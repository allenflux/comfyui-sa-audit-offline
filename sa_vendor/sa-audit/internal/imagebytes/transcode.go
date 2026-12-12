package imagebytes

import (
	"bytes"
	"context"
	"image"
	"image/draw"
	"image/jpeg"
	"strings"
)

// jpegQualityForTranscode 是转码产物的质量。90 与旧版 Python 实现的 Pillow 版一致 ——
// 这一步是「换个下游认得的容器」，不是压缩，压缩由 CompressImageBytes 单独负责。
const jpegQualityForTranscode = 90

// goDecodable 用 Go 的解码器真解一遍。
//
// ⚠️ 与 Python 的 _pillow_can_decode 三态（能 / 不能 / 没装 Pillow）不同，
// 这里只有两态：Go 的解码器是编译进二进制的，永远在。
// 三态塌两态时哪条降级分支要整条删掉，见设计 §6.2 —— 不要在这里补一个假的第三态。
//
// 覆盖面：stdlib 的 jpeg/png/gif + x/image 的 webp/tiff/bmp（在 doc.go 里匿名 import 注册）。
// **不含** HEIC / AVIF / JXL / JP2 / ICO —— 那些只能靠 ffmpeg。
func goDecodable(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	_, _, err := image.Decode(bytes.NewReader(data))

	return err == nil
}

// goToJPEG 用 Go 的解码器把字节转成 JPEG，解不开返回 nil。
func goToJPEG(data []byte) []byte {
	if len(data) == 0 {
		return nil
	}
	src, format, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		logger.Errorf("[转码] Go 解码器解不开 | %v | %dB", err, len(data))

		return nil
	}

	out := flattenOntoWhite(src)

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: jpegQualityForTranscode}); err != nil {
		logger.Errorf("[转码] JPEG 编码失败 | %v | format=%s", err, format)

		return nil
	}

	return buf.Bytes()
}

// flattenOntoWhite 把图合成到白底上。
//
// 带透明通道的直接丢 alpha 会把透明区涂成黑的，先合成到白底再转，
// 才跟浏览器 / 看图器里看到的一致。
//
// 无脑对所有图都做一次：不透明图合成到白底结果不变，省掉一次「有没有 alpha」的判断
// （Go 里判 alpha 要看具体 image 类型，分支比合成本身还长）。
func flattenOntoWhite(src image.Image) image.Image {
	b := src.Bounds()
	canvas := image.NewRGBA(b)
	draw.Draw(canvas, b, image.White, image.Point{}, draw.Src)
	draw.Draw(canvas, b, src, b.Min, draw.Over)

	return canvas
}

// TranscodeToJPEG 把下游吃不下的格式转成 JPEG，返回（jpeg 字节, "image/jpeg"）。
// 两级都不行返回 (nil, "")，调用方保持原样，最后由 LooksLikeValidImage 那道关拦下来。
//
// 两级：先 Go 解码器（快、不起子进程），解不开再交给 ffmpeg。
// 这个兜底不是摆设 —— HEIC / AVIF / JXL / JP2 / ICO 就得靠它：Go 根本没有这些解码器，
// 而 ffmpeg 直接就能解，且解不开时会明确报错，不会硬转出一张空图。
//
// ctx 只用于约束 ffmpeg 那一级（Go 解码器是纯计算，不受 ctx 影响）。
func TranscodeToJPEG(ctx context.Context, data []byte) ([]byte, string) {
	// ⚠️ 判 len>0 而不是只判 nil：空字节不是一张图。
	// 这条契约要是破了，调用方会把空切片当成转码成功，最后上传一张 0 字节的图。
	if out := goToJPEG(data); len(out) > 0 {
		return out, "image/jpeg"
	}
	if out := ffmpegToJPEG(ctx, data); len(out) > 0 {
		logger.Infof("[转码] Go 解码器解不开，ffmpeg 兜底成功 | %dB → %dB", len(data), len(out))

		return out, "image/jpeg"
	}

	return nil, ""
}

// nativeMIMEs 是下游（oneapi / 模型服）确定吃得下的格式，原样交出去就行。
var nativeMIMEs = map[string]struct{}{
	"image/jpeg": {}, "image/png": {}, "image/gif": {}, "image/webp": {},
}

// exemptMIMEs 是不该拿位图那一套去碰的类型：
// SVG 是矢量文本，PDF 是文档（转 JPEG 会悄悄只剩第一页）。
//
// HEIC/AVIF 曾经也豁免在这里，现在拿掉了：Go 侧解不开它们时还有 ffmpeg 兜底，
// 两个解码器都打不开的 HEIC/AVIF 就该老实报错，而不是原样传给一个根本不认它的下游。
//
// ⚠️ "application/pdf" 这一条**当前不可达**，两个用处都够不着它：
//
//	· NeedsTranscode 里被 HasPrefix(mime, "image/") 那关提前 return false；
//	· LooksLikeValidImage 里被「非 image/* 一律放行」那条分支短路。
//
// 保留它是与旧版 Python 实现的 _EXEMPT_MIMES 逐条对齐（那边同样不可达），
// 并且它写下了意图：**PDF 是文档，任何时候都不该走位图那套**。
// 哪天前缀门的写法变了（比如改成也处理非 image 类型），这一条会立刻变成承重的。
var exemptMIMEs = map[string]struct{}{
	"image/svg+xml": {}, "application/pdf": {},
}

// NeedsTranscode 判断这个类型要不要转成 JPEG 再交给下游。
//
// ⚠️ 判据是**白名单**而不是黑名单：以前写死 {avif, heic} 两个，等于每冒出一种新格式
// 都得再改一次代码，而且在改之前一路静默通过。现在反过来 —— 只有确定下游吃得下的才原样放行。
//
// ⚠️ 入参契约：调用方必须传**已经去过空白、剥过参数**的 MIME。
// 本函数刻意不做归一化（与旧版 Python 实现的 needs_transcode 一致，那边也只 lower()）。
// 危险方向只有一个：**前导**空白 + 非原生 image 类型（如 " image/heic"）——
// HasPrefix 落空 → 返回 false → 一张下游读不了的图被原样放行，正是本函数要防的事。
// 尾随空白与带参数（image/jpeg; charset=x）都落在安全方向（多转一次，产物仍合法）。
// 现有调用方都已归一化：SniffImageMIME 自己 TrimSpace + 剥参数；
// convert.go 的 normaliseContentType 同样。新增调用方请照办。
func NeedsTranscode(mime string) bool {
	mime = strings.ToLower(mime)
	if !strings.HasPrefix(mime, "image/") {
		return false // PDF、压缩包之类不归这里管
	}
	_, native := nativeMIMEs[mime]
	_, exempt := exemptMIMEs[mime]

	return !native && !exempt
}
