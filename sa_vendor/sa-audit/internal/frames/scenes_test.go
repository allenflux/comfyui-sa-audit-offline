package frames

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// withDefaults 的四个缺省值就是「线上生效值」。钉住它们，
// 谁改了这几个数（哪怕手滑）都会红——帧数/分辨率一变，判定就可能跟着变。
func TestWithDefaultsAreOnlineEffectiveValues(t *testing.T) {
	got := SceneOptions{}.withDefaults()

	if got.Threshold != 10.0 || got.MaxFrames != 6 || got.MaxResolution != 512 || got.ProcessTimeout != 40*time.Second {
		t.Fatalf("缺省值漂了：%+v", got)
	}

	// 已显式设的字段不被兜底覆盖。
	custom := SceneOptions{Threshold: 5, MaxFrames: 3, MaxResolution: 256, ProcessTimeout: time.Second}.withDefaults()
	if custom.Threshold != 5 || custom.MaxFrames != 3 || custom.MaxResolution != 256 || custom.ProcessTimeout != time.Second {
		t.Fatalf("显式值被缺省覆盖了：%+v", custom)
	}
}

// scaleFilter 的串会进 ffmpeg 命令行，逐字节影响抽出的帧。锁住它。
func TestScaleFilter(t *testing.T) {
	if got := scaleFilter(512); got != "scale=512:512:force_original_aspect_ratio=decrease" {
		t.Fatalf("scaleFilter 串变了：%q", got)
	}
}

// sortedFrames 必须按序号升序，且跳过 0 字节文件——顺序进 data URI 序列，
// 抖动会让同一段视频的样本字节序列不确定。
func TestSortedFramesOrderAndSkipEmpty(t *testing.T) {
	dir := t.TempDir()

	// 乱序写入，外加一个 0 字节的。
	for _, f := range []struct {
		name string
		data string
	}{
		{"scene-003.jpg", "c"},
		{"scene-001.jpg", "a"},
		{"scene-002.jpg", "b"},
		{"scene-004.jpg", ""},  // 0 字节，应被跳过
		{"other-001.jpg", "x"}, // 前缀不符，应被忽略
	} {
		if err := os.WriteFile(filepath.Join(dir, f.name), []byte(f.data), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	got := sortedFrames(dir, "scene")
	if len(got) != 3 {
		t.Fatalf("应收 3 帧（跳过 0 字节与异前缀），实际 %d：%v", len(got), got)
	}

	want := []string{"scene-001.jpg", "scene-002.jpg", "scene-003.jpg"}
	for i, p := range got {
		if filepath.Base(p) != want[i] {
			t.Errorf("第 %d 个应是 %s，实际 %s", i, want[i], filepath.Base(p))
		}
	}
}
