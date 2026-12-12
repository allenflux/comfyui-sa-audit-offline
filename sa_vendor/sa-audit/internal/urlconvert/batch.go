package urlconvert

import (
	"context"
	"strings"
	"sync"
	"time"
)

const (
	// maxConcurrency 与旧版 Python 实现的 ThreadPoolExecutor(max_workers=min(5, n)) 一致。
	//
	// ⚠️ 别放大。它同时限制着并发 ffmpeg 子进程数（每个最多 15s），
	// 而本服务的进程还要处理其它请求，不像旧版 Python 实现那边只是个 web worker。
	//
	// ⚠️ 它是**每次 ConvertBatch 现开**的，只管得住单个请求内部 —— 跨请求那一半
	// 归下面的 globalConcurrency 管。别把这里当成进程级的闸。
	maxConcurrency = 5

	// globalConcurrency 是**进程级**的在途转换上限，压住 maxConcurrency 压不住的那一半：
	// 后者是每次 ConvertBatch 现开的信号量，只管住单个请求内部，N 个并发请求照样是
	// 5N 个并发下载与 ffmpeg 子进程。
	//
	// 取 16 = 约 3 个批次同时满负荷：单批那 5 个名额完全不受影响（5 < 16），
	// 正常流量一点都不被节流，只在真被打起来时把爆炸半径封住。
	//
	// 内存账：单条在途最坏 ≈ 2 × maxDownloadBytes（下载的 64MB + XOR 还原的工作缓冲），
	// 16 条就是 ~2GB 封顶。真要收紧，先动 fetch.go 的 maxDownloadBytes，那才是量纲所在。
	globalConcurrency = 16

	// defaultBudget 是整批的总预算，与旧版 Python 实现的 cf.wait(timeout=30) 一致。
	//
	// 超时后未完成的位置填「处理超时」，**已完成的照常返回** —— 避免调用方 499。
	// 这个值必须小于路由的 rest.WithTimeout(60s)，让逐条超时先生效，
	// 而不是整个请求被框架截断（框架层的超时连统一外壳都包不到）。
	defaultBudget = 30 * time.Second
)

// ConvertBatch 处理一批 URL：去重保序 → 限流并发 → 总预算兜底。
//
// ⚠️ 返回的条数**可能少于**入参条数（去重的结果）。这是旧版 Python 实现的既有契约，
// 业务方按 original_url 匹配而不是按下标，所以保留。
func (s *Service) ConvertBatch(ctx context.Context, urls []string) []Result {
	unique := dedupePreservingOrder(urls)
	results := make([]Result, len(unique))
	if len(unique) == 0 {
		return results
	}

	budget := s.budget
	if budget <= 0 {
		budget = defaultBudget
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	// 先把每个位置预填成超时结果。这样预算到点直接返回时，
	// 没跑完的位置天然是「处理超时」，不需要另外一轮遍历去补。
	for i, u := range unique {
		results[i] = Result{
			OriginalURL: u,
			Status:      "error",
			Error:       "处理超时(>" + budget.String() + ")",
		}
	}

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		sem  = make(chan struct{}, min(maxConcurrency, len(unique)))
		done = make(chan struct{})
	)

	for i, u := range unique {
		wg.Add(1)
		go func(idx int, target string) {
			defer wg.Done()

			// 两道闸，顺序固定「先本批、后全局」：等全局名额时手里攥着本批的名额，
			// 于是任一批次最多只有 maxConcurrency 个 goroutine 排在全局队列上，
			// 一个几百条 URL 的大批次没法把全局队列独占掉。
			// 两者都是 ctx-aware —— 预算到点就别再排队了。
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return // 预算已到，这一条保持预填的超时结果
			}

			select {
			case s.globalSem <- struct{}{}:
				defer func() { <-s.globalSem }()
			case <-ctx.Done():
				return
			}

			r := s.ConvertOne(ctx, target)

			mu.Lock()
			results[idx] = r
			mu.Unlock()
		}(i, u)
	}

	go func() { wg.Wait(); close(done) }()

	select {
	case <-done:
	case <-ctx.Done():
		// 预算到点：直接返回当前快照，不等剩下的 goroutine（等就等于没有超时）。
		//
		// 被放弃的 goroutine 会**立刻收尾**，不留 detached：ctx 一取消，卡在 HTTP 上
		// 的随请求断开；卡在 ffmpeg 上的也一样 —— runFFmpegOnBytes 的子进程从
		// **入参 ctx** 派生（取「上层预算」与「自己 15s」中先到的那个），本预算到点即杀掉
		// 子进程，不再让它跑满自己那 15s、反复把最大 64MB 的输入写进临时文件。
		// 见设计偏离清单第「庚」条。
		//
		// 最坏情况：单条 URL 串行起 **2 次** ffmpeg ——
		//   ① 4.4 转码  ② 4.5 的校验（LooksLikeValidImage → ffmpegCanDecode，内部也是
		//   一次完整的 ffmpeg 调用，最容易被漏算）。2 × 15s = 30s，正好落在本预算内。
		//
		// （旧版 Python 实现那边 4.5 后面还接一个「末次转码抢救 + 再校验」，会把最坏值推到 4 次；
		//  那段在 Go 侧可证明不可达，已删，见第「辛」条。旧版 Python 实现的 subprocess.run 也不挂
		//  请求上下文，所以 ffmpeg 挂 ctx 是一处**主动加固**，不是忠实移植。）
	}

	mu.Lock()
	defer mu.Unlock()
	snapshot := make([]Result, len(results))
	copy(snapshot, results)

	return snapshot
}

// dedupePreservingOrder 去空、去重，保持首次出现的顺序。
func dedupePreservingOrder(urls []string) []string {
	seen := make(map[string]struct{}, len(urls))
	out := make([]string, 0, len(urls))
	for _, u := range urls {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		if _, dup := seen[u]; dup {
			continue
		}
		seen[u] = struct{}{}
		out = append(out, u)
	}

	return out
}
