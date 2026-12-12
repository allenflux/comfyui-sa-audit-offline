package imagebytes

import (
	"bytes"
	"context"
	"testing"
)

func TestValidImageAcceptsRealImages(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		mime string
	}{
		{"基线 JPEG", load(t, "plain_baseline.jpg"), "image/jpeg"},
		{"渐进式 JPEG", load(t, "plain_progressive.jpg"), "image/jpeg"},
		{"PNG", load(t, "plain.png"), "image/png"},
		{"JPEG 但 mime 为空", load(t, "plain_baseline.jpg"), ""},
	}
	for _, c := range cases {
		if !LooksLikeValidImage(context.Background(), c.data, c.mime) {
			t.Errorf("%s 应判有效", c.name)
		}
	}
}

func TestValidImageRejects(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		mime string
	}{
		{"空字节", nil, "image/jpeg"},
		{"坏残片", load(t, "broken_current_output.jpg"), "image/jpeg"},
		{"密文冒充 JPEG", load(t, "obfuscated_baseline.bin"), "image/jpeg"},
		{"纯垃圾冒充 PNG", bytes.Repeat([]byte{0x77}, 500), "image/png"},
	}
	for _, c := range cases {
		if LooksLikeValidImage(context.Background(), c.data, c.mime) {
			t.Errorf("%s 必须判无效", c.name)
		}
	}
}

// TestValidImageExemptsVectorAndDocument：SVG 是矢量文本、PDF 是文档，
// 不该拿位图解码那一套去碰。
func TestValidImageExemptsVectorAndDocument(t *testing.T) {
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><rect width="1" height="1"/></svg>`)
	if !LooksLikeValidImage(context.Background(), svg, "image/svg+xml") {
		t.Error("SVG 应豁免位图解码校验")
	}
	if !LooksLikeValidImage(context.Background(), []byte("%PDF-1.7\n"), "application/pdf") {
		t.Error("PDF 应豁免位图解码校验")
	}
}

// TestValidImageIgnoresNonImageTypes：PDF、压缩包之类不归这道关管。
func TestValidImageIgnoresNonImageTypes(t *testing.T) {
	if !LooksLikeValidImage(context.Background(), []byte("PK\x03\x04whatever"), "application/zip") {
		t.Error("非 image/* 类型不归这道关管，应放行")
	}
}

// TestHeicAvifNoLongerGetAFreePass：HEIC/AVIF 曾经豁免在 exemptMIMEs 里，
// 现在拿掉了 —— 两个解码器都打不开就该老实报错，
// 而不是原样传给一个根本不认它的下游。
func TestHeicAvifNoLongerGetAFreePass(t *testing.T) {
	garbageHeic := append([]byte{0, 0, 0, 0x20}, []byte("ftypheic")...)
	garbageHeic = append(garbageHeic, bytes.Repeat([]byte{0x00}, 64)...)
	if LooksLikeValidImage(context.Background(), garbageHeic, "image/heic") {
		t.Error("解不开的 HEIC 不该被放行（它不再是豁免类型）")
	}
}

// ────────────────────────────────────────────────────────────────────────
// 下面两个用例**必须成对存在**，它们一起锁住设计 §9.1 那个刻意偏离：
// Go 侧删掉了 Python 的 `if is_jpeg: return False` 提前返回，让 JPEG 也问 ffmpeg。
// 少了任何一个，那处改动都可能被「照着 Python 注释改回去」而全绿通过。
// ────────────────────────────────────────────────────────────────────────

// TestValidImageAcceptsTruncatedJPEG 是本次移植最重要的一个新增用例。
//
// CDN 抖动会把响应截断，半截图浏览器照样显示大半张，不该因为少了几个字节就判成坏图。
// Python 靠 Pillow 的 LOAD_TRUNCATED_IMAGES 收下它们；Go 的 image/jpeg 拒收，
// 只能靠 ffmpeg 这第三个法官救回来。
//
// ⚠️ 这个用例红了先别改断言 —— 多半是有人把 `if isJPEG { return false }` 加回来了。
func TestValidImageAcceptsTruncatedJPEG(t *testing.T) {
	requireFFmpeg(t)
	full := load(t, "plain_baseline.jpg")
	for _, frac := range []float64{0.9, 0.7, 0.5} {
		trunc := full[:int(float64(len(full))*frac)]
		if !LooksLikeValidImage(context.Background(), trunc, "image/jpeg") {
			t.Errorf("截断到 %.0f%% 的 JPEG 应判有效（见设计 §9.1）", frac*100)
		}
	}
}

// TestBrokenRemnantStillRejectedEvenThoughJPEGNowAsksFFmpeg 是上一条的配对：
// 放开「JPEG 也问 ffmpeg」之后，坏残片那个洞不能被重开。
func TestBrokenRemnantStillRejectedEvenThoughJPEGNowAsksFFmpeg(t *testing.T) {
	requireFFmpeg(t)
	if LooksLikeValidImage(context.Background(), load(t, "broken_current_output.jpg"), "image/jpeg") {
		t.Error("坏残片必须仍被拒（ffmpeg 解不开它）")
	}
}

// TestRescueIsUnreachable 用穷举证明 ConvertOne 里 4.5 那个「末次转码抢救」进不去：
// LooksLikeValidImage 为 false 的输入，TranscodeToJPEG 必然也失败。
//
// 这是设计偏离清单第「辛」条的锁。**这条一旦变红**，说明有人动了其中一个函数
// 所依赖的解码器集合（比如把第「己」条那句 `if isJPEG return false` 加了回来），
// 那么 convert.go 里删掉的那个救援分支**必须加回来**。
func TestRescueIsUnreachable(t *testing.T) {
	requireFFmpeg(t)
	ctx := context.Background()
	full := load(t, "plain_baseline.jpg")
	samples := map[string][]byte{
		"坏残片":    load(t, "broken_current_output.jpg"),
		"密文":     load(t, "obfuscated_baseline.bin"),
		"纯垃圾":    bytes.Repeat([]byte{0x77}, 500),
		"XML错误页": []byte(`<?xml version="1.0"?><Error><Code>AccessDenied</Code></Error>`),
		// 下面三个是 ffmpeg 解得开、Go 解不开的输入。未变异时 LooksLikeValidImage 恒判
		// 有效（被下面的 continue 跳过），但只要有人把第「己」条那句 `if isJPEG return false`
		// 加回来，在 image/jpeg 标签下它们就翻成「校验说无效、转码却成功」——正是本用例要抓
		// 的那个分叉。**少了这三个，穷举根本覆盖不到 isJPEG 那条早退路径**（上面四个全是
		// ffmpeg 也解不开的，进不了那个分支）。截断图与 HEIC/AVIF 都属于这一类。
		"HEIC":   load(t, "plain.heic"),
		"AVIF":   load(t, "plain.avif"),
		"截断JPEG": full[:int(float64(len(full))*0.7)],
	}
	for name, data := range samples {
		for _, mime := range []string{"image/jpeg", "image/heic", "image/png", ""} {
			if LooksLikeValidImage(ctx, data, mime) {
				continue // 这类输入本来就判有效，不在本命题的讨论范围
			}
			if _, m := TranscodeToJPEG(ctx, data); m != "" {
				t.Errorf("%s(mime=%q)：LooksLikeValidImage 说无效，TranscodeToJPEG 却成功了 —— "+
					"救援分支重新可达，convert.go 里删掉的那段必须加回来", name, mime)
			}
		}
	}
}
