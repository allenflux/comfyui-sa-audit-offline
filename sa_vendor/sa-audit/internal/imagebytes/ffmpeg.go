package imagebytes

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ffmpegTimeout 是子进程超时。转码是同步跑在请求处理里的，
// 不能让某个格式把整个请求拖死。15s 是照着接口自己那 30s 预算留的余量；
// 解一张图远用不了这么久，真到了这个量级就是源有问题。
const ffmpegTimeout = 15 * time.Second

var (
	ffmpegOnce sync.Once
	ffmpegExe  string
)

// ffmpegPath 找 ffmpeg 可执行文件，找不到返回空串
// （一切 ffmpeg 能力随之降级，但不报错）。
//
// 结果只探一次并记住：每转一张图都问一遍会把请求拖垮，而这条链路是 5 并发。
//
// 与 Python 版的区别：那边找不到 PATH 时会回退 static-ffmpeg（一个会在运行期
// 现场下载二进制的 pip 包）。Go 这边不做等价物 —— 镜像的 builder 与 runtime
// 两层都 apk add 了 ffmpeg（见 Dockerfile），运行期不该再去出网下载什么东西。
func ffmpegPath() string {
	ffmpegOnce.Do(func() {
		exe, err := exec.LookPath("ffmpeg")
		if err != nil {
			logger.Errorf("[转码] ffmpeg 不可用，兜底转码能力降级 | %v", err)

			return
		}
		ffmpegExe = exe
	})

	return ffmpegExe
}

// runFFmpegOnBytes 把字节写进临时文件交给 ffmpeg 跑一遍，失败一律返回 nil。
// outName 为空表示不要产物（只想知道解不解得开），成功时返回长度为 0 的非 nil 切片。
//
// ⚠️ 走临时文件而不是管道：AVIF / HEIC 这类 ISO-BMFF 容器要能 seek，喂管道解不出来。
//
// ⚠️ `outName == ""` 这条分支目前**没有任何调用方** —— 唯一的调用者 ffmpegToJPEG
// 恒传 "out.jpg"。保留它是与旧版 Python 实现的 _run_ffmpeg_on_bytes 逐行对齐：
// 那边的 out_name=None 分支同样没人用，因为 _ffmpeg_can_decode 刻意复用
// _ffmpeg_to_jpeg 而**不**另跑 -f null 探测（理由见下面 ffmpegCanDecode 的注释）。
// 别把这条分支「激活」成一条省事的 -f null 探测路径 —— 那正是被否掉的那个写法。
func runFFmpegOnBytes(ctx context.Context, data []byte, outName string, outArgs []string) []byte {
	exe := ffmpegPath()
	if exe == "" {
		return nil
	}

	tmpDir, err := os.MkdirTemp("", "sabiz-img-")
	if err != nil {
		logger.Errorf("[转码] 建临时目录失败 | %v", err)

		return nil
	}
	defer os.RemoveAll(tmpDir)

	src := filepath.Join(tmpDir, "in.bin")
	if err := os.WriteFile(src, data, 0o600); err != nil {
		logger.Errorf("[转码] 写临时文件失败 | %v", err)

		return nil
	}

	dst := "-"
	if outName != "" {
		dst = filepath.Join(tmpDir, outName)
	}

	// ⚠️ 从**入参** ctx 派生，不是 context.Background()。
	//
	// 用 Background 的代价是实打实的：ConvertBatch 的 30s 预算到点后会直接返回快照、
	// 响应立即发出，但被放弃的 goroutine 里这个子进程照跑不误 —— 5 并发下持续收到
	// 畸形输入时，detached 的 ffmpeg 进程与反复的 64MB 临时文件写会不断叠加。
	//
	// 这么写取的是「上层预算」与「自己 15s」中先到的那个：上层还宽裕时仍受 15s 约束，
	// 上层到点时立即杀掉子进程。
	//
	// （旧版 Python 实现的 subprocess.run 同样不挂请求上下文，所以这是一处**主动加固**，
	// 已登记为设计偏离清单第「庚」条 —— 无对外行为变化。）
	ctx, cancel := context.WithTimeout(ctx, ffmpegTimeout)
	defer cancel()

	// -frames:v 1 只取第一帧：动图、HEIC 图片序列、乃至被当成视频的输入
	//   都能收敛成一张静态图。
	// -nostdin：不加的话 ffmpeg 会去读继承来的 stdin（它把 stdin 当交互命令通道），
	//   在服务进程里可能吞掉输入甚至卡住。
	args := append([]string{"-nostdin", "-y", "-v", "error", "-i", src, "-frames:v", "1"}, outArgs...)
	args = append(args, dst)

	cmd := exec.CommandContext(ctx, exe, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		switch {
		case errors.Is(ctx.Err(), context.Canceled):
			// ⚠️ 上层主动取消（批量预算到点、或调用方断开）**不是**「解不开」。
			// 记成解码失败会把排查引向图片本身，而问题其实在负载/超时。
			logger.Infof("[转码] ffmpeg 被上层取消 | %dB", len(data))
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			// 可能是自己那 15s，也可能是上层预算的 deadline 先到 —— 两者都是 deadline，
			// 派生 ctx 分不出来，所以文案两种都提。
			logger.Errorf("[转码] ffmpeg 超时（自身 %s 或上层预算先到）| %dB", ffmpegTimeout, len(data))
		default:
			msg := strings.ReplaceAll(strings.TrimSpace(stderr.String()), "\n", " ")
			logger.Errorf("[转码] ffmpeg 解不开 | %s | %dB", truncate(msg, 200), len(data))
		}

		return nil
	}

	if outName == "" {
		return []byte{}
	}

	out, err := os.ReadFile(dst)
	if err != nil || len(out) == 0 {
		// ffmpeg 偶尔会「成功」但什么都没写出来，这种必须当失败，
		// 否则上传上去就是一张 0 字节的图 —— 又一个静默失败。
		logger.Errorf("[转码] ffmpeg 返回 0 却没有产物 | %dB", len(data))

		return nil
	}

	return out
}

// ffmpegToJPEG 用 ffmpeg 转 JPEG。它认得的格式比 Go 的解码器多得多。
//
// -update 1 让 image2 muxer 接受单文件输出；-q:v 2 是高质量档。
func ffmpegToJPEG(ctx context.Context, data []byte) []byte {
	if len(data) == 0 {
		return nil
	}
	// ⚠️ 只保留第 1 帧是 -frames:v 1 的固有行为。多页 TIFF / HEIC 序列 / 动图
	// 都会丢掉后续页，这个事实必须留在日志里 —— 产物是一张合法 JPEG、接口报 ok，
	// 不吭声就没有任何人会发现少了内容。
	// （Pillow 那边能报出「丢了几页」，x/image 没有等价 API，见设计偏离清单第「戊」条。）
	return runFFmpegOnBytes(ctx, data, "out.jpg", []string{"-update", "1", "-q:v", "2"})
}

// ffmpegCanDecode 判断 ffmpeg 能不能真把这堆字节解成一张图。
//
// ⚠️ 刻意直接复用 ffmpegToJPEG，而不是另跑一条更省的 `-f null` 探测：
// null muxer 只要输入里含**任何**可解码的流就返回 0，一个纯音频文件照样过关
// （video:0KiB 也算成功），于是「校验器说能用、转码器说不能用」两个判据当场分叉 ——
// 音频会被当成一张有效图片传上去。这条链路上「两个法官各说各话」已经出过事，
// 所以这里只留一个法官：转得出 JPEG 才算解得开。
func ffmpegCanDecode(ctx context.Context, data []byte) bool {
	return len(ffmpegToJPEG(ctx, data)) > 0
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}

	return s[:n]
}
