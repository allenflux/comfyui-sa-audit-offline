package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/audit"
)

type fakeAuditor struct {
	got audit.Request
	res audit.Result
	err error
}

func (f *fakeAuditor) Audit(_ context.Context, req audit.Request) (audit.Result, error) {
	f.got = req

	return f.res, f.err
}

func post(t *testing.T, s *Server, auth, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()

	r := httptest.NewRequest(http.MethodPost, "/v1/audit", strings.NewReader(body))
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}

	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)

	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是 JSON：%v\n%s", err, w.Body.String())
	}

	return w, out
}

func TestAuditRejectsBadToken(t *testing.T) {
	s := New("tok", &fakeAuditor{}, "m")

	for _, auth := range []string{"", "Bearer nope", "tok", "Basic tok"} {
		w, out := post(t, s, auth, `{"text":"x"}`)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("Authorization=%q 应 401，得 %d", auth, w.Code)
		}

		if code := out["error"].(map[string]any)["code"]; code != CodeUnauthorized {
			t.Errorf("error.code 应为 unauthorized，得 %v", code)
		}
	}
}

func TestAuditBadBody(t *testing.T) {
	s := New("tok", &fakeAuditor{}, "m")

	for _, body := range []string{`not json`, `{}`, `{"text":"  "}`} {
		w, out := post(t, s, "Bearer tok", body)
		if w.Code != http.StatusBadRequest {
			t.Errorf("body=%q 应 400，得 %d", body, w.Code)
		}

		if code := out["error"].(map[string]any)["code"]; code != CodeBadRequest {
			t.Errorf("error.code 应为 bad_request，得 %v", code)
		}
	}
}

func TestAuditTooLarge(t *testing.T) {
	s := New("tok", &fakeAuditor{}, "m")

	w, _ := post(t, s, "Bearer tok", `{"text":"`+strings.Repeat("a", maxBody)+`"}`)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("超长请求体应 413，得 %d", w.Code)
	}
}

func TestAuditSuccessShape(t *testing.T) {
	checks := audit.ParseChecks(map[string]any{"contact": true, "minor": true, "age_limit": float64(16)}, audit.PolicyExplicit)

	f := &fakeAuditor{res: audit.Result{
		RunID: "r1",
		Verdict: audit.Verdict{
			Approved: false, Message: "含联系方式", Labels: []string{"contact"},
			Error: 1, ErrorMessage: "视频路失败", Reasons: []string{"微信号"},
		},
		Checks:   checks,
		Warnings: []audit.Warning{{Code: "w", Field: "checks.x", Message: "不生效"}},
		Branches: []audit.BranchReport{
			{Name: "video", Approved: true, Failed: true, ErrorMessage: "抽帧失败"},
			{Name: "image_text", Approved: false, Message: "含联系方式", Labels: []string{"contact"}},
		},
		PromptRole: "system", Scene: "mixed", ImageCount: 1, FrameCount: 0, ElapsedMS: 12,
		PromptTokens: 100, CompletionTokens: 7, UpstreamMessages: []string{"raw"},
	}}

	s := New("tok", f, "PanShi-Audit0.2-12B")

	w, out := post(t, s, "Bearer tok", `{"query":{"text":"加微信 abc","images":["https://x/a.png"],"video":"https://x/v.mp4","checks":{"contact":true},"request_id":"q1"}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("应 200，得 %d：%s", w.Code, w.Body.String())
	}

	if f.got.Text != "加微信 abc" || len(f.got.Images) != 1 || f.got.Video == "" || f.got.RequestID != "q1" {
		t.Errorf("请求解析不对：%+v", f.got)
	}

	if out["run_id"] != "r1" || out["decision"] != DecisionReject || out["message"] != "含联系方式" {
		t.Errorf("顶层字段不对：%v", out)
	}

	if e := out["error"].(map[string]any); e["code"] != CodeBranchFailed || e["message"] != "视频路失败" {
		t.Errorf("error 不对：%v", e)
	}

	c := out["checks"].(map[string]any)
	if c["age_limit"].(float64) != 16 || len(c["executed"].([]any)) != 2 || len(c["warnings"].([]any)) != 1 {
		t.Errorf("checks 不对：%v", c)
	}

	bs := out["branches"].([]any)
	if len(bs) != 2 || bs[0].(map[string]any)["error"] == nil || bs[1].(map[string]any)["decision"] != DecisionReject {
		t.Errorf("branches 不对：%v", bs)
	}

	st := out["stats"].(map[string]any)
	if st["scene"] != "mixed" || st["prompt_tokens"].(float64) != 100 {
		t.Errorf("stats 不对：%v", st)
	}

	tr := out["trace"].(map[string]any)
	if tr["model"] != "PanShi-Audit0.2-12B" || tr["check_policy"] != "explicit" || tr["prompt_role"] != "system" {
		t.Errorf("trace 不对：%v", tr)
	}
}

func TestAuditExecutedNeverNull(t *testing.T) {
	f := &fakeAuditor{res: audit.Result{RunID: "r", Verdict: audit.Verdict{Approved: true, Message: "通过"}}}

	_, out := post(t, New("tok", f, "m"), "Bearer tok", `{"text":"x"}`)

	if ex, ok := out["checks"].(map[string]any)["executed"].([]any); !ok || len(ex) != 0 {
		t.Errorf("没开检查项时 executed 应为 []，得 %v", out["checks"])
	}
}

func TestAuditErrorWithVerdictStillReturns(t *testing.T) {
	f := &fakeAuditor{
		res: audit.Result{RunID: "r", Verdict: audit.Verdict{Approved: true, Message: "审核失败：内部错误", Error: 1, ErrorMessage: "boom"}},
		err: errors.New("boom"),
	}

	w, out := post(t, New("tok", f, "m"), "Bearer tok", `{"text":"x"}`)
	if w.Code != http.StatusOK || out["error"] == nil {
		t.Errorf("有结论时应照常 200 并带 error，得 %d %v", w.Code, out)
	}
}

func TestAuditErrorWithoutVerdict(t *testing.T) {
	f := &fakeAuditor{err: errors.New("boom")}

	w, out := post(t, New("tok", f, "m"), "Bearer tok", `{"text":"x"}`)
	if w.Code != http.StatusInternalServerError || out["error"].(map[string]any)["code"] != CodeInternal {
		t.Errorf("没结论时应 500 internal_error，得 %d %v", w.Code, out)
	}
}

type slowAuditor struct{}

func (slowAuditor) Audit(ctx context.Context, _ audit.Request) (audit.Result, error) {
	<-ctx.Done()

	return audit.Result{}, ctx.Err()
}

func TestAuditTimeout(t *testing.T) {
	s := New("tok", slowAuditor{}, "m")
	s.budget = 10 * time.Millisecond

	w, out := post(t, s, "Bearer tok", `{"text":"x"}`)
	if w.Code != http.StatusGatewayTimeout || out["error"].(map[string]any)["code"] != CodeTimeout {
		t.Errorf("超预算应 504 timeout，得 %d %v", w.Code, out)
	}
}

func TestHealthz(t *testing.T) {
	w := httptest.NewRecorder()
	New("tok", &fakeAuditor{}, "m").Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	if w.Code != http.StatusOK {
		t.Errorf("healthz 应 200，得 %d", w.Code)
	}
}

func TestDataURLUploader(t *testing.T) {
	got, err := DataURLUploader{}.UploadBytes(context.Background(), []byte("abc"), "image/jpeg")
	if err != nil || got != "data:image/jpeg;base64,"+base64.StdEncoding.EncodeToString([]byte("abc")) {
		t.Errorf("data URL 不对：%q %v", got, err)
	}
}

func TestLoadConfig(t *testing.T) {
	t.Setenv("AUDIT_API_TOKEN", "")
	t.Setenv("AUDIT_MODEL_BASE_URL", "http://m:1/")

	if _, err := LoadConfig(); err == nil {
		t.Error("没令牌应拒绝启动")
	}

	t.Setenv("AUDIT_API_TOKEN", "tok")

	c, err := LoadConfig()
	if err != nil {
		t.Fatalf("不应出错：%v", err)
	}

	if c.ModelBaseURL != "http://m:1" || c.ModelName == "" || c.Listen != ":50030" || c.ModelTimeout != 60*time.Second {
		t.Errorf("缺省值不对：%+v", c)
	}

	t.Setenv("AUDIT_MODEL_TIMEOUT_SECONDS", "1")

	if _, err := LoadConfig(); err == nil {
		t.Error("超时越界应报错")
	}

}
