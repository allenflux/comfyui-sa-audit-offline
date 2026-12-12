package imagebytes

import (
	"strings"

	"github.com/gabriel-vasile/mimetype"
)

// SniffImageMIME 用 mimetype 认一下这是什么图片格式，认不出返回空串。
//
// 定位是手写魔术字节表（DetectMIME）的**补充**而不是替代：手写表管的是链路上真正
// 跑得通的那几种，判得死；这里补的是 JXL / JP2 这类没人手写过的长尾格式 ——
// 它们以前只会返回空，然后被 Content-Type 一路带到「静默传一张下游打不开的图」上面去。
//
// ⚠️ 调用顺序必须排在还原链（base64 / XOR / 内嵌扫描）**之后**：它一旦给出结论，
// 上面三条还原路径就全被跳过了。
//
// ── 关于门槛（对照旧版 Python 实现的 puremagic 版本，设计 §6.1）──
//
// Python 那边采信结论有三道门槛：置信度 ≥0.5、签名偏移落在 [0,64]、结论必须需要转码。
// **前两道在这里没有对应物，也不需要**：那是专为 puremagic 那些两三字节松散签名设的
// （wmf=\x01\x00 置信度 0.2、PNM 0.3、裸 JXL 码流 0.2、SVG 的 </svg> 记在偏移 -6），
// mimetype 是树形精确匹配器，既不给置信度也不给偏移，它本身不产生那类误判。
//
// **第三道必须保留**，它才是真正的护栏，且与用哪个库无关。挡的是两件已实测过的事：
//   - 任何 RIFF 容器（WAV / AVI）被判成 image/webp —— 而 webp 恰好原生放行，
//     采信它等于让一整段音频原样上传还报 ok；
//   - JP2 被判成 image/jpeg —— 照单全收就是把 JP2 当 JPEG 传下去。
//
// 写成「调 NeedsTranscode」而不是列一张已裁决类型表，是因为 MIME 别名防不胜防
// （实测 heic 会被叫成 image/heif，任何靠列举的名单都会被别名绕过去）。
//
// 另外它只认魔术字节、不验结构：坏图残片在它眼里照样是 image/jpeg。
// 所以它只负责「叫得出名字」，能不能用仍旧得过真解码器那一关（LooksLikeValidImage）。
func SniffImageMIME(data []byte) string {
	// 空输入快速返回。注意这条也测不出来 —— 空输入交给 mimetype 也会回落成
	// octet-stream 而被下面的 image/ 前缀门挡掉，删了行为不变。留着是省一次库调用。
	if len(data) == 0 {
		return ""
	}

	mt := mimetype.Detect(data)
	// ⚠️ 死分支：mimetype v1.4.15 的 Detect 恒返回合法 MIME，认不出会回落
	// application/octet-stream，永远不会是 nil。留着只是廉价防御 ——
	// 对应 Python 的 `if not matches: return None`，那一条在 puremagic 下**是可达的**
	// （那个库认不出会返回空列表）。两个库行为不同，不是移植错漏。
	if mt == nil {
		return ""
	}
	// String() 可能带参数（如 text/plain; charset=utf-8），只取类型本身
	mime := strings.ToLower(strings.TrimSpace(strings.SplitN(mt.String(), ";", 2)[0]))

	if !strings.HasPrefix(mime, "image/") {
		return ""
	}
	if !NeedsTranscode(mime) {
		return ""
	}

	return mime
}
