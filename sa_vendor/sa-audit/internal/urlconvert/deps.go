package urlconvert

import "context"

// 本包是叶子包：「下载→还原→转码→压缩→落地」这条链路的两处外部依赖收成包内可注入的接口：
//
//   - Uploader：把处理后的字节落地。sa-audit 传的是编成 data URL 的实现（见 internal/server）。
//   - logger：默认 no-op，服务启动时注入转发到服务日志的适配器，线上日志一条不丢。

// Uploader 把处理后的图片字节落地，返回一个可供模型消费的地址。
//
// sa-audit 的实现返回 data URL，模型直接消费字节、不需要再去拉图。
// 签名与 internal/objstore.Uploader 完全一致，svcCtx 里的 objstore.Store 天然满足它。
type Uploader interface {
	UploadBytes(ctx context.Context, data []byte, mime string) (string, error)
}

// Fetcher 是 ConvertOne 取字节的来源，供外部包注入替换出网下载（测试、离线批处理）。方法导出，
// 好让 internal/agent/materialize 那样的别处实现「读 by-url 缓存原始字节」——同一条
// ConvertOne（下载→还原→转码→压缩→上传）只把「下载」换成读缓存，其余逐字节一致。
//
// 线上不用它：NewService 内部用出网的 newFetcher()。
type Fetcher interface {
	// SniffRemoteMIME 探测该地址上的真实格式，探不出返回空串（不该反成失败点）。
	SniffRemoteMIME(ctx context.Context, rawURL string) string
	// Download 完整取字节，返回（字节, Content-Type）。读缓存的实现 Content-Type 可留空
	// （ConvertOne 会按魔术字节重认 MIME）。
	Download(ctx context.Context, rawURL string) ([]byte, string, error)
}

// externalFetcher 把导出的 Fetcher 适配到包内的 fetchSource（方法不导出）。
type externalFetcher struct{ f Fetcher }

func (e externalFetcher) sniffRemoteMIME(ctx context.Context, rawURL string) string {
	return e.f.SniffRemoteMIME(ctx, rawURL)
}

func (e externalFetcher) download(ctx context.Context, rawURL string) ([]byte, string, error) {
	return e.f.Download(ctx, rawURL)
}

// Logger 是本包的日志出口，方法签名对齐 logx.Infof / logx.Errorf。
type Logger interface {
	Infof(format string, args ...any)
	Errorf(format string, args ...any)
}

type nopLogger struct{}

func (nopLogger) Infof(string, ...any)  {}
func (nopLogger) Errorf(string, ...any) {}

var logger Logger = nopLogger{}

// SetLogger 注入日志实现。传 nil 忽略，避免误注入把线上日志关掉。
func SetLogger(l Logger) {
	if l != nil {
		logger = l
	}
}
