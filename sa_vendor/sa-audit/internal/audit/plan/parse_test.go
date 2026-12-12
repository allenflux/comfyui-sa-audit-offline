package plan

import (
	"strings"
	"testing"
)

func TestParseBranchEmptyInput(t *testing.T) {
	if b := ParseBranch(ParseInput{}); !b.Approved || b.Error != 0 {
		t.Errorf("什么都没传应放行：%+v", b)
	}

	if b := ParseBranch(ParseInput{Text: "t"}); b.Approved || b.Error != 1 {
		t.Errorf("有内容却没有返回应是执行错误：%+v", b)
	}
}

// 拿不到结论一律是执行错误（error=1），绝不能落成拒绝或通过。
func TestParseBranchToolErrors(t *testing.T) {
	spec, _ := BuildV6(V6Input{Checks: Checks{Ad: true}, HasImages: true})

	cases := []struct {
		code int
		msg  string
		want string
	}{
		{504, "504 Gateway Timeout: context deadline exceeded", "超时"},
		{429, "429 Too Many Requests", "频率过高"},
		{500, "500 Internal Server Error", "服务异常"},
		{502, "502 Bad Gateway", "服务异常"},
		{402, "402 Payment Required", "内部出现错误"},
		{422, `422 Unprocessable Entity: Failed to fetch media from URL: HTTP 403 error`, "图片加载失败"},
		{400, "400 Bad Request: cannot identify image file", "图片加载失败"},
		{403, "403 Forbidden", "调用失败"},
		{1, "调用模型失败: dial tcp: connection refused", "调用失败"},
	}

	for _, c := range cases {
		b := ParseBranch(ParseInput{Result: &ToolResult{Error: c.code, ErrorMessage: c.msg}, HasImages: true, V6: &spec})
		if b.Approved || b.Error != 1 || !strings.Contains(b.Message, c.want) {
			t.Errorf("%d %q：得 %+v，期望执行错误「%s」", c.code, c.msg, b, c.want)
		}
	}
}

func TestParseBranchEmptyBodyAndMissingSpec(t *testing.T) {
	spec, _ := BuildV6(V6Input{Checks: Checks{Ad: true}, HasImages: true})

	if b := ParseBranch(ParseInput{Result: &ToolResult{}, HasImages: true, V6: &spec}); b.Error != 1 {
		t.Errorf("空正文应是执行错误：%+v", b)
	}

	if b := ParseBranch(ParseInput{Result: &ToolResult{Description: "{}"}, HasImages: true}); b.Error != 1 {
		t.Errorf("缺判定上下文应是执行错误：%+v", b)
	}

	body := `{"image_text":"","checks":{"ad":{"evidence":"图：右下角导流水印 xx.site","hit":true}}}`
	if b := ParseBranch(ParseInput{Result: &ToolResult{Description: body}, HasImages: true, V6: &spec}); b.Approved || b.Error != 0 {
		t.Errorf("正常正文应交给 ParseV6 判拒：%+v", b)
	}
}
