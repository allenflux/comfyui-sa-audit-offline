package urlconvert

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/imagebytes"
)

const (
	// sniffBytes 是探测真实格式时取多少字节。
	// 魔术字节最长的判断（WebP / HEIF 的 ftyp 容器）只需要 12 字节，64 足够宽裕。
	sniffBytes = 64

	// sniffTimeout / downloadTimeout 与旧版 Python 实现的 8s / 15s 一致。
	sniffTimeout    = 8 * time.Second
	downloadTimeout = 15 * time.Second

	// maxDownloadBytes 是响应体上限（设计偏离清单第「乙」条，唯一一处主动加固）。
	//
	// Python 侧 resp.content 没有任何上限，一个超大响应就能把内存打爆 ——
	// 而这条链路是 5 并发，在本服务里打爆的是**整个进程**，不像旧版 Python 实现
	// 那边是 3 个 uvicorn worker 之一。64MB 远大于任何正常图片。
	maxDownloadBytes = 64 << 20
)

// fetchSource 是 ConvertOne 取字节的来源，抽成接口好让外部注入「读缓存」实现：
//   - 线上：newFetcher() 出网下载（下面这套）。
//   - 外部经 NewServiceWithFetcher 注入的 Fetcher（如读缓存原始字节、不出网），
//     由 externalFetcher 适配到本接口。
//
// 方法保持不导出，*fetcher 天然满足；外部实现走导出的 Fetcher + 适配器（见 deps.go）。
type fetchSource interface {
	sniffRemoteMIME(ctx context.Context, rawURL string) string
	download(ctx context.Context, rawURL string) ([]byte, string, error)
}

// fetcher 是这条链路专用的出网客户端。
//
// 刻意不复用 go-zero 的 httpc：这里要的是「按用途分两个超时 + 自定义 UA +
// 跟随重定向 + 读取上限」，用标准库直接写比套一层清楚。
type fetcher struct {
	client *http.Client
}

func newFetcher() *fetcher {
	return &fetcher{client: &http.Client{
		// 单请求超时由每次调用的 ctx 控制，client 这里不设 Timeout ——
		// 设了会与 ctx 谁先到期谁生效，两套超时并存只会让人搞不清是哪个触发的。
		Transport: http.DefaultTransport,
	}}
}

// sniffRemoteMIME 发一个 Range 请求只取开头几十字节，认一下这个地址上的真实格式。
//
// 专治「后缀撒谎」：文件叫 .jpg、Content-Type 也写 image/jpeg，内容却是别的格式。
// 只取 64 字节，比整份下载便宜得多。
//
// ⚠️ 探不出来就返回空串，按原样放行 —— **这一步是为了识破伪装，
// 不该反过来变成新的失败点**。
func (f *fetcher) sniffRemoteMIME(ctx context.Context, rawURL string) string {
	ctx, cancel := context.WithTimeout(ctx, sniffTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		logger.Errorf("[URL处理] 格式探测建请求失败，按后缀放行 | %v | %s", err, rawURL)

		return ""
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", sniffBytes-1))

	resp, err := f.client.Do(req)
	if err != nil {
		logger.Errorf("[URL处理] 格式探测失败，按后缀放行 | %v | %s", err, rawURL)

		return ""
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return ""
	}

	head, err := io.ReadAll(io.LimitReader(resp.Body, sniffBytes))
	if err != nil {
		logger.Errorf("[URL处理] 格式探测读取失败，按后缀放行 | %v | %s", err, rawURL)

		return ""
	}

	return imagebytes.DetectMIME(head)
}

// errTooLarge 是响应体超过上限时的错误。
var errTooLarge = errors.New("响应体过大")

// download 完整下载，返回（字节, Content-Type）。
func (f *fetcher) download(ctx context.Context, rawURL string) ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")

	resp, err := f.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", statusError(resp)
	}

	// 多读 1 字节：读满 maxDownloadBytes+1 就说明真的超了，而不是恰好等于上限。
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxDownloadBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > maxDownloadBytes {
		return nil, "", fmt.Errorf("%w(>%dMB)", errTooLarge, maxDownloadBytes>>20)
	}

	ct := strings.TrimSpace(resp.Header.Get("Content-Type"))

	return data, ct, nil
}

// statusError 复刻 requests 的 Response.raise_for_status() 文案。
//
// ⚠️ 为什么要逐字对齐而不用 Go 更自然的 "404 Not Found"：
// 生产日志实测，**103/104 的失败是上游 404**，这句是业务方实际最常看到的错误输出，
// 会原样出现在响应的 results[].error 里。他们那侧若对文案做了字符串匹配
// （比如 contains("Client Error")），换成 Go 的简洁格式就会断。
//
// 三个细节照抄 requests：
//   · reason 用 HTTP 原因短语（Not Found / Forbidden…）
//   · url 用**跟随重定向后的最终 URL**（requests 的 self.url 就是最终的），
//     不是调用方传进来的那个
//   · 只有 4xx 叫 Client Error、5xx 叫 Server Error
//
// 非 4xx/5xx 的非 2xx（主要是 3xx —— Go 的 client 已跟随重定向，走到这里属异常）
// requests 压根不会报错、没有可对齐的文案，保持简洁格式即可。
func statusError(resp *http.Response) error {
	final := resp.Request.URL.String()
	switch {
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		return fmt.Errorf("%d Client Error: %s for url: %s",
			resp.StatusCode, http.StatusText(resp.StatusCode), final)
	case resp.StatusCode >= 500 && resp.StatusCode < 600:
		return fmt.Errorf("%d Server Error: %s for url: %s",
			resp.StatusCode, http.StatusText(resp.StatusCode), final)
	default:
		return fmt.Errorf("%d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
}
