package urlconvert

import (
	"context"
	"encoding/base64"
	"fmt"
	"mime"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/imagebytes"
)

// Result 是单个 URL 的处理结果。
//
// ⚠️ 除 original_url / status 外**全部带 omitempty**，这是刻意的：
// 旧版 Python 实现那边是往 dict 里按需塞键，image_url 分支只有 {original_url,status,type,url}、
// s3_url 分支多 {mime_type,size}、error 分支只有 {original_url,status,error}。
// 不加 omitempty，业务方会看到一堆凭空多出来的空字段。
//
// （这与 internal/response.Body 那三个字段「一律不加 omitempty」不矛盾：
// 那边是外壳，靠三个键齐全才认得出；这边是业务对象，形状本来就是变的。）
type Result struct {
	OriginalURL string `json:"original_url"`
	Status      string `json:"status"`
	Type        string `json:"type,omitempty"`
	URL         string `json:"url,omitempty"`
	MimeType    string `json:"mime_type,omitempty"`
	Size        int    `json:"size,omitempty"`
	Error       string `json:"error,omitempty"`
}

// imageExtensions 是「URL 带这些扩展名才视为图片地址」的集合。
var imageExtensions = map[string]struct{}{
	".jpg": {}, ".jpeg": {}, ".png": {}, ".gif": {}, ".webp": {},
	".bmp": {}, ".svg": {}, ".ico": {}, ".tiff": {}, ".tif": {},
}

// extToMIME 供 Content-Type 复合子类型规范化用（text/base64.jpg → image/jpeg）。
var extToMIME = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png",
	".gif": "image/gif", ".webp": "image/webp", ".bmp": "image/bmp",
	".svg": "image/svg+xml", ".ico": "image/x-icon",
	".tiff": "image/tiff", ".tif": "image/tiff",
	".heic": "image/heic", ".avif": "image/avif", ".pdf": "application/pdf",
}

// Service 是这条链路的入口。
type Service struct {
	fetcher  fetchSource
	uploader Uploader

	// alwaysDownload 关掉第 1 步「带图片后缀直接返回原 URL」，一律下载→还原→上传，见 AlwaysDownload。
	alwaysDownload bool

	// globalSem 是进程级的在途转换名额，**必须由所有请求共享**才有意义 ——
	// 所以放在这里而不是 ConvertBatch 里现开（那样只管得住单个请求内部）。
	// 生产里 Service 是 svcCtx.URLConvert，启动时构造一次的单例。
	//
	// ⚠️ 只能经 NewService 构造。绕过去直接写 &Service{...} 的话这里是 nil，
	// 而往 nil channel 上发送是**永久阻塞** —— 表现是请求全部挂到预算超时，
	// 比 panic 难查得多。
	globalSem chan struct{}

	// budget 是整批的总预算，零值表示用 defaultBudget。
	// 留成字段只为让测试能把 30s 缩成几百毫秒 —— 生产代码永远不设它。
	budget time.Duration
}

func NewService(uploader Uploader) *Service {
	return &Service{
		fetcher:   newFetcher(),
		uploader:  uploader,
		globalSem: make(chan struct{}, globalConcurrency),
	}
}

// AlwaysDownload 让带图片后缀的地址也下载下来交给 uploader，不再把原 URL 直接交给模型。
//
// sa-audit 的模型是集群里的 vLLM：让它自己去外网拉图，对方站点会拦它的 UA
// （2026-10-20 部署后 Wikimedia 回 403），而 vLLM 的 403 又会被解析层当成「内容拦截」。
// 由本服务带浏览器 UA 下载、编成 data URL 送过去，模型就不需要出外网。
func (s *Service) AlwaysDownload() *Service {
	s.alwaysDownload = true

	return s
}

// NewServiceWithFetcher 造一个用注入 Fetcher 取字节的 Service（测试、离线批处理用）：Fetcher 读
// 缓存原始字节（不出网、确定性），Uploader 把处理后的字节写成 resolved 文件。ConvertOne 的
// 还原/转码/压缩链与线上共用同一份代码，只把「下载」这一步换掉。
func NewServiceWithFetcher(uploader Uploader, fetcher Fetcher) *Service {
	return &Service{
		fetcher:   externalFetcher{fetcher},
		uploader:  uploader,
		globalSem: make(chan struct{}, globalConcurrency),
	}
}

// ConvertOne 处理单个 URL。步骤编号与旧版 Python 实现 url_utils._convert_single_url 对齐，
// **顺序一步都不能换** —— 每一步的位置都有实测样本顶着（见设计 §6）。
func (s *Service) ConvertOne(ctx context.Context, rawURL string) Result {
	res := Result{OriginalURL: rawURL, Status: "ok"}

	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return errResult(res, "URL 为空")
	}

	parsed, err := url.Parse(rawURL)
	if err != nil {
		return errResult(res, err.Error())
	}
	urlPath := strings.ToLower(parsed.Path)

	// ── 1. 带图片扩展名 → 直接返回原 URL（但后缀不可全信，先探一眼真实格式）──
	if ext := path.Ext(urlPath); ext != "" && !s.alwaysDownload {
		if _, isImageExt := imageExtensions[ext]; isImageExt {
			sniffed := s.fetcher.sniffRemoteMIME(ctx, rawURL)
			if imagebytes.NeedsTranscode(sniffed) {
				// 后缀骗人：叫 .jpg 其实是 AVIF/HEIC。原样透传的话下游根本不认，
				// 而这条分支从不下载内容，链路上没有一环会发现。落到下面走转码。
				logger.Infof("[URL处理] 后缀是 %s 实际是 %s，改走下载转码 | %s", ext, sniffed, rawURL)
			} else {
				res.Type = "image_url"
				res.URL = rawURL
				logger.Infof("[URL处理] image_url | 直接返回 | %s", rawURL)

				return res
			}
		}
	}

	// ── 2. 下载 ──
	raw, contentType, err := s.fetcher.download(ctx, rawURL)
	if err != nil {
		logger.Errorf("[URL处理] error | %v | %s", err, rawURL)

		return errResult(res, err.Error())
	}

	// ── 3. 识别与还原链（顺序即优先级）──
	detected := imagebytes.DetectMIME(raw)

	// 3.1 魔术字节认不出 → 试 base64（上游可能返回 base64 文本而非二进制）
	if detected == "" {
		if decoded, decodedMIME := tryBase64(raw); decodedMIME != "" {
			raw, detected = decoded, decodedMIME
			logger.Infof("[URL处理] base64解码成功 → 真实MIME: %s | %s", detected, rawURL)
		}
	}

	// 3.2 还都失败 → 头部可能被循环 XOR 混淆了，按已知明文反推密钥还原
	if detected == "" {
		if recovered, recoveredMIME := imagebytes.RecoverImage(raw); recoveredMIME != "" {
			raw, detected = recovered, recoveredMIME
			logger.Infof("[URL处理] 混淆头还原成功 → %s | %dB | %s", detected, len(raw), rawURL)
		}
	}

	// 3.3 再不行 → 扫描前面挂了垃圾头、后面跟着一张完整图片的情况
	if detected == "" {
		if extracted, extractedMIME := imagebytes.FindEmbeddedImage(raw); extractedMIME != "" {
			raw, detected = extracted, extractedMIME
		}
	}

	// 3.4 还原链全部走完仍认不出 → 最后请 mimetype 扩面（JXL / JP2 这类长尾格式）。
	//     ⚠️ 顺序必须排在还原链之后：它一旦给出结论，上面三条还原路径就全被跳过了。
	if detected == "" {
		if sniffed := imagebytes.SniffImageMIME(raw); sniffed != "" {
			detected = sniffed
			logger.Infof("[URL处理] 手写表认不出，mimetype 认出 %s | %s", sniffed, rawURL)
		}
	}

	// ── 4. 定 MIME（优先级：魔术字节 > Content-Type > URL 扩展名 > 兜底）──
	finalMIME := detected
	if finalMIME == "" {
		finalMIME = normaliseContentType(contentType, rawURL)
	}
	if finalMIME == "" || finalMIME == "application/octet-stream" {
		if guessed := mime.TypeByExtension(path.Ext(urlPath)); guessed != "" {
			finalMIME = strings.SplitN(guessed, ";", 2)[0]
		}
	}
	if finalMIME == "" {
		finalMIME = "application/octet-stream"
	}

	// 4.4 下游吃不下的格式统一转成 JPEG 再交出去。
	//     转不了就保持原样 —— 上传一张下游不认的图，总好过传一张空的；
	//     真到了「谁都解不开」那一步，下面 4.5 那道关会把它拦成 error。
	if imagebytes.NeedsTranscode(finalMIME) {
		if converted, convertedMIME := imagebytes.TranscodeToJPEG(ctx, raw); convertedMIME != "" {
			before := len(raw)
			raw, finalMIME = converted, convertedMIME
			logger.Infof("[URL处理] 转码 %.1fKB → %.1fKB %s | %s",
				float64(before)/1024, float64(len(raw))/1024, finalMIME, rawURL)
		} else {
			logger.Errorf("[URL处理] 转码失败，保持原样 | mime=%s | %.1fKB | %s",
				finalMIME, float64(len(raw))/1024, rawURL)
		}
	}

	// 4.5 上传前把关：确认这真的是一张能解码的图，而不是没还原出来的密文。
	//     少了这一步，原始密文会被 Content-Type(text/base64.jpg) 规范化成 image/jpeg
	//     原样传上去，接口照样返回 ok —— 下游拿着坏图去审核，台账上却全是绿的。
	//
	// ⚠️ 这里**没有**旧版 Python 实现那个「末次转码抢救」——它在 Go 侧可证明不可达
	//    （设计偏离清单第「辛」条）：
	//        LooksLikeValidImage == false ⟺ goDecodable 失败 且 ffmpegCanDecode 失败
	//        TranscodeToJPEG    成功      ⟺ goToJPEG 成功   或 ffmpegToJPEG 成功
	//    两者问的是同一对解码器，所以进得了救援就必然救不回来。
	//
	//    根因是第「己」条：Python 的 LooksLikeValidImage 里有句 `if is_jpeg: return False`
	//    （不问 ffmpeg 就返回 false），正是那句让救援有活干；Go 为了救回截断图删掉了它。
	//    **若哪天把那句提前返回加回来，这里的救援必须一并加回来。**
	//
	//    删掉的收益是实打实的：最坏情况单条 URL 从 4 次串行 ffmpeg（60s，后 2 次必然失败）
	//    降到 2 次（30s），正好落在 ConvertBatch 的 30s 预算内。
	if !imagebytes.LooksLikeValidImage(ctx, raw, finalMIME) {
		// 这句话是写给业务方看的，不是写给我们自己看的。走到这里意味着还原链
		// （base64/XOR/内嵌扫描）和转码都试过了仍然解不开 —— 同一个 URL 再
		// 请求多少次都是这个结果，所以要明说「重试无效」，让对方去查图源而不是
		// 排队重试。诊断细节（head16 等）留在下面那行日志里，别塞进对外文案。
		logger.Errorf("[URL处理] error | 图片校验不通过 | mime=%s | %dB | head16=%x | %s",
			finalMIME, len(raw), raw[:min(len(raw), 16)], rawURL)

		return errResult(res, fmt.Sprintf(
			"图片格式无法解析: %s。该错误重试无效，请确认图片格式或联系我们适配"+
				"(上游声明 Content-Type=%s, 实际大小=%dB)", rawURL, finalMIME, len(raw)))
	}

	// ── 5. 图片超过 400KB 则压缩 ──
	if len(raw) > imagebytes.MaxImageSize && (strings.HasPrefix(finalMIME, "image/") || detected != "") {
		raw, finalMIME = imagebytes.CompressImageBytes(raw, finalMIME)
	}

	// ── 6. 上传到 MinIO/S3 ──
	s3URL, err := s.uploader.UploadBytes(ctx, raw, finalMIME)
	if err != nil {
		logger.Errorf("[URL处理] error | %v", err)

		return errResult(res, err.Error())
	}

	logger.Infof("[URL处理] 已还原 | %.1fKB | %s | %s", float64(len(raw))/1024, finalMIME, rawURL)
	// Type 沿用 /api/url/convert 时代的取值（s3_url = 还原过的字节），在 sa-audit 里 URL 实际是 data URL。
	res.Type = "s3_url"
	res.URL = s3URL
	res.MimeType = finalMIME
	res.Size = len(raw)

	return res
}

// tryBase64 试着把响应体当 base64 文本解开，成功返回（字节, mime）。
//
// 处理四种变体：data: 前缀、中间的换行/空格、缺失的 padding、URL-safe 字母表。
func tryBase64(raw []byte) ([]byte, string) {
	text := strings.TrimSpace(string(raw))

	// 去掉可能的 data:image/xxx;base64, 前缀
	if head, rest, found := strings.Cut(text, ","); found && strings.Contains(head, "base64") {
		text = rest
	}
	// 去除所有空白字符（中间换行/空格会打断解码）
	text = strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\v' || r == '\f' {
			return -1
		}

		return r
	}, text)
	if text == "" {
		return nil, ""
	}
	// 补齐缺失的 padding
	if pad := len(text) % 4; pad != 0 {
		text += strings.Repeat("=", 4-pad)
	}

	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		decoded, err := enc.DecodeString(text)
		if err != nil {
			continue
		}
		if m := imagebytes.DetectMIME(decoded); m != "" {
			return decoded, m
		}
	}

	return nil, ""
}

// normaliseContentType 把上游声明的 Content-Type 收拾成一个正经 MIME，收拾不了返回空串。
//
// 两件事：剥掉参数（; charset=…），以及规范化复合子类型 ——
// 上游那套 text/base64.jpg 要变成 image/jpeg，否则后面的白名单判断全都对不上。
func normaliseContentType(contentType, rawURL string) string {
	ct := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	if ct == "" || strings.Count(ct, "/") != 1 || strings.Contains(ct, " ") {
		return ""
	}

	_, sub, _ := strings.Cut(ct, "/")
	if idx := strings.LastIndex(sub, "."); idx >= 0 {
		if m, ok := extToMIME["."+sub[idx+1:]]; ok {
			logger.Infof("[URL处理] MIME规范化: %s → %s | %s", ct, m, rawURL)

			return m
		}
	}

	return ct
}

func errResult(res Result, msg string) Result {
	res.Status = "error"
	res.Type = ""
	res.URL = ""
	res.MimeType = ""
	res.Size = 0
	res.Error = msg

	return res
}
