package imagebytes

import (
	"bytes"
	"testing"
)

func TestNeedsTranscode(t *testing.T) {
	cases := map[string]bool{
		// 下游确定吃得下的，原样放行
		"image/jpeg": false, "image/png": false, "image/gif": false, "image/webp": false,
		// 不该拿位图那套去碰的
		"image/svg+xml": false, "application/pdf": false,
		// 其余一切 image/* 都得转
		"image/avif": true, "image/heic": true, "image/heif": true,
		"image/tiff": true, "image/bmp": true, "image/x-icon": true,
		"image/jxl": true, "image/jp2": true, "image/vnd.adobe.photoshop": true,
		// 非图片不归这里管
		"application/zip": false, "audio/wav": false, "text/html": false, "": false,
		// 大小写不敏感
		"IMAGE/AVIF": true,
	}
	for mime, want := range cases {
		if got := NeedsTranscode(mime); got != want {
			t.Errorf("NeedsTranscode(%q)=%v，期望 %v", mime, got, want)
		}
	}
}

// TestSniffRecognisesLongTailFormats：手写表认不出的长尾格式，
// 靠 mimetype 补上 —— 它们以前只会返回空，然后被 Content-Type 一路带到
// 「静默传一张下游打不开的图」上面去。
func TestSniffRecognisesLongTailFormats(t *testing.T) {
	// JP2 容器头：签名框（12B）+ 文件类型框 ftyp（brand "jp2 "）。
	// mimetype 的 jpeg2k 匹配器要求 raw[4:8]=="jP  " 且 raw[20:24]=="jp2 "，
	// 只给签名框会被判成 application/octet-stream，必须带上 ftyp 框才是一份真 JP2。
	jp2 := append([]byte{
		0x00, 0x00, 0x00, 0x0C, 0x6A, 0x50, 0x20, 0x20, 0x0D, 0x0A, 0x87, 0x0A, // JP2 signature box
		0x00, 0x00, 0x00, 0x14, 0x66, 0x74, 0x79, 0x70, 0x6A, 0x70, 0x32, 0x20, // ftyp box: len, "ftyp", brand "jp2 "
		0x00, 0x00, 0x00, 0x00, 0x6A, 0x70, 0x32, 0x20, // minor version, compatible brand "jp2 "
	}, make([]byte, 32)...)
	if got := SniffImageMIME(jp2); got == "" {
		t.Error("JP2 应被 mimetype 认出来")
	} else if !NeedsTranscode(got) {
		t.Errorf("JP2 的结论 %q 必须是需要转码的类型", got)
	}
	// AVIF / HEIC 真样本
	for _, name := range []string{"plain.avif", "plain.heic"} {
		got := SniffImageMIME(load(t, name))
		if got == "" {
			t.Errorf("%s 应被认出来", name)

			continue
		}
		if !NeedsTranscode(got) {
			t.Errorf("%s 的结论 %q 必须是需要转码的类型", name, got)
		}
	}
}

// TestSniffNeverReturnsANativeFormat 是这个函数**唯一真正的护栏**（设计 §6.1）。
//
// sniff 永远不许给出一个原生格式（jpeg/png/gif/webp）或豁免格式（svg/pdf）的结论 ——
// 那几种是「认出来就直接放行」的，把裁决权交给一个只看魔术字节的库，
// 等于给它一条直通对象存储的路。
func TestSniffNeverReturnsANativeFormat(t *testing.T) {
	samples := map[string][]byte{
		"真 JPEG": load(t, "plain_baseline.jpg"),
		"真 PNG":  load(t, "plain.png"),
		"WAV":    append([]byte("RIFF\x24\x00\x00\x00WAVEfmt "), make([]byte, 48)...),
		"AVI":    append([]byte("RIFF\x24\x00\x00\x00AVI LIST"), make([]byte, 48)...),
		"SVG":    []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`),
		"PDF":    []byte("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n"),
	}
	for name, data := range samples {
		got := SniffImageMIME(data)
		if got == "" {
			continue
		}
		if !NeedsTranscode(got) {
			t.Errorf("%s: sniff 给出了 %q —— 原生/豁免格式的结论绝不能从这里出来", name, got)
		}
	}
}

// TestSniffNeverMistakesRIFFForWebP 是一道**换库守卫**，不是对当前实现的测试。
//
// ⚠️ 实测：mimetype 把这段合成 WAV 判成 audio/wav，早在 strings.HasPrefix(mime, "image/")
// 那一关就被挡掉了，**根本轮不到 NeedsTranscode 那道护栏** —— 把护栏整个删掉，
// 这个用例照样绿。也就是说它对当前实现不敏感，别指望它能抓到「护栏被删」。
// 那件事由 TestSniffNeverReturnsANativeFormat 负责（已实测：删护栏它会红）。
//
// 那为什么还留着？因为它锁的是**另一件事**：旧版 Python 实现用的 puremagic 会把任何 RIFF
// 容器（WAV / AVI）判成 image/webp，而 webp 恰好原生放行 —— 采信它等于让一整段音频
// 原样传上对象存储还报 ok。那是 Python 侧实测过的真事故场景。
// 哪天有人把 mimetype 换成 puremagic 之类的松散库，这个用例会第一个红。
func TestSniffNeverMistakesRIFFForWebP(t *testing.T) {
	wav := append([]byte("RIFF\x24\x00\x00\x00WAVEfmt "), make([]byte, 48)...)
	if got := SniffImageMIME(wav); got == "image/webp" {
		t.Error("WAV 绝不能被判成 image/webp")
	}
}

func TestSniffIgnoresNonImageConclusions(t *testing.T) {
	cases := map[string][]byte{
		"ZIP":  {0x50, 0x4B, 0x03, 0x04, 0, 0, 0, 0, 0, 0, 0, 0},
		"HTML": []byte("<!DOCTYPE html><html><body>404</body></html>"),
		"纯文本":  []byte("just some plain text, nothing to see here"),
	}
	for name, data := range cases {
		if got := SniffImageMIME(data); got != "" {
			t.Errorf("%s 不是图片，sniff 应返回空，得到 %q", name, got)
		}
	}
}

func TestSniffGivesUpOnCiphertext(t *testing.T) {
	if got := SniffImageMIME(load(t, "obfuscated_baseline.bin")); got != "" {
		t.Errorf("密文认不出才对（该走还原链），得到 %q", got)
	}
}

func TestSniffOnEmptyInput(t *testing.T) {
	if got := SniffImageMIME(nil); got != "" {
		t.Errorf("空输入应返回空，得到 %q", got)
	}
	if got := SniffImageMIME(bytes.Repeat([]byte{0}, 4)); got != "" {
		t.Errorf("全零 4 字节应返回空，得到 %q", got)
	}
}
