package frames

import (
	"context"
	"os/exec"
	"strings"
	"sync"
)

// rwTimeoutUS 是 ffmpeg 远端读写超时（微秒），无数据即中断。逐字对齐 videoframe 那份。
const rwTimeoutUS = "15000000"

// ffmpegTools 是抽帧对 ffmpeg 的依赖。抽帧本身只用 ffmpeg（不探时长），但仍要求
// ffprobe 一并存在——与 videoframe 的 lookupFFmpeg 判据保持一致，免得「有 ffmpeg
// 没 ffprobe」的机器上，同步抽帧路和异步抽帧路对同一台机器给出不同结论。
type ffmpegTools struct {
	ffmpeg  string
	ffprobe string
}

var (
	lookupOnce sync.Once
	lookupRes  *ffmpegTools
	lookupErr  error
)

// lookupFFmpeg 找 ffmpeg 与 ffprobe，只探一次并记住。
//
// 找不到就让抽帧以「ffmpeg 不可用」失败，不做运行期下载兜底——镜像的 builder 与
// runtime 两层都 apk add 了 ffmpeg（alpine 的包自带 ffprobe），运行期不该再出网。
func lookupFFmpeg() (*ffmpegTools, error) {
	lookupOnce.Do(func() {
		ff, err := exec.LookPath("ffmpeg")
		if err != nil {
			lookupErr = err

			return
		}
		fp, err := exec.LookPath("ffprobe")
		if err != nil {
			lookupErr = err

			return
		}
		lookupRes = &ffmpegTools{ffmpeg: ff, ffprobe: fp}
	})

	return lookupRes, lookupErr
}

// FFmpegVersion 返回 `ffmpeg -version` 的首行（如 "ffmpeg version 6.1.1 ..."），取不到返回空串。
//
// 用来在日志或状态里标明 ffmpeg 版本——
// 两处版本不一致意味着同一视频抽出的帧字节可能不同（硬规矩 3），前端据此给警告。
// 取首行而非整段，是因为后面几行是编译配置、太长且对「是否同版本」的判断无用。
func FFmpegVersion(ctx context.Context) string {
	bin, err := exec.LookPath("ffmpeg")
	if err != nil {
		return ""
	}

	out, err := exec.CommandContext(ctx, bin, "-version").Output()
	if err != nil {
		return ""
	}

	line := out
	if i := strings.IndexByte(string(out), '\n'); i >= 0 {
		line = out[:i]
	}

	return strings.TrimSpace(string(line))
}
