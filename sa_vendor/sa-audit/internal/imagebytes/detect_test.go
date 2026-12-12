package imagebytes

import (
	"bytes"
	"strings"
	"testing"
)

func TestDetectMIMEKnownFormats(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"JPEG", []byte{0xFF, 0xD8, 0xFF, 0xE0}, "image/jpeg"},
		{"JPEG 恰好 3 字节", []byte{0xFF, 0xD8, 0xFF}, "image/jpeg"}, // 钉住 len(data) < 3 这个下限
		{"PNG", []byte("\x89PNG\r\n\x1a\n----"), "image/png"},
		{"GIF87a", []byte("GIF87a--------"), "image/gif"},
		{"GIF89a", []byte("GIF89a--------"), "image/gif"},
		{"WebP", append([]byte("RIFF\x00\x00\x00\x00WEBP"), make([]byte, 8)...), "image/webp"},
		{"BMP", []byte("BM------------"), "image/bmp"},
		{"TIFF-LE", []byte("II*\x00--------"), "image/tiff"},
		{"TIFF-BE", []byte("MM\x00*--------"), "image/tiff"},
		{"ICO", []byte{0x00, 0x00, 0x01, 0x00, 1, 0, 0, 0, 0, 0, 0, 0}, "image/x-icon"},
		{"PDF", []byte("%PDF-1.7----"), "application/pdf"},
		{"太短", []byte{0xFF, 0xD8}, ""},
		{"空", nil, ""},
		{"纯垃圾", []byte("not an image at all"), ""},
	}
	for _, c := range cases {
		if got := DetectMIME(c.data); got != c.want {
			t.Errorf("%s: DetectMIME()=%q，期望 %q", c.name, got, c.want)
		}
	}
}

func TestDetectMIMEHeifFamily(t *testing.T) {
	// ftyp 容器：前 4 字节是长度、5-8 是 "ftyp"、9-12 是子类型。
	box := func(subtype string) []byte {
		b := make([]byte, 0, 16)
		b = append(b, 0x00, 0x00, 0x00, 0x20)
		b = append(b, []byte("ftyp")...)
		b = append(b, []byte(subtype)...)
		b = append(b, make([]byte, 4)...)

		return b
	}
	cases := map[string]string{
		"heic": "image/heic", "heix": "image/heic", "hevc": "image/heic",
		"hevx": "image/heic", "mif1": "image/heic", "avif": "image/avif",
		"mp42": "", // 不是图片的 ftyp 子类型必须落空，不能瞎认
	}
	for sub, want := range cases {
		if got := DetectMIME(box(sub)); got != want {
			t.Errorf("ftyp 子类型 %q: DetectMIME()=%q，期望 %q", sub, got, want)
		}
	}
}

// TestDetectMIMESVGIsStrict 锁住整条链路上最容易被放松的一条判据。
//
// 只凭 <?xml 就判 SVG，会把上游返回的 XML 错误页（<Error>…）当成图片，
// 而 SVG 在 LooksLikeValidImage 里是**豁免位图解码校验**的 ——
// 等于给垃圾开了一扇直通对象存储的后门。对应 Python 的
// test_xml_error_page_is_not_detected_as_svg。
func TestDetectMIMESVGIsStrict(t *testing.T) {
	if got := DetectMIME([]byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)); got != "image/svg+xml" {
		t.Errorf("裸 <svg 开头应判 SVG，得到 %q", got)
	}
	xmlErr := []byte(`<?xml version="1.0" encoding="UTF-8"?><Error><Code>AccessDenied</Code></Error>`)
	if got := DetectMIME(xmlErr); got != "" {
		t.Errorf("XML 错误页绝不能被当成图片，得到 %q", got)
	}
	// 前面有空白也要能认（lstrip）
	if got := DetectMIME([]byte("\n\t  <svg></svg>")); got != "image/svg+xml" {
		t.Errorf("带前导空白的 <svg 应判 SVG，得到 %q", got)
	}
}

// TestDetectMIMESVGLongPrologue 对应 Python 的
// test_large_svg_with_long_prologue_is_still_detected：<?xml 声明后面可能跟着
// 很长的 DOCTYPE / 注释 / 样式表指令，搜索范围卡太窄会把真 SVG 漏判掉。
func TestDetectMIMESVGLongPrologue(t *testing.T) {
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0"?>`)
	b.WriteString("<!-- " + strings.Repeat("x", 60000) + " -->")
	b.WriteString(`<svg xmlns="http://www.w3.org/2000/svg"/>`)
	if got := DetectMIME(b.Bytes()); got != "image/svg+xml" {
		t.Errorf("6 万字节前言之后的 <svg 仍应判 SVG，得到 %q", got)
	}
	// 超出 64KB 搜索窗之后才出现的 <svg 判不出来，是可接受的边界（与 Python 一致）
	var far bytes.Buffer
	far.WriteString(`<?xml version="1.0"?>`)
	far.WriteString("<!-- " + strings.Repeat("x", 70000) + " -->")
	far.WriteString(`<svg/>`)
	if got := DetectMIME(far.Bytes()); got != "" {
		t.Errorf("7 万字节之后的 <svg 超出搜索窗，应判不出，得到 %q", got)
	}
}

func TestDetectMIMERIFFNeedsWEBP(t *testing.T) {
	// RIFF 容器不止 WebP，WAV/AVI 也是。没有 WEBP 四字节就不能认。
	cases := map[string][]byte{
		"WAV": append([]byte("RIFF\x00\x00\x00\x00WAVE"), make([]byte, 8)...),
		"AVI": append([]byte("RIFF\x00\x00\x00\x00AVI "), make([]byte, 8)...),
	}
	for name, data := range cases {
		if got := DetectMIME(data); got != "" {
			t.Errorf("%s 的 RIFF 容器不能被认成图片，得到 %q", name, got)
		}
	}
}
