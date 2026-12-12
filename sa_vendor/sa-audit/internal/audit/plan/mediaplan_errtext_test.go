package plan

import (
	"context"
	"testing"
)

// stubErrConverter 按 ok 表决定每个 URL 还原成功还是失败；成功回一个带 .jpg 后缀的
// 还原 URL（好让 MergeImageLists 的 feedExtensions 留下它）。不在表里即失败。
type stubErrConverter struct {
	ok map[string]string
}

func (c stubErrConverter) ConvertBatch(_ context.Context, urls []string) []ConvertResult {
	out := make([]ConvertResult, len(urls))
	for i, u := range urls {
		if r, ok := c.ok[u]; ok {
			out[i] = ConvertResult{Status: "ok", URL: r}

			continue
		}

		out[i] = ConvertResult{Status: "error"}
	}

	return out
}

// 线上（非 Strict）无后缀图全部还原失败时，对外错误文案必须与 2cab04b 逐字一致：
// 「图片还原全部失败（N 张）」。这条经 runImageText → Merge → auditview 映射进
// /open/v1/audit 响应 data 里的 error.message，有调用方对文案做子串匹配，改一个字都是线上回归。
func TestResolveImagesOnlineAllFailedMessage(t *testing.T) {
	deps := Deps{Converter: stubErrConverter{ok: map[string]string{}}, Strict: false}

	_, err := ResolveImages(context.Background(), []string{"http://h/x", "http://h/y"}, deps)
	if err == nil {
		t.Fatal("全部还原失败应返回 error")
	}

	if got, want := err.Error(), "图片还原全部失败（2 张）"; got != want {
		t.Fatalf("线上全失败文案回归\n got=%q\nwant=%q", got, want)
	}
}

// Strict 下部分还原失败即报错，用短文案（不外发），
// 与线上全失败文案区分开——但不能借此改动线上那条。
func TestResolveImagesStrictPartialFailedMessage(t *testing.T) {
	deps := Deps{
		Converter: stubErrConverter{ok: map[string]string{"http://h/x": "http://img/x.jpg"}},
		Strict:    true,
	}

	_, err := ResolveImages(context.Background(), []string{"http://h/x", "http://h/y"}, deps)
	if err == nil {
		t.Fatal("Strict 下部分失败应返回 error")
	}

	if got, want := err.Error(), "图片还原失败（1 张）"; got != want {
		t.Fatalf("Strict 部分失败文案回归\n got=%q\nwant=%q", got, want)
	}
}
