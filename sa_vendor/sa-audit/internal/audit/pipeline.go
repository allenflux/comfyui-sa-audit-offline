package audit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/audit/plan"
	"github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/frames"
	"github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/urlconvert"
)

// 本文件是编排层：把 input / checks / v6 / engine / parse / merge 串成一次完整审核。
// 统计上报、异步通知、留痕不属于判定，归调用方（审核网关）。

// ImageConverter 是「把不能直接喂模型的图片地址变成能喂的」那一跳。
//
// 旧版是 HTTP 调另一个服务的图片转换接口；本服务在进程内做
// （internal/urlconvert），少一次出站。抽成接口只为测试能替换——
// 真实实现里它会下载、XOR 还原、嗅探真实格式、必要时 ffmpeg 转码，再编成 data URL。
type ImageConverter interface {
	ConvertBatch(ctx context.Context, urls []string) []urlconvert.Result
}

// VideoExtractor 是视频抽帧那一跳，返回 JPEG 字节。
type VideoExtractor interface {
	ExtractScenes(ctx context.Context, rawURL string, opt frames.SceneOptions) ([][]byte, error)
}

// ServiceConfig 是编排层的配置。
type ServiceConfig struct {
	// Policy 决定没传的检查项按开还是按关。对外接口一律 PolicyExplicit，
	// 只有跑一致率对照时才切 PolicyLegacy，见 checks.go。
	Policy DefaultPolicy

	// SceneOptions 是抽帧参数，缺省对齐旧版插件。
	SceneOptions frames.SceneOptions

	// DownloadAllImages 让带后缀的图片也由本服务下载、以字节送模型（converter 要配 AlwaysDownload）。
	// 模型在集群内、不出外网时打开。
	DownloadAllImages bool

	// ModelVersion 会原样回进响应：调用方按它做版本路由，缺了就没法灰度。
	//
	// ⚠️ 自 N1 起只有 NewService（静态 Resolver）这条路读它：走 NewServiceWithResolver 时
	// 版本号由每次 Resolve 得到的 Binding 决定，这个字段不再兜底进响应。
	ModelVersion string

	// PromptRole 是静态 Resolver（NewService）回进 Binding 的 prompt_role（system / user）。
	// 走 NewServiceWithResolver 时同样由 Resolve 决定，这个字段不被读。空 = 交给引擎默认（system）。
	PromptRole string

	// Now 是「当前时间」的来源，nil 用 time.Now。
	//
	// 测试与评测要把时间钉住，线上取实时时钟。
	Now func() time.Time
}

// Service 是一次审核的执行者，进程内单例，并发安全。
type Service struct {
	// resolver 定出每次审核该用哪套模型（引擎 + 版本 + prompt_role）。Audit() 入口取一次，
	// 图文路 / 视频路共用。NewService 装静态实现（引擎装配时定死），NewServiceWithResolver
	// 装 modelroute 的适配器（读内存快照）。
	resolver  Resolver
	converter ImageConverter
	extractor VideoExtractor
	cfg       ServiceConfig

	// now 只为测试能钉住日期——提示词正文里印了「当前日期」。
	now func() time.Time
}

// NewService 组装编排层（引擎在装配时定死，走静态 Resolver——现有调用方与测试不改也能过）。
// converter / extractor 允许为 nil：那表示这个部署不打算支持图片还原 / 视频，对应的输入会以
// 执行错误回绝，而不是静默当成「没有内容」放行。
func NewService(engine Engine, converter ImageConverter, extractor VideoExtractor, cfg ServiceConfig) *Service {
	if cfg.ModelVersion == "" {
		cfg.ModelVersion = DefaultModelVersion
	}

	// 静态 Resolver 把老行为原样封住：ModelVersion / PromptRole 取自 cfg，引擎是收到的那一个。
	r := staticResolver{engine: engine, modelVersion: cfg.ModelVersion, promptRole: cfg.PromptRole}

	return newService(r, converter, extractor, cfg)
}

// NewServiceWithResolver 组装编排层，模型由 Resolver 每次审核解析（生产：modelroute 适配器读
// 内存快照）。ModelVersion / PromptRole / 端点名都由 Resolve 得到的 Binding 决定，不再取 cfg。
func NewServiceWithResolver(resolver Resolver, converter ImageConverter, extractor VideoExtractor, cfg ServiceConfig) *Service {
	return newService(resolver, converter, extractor, cfg)
}

// newService 是两个构造器共用的收尾：补 Policy 缺省、钉 now。
func newService(resolver Resolver, converter ImageConverter, extractor VideoExtractor, cfg ServiceConfig) *Service {
	if cfg.Policy == "" {
		cfg.Policy = PolicyExplicit
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	return &Service{
		resolver:  resolver,
		converter: converter,
		extractor: extractor,
		cfg:       cfg,
		now:       now,
	}
}

// DefaultModelVersion 是审核的对外版本号缺省值，规范是 <接口>-v<主>.<次>。
// 一般由网关的路由配置决定，这里只是没配时的兜底。
//
// 它标的是「这一版判定」——提示词与模型任一变了都要升版本号，否则线上行为变了却查不出来。
// 不把模型名拼进来：对外不暴露用的是哪个模型。
const DefaultModelVersion = "audit-v2.0"

// Result 是一次审核的完整产出：结论 + 给留痕用的元信息。
type Result struct {
	// RunID 是这一次审核的身份。同步调用把它当 task_id 回给业务方，
	// 留痕按它落行——业务方拿着响应里那个串就能回查这一次跑了什么。
	//
	// 在判定层生成而不是在留痕层：它是「这次运行」的身份，就算没有留痕
	// 也该有（日志要靠它把两条分支的记录串起来）。
	RunID string

	Verdict Verdict

	// Checks 是本次实际执行的检查项（归一化之后）。回给调用方，
	// 让「我只要求查 minor 怎么被水印拒了」这种事在响应里就能看出来。
	Checks Checks
	// Warnings 是参数层面的「你传了但不生效」，见 checks.go。
	Warnings []Warning

	ModelVersion string

	// PromptRole 是这次审核提示词送进模型的角色（system / user），取自 Resolve 得到的 Binding。
	// 一致率对不上时第一个要看的，进留痕 detail（见 auditlog）。
	PromptRole string
	// ModelEndpoint 是这次审核实际用的端点名（路由表里的 name），取自 Binding；静态 Resolver 下为空。
	// 只用于留痕与诊断，不参与判定。
	ModelEndpoint string

	ElapsedMS int64

	// ImageCount / FrameCount 是真正送进模型的数量，不是业务方传进来的数量。
	// 两者不等就说明中间丢了图（没后缀又没转换成功），这是排查误判的第一线索。
	ImageCount int
	FrameCount int

	// Scene 是这次请求的形态：text / image / video / mixed。
	// 留痕按它分桶——视频路与图文路的一致率必然不同，混在一起算没有意义。
	Scene string

	// Branches 是两条审核路各自的结论，视频路在前、图文路在后。没跑的路不出现。
	//
	// Verdict 回答「过不过」，Branches 回答「是哪一路说的、为什么」。
	// 旧版只有一个裸字符串数组（Verdict.Reasons），归属靠下标猜——
	// 少跑一路整个数组就错位，而「少跑一路」恰恰是最常见的情况（只传图不传视频）。
	Branches []BranchReport

	// PromptTokens / CompletionTokens 是两路合计的 token 用量。
	//
	// 用量不在这里收下就彻底没有来源。
	// ⚠️ 上游没回 usage 时它们是 0，而 0 与「真的没花 token」无法区分——
	// 算成本时要先把 0 行摘出来看，别直接求和当真值。
	PromptTokens     int64
	CompletionTokens int64

	// UpstreamMessages 是两路模型的**原始正文**（ToolResult.Description），
	// 视频路在前、图文路在后，与 Verdict.Reasons 同序。
	//
	// 留它是为了逐条 diff：一致率对不上时，唯一能回答「是提示词不同还是模型不同」
	// 的东西就是两边的原始输出。⚠️ 它含模型对业务方内容的描述，是业务内容，
	// 落库要压缩且受保留期约束，别往日志里打。
	UpstreamMessages []string
}

// BranchReport 是一条审核路对外可见的结论。
type BranchReport struct {
	// Name 取 video / image_text。
	Name     string
	Approved bool
	Message  string

	// Failed 为 true 表示这条路**执行失败**（抽帧挂了、模型连不上、图片拉不到），
	// 不是「内容违规」。两者都让 Approved=false，但只有前者值得重试——
	// 把它们混成一个布尔，是旧版「审核不通过」与「审核失败」被业务方一起重试的根因。
	Failed       bool
	ErrorMessage string

	// Labels 是这一路模型自报的命中项，未按 Checks 过滤，见 BranchResult.Types。
	Labels []string
}

// Audit 跑一次完整审核。
//
// 图文路与视频路**并行**跑，与旧版一致。串行会让「图 + 视频」的请求耗时叠加，
// 而视频路单条就要几十秒，叠起来必然撞网关超时。
func (s *Service) Audit(ctx context.Context, req Request) (Result, error) {
	start := s.now()
	runID := newRunID()

	// 入口处 Resolve 一次：图文路、视频路共用这一个 Binding（两路并行，各取一次会拿到不同版本）。
	// 解析失败（该 SKU 没有启用的在线模型，503）→ 直接回错误，仍带 RunID 供留痕对上；对外由 handler
	// 映射成「模型不可用」（auditview 的 CodeUnavailable，与 502/503 同类）。
	binding, err := s.resolver.Resolve(ctx)
	if err != nil {
		return Result{RunID: runID}, err
	}

	checks := ParseChecks(req.Checks, s.cfg.Policy)

	res := Result{
		RunID:         runID,
		Checks:        checks,
		Warnings:      checks.Warnings,
		ModelVersion:  binding.ModelVersion,
		PromptRole:    binding.PromptRole,
		ModelEndpoint: binding.EndpointName,
	}

	var (
		wg           sync.WaitGroup
		image        branchOutcome
		video        branchOutcome
		branchErrMu  sync.Mutex
		firstBranchE error
	)

	record := func(err error) {
		if err == nil {
			return
		}

		branchErrMu.Lock()
		if firstBranchE == nil {
			firstBranchE = err
		}
		branchErrMu.Unlock()
	}

	if req.Text != "" || len(req.Images) > 0 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			image = safeBranch("图文", func() branchOutcome { return s.runImageText(ctx, binding.Engine, req, checks) })

			record(image.err)
		}()
	}

	if req.Video != "" {
		wg.Add(1)

		go func() {
			defer wg.Done()

			video = safeBranch("视频", func() branchOutcome { return s.runVideo(ctx, binding.Engine, req, checks) })

			record(video.err)
		}()
	}

	wg.Wait()

	res.ImageCount = image.count
	res.FrameCount = video.count
	res.Scene = sceneOf(req)
	res.PromptTokens = image.promptTokens + video.promptTokens
	res.CompletionTokens = image.completionTokens + video.completionTokens

	// 顺序与 Verdict.Reasons 一致：视频路在前、图文路在后。
	for _, b := range []branchOutcome{video, image} {
		if b.upstream != "" {
			res.UpstreamMessages = append(res.UpstreamMessages, b.upstream)
		}
	}

	for _, b := range []struct {
		name string
		out  branchOutcome
	}{{"video", video}, {"image_text", image}} {
		if b.out.result == nil {
			continue
		}

		r := b.out.result
		res.Branches = append(res.Branches, BranchReport{
			Name:         b.name,
			Approved:     r.Approved,
			Message:      r.Message,
			Failed:       r.Error != 0,
			ErrorMessage: r.ErrorMessage,
			Labels:       r.Types,
		})
	}

	// ⚠️ 两路都没跑（text/images/video 一个都没传）时，Merge 会因为两路都是 nil
	// 而回「审核没问题」。这与旧版一致：空请求是一次通过，不是一次错误。
	// 校验「至少传一个」是接口层的事，不是判定层的。
	res.Verdict = Merge(MergeInput{
		Video:     video.result,
		ImageText: image.result,
		// 权限白名单 2026-09-22 随网关改纯透传一起没了：现在鉴权在接口层，
		// 判定层不再持有名单。恒 true 不是忘了判，是这一层不该判。
		HasPermission: true,
		// ⚠️ 恒空：请求里已经没有 user 了（见 input.go 末尾那段）。
		// MergeInput.User 只在 HasPermission=false 那条分支里拼话术，而那条分支
		// 在生产永远不会走——留着它是因为 merge_gold.json 有两条用例钉着它，
		// 那是与旧版逐字一致的一部分。别因为「这里恒空」就去删 Merge 里那段。
		User:    "",
		Summary: checks.Summary(),
	})

	res.ElapsedMS = s.now().Sub(start).Milliseconds()

	return res, firstBranchE
}

// safeBranch 跑一条分支并把 panic 收成这条分支的执行错误。
//
// ⚠️ 两条分支跑在**子 goroutine** 里，而 go-zero 的请求级 recover 只兜得住
// handler 自己那个 goroutine。这里不兜的话，任意一条分支 panic 会直接掀掉
// 整个进程——HTTP 与同进程的 asynq worker 一起死。而这两条分支正好在处理
// 业务方可控的字节（urlconvert 的 XOR 还原/格式嗅探、ffmpeg 抽帧）。
//
// 也不能用 threading.GoSafe：它 recover 之后 goroutine 直接返回，
// 分支结果留在零值，而零值的 *BranchResult 是 nil，Merge 会把 nil 当成
// 「这条路没跑」→ **放行**。panic 换来一次放行，方向正好反了。
// 所以这里自己 recover，落成一条 error=1 的结论。
func safeBranch(name string, fn func() branchOutcome) (out branchOutcome) {
	defer func() {
		r := recover()
		if r == nil {
			return
		}

		err := fmt.Errorf("%s路执行 panic: %v", name, r)
		slog.Error(fmt.Sprintf("审核%s路 panic（已收成执行错误）: %v\n%s", name, r, debug.Stack()))

		b := fail("审核失败：内部错误，请联系管理员", err.Error())
		out = branchOutcome{result: &b, err: err}
	}()

	return fn()
}

// branchOutcome 是一条审核路跑完之后要往外带的全部东西。
//
// 收成结构体而不是多返回值：这里已经有结论、数量、token、原始正文、错误五样，
// 再加一个就得数括号了，而且多返回值在 goroutine 里赋值时特别容易串位置。
type branchOutcome struct {
	result *BranchResult
	// count 是真正送进模型的图片/帧数。
	count            int
	promptTokens     int64
	completionTokens int64
	// upstream 是模型的原始正文，给逐条 diff 用。
	upstream string
	err      error
}

// sceneOf 按输入形态分桶。留痕按它分组——视频路与图文路的一致率必然不同，
// 混在一起算没有意义。
func sceneOf(req Request) string {
	hasIT := req.Text != "" || len(req.Images) > 0

	switch {
	case hasIT && req.Video != "":
		return "mixed"
	case req.Video != "":
		return "video"
	case len(req.Images) > 0:
		return "image"
	case req.Text != "":
		return "text"
	default:
		return "empty"
	}
}

// runImageText 跑图文路：必要时还原图片 → 拼提示词 → 调模型 → 解析。
// engine 是入口 Resolve 得到的引擎，与视频路共用同一个。
func (s *Service) runImageText(ctx context.Context, engine Engine, req Request, checks Checks) branchOutcome {
	// 媒体解析交给 plan.ResolveImages（见 plan/mediaplan.go）；
	// 线上依赖：Passthrough 为 nil（带后缀图直发 URL）、Strict=false（部分还原失败照走）。
	media, convErr := plan.ResolveImages(ctx, req.Images, s.imagePlanDeps())
	if convErr != nil {
		// 还原失败不是「内容违规」，是执行错误。回 error=1 让调用方重试，
		// 而不是把一张拉不到的图判成拒绝。
		b := fail("审核失败：图片预处理失败，请稍后重试", convErr.Error())

		return branchOutcome{result: &b, err: convErr}
	}

	// images 是最终送进模型的地址（带后缀原图 URL 或还原后 s3 URL），保序。
	images := plan.RefStrings(media)

	// ⚠️ 文本预筛用的是**原始文本**，与图片处理无关；而 HasImages 用的是
	// 业务方传进来的原始数量，不是还原后的数量。旧版就是这么分的
	// （`图文信息` 节点拿的是 `提取信息` 的 images_str，不是汇总之后的）。
	// 用还原后的数量会让「图全丢了」的请求悄悄退化成纯文本审核。
	spec, err := BuildV6(plan.V6Input{Text: req.Text, Checks: checks, HasImages: len(req.Images) > 0})
	if err != nil {
		b := fail("审核失败：内部错误，请联系管理员", err.Error())

		return branchOutcome{result: &b, count: len(images), err: err}
	}

	// 没有要查的项（比如纯文本只开了 minor、文本又没有年龄证据）：不调模型，直接通过。
	if spec.Empty() {
		b := BranchResult{Approved: true, Message: "审核通过"}

		return branchOutcome{result: &b, count: len(images)}
	}

	tool, err := engine.Analyze(ctx, spec.Request(images))
	if err != nil {
		b := fail("审核失败：内部错误，请联系管理员", err.Error())

		return branchOutcome{result: &b, count: len(images), err: err}
	}

	b := ParseBranch(ParseInput{
		Result:    &tool,
		Modality:  ModalityImageText,
		Text:      req.Text,
		HasImages: len(req.Images) > 0,
		V6:        &spec,
	})

	return branchOutcome{
		result:           &b,
		count:            len(images),
		promptTokens:     tool.PromptTokens,
		completionTokens: tool.CompletionTokens,
		upstream:         tool.Description,
	}
}

// runVideo 跑视频路：抽帧 → 拼提示词 → 调模型 → 解析。
// engine 是入口 Resolve 得到的引擎，与图文路共用同一个。
func (s *Service) runVideo(ctx context.Context, engine Engine, req Request, checks Checks) branchOutcome {
	if s.extractor == nil {
		b := fail("审核失败：内部错误，请联系管理员", "未配置视频抽帧能力")

		return branchOutcome{result: &b, err: fmt.Errorf("未配置视频抽帧能力")}
	}

	frames, err := s.extractor.ExtractScenes(ctx, req.Video, s.cfg.SceneOptions)
	if err != nil {
		// 与旧版 `视频关键帧提取` 节点的 default_value 同一句话，
		// 好让两边的失败在日志里认得出是同一类。
		b := fail("审核失败：视频抽帧超时或失败", err.Error())

		return branchOutcome{result: &b, err: err}
	}

	if len(frames) == 0 {
		// 抽不出帧 ≠ 抽帧失败。一段纯黑或极短的视频就是这样，
		// 按「无内容」放行，与 ParseBranch 里那条同源。
		b := BranchResult{Approved: true, Message: "无内容需要审核，默认通过"}

		return branchOutcome{result: &b}
	}

	// 帧 → data URI 的拼法在 plan.FramesToMedia。
	// data URI 而不是先传对象存储再给 URL：旧版视频路也是喂 base64，
	// 而且少一次上传就少一类「刚写进去取不到」的故障（那类故障 2026-09-10
	// 真实发生过：同名对象被重试风暴反复覆写，模型侧拉图被 RST）。
	images := plan.RefStrings(plan.FramesToMedia(frames))

	// 视频路与图文路共用 BuildV6，只多告诉模型「这些图是同一段视频的帧」。
	// Text 传的是请求里的文本——旧版视频路也会把 text 拼进提示词（`视频参数处理` 收 text）。
	spec, err := BuildV6(plan.V6Input{Text: req.Text, Checks: checks, Frames: len(frames)})
	if err != nil {
		b := fail("审核失败：内部错误，请联系管理员", err.Error())

		return branchOutcome{result: &b, count: len(frames), err: err}
	}

	if spec.Empty() {
		b := BranchResult{Approved: true, Message: "审核通过"}

		return branchOutcome{result: &b, count: len(frames)}
	}

	tool, err := engine.Analyze(ctx, spec.Request(images))
	if err != nil {
		b := fail("审核失败：内部错误，请联系管理员", err.Error())

		return branchOutcome{result: &b, count: len(frames), err: err}
	}

	b := ParseBranch(ParseInput{
		Result:    &tool,
		Modality:  ModalityVideo,
		Text:      req.Text,
		HasImages: true,
		V6:        &spec,
	})

	return branchOutcome{
		result:           &b,
		count:            len(frames),
		promptTokens:     tool.PromptTokens,
		completionTokens: tool.CompletionTokens,
		upstream:         tool.Description,
	}
}

// sceneExtractor 是 VideoExtractor 的生产实现，薄薄一层转发。
type sceneExtractor struct{}

// NewSceneExtractor 返回基于 ffmpeg 的抽帧实现。
func NewSceneExtractor() VideoExtractor { return sceneExtractor{} }

func (sceneExtractor) ExtractScenes(ctx context.Context, rawURL string, opt frames.SceneOptions) ([][]byte, error) {
	return frames.ExtractScenes(ctx, rawURL, opt)
}

// newRunID 生成一次审核的身份，32 位十六进制。
//
// 随机而不是自增或时间戳：它会出现在响应里被业务方拿着回查，
// 可枚举的 id 等于让任何人遍历别人的审核记录。形状与 audittask 的 task id
// 一致——两者会出现在同一个 task_id 字段里，长得不一样只会让人以为是两种东西。
//
// 随机源出错时退回纳秒时间戳：撞 id 只会让留痕少一行
// （ReplacingMergeTree 按 id 收敛），比因为拿不到随机数就跑不了审核要好。
func newRunID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%032x", time.Now().UnixNano())
	}

	return hex.EncodeToString(b[:])
}
