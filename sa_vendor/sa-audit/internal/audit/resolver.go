package audit

import "context"

// Binding 是一次审核该用哪套模型的一组值：引擎 + 版本号 + prompt_role + 端点标识。
//
// 由 Resolver 在 Audit() 入口解析一次，图文路与视频路共用同一个（两路并行，不能各取一次）。
// 与 modelroute.Binding 同形状——生产实现是 modelroute 的适配器（svc 那边），把快照里的
// 那个逐字段抄进来，避免 audit 反向依赖 modelroute。
type Binding struct {
	// Engine 是已就绪的模型调用引擎（快照里按端点 + prompt_role 组合缓存好的）。
	Engine Engine
	// ModelVersion 会原样回进响应，调用方按它做版本路由。
	ModelVersion string
	// PromptRole 是提示词以 system 还是 user 角色送进模型。全局一个值（config.Audit.PromptRole）。
	PromptRole string
	// EndpointName / BaseURL / Model 供留痕与状态展示（不参与判定）。
	EndpointName string
	BaseURL      string
	Model        string
}

// Resolver 定出这一次审核该用哪套模型。
//
// 生产实现是 modelroute 注册表的适配器（读进程内存快照，见 svc）：某 SKU 没有启用的在线模型
// 时回 503 类错误，Audit() 据此对外映射成「模型不可用」。NewService 用的静态实现恒成功
// （引擎在装配时定死），现有测试不改也能过。
type Resolver interface {
	Resolve(ctx context.Context) (Binding, error)
}

// staticResolver 恒返回同一套模型：引擎与版本在装配时定死（NewService 用）。
//
// 这是把「模型地址搬进路由表」之前的老行为原样封装：ModelVersion / PromptRole 取自
// ServiceConfig，引擎是 NewService 收到的那一个。Resolve 永不出错。
type staticResolver struct {
	engine       Engine
	modelVersion string
	promptRole   string
}

func (r staticResolver) Resolve(context.Context) (Binding, error) {
	return Binding{
		Engine:       r.engine,
		ModelVersion: r.modelVersion,
		PromptRole:   r.promptRole,
	}, nil
}
