package plan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Engine 是「把提示词与图片送进视觉模型、拿回一段正文」这一跳。
//
// 抽成接口只为两件事：测试里换成假引擎，以及换模型端点时不动编排层。**不要**在这个接口上
// 长出别的方法——一旦它开始知道 checks、知道审核语义，换端点就又变成改编排了。
type Engine interface {
	// ⚠️ 实现**必须并发安全**：同一次请求里图文路与视频路是并行跑的，
	// 两条会同时打到同一个 Engine 实例上。XinferenceEngine 满足这一点是因为
	// 它没有可变状态（http.Client 本身并发安全）；写别的实现时别在里面攒状态。
	//
	// Analyze 的返回**不是** (结果, 错误) 的常规语义：模型那一跳的失败
	// （超时、502、限流）要变成带状态码的 ToolResult 交给 ParseBranch 去分流，
	// 而不是往上抛。只有「请求根本没发出去」这类本地错误才回 error。
	Analyze(ctx context.Context, req AnalyzeRequest) (ToolResult, error)
}

// AnalyzeRequest 是一次模型调用的输入：system 是提示词，user 是图片在前、Prompt 在后；
// Schema 走 response_format 约束解码，temperature 0。由 V6Spec.Request 生成。
type AnalyzeRequest struct {
	System string
	Prompt string
	// Images 是图片地址，http(s) URL 或 data:image/...;base64,... 都行。
	// 视频路传的是抽帧后的 data URI。
	Images []string
	// Schema 是输出要满足的 JSON Schema。
	Schema map[string]any
	// MaxTokens 为 0 表示不设上限。
	MaxTokens int
}

// XinferenceConfig 是直连模型端点（OpenAI 兼容的 /v1/chat/completions）需要的配置，
// 由部署的环境变量 AUDIT_MODEL_* 决定。
type XinferenceConfig struct {
	BaseURL string
	Model   string
	APIKey  string

	// MaxRetries / RetryInterval 是 5xx、429、网络错误时的重试。
	MaxRetries    int
	RetryInterval time.Duration

	// Timeout 是单次请求的预算，不含重试。
	Timeout time.Duration
}

const (
	DefaultModel         = "PanShi-Audit1.0-27B"
	DefaultMaxRetries    = 5
	DefaultRetryInterval = 1833 * time.Millisecond
	DefaultTimeout       = 60 * time.Second
)

// XinferenceEngine 直连 OpenAI 兼容端点（vLLM、Xinference 都行）。
type XinferenceEngine struct {
	cfg    XinferenceConfig
	client *http.Client
}

// NewXinferenceEngine 建一个引擎。缺省值就地补齐，免得每个调用方各填一遍。
func NewXinferenceEngine(cfg XinferenceConfig) *XinferenceEngine {
	if cfg.Model == "" {
		cfg.Model = DefaultModel
	}

	if cfg.MaxRetries <= 0 {
		cfg.MaxRetries = DefaultMaxRetries
	}

	if cfg.RetryInterval <= 0 {
		cfg.RetryInterval = DefaultRetryInterval
	}

	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout
	}

	return &XinferenceEngine{
		cfg: cfg,
		// 不设 http.Client.Timeout：预算由每次请求的 ctx 带，
		// 这样上层的总预算（能力级超时）能一路传下来，而不是被这里的固定值截断。
		client: &http.Client{},
	}
}

type chatRequest struct {
	Model       string        `json:"model"`
	Messages    []ChatMessage `json:"messages"`
	Temperature float64       `json:"temperature"`
	TopP        float64       `json:"top_p"`
	// ChatTemplateKwargs 关掉思维链（enable_thinking=false）：不关的话模型会把推理过程
	// 也吐进正文，解析层虽然会剥 <think> 标签，白烧的 token 是实打实的。
	ChatTemplateKwargs map[string]any `json:"chat_template_kwargs,omitempty"`
	ResponseFormat     map[string]any `json:"response_format,omitempty"`
	MaxTokens          int            `json:"max_tokens,omitempty"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int64 `json:"prompt_tokens"`
		CompletionTokens int64 `json:"completion_tokens"`
		TotalTokens      int64 `json:"total_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

// Analyze 发一次（必要时重试若干次）模型调用。
func (e *XinferenceEngine) Analyze(ctx context.Context, req AnalyzeRequest) (ToolResult, error) {
	body, err := json.Marshal(e.buildRequest(req))
	if err != nil {
		return ToolResult{}, fmt.Errorf("拼模型请求体: %w", err)
	}

	var last ToolResult

	for attempt := 0; attempt <= e.cfg.MaxRetries; attempt++ {
		if attempt > 0 {
			// ctx 取消要立刻退出，不能把剩下的重试跑完——上层的超时预算
			// 就是靠这个 ctx 收口的，睡过去等于把预算当建议。
			select {
			case <-ctx.Done():
				return last, nil
			case <-time.After(e.cfg.RetryInterval):
			}
		}

		start := time.Now()

		res, retryable := e.once(ctx, body)
		if !retryable {
			return res, nil
		}

		last = res

		e.logRetry(ctx, attempt, len(req.Images), time.Since(start), res)

		if ctx.Err() != nil {
			return last, nil
		}
	}

	return last, nil
}

// logRetry 给每次可重试的失败留一行日志。
//
// 重试本身是静默的：一次 30s 的调用，不打这行就分不清是模型在排队还是这里
// 重试了几轮。带 ctx 是为了挂上 trace，能与同一请求的 HTTP 访问日志对上；
// 图片张数用来区分同一请求里并行的图文路与视频路。
//
// 日志出口是包级可注入的 engineLogger（见 enginelog.go）：本包不许直连 logx，
// 服务启动时注入转发到服务日志的适配器，线上这行日志一条不丢。
func (e *XinferenceEngine) logRetry(ctx context.Context, attempt, images int, took time.Duration, res ToolResult) {
	next := e.cfg.RetryInterval.String() + " 后重试"

	switch {
	case ctx.Err() != nil:
		next = "预算已用尽，不再重试"
	case attempt == e.cfg.MaxRetries:
		next = "已到重试上限"
	}

	engineLogger.Errorf(ctx, "审核模型调用失败（第 %d/%d 次，%d 张图，耗时 %s）：%s；%s",
		attempt+1, e.cfg.MaxRetries+1, images, took.Round(time.Millisecond), res.ErrorMessage, next)
}

// buildRequest 把提示词与图片拼成 OpenAI 兼容的请求体，形状见 AnalyzeRequest。
func (e *XinferenceEngine) buildRequest(req AnalyzeRequest) chatRequest {
	parts := make([]ContentPart, 0, len(req.Images)+1)
	for _, u := range req.Images {
		parts = append(parts, ContentPart{Type: "image_url", ImageURL: &ImageRef{URL: u}})
	}

	parts = append(parts, ContentPart{Type: "text", Text: req.Prompt})

	r := chatRequest{
		Model: e.cfg.Model,
		Messages: []ChatMessage{
			{Role: PromptRoleSystem, Content: req.System},
			{Role: PromptRoleUser, Content: parts},
		},
		// 0：结论由程序从事实算，事实本身要可复现；0.1 下同一条重跑会翻。
		Temperature:        0,
		TopP:               1,
		ChatTemplateKwargs: map[string]any{"enable_thinking": false},
		MaxTokens:          req.MaxTokens,
	}

	if req.Schema != nil {
		r.ResponseFormat = map[string]any{
			"type":        "json_schema",
			"json_schema": map[string]any{"name": "audit_facts", "schema": req.Schema, "strict": true},
		}
	}

	return r
}

// once 发一次请求。第二个返回值表示「值得重试吗」。
//
// 重试判据刻意窄：5xx、429、以及网络层错误。4xx（除 429）重试没有意义，
// 而 402 重试还会继续烧额度。
func (e *XinferenceEngine) once(ctx context.Context, body []byte) (ToolResult, bool) {
	reqCtx, cancel := context.WithTimeout(ctx, e.cfg.Timeout)
	defer cancel()

	url := strings.TrimRight(e.cfg.BaseURL, "/") + "/v1/chat/completions"

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return ToolResult{Error: 1, ErrorMessage: "构造请求失败: " + err.Error()}, false
	}

	httpReq.Header.Set("Content-Type", "application/json")

	if e.cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+e.cfg.APIKey)
	}

	resp, err := e.client.Do(httpReq)
	if err != nil {
		// 超时在这里要翻成 504：ParseBranch 那一层是按状态码分流话术的，
		// 回一句 Go 的 context deadline exceeded 会掉进「审核工具调用失败」，
		// 业务方看到的提示就与旧版不同了。
		if errors.Is(err, context.DeadlineExceeded) {
			return ToolResult{Error: 504, ErrorMessage: "504 Gateway Timeout: " + err.Error()}, true
		}

		return ToolResult{Error: 1, ErrorMessage: "调用模型失败: " + err.Error()}, true
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return ToolResult{Error: 1, ErrorMessage: "读模型响应失败: " + err.Error()}, true
	}

	if resp.StatusCode != http.StatusOK {
		// 状态码要进 error_message 的文本里：下游是按子串找 "403"/"500" 这些的，
		// 只放进 Error 字段的话那几条分流全都匹配不上。
		msg := strconv.Itoa(resp.StatusCode) + " " + http.StatusText(resp.StatusCode) + ": " + truncate(string(raw), 500)

		return ToolResult{Error: resp.StatusCode, ErrorMessage: msg}, resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests
	}

	var parsed chatResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ToolResult{Error: 1, ErrorMessage: "模型响应不是 JSON: " + truncate(string(raw), 500)}, true
	}

	if parsed.Error != nil {
		return ToolResult{Error: 1, ErrorMessage: parsed.Error.Message}, false
	}

	if len(parsed.Choices) == 0 {
		// 不重试：choices 为空是上游把话说完了，再问一次大概率还是空，
		// 而 ParseBranch 对空正文有专门的话术（审核模型无响应内容）。
		return ToolResult{}, false
	}

	return ToolResult{
		Description:      parsed.Choices[0].Message.Content,
		PromptTokens:     parsed.Usage.PromptTokens,
		CompletionTokens: parsed.Usage.CompletionTokens,
	}, false
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}

	return s[:n] + "…"
}
