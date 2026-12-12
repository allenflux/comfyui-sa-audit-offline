// Package frames 是视频「同步抽帧」的叶子实现：给定视频地址（或本地文件路径），
// shell 出 ffmpeg 抽若干张代表帧，按出现顺序返回 JPEG 字节。**纯 stdlib**，
// 不碰 MySQL / 对象存储 / go-zero。
//
// 做法是「场景切变检测」：用 ffmpeg 的 select='gt(scene,T)' 取切变处的帧，
// 缺省参数沿用旧版抽帧插件（threshold=10 / max_frames=6 / max_resolution=512）。
// ⚠️ 旧版的 min_scene_len（最短场景长度）没有对应实现——ffmpeg 的 select 滤镜没有这个参数，
// 所以同一段视频与旧版抽到的帧可能不同。
// 这是视频路一致率的主要来源之一，量的时候要算在这上面，别去怀疑提示词。
package frames

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"time"
)

// SceneOptions 是抽帧参数，字段与旧版插件的同名参数一一对应。
type SceneOptions struct {
	// Threshold 是场景切变阈值，旧版插件传的是 10。插件那侧多半是百分比，
	// ffmpeg 的 scene 分值是 0~1，所以这里按 /100 换算（10 → 0.1）。
	// ⚠️ 这个换算是**推断**，不是查到的。
	Threshold float64
	// MaxFrames 是最多抽几帧。旧版是 6。
	//
	// 6 这个数看着少，是旧版受输出长度上限逼出来的；本包没有那个限制，但先照抄：
	// 帧数变了判定就会变。
	MaxFrames int
	// MaxResolution 是长边像素上限，旧版是 512。
	MaxResolution int
	// ProcessTimeout 是 ffmpeg 子进程预算，旧版节点上是 40s。
	ProcessTimeout time.Duration
}

// 缺省值取自旧版 `视频关键帧提取` 节点 2026-09-22 的导出。
//
// ⚠️ 这是「线上生效值」的**唯一来源**：线上装配 audit.Service 时传 SceneOptions 零值，
// 由 withDefaults 兜成这四个数。
const (
	DefaultSceneThreshold     = 10.0
	DefaultSceneMaxFrames     = 6
	DefaultSceneMaxResolution = 512
	DefaultSceneTimeout       = 40 * time.Second
)

func (o SceneOptions) withDefaults() SceneOptions {
	if o.Threshold <= 0 {
		o.Threshold = DefaultSceneThreshold
	}

	if o.MaxFrames <= 0 {
		o.MaxFrames = DefaultSceneMaxFrames
	}

	if o.MaxResolution <= 0 {
		o.MaxResolution = DefaultSceneMaxResolution
	}

	if o.ProcessTimeout <= 0 {
		o.ProcessTimeout = DefaultSceneTimeout
	}

	return o
}

// ExtractScenes 从视频地址（或本地文件路径）抽若干张代表帧，按出现顺序返回 JPEG 字节。
//
// src 既可以是 http(s) URL（线上审核路直接喂给 ffmpeg 拉流），也可以是本地文件路径
// ——ffmpeg 两者都吃，本函数不区分。
//
// 返回空切片而不是错误的情况：视频能打开但一帧都抽不出来（太短、全黑、纯音频）。
// 调用方要把「抽不出帧」与「抽帧失败」区分开——前者该按「无内容」放行，
// 后者该按执行错误回 error=1。
func ExtractScenes(ctx context.Context, src string, opt SceneOptions) ([][]byte, error) {
	opt = opt.withDefaults()

	t, err := lookupFFmpeg()
	if err != nil {
		return nil, fmt.Errorf("ffmpeg 不可用: %w", err)
	}

	outDir, err := os.MkdirTemp("", "vfscene_")
	if err != nil {
		return nil, fmt.Errorf("建临时目录: %w", err)
	}
	// 帧是业务方的内容，跑完就删。不 defer 在更外层是因为读完字节之后
	// 这个目录就再没人用了，留着只会在容器里堆垃圾。
	defer os.RemoveAll(outDir)

	paths := t.extractScenes(ctx, src, outDir, opt)
	if len(paths) == 0 {
		// 切变检测抽不到帧是常见情况：静止画面、单场景短视频都会这样。
		// 退回按 I 帧抽——旧版插件大概率也有类似兜底，否则一段静止视频
		// 就什么都审不到、直接放行了。
		paths = t.extractScenesFallback(ctx, src, outDir, opt)
	}

	frames := make([][]byte, 0, len(paths))

	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil || len(b) == 0 {
			continue
		}

		frames = append(frames, b)
	}

	return frames, nil
}

// extractScenes 跑一次切变检测抽帧，回按序号排好的文件路径。
func (t *ffmpegTools) extractScenes(ctx context.Context, src, outDir string, opt SceneOptions) []string {
	vf := fmt.Sprintf("select='gt(scene,%.4f)',%s", opt.Threshold/100, scaleFilter(opt.MaxResolution))

	return t.runFrameExtract(ctx, src, outDir, "scene", vf, opt)
}

// extractScenesFallback 在切变检测一帧都没抽到时退回 I 帧。
func (t *ffmpegTools) extractScenesFallback(ctx context.Context, src, outDir string, opt SceneOptions) []string {
	vf := fmt.Sprintf(`select=eq(pict_type\,I),%s`, scaleFilter(opt.MaxResolution))

	return t.runFrameExtract(ctx, src, outDir, "ikey", vf, opt)
}

func (t *ffmpegTools) runFrameExtract(ctx context.Context, src, outDir, tag, vf string, opt SceneOptions) []string {
	runCtx, cancel := context.WithTimeout(ctx, opt.ProcessTimeout)
	defer cancel()

	pattern := filepath.Join(outDir, tag+"-%03d.jpg")

	cmd := exec.CommandContext(runCtx, t.ffmpeg,
		"-nostdin", "-y",
		// 远端读写超时与同包其它子进程一致：慢源不能把整个审核请求拖到网关超时。
		"-rw_timeout", rwTimeoutUS,
		"-fflags", "+genpts",
		"-i", src,
		"-an", "-vf", vf,
		"-vsync", "vfr",
		"-frames:v", strconv.Itoa(opt.MaxFrames),
		"-q:v", "2",
		pattern,
	)
	// 与同包其它抽帧一样：超时/失败都不看返回码，只看目录里落了什么。
	// ffmpeg 抽到一半被掐掉时前几帧仍然是完整可用的。
	_ = cmd.Run()

	return sortedFrames(outDir, tag)
}

// scaleFilter 把长边压到 max 以内，短边等比，且不放大（只缩不放）。
//
// 不放大很重要：源本来就小于 512 时放大既不会让模型看得更清，
// 又会让 base64 体积翻几倍、白烧 token。
func scaleFilter(max int) string {
	return fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease", max, max)
}

// sortedFrames 收集 tag-NNN.jpg 并按序号排序。
func sortedFrames(outDir, tag string) []string {
	entries, err := os.ReadDir(outDir)
	if err != nil {
		return nil
	}

	type item struct {
		idx  int
		path string
	}

	var items []item

	prefix := tag + "-"

	for _, e := range entries {
		name := e.Name()
		if len(name) < len(prefix)+7 || name[:len(prefix)] != prefix || filepath.Ext(name) != ".jpg" {
			continue
		}

		idx, err := strconv.Atoi(name[len(prefix) : len(prefix)+3])
		if err != nil {
			continue
		}

		p := filepath.Join(outDir, name)
		if info, err := os.Stat(p); err != nil || info.Size() == 0 {
			continue
		}

		items = append(items, item{idx: idx, path: p})
	}

	sort.Slice(items, func(i, j int) bool { return items[i].idx < items[j].idx })

	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.path)
	}

	return out
}
