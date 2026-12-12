package imagebytes

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand"
	"testing"
)

// makeBigJPEG 造一张一定超过 400KB 的 JPEG（高熵噪声，压不动）。
func makeBigJPEG(t *testing.T) []byte {
	t.Helper()

	return encodeNoise(t, "jpeg", 1600, 1200)
}

func makeBigPNG(t *testing.T, withAlpha bool) []byte {
	t.Helper()
	if withAlpha {
		return encodeNoise(t, "png-alpha", 1200, 900)
	}

	return encodeNoise(t, "png", 1200, 900)
}

func encodeNoise(t *testing.T, kind string, w, h int) []byte {
	t.Helper()
	// 固定种子：同一份输入每次跑得到同一个结果，压缩梯的档位断言才稳
	rng := rand.New(rand.NewSource(42))
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			a := uint8(255)
			if kind == "png-alpha" {
				a = uint8(rng.Intn(256))
			}
			img.Set(x, y, color.RGBA{
				uint8(rng.Intn(256)), uint8(rng.Intn(256)), uint8(rng.Intn(256)), a,
			})
		}
	}
	var buf bytes.Buffer
	var err error
	if kind == "jpeg" {
		err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 100})
	} else {
		err = png.Encode(&buf, img)
	}
	if err != nil {
		t.Fatal(err)
	}
	if buf.Len() <= MaxImageSize {
		t.Fatalf("样本只有 %d 字节，没超过 400KB，测不出压缩", buf.Len())
	}

	return buf.Bytes()
}

func TestCompressSkipsSmallImages(t *testing.T) {
	small := load(t, "plain_baseline.jpg")
	out, mime := CompressImageBytes(small, "image/jpeg")
	if !bytes.Equal(out, small) || mime != "image/jpeg" {
		t.Error("未超 400KB 的图应原样返回")
	}
}

func TestCompressSkipsNonImages(t *testing.T) {
	big := bytes.Repeat([]byte{0x41}, MaxImageSize+1000)
	out, mime := CompressImageBytes(big, "application/pdf")
	if !bytes.Equal(out, big) || mime != "application/pdf" {
		t.Error("非 image/* 不该被压缩")
	}
}

func TestCompressJPEG(t *testing.T) {
	big := makeBigJPEG(t)
	out, mime := CompressImageBytes(big, "image/jpeg")
	if mime != "image/jpeg" {
		t.Errorf("JPEG 压缩后仍应是 JPEG，得到 %q", mime)
	}
	if len(out) > MaxImageSize {
		t.Errorf("压缩后 %d 字节，仍超过 400KB", len(out))
	}
	if _, _, err := image.Decode(bytes.NewReader(out)); err != nil {
		t.Errorf("压缩产物解不开: %v", err)
	}
}

// TestCompressPNGWithoutAlphaBecomesJPEG：无透明通道时转 JPEG 更有效（对齐 Python）。
func TestCompressPNGWithoutAlphaBecomesJPEG(t *testing.T) {
	big := makeBigPNG(t, false)
	out, mime := CompressImageBytes(big, "image/png")
	if mime != "image/jpeg" {
		t.Errorf("无透明通道的大 PNG 应转成 JPEG，得到 %q", mime)
	}
	if len(out) > MaxImageSize {
		t.Errorf("压缩后 %d 字节，仍超过 400KB", len(out))
	}
	if _, _, err := image.Decode(bytes.NewReader(out)); err != nil {
		t.Errorf("压缩产物解不开: %v", err)
	}
}

func TestCompressPNGWithAlphaStaysPNG(t *testing.T) {
	big := makeBigPNG(t, true)
	out, mime := CompressImageBytes(big, "image/png")
	if mime != "image/png" {
		t.Errorf("有透明通道的 PNG 应保持 PNG（转 JPEG 会丢掉透明），得到 %q", mime)
	}
	if _, _, err := image.Decode(bytes.NewReader(out)); err != nil {
		t.Errorf("压缩产物解不开: %v", err)
	}
}

// TestCompressWebPBecomesJPEG 锁住设计偏离清单第「甲」条。
//
// golang.org/x/image/webp 只有解码器没有编码器，CGO_ENABLED=0 也用不了 libwebp 绑定，
// 所以超 400KB 的 WebP 走「其余格式 → JPEG」那条分支。对外影响只有返回的
// mime_type 从 image/webp 变成 image/jpeg，下游原生吃 JPEG，无害。
//
// ⚠️ 这个用例红了不要改断言 —— 先确认 x/image 是不是真的加了 webp 编码器。
func TestCompressWebPBecomesJPEG(t *testing.T) {
	// 用一张大 PNG 冒充 webp 输入：压缩链路只看 mime 决定走哪支，
	// 解码走的是 image.Decode（认得出真实格式），所以这样构造是有效的。
	big := makeBigPNG(t, false)
	out, mime := CompressImageBytes(big, "image/webp")
	if mime != "image/jpeg" {
		t.Errorf("超 400KB 的 WebP 应降级成 JPEG，得到 %q", mime)
	}
	if len(out) > MaxImageSize {
		t.Errorf("压缩后 %d 字节，仍超过 400KB", len(out))
	}
}

// TestCompressFailureKeepsOriginal：压缩失败不该让整个转换失败，
// 但也**不能默默吞掉** —— 解码器打不开就说明这堆字节很可能根本不是图，
// 这个信号必须留在日志里（人工看日志验证，用例只断言不崩、原样返回）。
func TestCompressFailureKeepsOriginal(t *testing.T) {
	junk := bytes.Repeat([]byte{0x5B}, MaxImageSize+2000)
	out, mime := CompressImageBytes(junk, "image/jpeg")
	if !bytes.Equal(out, junk) || mime != "image/jpeg" {
		t.Error("解不开时应原样返回，不该崩也不该产出别的东西")
	}
}
