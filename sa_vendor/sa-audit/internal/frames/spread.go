package frames

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SpreadOptions 是「按时长均匀取帧」的参数。给多模态检索用：检索要回答「这段视频是什么」，
// 帧得覆盖整段，而 ExtractScenes 取的是前几次场景切换，一集短剧的 6 帧会全落在片头
// （2026-10-15 实测《琼明女神录》样片：6 帧全是片头雪山与石门）。
//
// ⚠️ 审核**不走这里**，仍走 ExtractScenes：换抽帧方式等于换模型输入，要单独评估。
type SpreadOptions struct {
	// Frames 是取几帧，缺省 8。
	Frames int
	// MaxResolution 是长边像素上限，缺省 512（与 ExtractScenes 同）。
	MaxResolution int
	// ProcessTimeout 是探时长 + 全部取帧的总预算，缺省 40s（与 ExtractScenes 同）。
	ProcessTimeout time.Duration
	// Parallel 是同时跑几个 ffmpeg，缺省 4。每个只解一帧（-ss 放在 -i 前，按关键帧跳过去，
	// 远端 MP4 走 Range 请求），并行主要是摊掉每次建连与读索引的那一两秒。
	Parallel int
}

const (
	DefaultSpreadFrames   = 8
	defaultSpreadParallel = 4
	// spreadProbeTimeout 是探时长那一步的上限，剩下的预算留给取帧。
	spreadProbeTimeout = 15 * time.Second
	// minSpreadSeconds：比这还短的视频没什么好铺的，交给场景切换那条路。
	minSpreadSeconds = 2.0
	// grabAttempts 是每一帧最多取几次。
	grabAttempts = 3
)

func (o SpreadOptions) withDefaults() SpreadOptions {
	if o.Frames <= 0 {
		o.Frames = DefaultSpreadFrames
	}

	if o.MaxResolution <= 0 {
		o.MaxResolution = DefaultSceneMaxResolution
	}

	if o.ProcessTimeout <= 0 {
		o.ProcessTimeout = DefaultSceneTimeout
	}

	if o.Parallel <= 0 {
		o.Parallel = defaultSpreadParallel
	}

	return o
}

// ExtractSpread 探出时长，把视频等分成 Frames 段、每段取中点那一帧，按时间顺序返回 JPEG 字节。
//
// 探不出时长（直播流、ffprobe 读不到 duration）或视频太短时，退回 ExtractScenes（同样的帧数与分辨率）。
// 与 ExtractScenes 一样：只有本机这一侧出问题（ffmpeg 不在、临时目录建不了）才回 error；
// 视频打不开、取不到帧回空切片，由调用方按「没有画面」处理。
func ExtractSpread(ctx context.Context, src string, opt SpreadOptions) ([][]byte, error) {
	opt = opt.withDefaults()

	t, err := lookupFFmpeg()
	if err != nil {
		return nil, fmt.Errorf("ffmpeg 不可用: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, opt.ProcessTimeout)
	defer cancel()

	dur := t.probeSeconds(ctx, src)
	if dur < minSpreadSeconds {
		return ExtractScenes(ctx, src, SceneOptions{
			MaxFrames: opt.Frames, MaxResolution: opt.MaxResolution, ProcessTimeout: opt.ProcessTimeout,
		})
	}

	outDir, err := os.MkdirTemp("", "vfspread_")
	if err != nil {
		return nil, fmt.Errorf("建临时目录: %w", err)
	}
	defer os.RemoveAll(outDir)

	stamps := spreadTimestamps(dur, opt.Frames)
	paths := make([]string, len(stamps))
	sem := make(chan struct{}, opt.Parallel)

	var wg sync.WaitGroup

	for i, ts := range stamps {
		wg.Add(1)

		go func(i int, ts float64) {
			defer wg.Done()

			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()

			dst := filepath.Join(outDir, fmt.Sprintf("spread-%03d.jpg", i))

			// 远端偶尔在建连时就回 EOF（2026-10-15 实测 FluxDrop：顺序取也有约三成第一次失败），再来一次基本都能成。
			for attempt := 0; attempt < grabAttempts && paths[i] == "" && ctx.Err() == nil; attempt++ {
				paths[i] = t.grabFrame(ctx, src, dst, ts, opt.MaxResolution)
			}
		}(i, ts)
	}

	wg.Wait()

	frames := make([][]byte, 0, len(paths))

	for _, p := range paths {
		if p == "" {
			continue
		}

		if b, err := os.ReadFile(p); err == nil && len(b) > 0 {
			frames = append(frames, b)
		}
	}

	// 一帧都没跳成（远端不支持 Range、每次建连都失败）而预算还在：退回顺序读的场景切换，至少看到片头。
	if len(frames) == 0 && ctx.Err() == nil {
		return ExtractScenes(ctx, src, SceneOptions{
			MaxFrames: opt.Frames, MaxResolution: opt.MaxResolution, ProcessTimeout: opt.ProcessTimeout,
		})
	}

	return frames, nil
}

// spreadTimestamps 把 [0, dur) 等分成 n 段，取每段中点（秒）。取中点而不是段首：段首的 0 秒多半是黑场或片头。
func spreadTimestamps(dur float64, n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = dur * (float64(i) + 0.5) / float64(n)
	}

	return out
}

// probeSeconds 用 ffprobe 读容器时长，读不到回 0。
func (t *ffmpegTools) probeSeconds(ctx context.Context, src string) float64 {
	ctx, cancel := context.WithTimeout(ctx, spreadProbeTimeout)
	defer cancel()

	// ffprobe 没有 -nostdin（ffmpeg 才有），给了会直接报 Option not found。
	out, _ := exec.CommandContext(ctx, t.ffprobe,
		"-v", "error",
		"-rw_timeout", rwTimeoutUS,
		"-show_entries", "format=duration",
		"-of", "default=nw=1:nk=1",
		src,
	).Output()

	dur, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil || dur <= 0 {
		return 0
	}

	return dur
}

// grabFrame 跳到 ts 秒取一帧写到 dst，成功回 dst，否则回空串（不看返回码，只看文件落没落）。
func (t *ffmpegTools) grabFrame(ctx context.Context, src, dst string, ts float64, maxRes int) string {
	cmd := exec.CommandContext(ctx, t.ffmpeg,
		"-nostdin", "-y",
		"-rw_timeout", rwTimeoutUS,
		"-ss", strconv.FormatFloat(ts, 'f', 3, 64),
		"-i", src,
		"-an",
		"-frames:v", "1",
		"-vf", scaleFilter(maxRes),
		"-q:v", "2",
		dst,
	)
	_ = cmd.Run()

	if info, err := os.Stat(dst); err != nil || info.Size() == 0 {
		return ""
	}

	return dst
}
