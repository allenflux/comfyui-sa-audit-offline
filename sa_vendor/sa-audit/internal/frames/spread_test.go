package frames

import (
	"bytes"
	"context"
	"image/jpeg"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// makeColorVideo 用 ffmpeg 生成一段每 segSec 秒换一种纯色的视频。本机 / 构建镜像里都有 ffmpeg；没有就跳过。
func makeColorVideo(t *testing.T, segSec string, colors ...string) string {
	t.Helper()

	if _, err := lookupFFmpeg(); err != nil {
		t.Skipf("没有 ffmpeg：%v", err)
	}

	out := filepath.Join(t.TempDir(), "colors.mp4")
	args := []string{"-nostdin", "-y", "-loglevel", "error"}
	filter := ""

	for i, c := range colors {
		args = append(args, "-f", "lavfi", "-i", "color=c="+c+":s=320x240:r=10:d="+segSec)
		filter += "[" + string(rune('0'+i)) + ":v]"
	}

	filter += "concat=n=" + string(rune('0'+len(colors))) + ":v=1:a=0"
	args = append(args, "-filter_complex", filter, "-pix_fmt", "yuv420p", out)

	if b, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("生成测试视频失败：%v\n%s", err, b)
	}

	return out
}

// dominant 回 JPEG 中心点哪个通道最亮（r / g / b），三个都高回 w。
func dominant(t *testing.T, b []byte) string {
	t.Helper()

	img, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("不是 JPEG：%v", err)
	}

	bd := img.Bounds()
	r, g, bl, _ := img.At(bd.Dx()/2, bd.Dy()/2).RGBA()

	switch {
	case r > 0xc000 && g > 0xc000 && bl > 0xc000:
		return "w"
	case r > g && r > bl:
		return "r"
	case g > r && g > bl:
		return "g"
	default:
		return "b"
	}
}

func TestExtractSpreadCoversWholeVideo(t *testing.T) {
	src := makeColorVideo(t, "3", "red", "green", "blue", "white")

	frames, err := ExtractSpread(context.Background(), src, SpreadOptions{Frames: 4, ProcessTimeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}

	got := ""
	for _, f := range frames {
		got += dominant(t, f)
	}

	// 12 秒等分 4 段取中点：1.5 / 4.5 / 7.5 / 10.5 秒，正好每种颜色一帧、按时间顺序。
	if got != "rgbw" {
		t.Errorf("帧应覆盖整段且按时间排：想要 rgbw，实际 %q（%d 帧）", got, len(frames))
	}
}

func TestExtractSpreadShortVideoFallsBack(t *testing.T) {
	src := makeColorVideo(t, "1", "red")

	frames, err := ExtractSpread(context.Background(), src, SpreadOptions{Frames: 4, ProcessTimeout: 30 * time.Second})
	if err != nil || len(frames) == 0 {
		t.Errorf("太短的视频退回场景切换那条路，也该有帧：%d 帧，%v", len(frames), err)
	}
}

func TestExtractSpreadUnreachable(t *testing.T) {
	if _, err := lookupFFmpeg(); err != nil {
		t.Skip("没有 ffmpeg")
	}

	frames, err := ExtractSpread(context.Background(), filepath.Join(t.TempDir(), "nope.mp4"), SpreadOptions{ProcessTimeout: 10 * time.Second})
	if err != nil || len(frames) != 0 {
		t.Errorf("打不开的视频回空、不报错：%d 帧，%v", len(frames), err)
	}
}

func TestSpreadTimestamps(t *testing.T) {
	got := spreadTimestamps(80, 8)
	if len(got) != 8 || got[0] != 5 || got[7] != 75 {
		t.Errorf("等分取中点：%v", got)
	}
}
