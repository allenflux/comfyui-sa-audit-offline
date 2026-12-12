package imagebytes

import (
	"os"
	"path/filepath"
	"testing"
)

// load 读 testdata 下的样本。除 obfuscated_many_candidates.bin 外，样本都来自
// 旧版 Python 实现的测试素材，原样拷贝而非重新合成 —— 两个实现必须考同一份题，
// 换一套样本就谈不上「行为对齐」。那批内容是一张 320x180 的本地合成渐变图，不含业务内容。
//
// ⚠️ obfuscated_many_candidates.bin 是例外：它是 2026-09-03 从线上抓的真实混淆图。
// 破例入库是因为这个 bug **合成图复现不出来** —— 假候选的数量取决于真实图的量化表与
// 数据分布，本地渐变图混淆 96 字节照样一次还原成功，测不到任何东西。
func load(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("读样本 %s 失败: %v", name, err)
	}

	return data
}

// TestFixturesArePresent 是一道自检：样本缺失时让报错停在这里，
// 而不是让后面几十个用例各报各的「解码失败」，把人往错误方向带。
func TestFixturesArePresent(t *testing.T) {
	want := map[string]int{
		// 名字 -> 最小字节数（防止拷成了 0 字节或 LFS 指针文件）
		"plain_baseline.jpg":         1000,
		"plain_progressive.jpg":      1000,
		"obfuscated_baseline.bin":    1000,
		"obfuscated_progressive.bin": 1000,
		"broken_current_output.jpg":  1000,
		"plain.avif":                 500,
		"plain.heic":                 500,
		"plain.png":                  500,
		// 线上真实混淆图（见上面 load 的说明），加密长度 96、密钥 2020-zq3-888
		"obfuscated_many_candidates.bin": 10000,
	}
	for name, minSize := range want {
		data := load(t, name)
		if len(data) < minSize {
			t.Errorf("样本 %s 只有 %d 字节，疑似没拷全", name, len(data))
		}
	}
}
