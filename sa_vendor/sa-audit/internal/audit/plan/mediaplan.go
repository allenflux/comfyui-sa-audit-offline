package plan

import (
	"context"
	"encoding/base64"
	"fmt"
)

// 本文件决定一条审核请求的图片和视频帧以什么形式送给模型：
//   - 图片：要不要下载还原、怎么去重合并保序（ResolveImages）；线上 ConvertAll 打开，
//     所有图片都由本服务下载，编成 data URL 送模型，模型服务不需要出外网。
//   - 视频：抽帧后编成 data URI（FramesToMedia）。
// 外部能力（下载还原、取原始字节、抽帧）由 Deps 注入，测试里换成假的。

// 两条审核路的固定名，与 pipeline 的 Branches / Verdict.Reasons 同名。
const (
	BranchImageText = "image_text"
	BranchVideo     = "video"
)

// MediaRef 是送给模型的一张图：引擎消费 Ref（data URL 或 http(s) URL）；
// Bytes/Mime 只在注入的 Passthrough 取了原始字节时才有。
type MediaRef struct {
	Ref   string
	Bytes []byte
	Mime  string
}

// ConvertResult 是 urlconvert.Result 的 plan 本地子集，脱开对 urlconvert 的类型依赖
// （否则 plan 就把 imagebytes 之类拖进来了）。线上适配器只填 Status/URL。
type ConvertResult struct {
	Status string // "ok" | 其它（非 ok 即失败）
	URL    string // 还原后送模型的地址（线上是 data URL）
	Bytes  []byte
	Mime   string
}

// ImageConverter 还原「一批无后缀图」。ConvertBatch 必须返回与 urls 等长、按原序的结果。
type ImageConverter interface {
	ConvertBatch(ctx context.Context, urls []string) []ConvertResult
}

// PassthroughFetcher 取「带后缀图」的原始字节（离线批处理用）。
// 线上 Deps.Passthrough 为 nil。
type PassthroughFetcher interface {
	// Fetch 返回该 URL 的原始字节与 MIME，不转码不压缩。
	Fetch(ctx context.Context, url string) (data []byte, mime string, err error)
}

// VideoExtractor 抽帧，按出现顺序返回 JPEG 帧字节。
//
// ⚠️ 不带 SceneOptions：走 frames.ExtractScenes 且传零值，由 frames.withDefaults
// 兜成生效值（10/6/512/40s），不要另写常量。实现方在自己那层持有零值即可。
type VideoExtractor interface {
	ExtractScenes(ctx context.Context, src string) ([][]byte, error)
}

// Deps 是媒体解析的注入依赖。
type Deps struct {
	// Converter 还原无后缀图；nil 表示本部署不支持还原（无后缀图会以执行错误回绝）。
	Converter ImageConverter
	// Passthrough 取带后缀图的原始字节；nil（线上）表示不取。
	Passthrough PassthroughFetcher
	// Extractor 视频抽帧；nil 表示不支持视频（视频路以执行错误回绝）。
	Extractor VideoExtractor

	// ConvertAll 让带后缀图也交给 Converter（下载后送字节），不再把原 URL 交给模型自取。
	// 线上打开：模型服务不该依赖它自己出外网拉图。
	ConvertAll bool

	// Strict 收紧图片还原的容忍度：
	//   false（线上）——仅在「全部失败」时报错，部分失败照走。
	//   true （离线批处理）——任一还原/取字节失败即报错。
	Strict bool
}

// 未配置能力时的执行错误，文案与线上 pipeline 逐字一致，好让两边失败在日志里认得出同类。
var (
	errNoConverter = fmt.Errorf("图片地址不带后缀且未配置还原能力")
	errNoExtractor = fmt.Errorf("未配置视频抽帧能力")
)

// FramesToMedia 把抽帧字节拼成 MediaRef：Ref 是 data URI（引擎消费），Bytes 是帧字节。
func FramesToMedia(frames [][]byte) []MediaRef {
	media := make([]MediaRef, 0, len(frames))

	for _, f := range frames {
		media = append(media, MediaRef{
			Ref:   "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(f),
			Bytes: f,
			Mime:  "image/jpeg",
		})
	}

	return media
}

// ResolveImages 决定图文路的图片：要不要下载还原、怎么合并，产出有序 MediaRef。
func ResolveImages(ctx context.Context, raw []string, deps Deps) ([]MediaRef, error) {
	if len(raw) == 0 {
		return nil, nil
	}

	// ⚠️ 判据是「有没有任何一张带图片后缀」，不是逐张判。见 HasImageExtension。
	if HasImageExtension(raw) && !deps.ConvertAll {
		return resolvePassthrough(ctx, MergeImageLists(nil, raw), deps)
	}

	if deps.Converter == nil {
		return nil, errNoConverter
	}

	// 交给 Converter 前先去空格+去重保序（见 dedupImageURLs），与注入的 Converter 是否去重无关。
	raw = dedupImageURLs(raw)

	results := deps.Converter.ConvertBatch(ctx, raw)

	converted := make([]string, 0, len(results))
	byURL := make(map[string]ConvertResult, len(results))

	var failures int

	for _, r := range results {
		if r.Status == "ok" && r.URL != "" {
			converted = append(converted, r.URL)
			byURL[r.URL] = r

			continue
		}

		failures++
	}

	// Strict：任一还原失败即报错；非 Strict（线上）：只有全部失败才算失败，部分失败照走。
	if failures > 0 && (deps.Strict || len(converted) == 0) {
		// 全部失败的文案「图片还原全部失败」不要改：有调用方对错误文案做子串匹配（见 fetch.go statusError）。
		if len(converted) == 0 {
			return nil, fmt.Errorf("图片还原全部失败（%d 张）", failures)
		}

		return nil, fmt.Errorf("图片还原失败（%d 张）", failures)
	}

	// 无后缀图经 MergeImageLists 后只剩还原产物（原图无 feed 后缀，全被滤掉），
	// 所以每个 finalURL 都能在 byURL 里找到对应还原结果。
	final := MergeImageLists(converted, raw)
	if deps.ConvertAll {
		// 带后缀原图也已下载还原，raw 里的原 URL 不能再并进来（否则同一张图送两遍）。
		final = converted
	}

	media := make([]MediaRef, 0, len(final))

	for _, u := range final {
		ref := MediaRef{Ref: u}
		if r, ok := byURL[u]; ok {
			ref.Bytes = r.Bytes
			ref.Mime = r.Mime
		}

		media = append(media, ref)
	}

	return media, nil
}

// resolvePassthrough 处理带后缀图（ConvertAll 关闭时）：把原始 URL 交给模型（Ref=URL）；
// Passthrough 非 nil 时另取原始字节（不转码不压缩）。
func resolvePassthrough(ctx context.Context, urls []string, deps Deps) ([]MediaRef, error) {
	media := make([]MediaRef, 0, len(urls))

	for _, u := range urls {
		ref := MediaRef{Ref: u}

		if deps.Passthrough != nil {
			data, mime, err := deps.Passthrough.Fetch(ctx, u)
			if err != nil {
				return nil, fmt.Errorf("取带后缀图原始字节失败 %s: %w", u, err)
			}

			ref.Bytes = data
			ref.Mime = mime
		}

		media = append(media, ref)
	}

	return media, nil
}

// RefStrings 取每个 MediaRef 的 Ref，供线上引擎作为 AnalyzeRequest.Images 消费。
func RefStrings(media []MediaRef) []string {
	if len(media) == 0 {
		return nil
	}

	out := make([]string, len(media))
	for i, m := range media {
		out[i] = m.Ref
	}

	return out
}
