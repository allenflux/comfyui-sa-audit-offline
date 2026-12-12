package urlconvert

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDedupePreservesOrder(t *testing.T) {
	in := []string{" b ", "a", "b", "", "a", "c", "   "}
	got := dedupePreservingOrder(in)
	want := []string{"b", "a", "c"}
	if len(got) != len(want) {
		t.Fatalf("去重结果 %v，期望 %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("去重结果 %v，期望 %v", got, want)
		}
	}
}

// TestConvertBatchReturnsFewerThanRequestedOnDuplicates 明确记录一条既有契约：
// 去重后 results 条数**可能少于**请求的 urls 条数。这是旧版 Python 实现的既有行为，
// 移植时原样保留 —— 业务方的解析逻辑是按 original_url 匹配的，不是按下标。
func TestConvertBatchReturnsFewerThanRequestedOnDuplicates(t *testing.T) {
	srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
		"/a.jpg": bin(fixture(t, "plain_baseline.jpg"), "image/jpeg"),
	})
	u := srv.URL + "/a.jpg"
	got := newTestService(&fakeUploader{}).ConvertBatch(context.Background(), []string{u, u, u})
	if len(got) != 1 {
		t.Fatalf("三个相同 URL 去重后应只有 1 条结果，得到 %d 条", len(got))
	}
}

func TestConvertBatchPreservesInputOrder(t *testing.T) {
	// 让第一个 URL 慢、第二个快，验证结果仍按输入顺序排
	slow := make(chan struct{})
	srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
		"/slow.jpg": func(w http.ResponseWriter, r *http.Request) {
			<-slow
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write(fixture(t, "plain_baseline.jpg"))
		},
		"/fast.jpg": bin(fixture(t, "plain_baseline.jpg"), "image/jpeg"),
	})
	go func() { time.Sleep(150 * time.Millisecond); close(slow) }()

	urls := []string{srv.URL + "/slow.jpg", srv.URL + "/fast.jpg"}
	got := newTestService(&fakeUploader{}).ConvertBatch(context.Background(), urls)
	if len(got) != 2 {
		t.Fatalf("应有 2 条结果，得到 %d", len(got))
	}
	for i, u := range urls {
		if got[i].OriginalURL != u {
			t.Errorf("第 %d 条 original_url=%q，期望 %q（结果必须按输入顺序）", i, got[i].OriginalURL, u)
		}
	}
}

// TestConvertBatchCapsConcurrency：最多 5 个并发。
// 这同时限制了并发 ffmpeg 子进程数（每个最多 15s），不能放大。
func TestConvertBatchCapsConcurrency(t *testing.T) {
	var inFlight, peak int64
	var mu sync.Mutex
	release := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := atomic.AddInt64(&inFlight, 1)
		mu.Lock()
		if cur > peak {
			peak = cur
		}
		mu.Unlock()
		<-release
		atomic.AddInt64(&inFlight, -1)
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(fixture(t, "plain_baseline.jpg"))
	}))
	defer srv.Close()

	urls := make([]string, 20)
	for i := range urls {
		urls[i] = fmt.Sprintf("%s/img%d", srv.URL, i)
	}

	done := make(chan []Result, 1)
	go func() { done <- newTestService(&fakeUploader{}).ConvertBatch(context.Background(), urls) }()

	time.Sleep(200 * time.Millisecond)
	close(release)
	<-done

	mu.Lock()
	defer mu.Unlock()
	if peak > maxConcurrency {
		t.Errorf("并发峰值 %d，超过上限 %d", peak, maxConcurrency)
	}
	if peak < 2 {
		t.Errorf("并发峰值只有 %d，说明根本没并发起来", peak)
	}
}

// TestConvertBatchOverallBudget：整体 30s 预算到点后，未完成的位置填「处理超时」，
// **已完成的照常返回** —— 避免调用方 499。
func TestConvertBatchOverallBudget(t *testing.T) {
	block := make(chan struct{})
	defer close(block)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok.jpg" {
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write(fixture(t, "plain_baseline.jpg"))

			return
		}
		select {
		case <-block:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()

	svc := newTestService(&fakeUploader{})
	svc.budget = 300 * time.Millisecond // 测试里缩短预算，语义与 30s 一致

	urls := []string{srv.URL + "/ok.jpg", srv.URL + "/hang"}
	start := time.Now()
	got := svc.ConvertBatch(context.Background(), urls)
	elapsed := time.Since(start)

	if elapsed > 3*time.Second {
		t.Errorf("耗时 %v，预算没生效", elapsed)
	}
	if len(got) != 2 {
		t.Fatalf("应有 2 条结果（已完成的照常返回），得到 %d", len(got))
	}
	if got[0].Status != "ok" {
		t.Errorf("先完成的那条应正常返回，得到 %+v", got[0])
	}
	if got[1].Status != "error" || got[1].Error == "" {
		t.Errorf("超时的那条应是 error，得到 %+v", got[1])
	}
}

func TestConvertBatchEmptyInput(t *testing.T) {
	got := newTestService(&fakeUploader{}).ConvertBatch(context.Background(), nil)
	if len(got) != 0 {
		t.Errorf("空输入应返回空结果，得到 %d 条", len(got))
	}
	// 必须是空切片而不是 nil —— JSON 序列化后要是 [] 不是 null
	if got == nil {
		t.Error("应返回空切片而非 nil（序列化成 [] 而不是 null）")
	}
}

// TestConcurrencyCapIsGlobalNotPerBatch：maxConcurrency 是 ConvertBatch 里现 make 的
// 信号量，**每批一个**，跨请求完全不设防 —— N 个并发请求就是 5N 个并发下载与
// ffmpeg 子进程。而本服务的进程还要处理其它请求，
// 打爆的是**整个进程**，不像旧版 Python 实现那边是 3 个 uvicorn worker 之一
// （fetch.go 的 maxDownloadBytes 注释里已经写下这笔账，但闸只装了半道）。
//
// 用**同一个 Service**（生产里它是 svcCtx.URLConvert，启动时构造的单例）并发发起
// 多个批次，在途峰值必须被全局上限压住，而不是随批次数线性增长。
func TestConcurrencyCapIsGlobalNotPerBatch(t *testing.T) {
	const (
		batches     = 6
		urlsPerBase = 10
	)

	var inFlight, peak int64
	var mu sync.Mutex
	release := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := atomic.AddInt64(&inFlight, 1)
		mu.Lock()
		if cur > peak {
			peak = cur
		}
		mu.Unlock()
		<-release
		atomic.AddInt64(&inFlight, -1)
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(fixture(t, "plain_baseline.jpg"))
	}))
	defer srv.Close()

	svc := newTestService(&fakeUploader{})

	var wg sync.WaitGroup
	for b := range batches {
		wg.Add(1)
		go func(b int) {
			defer wg.Done()
			urls := make([]string, urlsPerBase)
			for i := range urls {
				urls[i] = fmt.Sprintf("%s/b%d-img%d", srv.URL, b, i)
			}
			svc.ConvertBatch(context.Background(), urls)
		}(b)
	}

	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	got := peak
	mu.Unlock()
	close(release)
	wg.Wait()

	if got > globalConcurrency {
		t.Errorf("%d 个并发批次的在途峰值 %d，超过全局上限 %d —— 信号量还是每批一个",
			batches, got, globalConcurrency)
	}
	// 反向把关：别把上限做成「串行」而让用例白白通过。
	if got <= maxConcurrency {
		t.Errorf("在途峰值只有 %d，不超过单批上限 %d —— 批次之间根本没并行起来", got, maxConcurrency)
	}
}
