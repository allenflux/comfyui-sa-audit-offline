package plan

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// captureEngineLog 是测试用的引擎日志出口：把渲染后的每行收下，供断言。
// 渲染成完整串（fmt.Sprintf），这样能像原来经 logtest 那样按内容子串断言。
type captureEngineLog struct {
	mu    sync.Mutex
	lines []string
}

func (c *captureEngineLog) Errorf(_ context.Context, format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lines = append(c.lines, fmt.Sprintf(format, args...))
}

func (c *captureEngineLog) snapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return append([]string(nil), c.lines...)
}

// useCapture 注入一个 capture logger 并在测试结束时还原，返回它供断言。
func useCapture(t *testing.T) *captureEngineLog {
	t.Helper()

	prev := engineLogger
	t.Cleanup(func() { engineLogger = prev })

	cap := &captureEngineLog{}
	SetEngineLogger(cap)

	return cap
}

// 重试本身是静默的，这行日志是唯一能看出「重试了几轮」的地方，
// 所以钉住：每次可重试的失败恰好一行，次数与结尾说明都对。
func TestAnalyzeLogsEachRetry(t *testing.T) {
	logs := useCapture(t)

	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) <= 2 {
			http.Error(w, "busy", http.StatusServiceUnavailable)

			return
		}

		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()

	eng := NewXinferenceEngine(XinferenceConfig{BaseURL: srv.URL, MaxRetries: 3, RetryInterval: time.Millisecond})

	res, err := eng.Analyze(context.Background(), AnalyzeRequest{Prompt: "p"})
	if err != nil || res.Description != "ok" {
		t.Fatalf("第三次该成功：res=%+v err=%v", res, err)
	}

	lines := logs.snapshot()
	if len(lines) != 2 {
		t.Fatalf("两次失败该有两行日志，实际 %d 行：%q", len(lines), lines)
	}

	for i, want := range []string{"第 1/4 次", "第 2/4 次"} {
		if !strings.Contains(lines[i], want) || !strings.Contains(lines[i], "503") || !strings.Contains(lines[i], "后重试") {
			t.Errorf("第 %d 行不对：%s", i+1, lines[i])
		}
	}
}

func TestAnalyzeLogsWhenRetriesExhausted(t *testing.T) {
	logs := useCapture(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "busy", http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	eng := NewXinferenceEngine(XinferenceConfig{BaseURL: srv.URL, MaxRetries: 1, RetryInterval: time.Millisecond})

	res, _ := eng.Analyze(context.Background(), AnalyzeRequest{Prompt: "p"})
	if res.Error != http.StatusServiceUnavailable {
		t.Fatalf("该回最后一次的 503：%+v", res)
	}

	lines := logs.snapshot()
	if len(lines) != 2 || !strings.Contains(lines[1], "已到重试上限") {
		t.Fatalf("两行日志、最后一行该说到上限了：%q", lines)
	}
}

// 引擎搬进叶子包后重试日志靠 SetEngineLogger 注入的适配器承载。这条证明注入生效
// 且传 nil 不清空——收不到就说明线上那行「审核模型调用失败」会静默丢掉（照 urlconvert 先例）。
func TestSetEngineLoggerInjection(t *testing.T) {
	prev := engineLogger
	t.Cleanup(func() { engineLogger = prev })

	cap := &captureEngineLog{}
	SetEngineLogger(cap)

	engineLogger.Errorf(context.Background(), "x=%d", 1)
	if got := cap.snapshot(); len(got) != 1 || got[0] != "x=1" {
		t.Fatalf("注入的 logger 没收到格式化后的 Errorf：%q", got)
	}

	// 传 nil 不该把已注入的实现清成 no-op。
	SetEngineLogger(nil)
	if _, ok := engineLogger.(*captureEngineLog); !ok {
		t.Error("SetEngineLogger(nil) 不该覆盖已注入的 logger")
	}
}

func TestAnalyzePostsV6Request(t *testing.T) {
	var raw []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		raw = body
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{}"}}]}`))
	}))
	defer srv.Close()

	eng := NewXinferenceEngine(XinferenceConfig{BaseURL: srv.URL, Model: "m", RetryInterval: time.Millisecond})

	spec, err := BuildV6(V6Input{Text: "标题", Checks: Checks{Minor: true, AgeLimit: 12, Ad: true}, HasImages: true})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := eng.Analyze(context.Background(), spec.Request([]string{"https://img/a.jpg"})); err != nil {
		t.Fatal(err)
	}

	var req map[string]any
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatal(err)
	}

	msgs := req["messages"].([]any)
	sys := msgs[0].(map[string]any)
	user := msgs[1].(map[string]any)
	parts := user["content"].([]any)

	if len(msgs) != 2 || sys["role"] != "system" || user["role"] != "user" || len(parts) != 2 ||
		parts[0].(map[string]any)["type"] != "image_url" || parts[1].(map[string]any)["type"] != "text" {
		t.Fatalf("该是 system + user（图在前、文本在后）：%s", raw)
	}

	if req["temperature"].(float64) != 0 || req["max_tokens"].(float64) != V6MaxTokens {
		t.Errorf("v6 要 temperature 0、带 max_tokens：%s", raw)
	}

	rf, _ := req["response_format"].(map[string]any)
	if rf["type"] != "json_schema" {
		t.Fatalf("要带 json_schema 约束：%s", raw)
	}

	// 证据要排在结论前面：schema 里 checks.ad 的属性顺序是 evidence、hit。
	if !strings.Contains(string(raw), `"properties":{"evidence":{"type":"string"},"hit":{"type":"boolean"}}`) {
		t.Errorf("checks.ad 的属性顺序不对：%s", raw)
	}

	if strings.Index(string(raw), `"evidence"`) > strings.LastIndex(string(raw), `"hit"`) {
		t.Errorf("evidence 应排在 hit 前：%s", raw)
	}
}
