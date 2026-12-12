package audit

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/frames"
	"github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/urlconvert"
)

type fakeEngine struct {
	// ⚠️ 必须加锁：两条审核路是并行跑的，同时打到这个假引擎上。
	// 不加锁时 go test -race 会在「图文 + 视频」那条用例上报 calls 切片的竞争——
	// 那是假引擎的问题不是被测代码的问题，但它同时说明 Engine 的实现
	// **必须并发安全**（见 Engine 接口上的说明）。
	mu     sync.Mutex
	calls  []AnalyzeRequest
	result ToolResult
	err    error
}

func (f *fakeEngine) Analyze(_ context.Context, req AnalyzeRequest) (ToolResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, req)
	f.mu.Unlock()

	return f.result, f.err
}

// requests 取一份调用记录的副本，供断言用。
func (f *fakeEngine) requests() []AnalyzeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]AnalyzeRequest(nil), f.calls...)
}

type fakeConverter struct {
	results []urlconvert.Result
	called  [][]string
}

func (f *fakeConverter) ConvertBatch(_ context.Context, urls []string) []urlconvert.Result {
	f.called = append(f.called, urls)

	return f.results
}

type fakeExtractor struct {
	frames [][]byte
	err    error
}

func (f *fakeExtractor) ExtractScenes(_ context.Context, _ string, _ frames.SceneOptions) ([][]byte, error) {
	return f.frames, f.err
}

func newTestService(e Engine, c ImageConverter, x VideoExtractor) *Service {
	// 经 ServiceConfig.Now 钉死日期，而不是再去戳私有的 s.now——
	// 后者已被收编成公开配置（评测靠它注入 prompt_date）。
	return NewService(e, c, x, ServiceConfig{
		Policy: PolicyExplicit,
		Now:    func() time.Time { return goldDate },
	})
}

// 带后缀的图直接喂模型，不经还原——省一次下载、一次上传。
func TestAuditImagesWithExtensionSkipConversion(t *testing.T) {
	eng := &fakeEngine{result: ToolResult{Description: `{"block": false, "reason": "合规"}`}}
	conv := &fakeConverter{}

	res, err := newTestService(eng, conv, nil).Audit(context.Background(), Request{
		Images: []string{"https://x/a.jpg", "https://x/b.png"},
		Checks: map[string]any{"minor": true},
	})
	if err != nil {
		t.Fatalf("审核出错: %v", err)
	}

	if len(conv.called) != 0 {
		t.Errorf("带后缀的图不该走还原，却调了 %v", conv.called)
	}

	if !res.Verdict.Approved || res.ImageCount != 2 {
		t.Errorf("结论或图片数不对：%+v", res)
	}
}

// ⚠️ 判据是「**有没有任何一张**带后缀」。一批里混进一张 .jpg，
// 其余不带后缀的就不会被还原，随后在合并时被丢掉。
// 这是旧版行为，写这条测试是为了让它被丢掉时有人知道。
func TestAuditMixedExtensionDropsBareURLs(t *testing.T) {
	eng := &fakeEngine{result: ToolResult{Description: `{"block": false, "reason": "合规"}`}}
	conv := &fakeConverter{}

	res, err := newTestService(eng, conv, nil).Audit(context.Background(), Request{
		Images: []string{"https://x/a.jpg", "https://x/bare"},
		Checks: map[string]any{"minor": true},
	})
	if err != nil {
		t.Fatalf("审核出错: %v", err)
	}

	if len(conv.called) != 0 {
		t.Error("混了一张带后缀的图，整批就不该走还原")
	}

	if res.ImageCount != 1 {
		t.Errorf("不带后缀的那张应当被丢掉，实际送了 %d 张", res.ImageCount)
	}
}

// 全部不带后缀时走还原，用还原后的地址喂模型。
func TestAuditBareURLsGoThroughConversion(t *testing.T) {
	eng := &fakeEngine{result: ToolResult{Description: `{"block": false, "reason": "合规"}`}}
	conv := &fakeConverter{results: []urlconvert.Result{
		{OriginalURL: "https://x/one", Status: "ok", URL: "https://img/one.jpg"},
		{OriginalURL: "https://x/two", Status: "error", Error: "拉不到"},
	}}

	res, err := newTestService(eng, conv, nil).Audit(context.Background(), Request{
		Images: []string{"https://x/one", "https://x/two"},
		Checks: map[string]any{"minor": true},
	})
	if err != nil {
		t.Fatalf("审核出错: %v", err)
	}

	if len(conv.called) != 1 {
		t.Fatalf("应当调一次还原，实际 %d 次", len(conv.called))
	}

	// 部分失败照常往下走：少一张图的审核仍然比直接报错有用。
	if res.ImageCount != 1 {
		t.Errorf("应当送 1 张还原成功的图，实际 %d 张", res.ImageCount)
	}

	if got := eng.requests()[0].Images; len(got) != 1 || got[0] != "https://img/one.jpg" {
		t.Errorf("送进模型的应当是还原后的地址，实际 %v", got)
	}
}

// 还原全失败是执行错误，不是「内容违规」。回 error=1 让调用方重试，
// 而不是把一张拉不到的图判成拒绝。
func TestAuditConversionAllFailedIsExecutionError(t *testing.T) {
	eng := &fakeEngine{result: ToolResult{Description: `{"block": false}`}}
	conv := &fakeConverter{results: []urlconvert.Result{
		{OriginalURL: "https://x/one", Status: "error", Error: "拉不到"},
	}}

	res, _ := newTestService(eng, conv, nil).Audit(context.Background(), Request{
		Images: []string{"https://x/one"},
		Checks: map[string]any{"minor": true},
	})

	if res.Verdict.Approved || res.Verdict.Error != 1 {
		t.Errorf("还原全失败该是执行错误：%+v", res.Verdict)
	}

	if len(eng.requests()) != 0 {
		t.Error("图都没准备好就不该调模型")
	}
}

// 视频帧以 data URI 送进模型，不经对象存储。
func TestAuditVideoSendsDataURIs(t *testing.T) {
	eng := &fakeEngine{result: ToolResult{Description: `{"block": false, "reason": "合规"}`}}
	ext := &fakeExtractor{frames: [][]byte{[]byte("\xff\xd8frame1"), []byte("\xff\xd8frame2")}}

	res, err := newTestService(eng, nil, ext).Audit(context.Background(), Request{
		Video:  "https://x/a.mp4",
		Checks: map[string]any{"minor": true},
	})
	if err != nil {
		t.Fatalf("审核出错: %v", err)
	}

	if res.FrameCount != 2 {
		t.Errorf("帧数不对：%d", res.FrameCount)
	}

	for _, u := range eng.requests()[0].Images {
		if !strings.HasPrefix(u, "data:image/jpeg;base64,") {
			t.Errorf("帧应当以 data URI 送，实际 %q", truncate(u, 40))
		}
	}
}

// 抽不出帧 ≠ 抽帧失败：纯黑或极短的视频按「无内容」放行。
func TestAuditVideoNoFramesPasses(t *testing.T) {
	eng := &fakeEngine{}
	ext := &fakeExtractor{}

	res, err := newTestService(eng, nil, ext).Audit(context.Background(), Request{
		Video:  "https://x/a.mp4",
		Checks: map[string]any{"minor": true},
	})
	if err != nil {
		t.Fatalf("审核出错: %v", err)
	}

	if !res.Verdict.Approved || res.Verdict.Error != 0 {
		t.Errorf("抽不出帧应当放行：%+v", res.Verdict)
	}

	if len(eng.requests()) != 0 {
		t.Error("没有帧就不该调模型")
	}
}

// 图文与视频都传时两路都跑，结论按「都通过才通过」归并。
func TestAuditBothBranchesRun(t *testing.T) {
	eng := &fakeEngine{result: ToolResult{Description: `{"image_text":"xx.site","checks":{"ad":{"evidence":"图：右下角水印 xx.site","hit":true}}}`}}
	ext := &fakeExtractor{frames: [][]byte{[]byte("\xff\xd8f")}}

	res, err := newTestService(eng, nil, ext).Audit(context.Background(), Request{
		Text:   "一些文案",
		Video:  "https://x/a.mp4",
		Checks: map[string]any{"ad": true},
	})
	if err != nil {
		t.Fatalf("审核出错: %v", err)
	}

	if got := len(eng.requests()); got != 2 {
		t.Fatalf("两路都该调模型，实际 %d 次", got)
	}

	if res.Verdict.Approved {
		t.Error("有一路拒绝就不该通过")
	}

	if len(res.Verdict.Reasons) != 2 {
		t.Errorf("reasons 该收两路的话，实际 %v", res.Verdict.Reasons)
	}
}

// 什么都没传是一次通过，不是一次错误。校验「至少传一个」是接口层的事。
func TestAuditEmptyRequestPasses(t *testing.T) {
	res, err := newTestService(&fakeEngine{}, nil, nil).Audit(context.Background(), Request{})
	if err != nil {
		t.Fatalf("审核出错: %v", err)
	}

	if !res.Verdict.Approved {
		t.Errorf("空请求应当通过：%+v", res.Verdict)
	}
}

// 响应里要带回本次实际执行的检查项与 model_version：
// 前者是业务方唯一能看出「我没要求查的项也被查了」的地方，
// 后者是调用方做版本路由的依据。
func TestAuditReportsChecksAndModelVersion(t *testing.T) {
	eng := &fakeEngine{result: ToolResult{Description: `{"block": false, "reason": "合规"}`}}

	res, err := newTestService(eng, nil, nil).Audit(context.Background(), Request{
		Text:   "文案",
		Checks: map[string]any{"minor": true, "age_limit": 14},
	})
	if err != nil {
		t.Fatalf("审核出错: %v", err)
	}

	if got := res.Checks.Enabled(); len(got) != 1 || got[0] != "minor" {
		t.Errorf("显式策略下只该查 minor，实际 %v", got)
	}

	if res.ModelVersion != DefaultModelVersion {
		t.Errorf("model_version 不对：%q", res.ModelVersion)
	}

	if !strings.Contains(res.Verdict.Message, "age_limit=14") {
		t.Errorf("message 里该带审核摘要：%q", res.Verdict.Message)
	}
}

type panicEngine struct{}

func (panicEngine) Analyze(context.Context, AnalyzeRequest) (ToolResult, error) {
	panic("模型客户端炸了")
}

// ⚠️ 分支跑在子 goroutine 里，go-zero 的请求级 recover 兜不到。
// 不兜的话一次 panic 会掀掉整个进程（HTTP 与同进程的 asynq worker 一起死），
// 而这两条分支正好在处理业务方可控的字节。
//
// 更要紧的是**方向**：panic 之后如果分支结果留在零值，Merge 会把 nil 当成
// 「这条路没跑」→ 放行。所以这里断言的不只是「没崩」，还有「没被放行」。
func TestAuditBranchPanicBecomesExecutionError(t *testing.T) {
	// 开 contact 而不是 minor：纯文本只开 minor 且文本没有年龄证据时 v6 不调模型，panic 不了。
	res, err := newTestService(panicEngine{}, nil, nil).Audit(context.Background(), Request{
		Text:   "文案",
		Checks: map[string]any{"contact": true},
	})

	if err == nil {
		t.Error("panic 应当被收成执行错误往上报")
	}

	if res.Verdict.Approved {
		t.Error("panic 换来了一次放行——方向反了")
	}

	if res.Verdict.Error != 1 {
		t.Errorf("该是 error=1 的执行错误：%+v", res.Verdict)
	}
}

// 两路都 panic 时也不能崩，且仍然是不通过。
func TestAuditBothBranchesPanic(t *testing.T) {
	ext := &fakeExtractor{frames: [][]byte{[]byte("\xff\xd8f")}}

	res, err := newTestService(panicEngine{}, nil, ext).Audit(context.Background(), Request{
		Text:   "文案",
		Video:  "https://x/a.mp4",
		Checks: map[string]any{"minor": true},
	})

	if err == nil || res.Verdict.Approved {
		t.Errorf("两路都 panic 却没报错或放行了：err=%v verdict=%+v", err, res.Verdict)
	}
}
