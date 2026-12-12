package urlconvert

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestSniffRemoteMIME 验证「只取开头 64 字节」这个优化的请求侧。
//
// ⚠️ 覆盖是**部分**的：这个 httptest 服务器不看 Range 头、无论如何都回同一份内容，
// 所以删掉 req.Header.Set("Range", ...) 之后，只有 Range 那条断言会红，
// 返回值那条照样绿。也就是说本用例钉住的是「请求头发对了」，
// **没有**端到端验证「客户端确实只读了 64 字节」。
// 真正省流量靠的是服务端认这个 Range 头（线上 CDN 都认），
// 客户端侧的 io.LimitReader(resp.Body, sniffBytes) 只是第二道保险。
// 要端到端验证得让服务端统计实际写出的字节数，但那会因 TCP/HTTP 缓冲而不稳，
// 收益不抵不稳定带来的噪音，所以停在这里。
func TestSniffRemoteMIME(t *testing.T) {
	jpegHead := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F'}
	var gotRange string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRange = r.Header.Get("Range")
		w.WriteHeader(http.StatusPartialContent)
		w.Write(jpegHead)
	}))
	defer srv.Close()

	f := newFetcher()
	if got := f.sniffRemoteMIME(context.Background(), srv.URL); got != "image/jpeg" {
		t.Errorf("sniffRemoteMIME=%q，期望 image/jpeg", got)
	}
	if gotRange != "bytes=0-63" {
		t.Errorf("Range 头=%q，期望 bytes=0-63（只取 64 字节，比整份下载便宜得多）", gotRange)
	}
}

// TestSniffFailureIsNotAFailurePoint：探测这一步是为了识破伪装，
// 不该反过来变成新的失败点 —— 探不出来就返回空、按后缀放行。
func TestSniffFailureIsNotAFailurePoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	f := newFetcher()
	if got := f.sniffRemoteMIME(context.Background(), srv.URL); got != "" {
		t.Errorf("探测失败应返回空，得到 %q", got)
	}
	if got := f.sniffRemoteMIME(context.Background(), "http://127.0.0.1:1/nope"); got != "" {
		t.Errorf("连不上应返回空，得到 %q", got)
	}
}

func TestSniffAcceptsBoth200And206(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n----")
	for _, code := range []int{http.StatusOK, http.StatusPartialContent} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			w.Write(png)
		}))
		f := newFetcher()
		if got := f.sniffRemoteMIME(context.Background(), srv.URL); got != "image/png" {
			t.Errorf("状态码 %d 应被接受，得到 %q", code, got)
		}
		srv.Close()
	}
}

func TestDownload(t *testing.T) {
	body := bytes.Repeat([]byte{0x41}, 5000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ua := r.Header.Get("User-Agent"); ua != "Mozilla/5.0" {
			t.Errorf("User-Agent=%q，期望 Mozilla/5.0", ua)
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(body)
	}))
	defer srv.Close()

	f := newFetcher()
	got, ct, err := f.download(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("download 失败: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Error("下载内容与服务端不一致")
	}
	if ct != "image/jpeg" {
		t.Errorf("Content-Type=%q", ct)
	}
}

func TestDownloadFollowsRedirects(t *testing.T) {
	final := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("final"))
	}))
	defer final.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, final.URL, http.StatusFound)
	}))
	defer redir.Close()

	f := newFetcher()
	got, _, err := f.download(context.Background(), redir.URL)
	if err != nil || string(got) != "final" {
		t.Errorf("应跟随重定向，得到 %q err=%v", got, err)
	}
}

// TestDownloadRaisesForStatus 锁住上游 HTTP 错误的文案，逐字对齐 requests 的
// raise_for_status —— 生产实测 103/104 的失败是上游 404，这句是业务方最常看到的
// 错误输出，会原样出现在 results[].error 里。别「简化」成 Go 风格的 "404 Not Found"。
func TestDownloadRaisesForStatus(t *testing.T) {
	cases := []struct {
		code int
		want string
	}{
		{http.StatusNotFound, "404 Client Error: Not Found for url: "},
		{http.StatusForbidden, "403 Client Error: Forbidden for url: "},
		{http.StatusInternalServerError, "500 Server Error: Internal Server Error for url: "},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.code)
		}))

		f := newFetcher()
		_, _, err := f.download(context.Background(), srv.URL+"/x")
		if err == nil {
			t.Errorf("%d 应报错", c.code)
			srv.Close()

			continue
		}
		want := c.want + srv.URL + "/x"
		if err.Error() != want {
			t.Errorf("%d 的文案=%q\n期望=%q", c.code, err.Error(), want)
		}
		srv.Close()
	}
}

// TestDownloadStatusErrorUsesFinalURLAfterRedirect：requests 的 raise_for_status
// 用的是**跟随重定向后的最终 URL**，不是调用方传进来的那个。
func TestDownloadStatusErrorUsesFinalURLAfterRedirect(t *testing.T) {
	final := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer final.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, final.URL+"/gone", http.StatusFound)
	}))
	defer redir.Close()

	f := newFetcher()
	_, _, err := f.download(context.Background(), redir.URL+"/start")
	if err == nil {
		t.Fatal("应报错")
	}
	if !strings.Contains(err.Error(), final.URL+"/gone") {
		t.Errorf("文案里应是**重定向后**的最终 URL，得到 %q", err.Error())
	}
	if strings.Contains(err.Error(), redir.URL+"/start") {
		t.Errorf("不该是调用方传进来的那个 URL，得到 %q", err.Error())
	}
}

// TestDownloadEnforcesSizeCap 锁住设计偏离清单第「乙」条：
// Python 侧 resp.content 没有任何上限，一个超大响应就能把内存打爆 ——
// 而这条链路是 5 并发，在本服务里打爆的是整个进程。
//
// ⚠️ 这个用例最初写错过一次，教训要留着：初版让服务端发**有限的 66MB**，
// 那测不到 io.LimitReader 那道内存护栏 —— 去掉 LimitReader 之后 io.ReadAll
// 照样把 66MB 读完、事后的长度检查照样报错，**用例照样绿**。
// 也就是说「删掉流式截断、只留事后长度检查」这种回归会一路绿灯，
// 而流式截断才是这条偏离存在的全部理由。
//
// download 里其实是两道独立的闸：
//   ① io.LimitReader —— 真正的内存护栏，把读进内存的量截在 64MB+1
//   ② len(data) > max —— 只负责产出那句错误
// 有限响应只测得到 ②。所以现在服务端发**不终止**的流：
//   · 有护栏 → 读满 64MB 立刻停，毫秒级返回「过大」
//   · 没护栏 → 一路读到 ctx 15s 超时，错误变成 deadline 而不是「过大」，耗时也爆表
// 两条断言（错误文案 + 耗时上界）合起来才钉得住 ①。
func TestDownloadEnforcesSizeCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chunk := bytes.Repeat([]byte{0x00}, 1<<20)
		for {
			// 客户端一断开，请求 ctx 就被取消，handler 随即收尾
			if r.Context().Err() != nil {
				return
			}
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	f := newFetcher()
	start := time.Now()
	_, _, err := f.download(context.Background(), srv.URL)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("不终止的超大响应必须报错，而不是把内存吃光")
	}
	if !strings.Contains(err.Error(), "过大") {
		t.Errorf("应因体积被拦下（错误里带「过大」），得到 %q —— "+
			"若这是 ctx 超时错误，说明 LimitReader 没生效、一直读到超时才停", err.Error())
	}
	// 有护栏时是毫秒级；没护栏时要拖到 downloadTimeout(15s) 才停。
	// 5s 这条线把两者分得很开。
	if elapsed > 5*time.Second {
		t.Errorf("耗时 %v —— LimitReader 应当读满 64MB 就立刻停，不该拖到 ctx 超时", elapsed)
	}
}

func TestDownloadRespectsContextCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := newFetcher()
	if _, _, err := f.download(ctx, srv.URL); err == nil {
		t.Error("ctx 已取消时应立刻报错")
	}
}
