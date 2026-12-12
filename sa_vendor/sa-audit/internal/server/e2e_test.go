package server

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/audit"
	"github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/audit/plan"
	"github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/urlconvert"
)

// 端到端：真编排层 + 真图片还原（data URL）+ 假模型端点，走一遍 HTTP。
func TestEndToEndWithFakeModel(t *testing.T) {
	var (
		mu     sync.Mutex
		bodies []map[string]any
	)

	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)

		var body map[string]any
		_ = json.Unmarshal(raw, &body)

		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()

		reply := `{"image_text":"","checks":{"contact":{"evidence":"","hit":false}}}`
		if strings.Contains(string(raw), "微信") {
			reply = `{"image_text":"","checks":{"contact":{"evidence":"文：微信号 abc123","hit":true}}}`
		}

		content, _ := json.Marshal(reply)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":` + string(content) + `}}],"usage":{"prompt_tokens":11,"completion_tokens":3}}`))
	}))
	defer model.Close()

	// 不带后缀的图片地址要经还原（下载 → 认格式 → 编成 data URL）才送模型。
	var pngBuf bytes.Buffer

	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(1, 1, color.RGBA{R: 255, A: 255})
	_ = png.Encode(&pngBuf, img)

	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(pngBuf.Bytes())
	}))
	defer media.Close()

	engine := plan.NewXinferenceEngine(plan.XinferenceConfig{BaseURL: model.URL, Model: "m1", MaxRetries: 1, RetryInterval: time.Millisecond})
	svc := audit.NewService(engine, urlconvert.NewServiceWithFetcher(DataURLUploader{}, httpFetcher{}), nil, audit.ServiceConfig{})
	s := New("tok", svc, "m1")

	w, out := post(t, s, "Bearer tok", `{"text":"加微信 abc123","images":["`+media.URL+`/img"],"checks":{"contact":true}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("应 200，得 %d：%s", w.Code, w.Body.String())
	}

	if out["decision"] != DecisionReject || out["error"] != nil || !strings.Contains(out["message"].(string), "联系方式：微信号 abc123") {
		t.Errorf("含微信号应 reject 且无 error、message 带证据：%v", out)
	}

	if st := out["stats"].(map[string]any); st["scene"] != "image" || st["image_count"].(float64) != 1 || st["prompt_tokens"].(float64) != 11 {
		t.Errorf("stats 不对：%v", st)
	}

	if len(bodies) != 1 {
		t.Fatalf("模型应只被调一次，得 %d", len(bodies))
	}

	sent, _ := json.Marshal(bodies[0])
	if !strings.Contains(string(sent), `data:image/png;base64,`) || bodies[0]["model"] != "m1" || bodies[0]["response_format"] == nil {
		t.Errorf("送模型的图片应是 data URL、模型名 m1、带 response_format：%.300s", sent)
	}

	// 只传视频但没装抽帧能力：视频路以执行错误回绝，仍有结论、带 error。
	w, out = post(t, s, "Bearer tok", `{"video":"https://x/v.mp4"}`)
	if w.Code != http.StatusOK || out["error"] == nil || out["error"].(map[string]any)["code"] != CodeBranchFailed {
		t.Errorf("视频路失败应 200 + branch_failed：%d %v", w.Code, out)
	}
}

// httpFetcher 绕开 urlconvert 自带的内网拦截（测试素材起在 127.0.0.1）。
type httpFetcher struct{}

func (httpFetcher) SniffRemoteMIME(_ context.Context, _ string) string { return "" }

func (httpFetcher) Download(ctx context.Context, rawURL string) ([]byte, string, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	b, err := io.ReadAll(resp.Body)

	return b, resp.Header.Get("Content-Type"), err
}
