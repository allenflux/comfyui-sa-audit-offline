package imagebytes

import (
	"bytes"
	"image"
	"image/jpeg"
	"image/png"
	"strings"

	xdraw "golang.org/x/image/draw"
)

// MaxImageSize 是压缩阈值，超过才压。与旧版 Python 实现的 MAX_IMAGE_SIZE 一致。
const MaxImageSize = 400 * 1024

// 质量梯与缩放梯，逐档与旧版 Python 实现的 Pillow 版对齐。
var (
	jpegQualityLadder = []int{75, 55, 35, 20, 10}
	scaleLadder       = []float64{0.7, 0.5, 0.35, 0.2}
)

// CompressImageBytes 把超过 400KB 的图压到阈值以下，返回（压缩后字节, 最终 mime）。
// 非图片或无需压缩则原样返回。
func CompressImageBytes(raw []byte, mime string) ([]byte, string) {
	if len(raw) <= MaxImageSize {
		return raw, mime
	}
	mime = strings.ToLower(mime)
	if !strings.HasPrefix(mime, "image/") {
		return raw, mime
	}

	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		// ⚠️ 绝不能像以前那样默默吞掉：压缩用的是解码器，它打不开就说明这堆字节
		// 很可能根本不是图，这个信号必须留在日志里。
		logger.Errorf("[压缩] 失败，保持原样 | %v | mime=%s | %dB", err, mime, len(raw))

		return raw, mime
	}

	// 有透明通道的 PNG 单独走一支：转 JPEG 会把透明区涂白，那是可见的画面变化。
	if mime == "image/png" && hasAlpha(src) {
		return compressPNG(raw, src)
	}

	// 其余一切（JPEG / 无 alpha 的 PNG / WebP / BMP / TIFF / GIF …）统一走 JPEG 梯。
	//
	// ⚠️ WebP 走到这里是**刻意**的（设计偏离清单第「甲」条）：
	// golang.org/x/image/webp 只有解码器没有编码器，纯 Go 压不出 WebP。
	// 对外影响只有 mime_type 从 image/webp 变成 image/jpeg，下游原生吃 JPEG。
	if out, ok := compressToJPEG(src); ok {
		logReduction(len(raw), len(out), mime, "image/jpeg")

		return out, "image/jpeg"
	}

	logger.Errorf("[压缩] 所有档位都没压到阈值以下，保持原样 | mime=%s | %dB", mime, len(raw))

	return raw, mime
}

// compressToJPEG 依次尝试质量梯 → 缩放梯 → 兜底档，第一个达标的就返回。
func compressToJPEG(src image.Image) ([]byte, bool) {
	flat := flattenOntoWhite(src)

	for _, q := range jpegQualityLadder {
		if out := encodeJPEG(flat, q); len(out) > 0 && len(out) <= MaxImageSize {
			return out, true
		}
	}

	// 质量降到底还太大 → 缩尺寸
	for _, scale := range scaleLadder {
		small := resize(flat, scale)
		if out := encodeJPEG(small, 55); len(out) > 0 && len(out) <= MaxImageSize {
			return out, true
		}
	}

	// 最后兜底：低质量 + 小尺寸。这一档**不再检查是否达标** —— 与 Python 一致，
	// 已经尽力了，返回最后的结果总好过原样交出一张几 MB 的图。
	if out := encodeJPEG(resize(flat, 0.2), 30); len(out) > 0 {
		return out, true
	}

	return nil, false
}

// compressPNG 处理带透明通道的 PNG：先试最高压缩率，不够就缩尺寸，始终保持 PNG。
func compressPNG(raw []byte, src image.Image) ([]byte, string) {
	enc := png.Encoder{CompressionLevel: png.BestCompression}

	if out := encodePNG(enc, src); len(out) > 0 && len(out) <= MaxImageSize {
		logReduction(len(raw), len(out), "image/png", "image/png")

		return out, "image/png"
	}

	best := raw
	for _, scale := range scaleLadder {
		out := encodePNG(enc, resize(src, scale))
		if len(out) == 0 {
			continue
		}
		best = out
		if len(out) <= MaxImageSize {
			logReduction(len(raw), len(out), "image/png", "image/png")

			return out, "image/png"
		}
	}

	// 已经尽力了，返回最后的结果（对齐 Python）
	logger.Errorf("[压缩] 带透明通道的 PNG 压不到阈值以下 | %dB → %dB", len(raw), len(best))

	return best, "image/png"
}

func encodeJPEG(img image.Image, quality int) []byte {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		logger.Errorf("[压缩] JPEG 编码失败 q=%d | %v", quality, err)

		return nil
	}

	return buf.Bytes()
}

func encodePNG(enc png.Encoder, img image.Image) []byte {
	var buf bytes.Buffer
	if err := enc.Encode(&buf, img); err != nil {
		logger.Errorf("[压缩] PNG 编码失败 | %v", err)

		return nil
	}

	return buf.Bytes()
}

// resize 按比例缩放。用 CatmullRom 近似 Pillow 的 LANCZOS ——
// 两者都是高质量重采样，产物不会逐字节一致，测试因此只断言
// 「尺寸落在预期档位、结果 ≤ 400KB、能被解码」，不断言字节相等。
func resize(src image.Image, scale float64) image.Image {
	b := src.Bounds()
	w := max(1, int(float64(b.Dx())*scale))
	h := max(1, int(float64(b.Dy())*scale))
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, b, xdraw.Over, nil)

	return dst
}

// hasAlpha 判断这张图是不是真的带透明像素。
//
// 只看类型不够：image.Decode 出来的 PNG 即使是 RGBA 类型也可能全不透明，
// 那种情况转 JPEG 完全无损失，没必要为它保住体积大得多的 PNG。
func hasAlpha(src image.Image) bool {
	b := src.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if _, _, _, a := src.At(x, y).RGBA(); a < 0xFFFF {
				return true
			}
		}
	}

	return false
}

func logReduction(before, after int, fromMIME, toMIME string) {
	pct := 0.0
	if before > 0 {
		pct = float64(before-after) / float64(before) * 100
	}
	logger.Infof("[压缩] %.1fKB → %.1fKB (%.0f%%) | %s → %s",
		float64(before)/1024, float64(after)/1024, pct, fromMIME, toMIME)
}
