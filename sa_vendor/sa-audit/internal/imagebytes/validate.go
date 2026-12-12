package imagebytes

import (
	"context"
	"strings"
)

// LooksLikeValidImage 是上传对象存储之前的最后一道关：这堆字节真的是一张能用的图吗？
//
// 加这道关是因为：就算不走硬切那条路，原始密文照样会被 Content-Type
// （text/base64.jpg）规范化成 image/jpeg 原样传上去，接口仍旧返回 ok。
// **静默失败比报错危险得多** —— 下游拿着坏图去审核，台账上却全是绿的。
func LooksLikeValidImage(ctx context.Context, data []byte, mime string) bool {
	if len(data) == 0 {
		return false
	}

	mime = strings.ToLower(mime)
	if _, exempt := exemptMIMEs[mime]; exempt {
		return true
	}
	// 非图片类型（压缩包之类）不归这道关管
	if mime != "" && !strings.HasPrefix(mime, "image/") {
		return true
	}

	// 到这里剩下的全是 image/*（或空 mime）。
	//
	// 这里原先还有一句「不在已知位图类型里就直接放行」——那是识别面窄的时候留下的口子：
	// 认不出来的格式压根走不到这一步。现在 SniffImageMIME 认得出 JXL/JP2 一大堆长尾格式，
	// 再放行就等于把「下游打不开」写成一个静默的 ok。
	isJPEG := mime == "image/jpeg" || (mime == "" && len(data) >= 2 && data[0] == 0xFF && data[1] == 0xD8)

	// 结构齐全就放行，最快的一条路
	if isJPEG && ProbeJPEG(data) != nil {
		return true
	}

	// 真解码器说了算
	if goDecodable(data) {
		return true
	}

	// ⚠️⚠️ Python 在这个位置有一句刻意的提前返回：
	//
	//     if is_jpeg:
	//         # 结构探测和 Pillow 两道都说不行，那就是不行，不值得再起一个子进程。
	//         return False
	//
	// **Go 侧必须没有这一句**（设计 §9.1）。理由是 Go 的解码器比 Pillow 严：
	//
	//   输入              Pillow(LOAD_TRUNCATED)  Go image/jpeg        ffmpeg
	//   完整 JPEG          解得开                   解得开                rc=0
	//   截断 90/70/50%     解得开                   拒收 short Huffman    rc=0 产物正常
	//   坏残片             解不开                   解不开                rc≠0（拒收）
	//
	// Python 敢不问 ffmpeg，是因为 Pillow 已经把截断图收下了，走到那句提前返回的
	// 只剩真正的坏残片。Go 的解码器不收截断图 —— 照搬那句就会把「CDN 抖动截断、
	// 浏览器照样显示大半张」的图判死。
	//
	// 而放开之后坏残片那个洞不会被重开：实测 ffmpeg 明确拒收它、返回非 0。
	// 也就是说 Go 用三个法官达到 Python 两个法官的同一个结论。
	//
	// 代价是坏残片会多起一次 ffmpeg 子进程。可接受 —— 坏图是少数路径，
	// 而把好图判死是天天都会发生的事。
	//
	// TestValidImageAcceptsTruncatedJPEG 与
	// TestBrokenRemnantStillRejectedEvenThoughJPEGNowAsksFFmpeg 两个用例锁着这条，
	// 它们必须成对存在。
	//
	// ⚠️ 还有一条连带后果：因为这里已经问过 ffmpeg，ConvertOne 里 4.5 那个
	// 「末次转码抢救」就永远救不回任何东西了（本函数为 false ⟺ 两个解码器都失败
	// ⟺ TranscodeToJPEG 必然失败），所以那段已被删除，见设计偏离清单第「辛」条。
	// **若哪天把上面那句提前返回加回来，救援分支必须一并加回来。**
	// TestRescueIsUnreachable 用穷举锁着这条蕴含关系。
	return ffmpegCanDecode(ctx, data)
}
