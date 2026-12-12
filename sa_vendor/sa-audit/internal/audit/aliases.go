package audit

// 判定的纯逻辑（输入解析 / checks 归一 / 文本预筛 / 提示词拼装 / 结果解析 / 归并 / 引擎）
// 在子包 internal/audit/plan；本包是编排层（Service），对 plan 的类型与函数用别名原样转发，
// 调用方（internal/server）只写 audit.X。要改判定逻辑改 plan，要改编排改本包。

import "github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/audit/plan"

// —— 类型别名（与 plan 同一类型，外部 importer 继续写 audit.X）——
type (
	Request           = plan.Request
	Checks            = plan.Checks
	Warning           = plan.Warning
	LinkPolicy        = plan.LinkPolicy
	DefaultPolicy     = plan.DefaultPolicy
	MinorTextEvidence = plan.MinorTextEvidence
	Modality          = plan.Modality
	ToolResult        = plan.ToolResult
	ParseInput        = plan.ParseInput
	BranchResult      = plan.BranchResult
	Verdict           = plan.Verdict
	MergeInput        = plan.MergeInput

	// 引擎（模型那一跳）。
	Engine           = plan.Engine
	AnalyzeRequest   = plan.AnalyzeRequest
	XinferenceEngine = plan.XinferenceEngine
	XinferenceConfig = plan.XinferenceConfig

	MediaRef = plan.MediaRef
	PlanDeps = plan.Deps
)

// —— 常量别名 ——
const (
	PolicyExplicit = plan.PolicyExplicit
	PolicyLegacy   = plan.PolicyLegacy

	ModalityImageText = plan.ModalityImageText
	ModalityVideo     = plan.ModalityVideo

	PromptRoleSystem = plan.PromptRoleSystem
	PromptRoleUser   = plan.PromptRoleUser

	BranchImageText = plan.BranchImageText
	BranchVideo     = plan.BranchVideo

	DefaultModel         = plan.DefaultModel
	DefaultMaxRetries    = plan.DefaultMaxRetries
	DefaultRetryInterval = plan.DefaultRetryInterval
	DefaultTimeout       = plan.DefaultTimeout
)

// —— 函数别名（外部 importer 与本包编排层继续写 audit.X / 裸名）——
var (
	ParseRequest      = plan.ParseRequest
	ParseChecks       = plan.ParseChecks
	ScanMinorText     = plan.ScanMinorText
	BuildV6           = plan.BuildV6
	ParseBranch       = plan.ParseBranch
	Merge             = plan.Merge
	HasImageExtension = plan.HasImageExtension
	MergeImageLists   = plan.MergeImageLists

	NewXinferenceEngine = plan.NewXinferenceEngine

	// fail 是编排层 safeBranch 拼「执行错误」结论用的，转发到 plan.Fail。
	fail = plan.Fail
)
