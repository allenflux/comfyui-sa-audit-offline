package server

import (
	"net/http"

	"github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/audit"
)

// 本文件是本服务回给调用方的 JSON 形状。
//
// 它就是对外接口 /open/v1/audit 的 data 去掉网关那几项（task_id / request_id / status /
// model_version / callback，由审核网关补），外加 trace（只给网关留痕用，不对外）。
// 判定层的 audit.Verdict 刻意不直接外露：approved → decision、error 从 0|1 变成对象、
// reasons 换成带归属的 branches。量一致率靠 Verdict 与旧版逐字相同，要改形状改这里。

const (
	DecisionPass   = "pass"
	DecisionReject = "reject"
)

// 错误码，与审核网关对外的 error.code 同一套取值。
const (
	CodeBadRequest   = "bad_request"
	CodeUnauthorized = "unauthorized"
	CodeTooLarge     = "payload_too_large"
	CodeBranchFailed = "branch_failed"
	CodeInternal     = "internal_error"
	CodeTimeout      = "timeout"
)

// Response 是 POST /v1/audit 成功时的响应体。
type Response struct {
	RunID    string     `json:"run_id"`
	Decision string     `json:"decision"`
	Message  string     `json:"message"`
	Labels   []string   `json:"labels,omitempty"`
	Branches []Branch   `json:"branches,omitempty"`
	Checks   ChecksView `json:"checks"`
	Stats    Stats      `json:"stats"`
	Error    *ErrorView `json:"error,omitempty"`
	Trace    Trace      `json:"trace"`
}

type Branch struct {
	Branch   string     `json:"branch"`
	Decision string     `json:"decision"`
	Message  string     `json:"message,omitempty"`
	Labels   []string   `json:"labels,omitempty"`
	Error    *ErrorView `json:"error,omitempty"`
}

type ChecksView struct {
	Executed []string  `json:"executed"`
	AgeLimit int       `json:"age_limit"`
	Warnings []Warning `json:"warnings,omitempty"`
}

type Warning struct {
	Code    string `json:"code"`
	Field   string `json:"field"`
	Message string `json:"message"`
}

type Stats struct {
	Scene            string `json:"scene"`
	ImageCount       int    `json:"image_count"`
	FrameCount       int    `json:"frame_count"`
	ElapsedMS        int64  `json:"elapsed_ms"`
	PromptTokens     int64  `json:"prompt_tokens"`
	CompletionTokens int64  `json:"completion_tokens"`
}

type ErrorView struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Trace 是给调用方留痕用的判定细节，不进对外响应。
type Trace struct {
	Model            string   `json:"model"`
	PromptRole       string   `json:"prompt_role"`
	CheckPolicy      string   `json:"check_policy"`
	Reasons          []string `json:"reasons,omitempty"`
	UpstreamMessages []string `json:"upstream_messages,omitempty"`
}

// errorBody 是非 2xx 时的响应体。
type errorBody struct {
	Error ErrorView `json:"error"`
}

func fromResult(res audit.Result, model string) Response {
	v := res.Verdict

	executed := res.Checks.Enabled()
	if executed == nil {
		executed = []string{}
	}

	ageLimit := 0
	if res.Checks.Minor {
		ageLimit = res.Checks.AgeLimit
	}

	policy := string(res.Checks.Policy)
	if policy == "" {
		policy = string(audit.PolicyExplicit)
	}

	out := Response{
		RunID:    res.RunID,
		Decision: decisionOf(v.Approved),
		Message:  v.Message,
		Labels:   v.Labels,
		Branches: branchesOf(res.Branches),
		Checks: ChecksView{
			Executed: executed,
			AgeLimit: ageLimit,
			Warnings: warningsOf(res.Warnings),
		},
		Stats: Stats{
			Scene:            res.Scene,
			ImageCount:       res.ImageCount,
			FrameCount:       res.FrameCount,
			ElapsedMS:        res.ElapsedMS,
			PromptTokens:     res.PromptTokens,
			CompletionTokens: res.CompletionTokens,
		},
		Trace: Trace{
			Model:            model,
			PromptRole:       res.PromptRole,
			CheckPolicy:      policy,
			Reasons:          v.Reasons,
			UpstreamMessages: res.UpstreamMessages,
		},
	}

	if v.Error != 0 {
		out.Error = &ErrorView{Code: CodeBranchFailed, Message: v.ErrorMessage}
	}

	return out
}

func decisionOf(approved bool) string {
	if approved {
		return DecisionPass
	}

	return DecisionReject
}

func branchesOf(in []audit.BranchReport) []Branch {
	if len(in) == 0 {
		return nil
	}

	out := make([]Branch, 0, len(in))

	for _, b := range in {
		item := Branch{
			Branch:   b.Name,
			Decision: decisionOf(b.Approved),
			Message:  b.Message,
			Labels:   b.Labels,
		}

		if b.Failed {
			item.Error = &ErrorView{Code: CodeBranchFailed, Message: b.ErrorMessage}
		}

		out = append(out, item)
	}

	return out
}

func warningsOf(in []audit.Warning) []Warning {
	if len(in) == 0 {
		return nil
	}

	out := make([]Warning, 0, len(in))
	for _, w := range in {
		out = append(out, Warning{Code: w.Code, Field: w.Field, Message: w.Message})
	}

	return out
}

func codeOf(status int) string {
	switch status {
	case http.StatusBadRequest:
		return CodeBadRequest
	case http.StatusUnauthorized:
		return CodeUnauthorized
	case http.StatusRequestEntityTooLarge:
		return CodeTooLarge
	case http.StatusGatewayTimeout:
		return CodeTimeout
	default:
		return CodeInternal
	}
}
