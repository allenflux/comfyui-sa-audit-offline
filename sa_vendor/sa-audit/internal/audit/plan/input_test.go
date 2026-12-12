package plan

import (
	"reflect"
	"strings"
	"testing"
)

// 新契约的入参是**顶层裸字段**，蛇形命名。
func TestParseRequestFlatShape(t *testing.T) {
	got := ParseRequest(map[string]any{
		"text":         " 商品描述 ",
		"images":       []any{"https://x/a.jpg"},
		"video":        "https://x/v.mp4",
		"request_id":   "req-1",
		"callback_url": "https://cb.example.com/hook",
		"checks":       map[string]any{"minor": true},
	})

	want := Request{
		Text:        "商品描述",
		Images:      []string{"https://x/a.jpg"},
		Video:       "https://x/v.mp4",
		RequestID:   "req-1",
		CallbackURL: "https://cb.example.com/hook",
		Checks:      map[string]any{"minor": true},
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("入参没收对\n实际：%+v\n期望：%+v", got, want)
	}
}

// 旧拼法要继续吃。删掉它们不会报错，只会让回调**静默不发**、
// 对账标识**静默丢失**——两样都要到出问题很久以后才有人发现。
func TestParseRequestAcceptsLegacyNames(t *testing.T) {
	got := ParseRequest(map[string]any{
		"text":       "x",
		"requestId":  "old-req",
		"notice_url": "https://cb.example.com/old",
	})

	if got.RequestID != "old-req" {
		t.Errorf("requestId 旧拼法该继续吃，实际 %q", got.RequestID)
	}

	if got.CallbackURL != "https://cb.example.com/old" {
		t.Errorf("notice_url 旧拼法该继续吃，实际 %q", got.CallbackURL)
	}
}

// 两种拼法同时出现时新名优先——迁移期里调用方可能两个都发。
func TestParseRequestNewNameWins(t *testing.T) {
	got := ParseRequest(map[string]any{
		"text":         "x",
		"request_id":   "new",
		"requestId":    "old",
		"callback_url": "https://new.example.com",
		"notice_url":   "https://old.example.com",
	})

	if got.RequestID != "new" || got.CallbackURL != "https://new.example.com" {
		t.Errorf("新名该优先，实际 %+v", got)
	}
}

// query 外壳仍要剥。网关重建请求体时会包一层，有的调用方自己还包了一层；
// 少剥一层的后果是所有字段都取不到 → 一次静默放行。
func TestParseRequestStillPeelsQueryWrapper(t *testing.T) {
	got := ParseRequest(map[string]any{
		"query": map[string]any{
			"query": map[string]any{"text": "里面那层", "request_id": "r"},
		},
	})

	if got.Text != "里面那层" || got.RequestID != "r" {
		t.Errorf("嵌套 query 没剥干净：%+v", got)
	}
}

// channel 与 user 在 2026-09-23 去掉了。传了要**静默忽略**，不能报错——
// 调用方的旧代码里可能还带着这两个字段，为此拒绝整个请求
// 等于用一次全量故障去纠正一个无害的多余字段。
func TestParseRequestIgnoresRemovedFields(t *testing.T) {
	got := ParseRequest(map[string]any{
		"text":    "x",
		"channel": "biz_demo",
		"user":    "u1",
	})

	if !reflect.DeepEqual(got, Request{Text: "x"}) {
		t.Errorf("channel / user 应当被忽略，实际 %+v", got)
	}
}

// 还原产物是 data URL 时按 MIME 推后缀再筛，与对象存储时代按地址后缀筛留下同一批格式。
func TestMergeImageListsDataURL(t *testing.T) {
	converted := []string{
		"data:image/png;base64,AAAA",
		"data:image/jpeg;base64,AAAA",
		"data:image/tiff;base64,AAAA", // 对象存储起 .tiff，不在 feed 表里 → 丢
		"data:image/avif;base64,AAAA", // .avif 同上
		"data:application/octet-stream;base64,AAAA",
		"data:image/x-icon;base64,AAAA",
	}

	got := MergeImageLists(converted, []string{"data:image/png;base64,BBBB", "https://x/a.jpg"})
	want := []string{"data:image/png;base64,AAAA", "data:image/jpeg;base64,AAAA", "data:image/x-icon;base64,AAAA", "https://x/a.jpg"}

	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("得 %v，应 %v", got, want)
	}
}
