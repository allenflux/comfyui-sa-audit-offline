package imagebytes

import (
	"bytes"
	"testing"
)

func TestFindEmbeddedPNGBehindJunk(t *testing.T) {
	png := load(t, "plain.png")
	junk := bytes.Repeat([]byte{0xDE, 0xAD, 0xBE, 0xEF}, 64)
	data, mime := FindEmbeddedImage(append(junk, png...))
	if mime != "image/png" {
		t.Fatalf("应扫描到内嵌 PNG，得到 mime=%q", mime)
	}
	if !bytes.Equal(data, png) {
		t.Error("切出来的字节应与原 PNG 逐字节相同")
	}
}

func TestFindEmbeddedJPEGBehindJunk(t *testing.T) {
	jpg := load(t, "plain_baseline.jpg")
	junk := bytes.Repeat([]byte{0x00, 0x11, 0x22}, 50)
	data, mime := FindEmbeddedImage(append(junk, jpg...))
	if mime != "image/jpeg" {
		t.Fatalf("应扫描到内嵌 JPEG，得到 mime=%q", mime)
	}
	if !bytes.Equal(data, jpg) {
		t.Error("切出来的字节应与原 JPEG 逐字节相同")
	}
}

// TestFindEmbeddedTakesEarliestMatch：有多个候选时取最早出现的那个，
// 否则会白白丢掉前面那张图的一部分。
func TestFindEmbeddedTakesEarliestMatch(t *testing.T) {
	jpg := load(t, "plain_baseline.jpg")
	png := load(t, "plain.png")
	junk := bytes.Repeat([]byte{0x77}, 32)
	// 垃圾头 + JPEG + PNG：应该切在 JPEG 那里
	data, mime := FindEmbeddedImage(append(append(junk, jpg...), png...))
	if mime != "image/jpeg" {
		t.Fatalf("应取最早的匹配（JPEG），得到 %q", mime)
	}
	if !bytes.HasPrefix(data, jpg) {
		t.Error("切出来的应从 JPEG 开头起算")
	}
}

// TestFindEmbeddedIgnoresOffsetZero：偏移 0 的匹配不算「内嵌」——
// 那是正常图片，归 DetectMIME 管，不该走到这里。
func TestFindEmbeddedIgnoresOffsetZero(t *testing.T) {
	if _, mime := FindEmbeddedImage(load(t, "plain_baseline.jpg")); mime != "" {
		t.Errorf("偏移 0 的图不算内嵌，得到 %q", mime)
	}
}

// TestFindEmbeddedRIFFNeedsWEBP：RIFF 是 WebP/WAV/AVI 共用的容器头，
// 没有 WEBP 四字节就不能当图片切出来。
//
// ⚠️ 这个用例最初写成「junk + WAV，断言扫不出东西」，那测不到本函数里的 WEBP 闸门：
// 就算把 embedded.go 里那段校验整个删掉，WAV 成了候选，DetectMIME 自己也会因为
// data[8:12] != "WEBP" 返回空串 —— 用例照样绿。闸门被 DetectMIME 的同名检查完全遮蔽了。
//
// 闸门真正的作用是「别让一个非 WEBP 的 RIFF 抢在真图前面成为候选、把真图遮蔽掉」，
// 所以现在把真图接在 WAV 后面：删掉闸门 → WAV 以更早偏移胜出 → DetectMIME 返回空 →
// 函数直接返回 nil，用例立刻变红。
func TestFindEmbeddedRIFFNeedsWEBP(t *testing.T) {
	png := load(t, "plain.png")
	junk := bytes.Repeat([]byte{0x01}, 20)
	wav := append([]byte("RIFF\x00\x00\x00\x00WAVEfmt "), make([]byte, 32)...)

	data, mime := FindEmbeddedImage(append(append(junk, wav...), png...))
	if mime != "image/png" {
		t.Fatalf("WAV 的 RIFF 不该抢在真 PNG 前面成为候选，得到 mime=%q", mime)
	}
	if !bytes.Equal(data, png) {
		t.Error("切出来的应是后面那张完整 PNG")
	}
}

// TestFindEmbeddedCannotRescueCorruptedSOI 记录一条**已知限制**，不是一项能力。
//
// ⚠️ 这个用例最初写反了：原本断言「2 字节 SOI 降级应能命中」——
// 但那是**不可能**的，第 2 层是可证明的死代码（证明见 embedded.go 里那段注释）。
// 破坏 byte[2]（SOI 后第一个标记的那个 0xFF）之后，这张图既过不了第 1 层的
// 3 字节签名，也过不了第 2 层的 ProbeJPEG 把关（它同样要求 data[2]==0xFF）。
//
// 保留这个用例是为了把「扫不出来」钉成**明确的已知行为**，免得下次有人看到
// 第 2 层那段代码，以为这种图能被救回来。
func TestFindEmbeddedCannotRescueCorruptedSOI(t *testing.T) {
	jpg := append([]byte{}, load(t, "plain_baseline.jpg")...)
	if jpg[2] != 0xFF {
		t.Fatalf("样本前提变了：byte[2] 应是 SOI 后第一个标记的 0xFF，得到 %#x", jpg[2])
	}
	jpg[2] = 0x00
	junk := bytes.Repeat([]byte{0x99}, 16)

	if _, mime := FindEmbeddedImage(append(junk, jpg...)); mime != "" {
		t.Errorf("byte[2] 被破坏的 JPEG 扫不出来是已知限制，现在却扫出了 %q —— "+
			"要么第 2 层活了（那就要重新审视 embedded.go 的死代码证明），要么把关被放松了", mime)
	}
}

// TestFindEmbeddedRejectsRemnant：2 字节 SOI 降级不能把坏残片放进来 ——
// 段结构校验就是为此存在的。
func TestFindEmbeddedRejectsRemnant(t *testing.T) {
	remnant := append([]byte{}, load(t, "broken_current_output.jpg")...)
	remnant[2] = 0x00
	junk := bytes.Repeat([]byte{0x42}, 16)
	if _, mime := FindEmbeddedImage(append(junk, remnant...)); mime != "" {
		t.Errorf("坏残片不该被 2 字节 SOI 降级捞出来，得到 %q", mime)
	}
}

func TestFindEmbeddedNothing(t *testing.T) {
	cases := map[string][]byte{
		"纯垃圾": bytes.Repeat([]byte{0x5C, 0x3A}, 200),
		"太短":  {1, 2, 3},
		"空":   nil,
	}
	for name, data := range cases {
		if _, mime := FindEmbeddedImage(data); mime != "" {
			t.Errorf("%s 不该扫出图片，得到 %q", name, mime)
		}
	}
}
