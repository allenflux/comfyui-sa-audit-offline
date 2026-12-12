package plan

import (
	"regexp"
	"strconv"
	"strings"
)

// 本文件把模型那一跳的返回分成三类：执行错误（模型调不通、图片拉不到）、无内容放行、
// 正常结论（交给 ParseV6 按 v6 协议解析）。图文路与视频路共用。

// Modality 标的是这条结果来自哪条审核路。只影响话术，不影响判定。
type Modality string

const (
	ModalityImageText Modality = "image_text"
	ModalityVideo     Modality = "video"
)

// ToolResult 是视觉模型那一跳的原始返回。
type ToolResult struct {
	// Error 0 = 正常；非 0 时是 HTTP 状态码（或 1 表示本地错误），ErrorMessage 是原文。
	Error        int    `json:"error"`
	ErrorMessage string `json:"error_message"`
	// Description 是模型的正文输出，v6 下是一段 JSON。
	Description string `json:"description"`

	// PromptTokens / CompletionTokens 是这一跳的 token 用量，只往留痕走，不参与判定。
	PromptTokens     int64 `json:"prompt_tokens,omitempty"`
	CompletionTokens int64 `json:"completion_tokens,omitempty"`
}

// ParseInput 是解析一条审核路结果需要的全部上下文。
type ParseInput struct {
	// Result 为 nil 表示这一跳什么都没回来。它与「回来了但 Error!=0」是两件事：
	// 前者连状态码都没有，只能报「工具返回数据为空」。
	Result   *ToolResult
	Modality Modality
	// Text / HasImages 用来判断「两者都没有」时直接放行。
	Text      string
	HasImages bool
	// V6 是拼请求时生成的判定上下文，正文按 ParseV6 解。
	V6 *V6Spec
}

// BranchResult 是一条审核路的结论。两条路各出一个，交给 Merge 归并。
type BranchResult struct {
	Approved     bool
	Message      string
	Error        int
	ErrorMessage string

	// Types 是命中的检查项（minor / ad / qrcode / …），由接口层拼成 labels 回出去。
	Types []string
}

var (
	reFenceHead = regexp.MustCompile("^```(?:json)?[ \\t\\r\\n\\f\\v]*")
	reFenceTail = regexp.MustCompile("[ \\t\\r\\n\\f\\v]*```$")
	reThink     = regexp.MustCompile(`(?s)<think>.*?</think>`)
)

// imageLoadKeywords 是「图片拉不到、认不出」的错误原文特征（自建 vLLM 与图片还原两处的说法）。
var imageLoadKeywords = []string{
	"fetch media", "failed to load image", "cannot identify image", "invalid image",
	"unsupported image", "image format", "bad image", "corrupted image",
}

// ParseBranch 把模型那一跳的返回解析成一条审核路的结论。
//
// ⚠️ 方向：拿不到结论时一律是执行错误（error=1，调用方应重试），绝不能落成「拒绝」或「通过」。
func ParseBranch(in ParseInput) BranchResult {
	hasText := strings.TrimSpace(in.Text) != ""

	if in.Result == nil {
		// 先判「有没有内容要审」再报空：两样都没传时回放行而不是错误，调用方拿空请求探活靠的就是它。
		if !hasText && !in.HasImages {
			return BranchResult{Approved: true, Message: "无内容需要审核，默认通过"}
		}

		return fail("审核工具无返回结果", "工具返回数据为空")
	}

	r := *in.Result

	// 只看状态码与错误原文，不看模型正文：正文是结构化事实，图中文字、账号里的数字
	// （「555001」「5000万部」）会被子串判据误当成 500 之类的状态码。
	if r.Error != 0 {
		return parseToolError(r)
	}

	if !hasText && !in.HasImages {
		return BranchResult{Approved: true, Message: "无内容需要审核，默认通过"}
	}

	if r.Description == "" {
		return fail("审核模型无响应内容", "模型返回内容为空")
	}

	if in.V6 == nil {
		return parseException("缺少判定上下文")
	}

	return ParseV6(r.Description, *in.V6)
}

// parseToolError 按状态码与错误原文分流执行错误的话术。
//
// 自建模型服务没有供应商那层内容拦截：4xx 是请求或图片本身的问题，一律是执行错误，
// 不能按「被拦截」判成拒绝。
func parseToolError(r ToolResult) BranchResult {
	lower := strings.ToLower(r.ErrorMessage)

	switch {
	case containsAny(lower, imageLoadKeywords):
		return fail("审核失败：图片加载失败或格式不支持，请检查图片是否有效", r.ErrorMessage)
	case r.Error == 504 || strings.Contains(lower, "gateway timeout"):
		return fail("审核失败：API 服务超时，请稍后重试", "API 请求超时（504 Gateway Timeout）")
	case r.Error == 429 || strings.Contains(lower, "too many requests"):
		return fail("审核失败：请求频率过高，请稍后重试", "API 请求限流（429）")
	case r.Error == 402:
		// 余额不足一类对调用方没有可操作信息，对外一律说「内部错误」。
		return fail("审核异常：内部出现错误，请联系管理员", "审核异常：内部出现错误，请联系管理员")
	case r.Error >= 500:
		return fail("审核失败：API 服务异常，请稍后重试", "API 服务器内部错误（"+strconv.Itoa(r.Error)+"）")
	default:
		return fail("审核工具调用失败", r.ErrorMessage)
	}
}

// parseException 是「拿到了正文但解析不了」的执行错误。
func parseException(reason string) BranchResult {
	return fail("审核处理异常", "解析审核结果异常: "+reason)
}

func sourcePrefix(source string) string {
	switch source {
	case "image":
		return "审核不通过（图片问题）"
	case "text":
		return "审核不通过（文本问题）"
	case "both":
		return "审核不通过（图文均违规）"
	default:
		return "审核不通过"
	}
}

func fail(message, errMessage string) BranchResult {
	return BranchResult{Approved: false, Message: message, Error: 1, ErrorMessage: errMessage}
}

// Fail 是 fail 的导出别名，供门面 audit 的 safeBranch 拼「执行错误」结论用。
func Fail(message, errMessage string) BranchResult { return fail(message, errMessage) }

func containsAny(s string, keys []string) bool {
	for _, k := range keys {
		if strings.Contains(s, k) {
			return true
		}
	}

	return false
}
