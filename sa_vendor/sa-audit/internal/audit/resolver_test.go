package audit

import (
	"context"
	"errors"
	"testing"
	"time"
)

// countingResolver 记 Resolve 被调了几次，并回一个带指定引擎 / 版本 / 角色 / 端点的 Binding。
// err 非空时 Resolve 直接失败（模拟无在线模型的 503）。
type countingResolver struct {
	calls   int
	binding Binding
	err     error
}

func (r *countingResolver) Resolve(context.Context) (Binding, error) {
	r.calls++
	if r.err != nil {
		return Binding{}, r.err
	}

	return r.binding, nil
}

// 图文路与视频路必须共用入口 Resolve 得到的同一个 Binding：假 Resolver 计数只被调 1 次，
// 且 ModelVersion / PromptRole / 端点名进 Result，两路各打一次同一个引擎。
func TestAuditResolvesOnceForBothBranches(t *testing.T) {
	eng := &fakeEngine{result: ToolResult{Description: `{"block": false, "reason": "合规"}`}}
	res := &countingResolver{binding: Binding{
		Engine:       eng,
		ModelVersion: "audit-test-9",
		PromptRole:   "user",
		EndpointName: "model-cand",
	}}
	svc := NewServiceWithResolver(res, nil, &fakeExtractor{frames: [][]byte{[]byte("f1")}}, ServiceConfig{
		Policy: PolicyExplicit,
		Now:    func() time.Time { return goldDate },
	})

	// 图文（text + 带后缀图，免转换）+ 视频，两路都触发。
	out, err := svc.Audit(context.Background(), Request{
		Text:   "文本",
		Images: []string{"http://x/y.jpg"},
		Video:  "http://x/v.mp4",
		Checks: map[string]any{"ad": true},
	})
	if err != nil {
		t.Fatalf("不应出错：%v", err)
	}
	if res.calls != 1 {
		t.Fatalf("Resolve 应只被调 1 次（两路共用一个 Binding），实得 %d", res.calls)
	}
	if out.ModelVersion != "audit-test-9" {
		t.Errorf("ModelVersion 应取自 Binding，得 %q", out.ModelVersion)
	}
	if out.PromptRole != "user" {
		t.Errorf("PromptRole 应取自 Binding，得 %q", out.PromptRole)
	}
	if out.ModelEndpoint != "model-cand" {
		t.Errorf("ModelEndpoint 应取自 Binding，得 %q", out.ModelEndpoint)
	}
	if got := len(eng.requests()); got != 2 {
		t.Errorf("两路应各打一次同一个引擎（共 2），实得 %d", got)
	}
}

// Resolve 失败 → Audit 直接回原错误，仍带 RunID 供留痕对上。
func TestAuditResolveFailurePropagates(t *testing.T) {
	res := &countingResolver{err: errors.New("未配置在线模型")}
	svc := NewServiceWithResolver(res, nil, nil, ServiceConfig{Now: func() time.Time { return goldDate }})

	out, err := svc.Audit(context.Background(), Request{Text: "文本"})
	if err == nil {
		t.Fatal("Resolve 失败时 Audit 应回错误")
	}
	if !errors.Is(err, res.err) {
		t.Errorf("应原样带回 Resolve 的错误，得 %v", err)
	}
	if out.RunID == "" {
		t.Error("即便解析失败也应带 RunID，供 auditlog 落一行对上响应")
	}
}

// NewService（静态 Resolver）保持原行为：ModelVersion 取 cfg（缺省 DefaultModelVersion），
// PromptRole 取 cfg.PromptRole，端点名为空。
func TestNewServiceStaticResolverKeepsCfg(t *testing.T) {
	eng := &fakeEngine{result: ToolResult{Description: `{"block": false, "reason": "合规"}`}}
	svc := NewService(eng, nil, nil, ServiceConfig{
		PromptRole: "user",
		Now:        func() time.Time { return goldDate },
	})

	out, err := svc.Audit(context.Background(), Request{Text: "文本"})
	if err != nil {
		t.Fatalf("不应出错：%v", err)
	}
	if out.ModelVersion != DefaultModelVersion {
		t.Errorf("ModelVersion 应回落 DefaultModelVersion，得 %q", out.ModelVersion)
	}
	if out.PromptRole != "user" {
		t.Errorf("PromptRole 应取 cfg.PromptRole，得 %q", out.PromptRole)
	}
	if out.ModelEndpoint != "" {
		t.Errorf("静态 Resolver 无端点名，应为空，得 %q", out.ModelEndpoint)
	}
}
