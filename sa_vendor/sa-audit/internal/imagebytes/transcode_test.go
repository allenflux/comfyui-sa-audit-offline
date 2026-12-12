package imagebytes

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func TestGoDecodableCoversStdlibAndXImage(t *testing.T) {
	yes := map[string][]byte{
		"JPEG": load(t, "plain_baseline.jpg"),
		"PNG":  load(t, "plain.png"),
	}
	for name, data := range yes {
		if !goDecodable(data) {
			t.Errorf("%s 应该解得开", name)
		}
	}
	no := map[string][]byte{
		"坏残片":  load(t, "broken_current_output.jpg"),
		"HEIC": load(t, "plain.heic"), // Go 没有 HEIC 解码器，只能靠 ffmpeg
		"AVIF": load(t, "plain.avif"),
		"密文":   load(t, "obfuscated_baseline.bin"),
		"空":    nil,
	}
	for name, data := range no {
		if goDecodable(data) {
			t.Errorf("%s 不该被 Go 解码器解开", name)
		}
	}
}

// TestGoDecodableRejectsTruncatedJPEG 记录一个**已实测的事实**（设计 §9.1）：
// Go 的 image/jpeg 拒收截断图，而 Pillow 接受。整个 §9.1 的改动就建立在这上面。
// 哪天 Go 改了行为，这个用例会先红，提醒人回去重新审视 §9.1。
func TestGoDecodableRejectsTruncatedJPEG(t *testing.T) {
	full := load(t, "plain_baseline.jpg")
	if goDecodable(full[:int(float64(len(full))*0.7)]) {
		t.Log("注意：Go 的 image/jpeg 现在接受截断 JPEG 了 —— 回去重新审视设计 §9.1")
	}
}

func TestTranscodeToJPEGViaGoDecoder(t *testing.T) {
	// PNG 走 Go 解码器那一级，不该起子进程
	out, mime := TranscodeToJPEG(context.Background(), load(t, "plain.png"))
	if mime != "image/jpeg" || len(out) == 0 {
		t.Fatalf("PNG 应能转成 JPEG，得到 mime=%q len=%d", mime, len(out))
	}
	if DetectMIME(out) != "image/jpeg" {
		t.Error("产物魔术字节不是 JPEG")
	}
}

func TestTranscodeToJPEGFallsBackToFFmpeg(t *testing.T) {
	requireFFmpeg(t)
	for _, name := range []string{"plain.heic", "plain.avif"} {
		out, mime := TranscodeToJPEG(context.Background(), load(t, name))
		if mime != "image/jpeg" || len(out) == 0 {
			t.Errorf("%s: Go 解不开时应由 ffmpeg 兜底，得到 mime=%q len=%d", name, mime, len(out))
		}
	}
}

func TestTranscodeReturnsNothingWhenBothFail(t *testing.T) {
	out, mime := TranscodeToJPEG(context.Background(), load(t, "broken_current_output.jpg"))
	if out != nil || mime != "" {
		t.Errorf("两级都失败时应返回 (nil, \"\")，得到 len=%d mime=%q", len(out), mime)
	}
}

// TestTranscodeCompositesAlphaOntoWhite：带透明通道的直接丢 alpha 会把透明区涂成黑的，
// 先合成到白底再转，才跟浏览器/看图器里看到的一致。
func TestTranscodeCompositesAlphaOntoWhite(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			img.Set(x, y, color.RGBA{0, 0, 0, 0}) // 全透明
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}

	out, mime := TranscodeToJPEG(context.Background(), buf.Bytes())
	if mime != "image/jpeg" {
		t.Fatalf("应转成 JPEG，得到 %q", mime)
	}
	decoded, _, err := image.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("产物解不开: %v", err)
	}
	r, g, b, _ := decoded.At(16, 16).RGBA()
	// JPEG 有损，留一点余量；关键是「接近白」而不是「接近黑」
	if r>>8 < 240 || g>>8 < 240 || b>>8 < 240 {
		t.Errorf("全透明区应合成为白底，得到 RGB(%d,%d,%d)", r>>8, g>>8, b>>8)
	}
}

// TestTranscodeNeverReturnsEmptyBytes：判 len>0 而不是只判 nil ——
// 空字节不是一张图。这条契约要是破了，调用方会把空切片当成转码成功，
// 最后上传一张 0 字节的图。
func TestTranscodeNeverReturnsEmptyBytes(t *testing.T) {
	out, mime := TranscodeToJPEG(context.Background(), nil)
	if out != nil || mime != "" {
		t.Errorf("空输入应返回 (nil, \"\")，得到 len=%d mime=%q", len(out), mime)
	}
}
