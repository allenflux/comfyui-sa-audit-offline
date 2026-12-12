package imagebytes

import (
	"bytes"
	"math"
	"testing"
)

func TestProbeJPEGProgressive(t *testing.T) {
	info := ProbeJPEG(load(t, "plain_progressive.jpg"))
	if info == nil {
		t.Fatal("渐进式 JPEG 应被识别，得到 nil")
	}
	if info.Width != 320 || info.Height != 180 {
		t.Errorf("尺寸=%dx%d，期望 320x180", info.Width, info.Height)
	}
	if !info.Progressive {
		t.Error("SOF2 应被标记为 progressive")
	}
}

func TestProbeJPEGBaseline(t *testing.T) {
	info := ProbeJPEG(load(t, "plain_baseline.jpg"))
	if info == nil {
		t.Fatal("基线 JPEG 应被识别，得到 nil")
	}
	if info.Width != 320 || info.Height != 180 {
		t.Errorf("尺寸=%dx%d，期望 320x180", info.Width, info.Height)
	}
	if info.Progressive {
		t.Error("SOF0 不该被标记为 progressive")
	}
}

// TestProbeJPEGRejectsBrokenRemnant 是最重要的回归用例：
// 旧代码的产物（SOI + DHT + SOS，没有 DQT 也没有 SOF）必须被判为无效 ——
// 这正是「转出来的图打不开、接口却报 ok」的那个文件。
func TestProbeJPEGRejectsBrokenRemnant(t *testing.T) {
	data := load(t, "broken_current_output.jpg")
	if len(data) < 2 || data[0] != 0xFF || data[1] != 0xD8 {
		t.Fatal("样本前提变了：它应该以 SOI 开头（魔术字节骗得过人）")
	}
	if info := ProbeJPEG(data); info != nil {
		t.Errorf("坏残片必须判无效，却得到 %+v", info)
	}
}

func TestProbeJPEGRejectsNonJPEG(t *testing.T) {
	cases := map[string][]byte{
		"PNG":    load(t, "plain.png"),
		"空":      nil,
		"只有 SOI": {0xFF, 0xD8},
		"纯文本":    []byte("not an image at all"),
	}
	for name, data := range cases {
		if ProbeJPEG(data) != nil {
			t.Errorf("%s 不该被判成可解码 JPEG", name)
		}
	}
}

func TestProbeJPEGRejectsHeaderOnly(t *testing.T) {
	// 截断到只剩头部（没有 SOS/EOI）不算可用图片
	data := load(t, "plain_progressive.jpg")
	if ProbeJPEG(data[:40]) != nil {
		t.Error("只剩 40 字节头部不该判成可用图片")
	}
}

// TestProbeJPEGAcceptsTrailingJunk：真实世界的 JPEG 后面常跟着填充字节或尾巴，
// 那不影响图片本身可用，所以只要求 SOS 之后能找到 EOI，不强求它正好落在末尾。
func TestProbeJPEGAcceptsTrailingJunk(t *testing.T) {
	data := append(load(t, "plain_baseline.jpg"), []byte("TRAILING GARBAGE")...)
	if ProbeJPEG(data) == nil {
		t.Error("末尾带垃圾的 JPEG 仍应判为可用")
	}
}

func TestProbeJPEGStillNeedsEOI(t *testing.T) {
	data := load(t, "plain_baseline.jpg")
	// 砍掉末尾的 EOI（以及它后面的一切）
	for i := len(data) - 2; i >= 0; i-- {
		if data[i] == 0xFF && data[i+1] == 0xD9 {
			data = data[:i]

			break
		}
	}
	if ProbeJPEG(data) != nil {
		t.Error("没有 EOI 的 JPEG 结构探测不该放行（截断图靠解码器而非本函数接纳）")
	}
}

func TestQuantRoughness(t *testing.T) {
	// 平滑递增的表（真实量化表长这样）毛刺应该远小于随机字节
	smooth := []byte{8, 8, 8, 9, 10, 13, 16, 20}
	noisy := []byte{200, 7, 199, 3, 250, 1, 190, 9}
	rs := quantRoughness([][]byte{smooth})
	rn := quantRoughness([][]byte{noisy})
	if !(rs < rn) {
		t.Errorf("平滑表毛刺=%.3f 应远小于随机表 %.3f", rs, rn)
	}
	// 没有 8 位表可比时返回 +Inf —— 这个取值本身有意义，
	// 歧义护栏的绝对裕度就是为了堵住 inf 这一端（见设计 §7.1）
	if got := quantRoughness(nil); !math.IsInf(got, 1) {
		t.Errorf("空表应返回 +Inf，得到 %v", got)
	}
}

func TestPrefixEntropy(t *testing.T) {
	// 结构化字节熵低，随机字节熵高
	structured := make([]byte, 256)
	random := make([]byte, 256)
	for i := range random {
		random[i] = byte(i) // 均匀分布 -> 熵 = 8
	}
	es := prefixEntropy(structured, 256)
	er := prefixEntropy(random, 256)
	if !(es < er) {
		t.Errorf("全零前缀熵=%.3f 应小于均匀分布 %.3f", es, er)
	}
	if prefixEntropy(nil, 256) != 0 {
		t.Error("空输入熵应为 0")
	}
}

// TestPixelFingerprintIgnoresBytesBeyondObfuscatablePrefix 锁住一条刻意的取舍：
// 指纹只覆盖前 MaxObfuscatedPrefix 字节的像素内容（外加各段长度）。
//
// 它唯一的消费者是 DeobfuscateXOR 的歧义护栏，而那里比较的所有候选都共享
// [MaxObfuscatedPrefix, end) 那一段——把它也哈希进去一点分辨力都不增加，
// 只是按文件大小白烧 CPU：线上那张 2.2MB 的图有 551 个候选各哈希一遍整份，
// 合计 1.2GB，占了整个还原耗时的 71%。
//
// ⚠️ 代价是它**不是**「两张图是不是同一张」的通用判据，别拿去做别的判断。
func TestPixelFingerprintIgnoresBytesBeyondObfuscatablePrefix(t *testing.T) {
	// 必须用大图：testdata 里那几张只有几 KB，像素段本身还不到 MaxObfuscatedPrefix，
	// 截不截断都一样，测不出东西来。
	plain := bigJPEG(t)

	mutated := bytes.Clone(plain)
	idx := len(plain) - 64 // 熵数据深处，远在加密区够得着的范围之外
	mutated[idx] ^= 0x01

	a, b := ProbeJPEG(plain), ProbeJPEG(mutated)
	if a == nil || b == nil {
		t.Fatalf("两份都该能探到结构：a=%v b=%v", a != nil, b != nil)
	}
	if a.PixelFingerprint != b.PixelFingerprint {
		t.Errorf("偏移 %d（> MaxObfuscatedPrefix=%d）的差异不该影响指纹 —— "+
			"那一段所有候选都一样，哈希它纯属白烧 CPU", idx, MaxObfuscatedPrefix)
	}
}

// markerOffsets 返回 SOS 之前所有类型为 marker 的段的偏移（指向 FF 那个字节）。
func markerOffsets(t *testing.T, data []byte, marker byte) []int {
	t.Helper()
	var offs []int
	i := 2
	for i+3 < len(data) {
		if data[i] != 0xFF {
			t.Fatalf("偏移 %d 处不是标记：% x", i, data[i:i+2])
		}
		m := data[i+1]
		if m == marker {
			offs = append(offs, i)
		}
		if m == 0xDA {
			break
		}
		segLen := int(data[i+2])<<8 | int(data[i+3])
		i += 2 + segLen
	}

	return offs
}

// hideSegment 把偏移 off 处那个段的标记字节改成 marker，段长与内容原样不动 ——
// 这正是混淆图「加密边界少解一字节」的产物：FF DB 留成 FF Ex，DQT 变成一个
// 段长与它完全相同的 APPn，整张量化表被吞进元数据。
func hideSegment(data []byte, off int, marker byte) []byte {
	out := bytes.Clone(data)
	out[off+1] = marker

	return out
}

// TestProbeJPEGRejectsScanWithUndefinedQuantTable：帧头里分量引用的量化表必须真的定义过，
// 「出现过 DQT 段」不算数。
//
// plain_baseline.jpg 的两张量化表各占一个 DQT 段（前一个是亮度表 0，后一个是色度表 1）。
// 把其中一个藏成 APPn，段结构照样自洽，但扫描引用了没定义的表：libjpeg / Pillow 拒收，
// Go 的 image/jpeg 却当全零表放行（那个分量整片平灰）。ProbeJPEG 必须自己拦，
// 不能指望解码器 —— 下面最后那段断言锁的就是这个前提。
func TestProbeJPEGRejectsScanWithUndefinedQuantTable(t *testing.T) {
	plain := load(t, "plain_baseline.jpg")
	if ProbeJPEG(plain) == nil {
		t.Fatal("前提：原图应能通过探测")
	}
	offs := markerOffsets(t, plain, 0xDB)
	if len(offs) != 2 {
		t.Fatalf("样本前提变了：应有两个 DQT 段，找到 %d 个", len(offs))
	}
	cases := map[string][]byte{
		"亮度表被吞成 APP11": hideSegment(plain, offs[0], 0xEB), // 线上 2026-09-11 那张就是 EB
		"色度表被吞成 APP3":  hideSegment(plain, offs[1], 0xE3),
	}
	for name, data := range cases {
		if info := ProbeJPEG(data); info != nil {
			t.Errorf("%s：扫描引用了没定义的量化表，不该放行（得到 %d 张表）", name, len(info.QuantTables))
		}
		// 锁前提：Go 的解码器对缺表宽容，所以上面那道检查不能省。
		// 这条哪天挂了，说明标准库开始拒收缺表的图 —— 检查仍然正确，但注释里的理由要改写。
		if !goDecodable(data) {
			t.Errorf("%s：前提变了，Go 解码器开始拒收缺量化表的 JPEG 了", name)
		}
	}
}
