package imagebytes

import (
	"bytes"
	"context"
	"testing"
	"time"
)

// requireFFmpeg 在本机没有 ffmpeg 时跳过用例。
//
// 不 fail 是刻意的：本机跑 go test 是日常动作，不该因为没装 ffmpeg 就红一片。
// 但**镜像的 builder 层装了 ffmpeg**（Task 17），所以构建关卡一定会真跑这些用例 ——
// 这条兜底链路不会因为 skip 而失去保护。
func requireFFmpeg(t *testing.T) {
	t.Helper()
	if ffmpegPath() == "" {
		t.Skip("本机没有 ffmpeg，跳过（镜像 builder 层装了，构建关卡会真跑）")
	}
}

func TestFFmpegDecodesHEICAndAVIF(t *testing.T) {
	requireFFmpeg(t)
	for _, name := range []string{"plain.heic", "plain.avif"} {
		out := ffmpegToJPEG(context.Background(), load(t, name))
		if len(out) == 0 {
			t.Errorf("%s: ffmpeg 应能转出 JPEG", name)

			continue
		}
		if DetectMIME(out) != "image/jpeg" {
			t.Errorf("%s: 产物不是 JPEG（head=%x）", name, out[:min(len(out), 8)])
		}
	}
}

// TestFFmpegRefusesBrokenRemnant 锁住设计 §9.1 的前提：
// 让 JPEG 也问 ffmpeg 之所以安全，就是因为它明确拒收坏残片。
// 这条一旦变了，§9.1 那个改动就不再成立。
func TestFFmpegRefusesBrokenRemnant(t *testing.T) {
	requireFFmpeg(t)
	if out := ffmpegToJPEG(context.Background(), load(t, "broken_current_output.jpg")); len(out) != 0 {
		t.Errorf("坏残片必须被 ffmpeg 拒收，却转出了 %d 字节", len(out))
	}
}

// TestFFmpegAcceptsTruncatedJPEG 是 §9.1 的另一半前提：
// Go 的 image/jpeg 拒收截断图，全靠 ffmpeg 把它们救回来。
func TestFFmpegAcceptsTruncatedJPEG(t *testing.T) {
	requireFFmpeg(t)
	full := load(t, "plain_baseline.jpg")
	for _, frac := range []float64{0.9, 0.7, 0.5} {
		trunc := full[:int(float64(len(full))*frac)]
		if out := ffmpegToJPEG(context.Background(), trunc); len(out) == 0 {
			t.Errorf("截断到 %.0f%% 的 JPEG，ffmpeg 应能解出来", frac*100)
		}
	}
}

// TestFFmpegDoesNotCallAudioAValidImage：纯音频不能被当成图片。
//
// 这条锁的是「绝不另跑 -f null 探测」那个决定：null muxer 只要输入里含**任何**
// 可解码的流就返回 0，一个纯音频文件照样过关（video:0KiB 也算成功），
// 于是「校验器说能用、转码器说不能用」两个判据当场分叉。
func TestFFmpegDoesNotCallAudioAValidImage(t *testing.T) {
	requireFFmpeg(t)
	wav := makeSilentWAV()
	if ffmpegCanDecode(context.Background(), wav) {
		t.Error("纯音频绝不能被判成可解码的图片")
	}
}

// TestTheTwoFFmpegJudgesNeverDisagree：ffmpegCanDecode 必须直接复用 ffmpegToJPEG，
// 两者的结论永远一致。这条链路上「两个法官各说各话」已经出过事。
func TestTheTwoFFmpegJudgesNeverDisagree(t *testing.T) {
	requireFFmpeg(t)
	samples := map[string][]byte{
		"heic": load(t, "plain.heic"),
		"avif": load(t, "plain.avif"),
		"坏残片":  load(t, "broken_current_output.jpg"),
		"音频":   makeSilentWAV(),
		"纯垃圾":  bytes.Repeat([]byte{0x3F}, 500),
	}
	for name, data := range samples {
		canDecode := ffmpegCanDecode(context.Background(), data)
		gotJPEG := len(ffmpegToJPEG(context.Background(), data)) > 0
		if canDecode != gotJPEG {
			t.Errorf("%s: canDecode=%v 但 toJPEG 成功=%v —— 两个法官分叉了", name, canDecode, gotJPEG)
		}
	}
}

func TestFFmpegRejectsGarbage(t *testing.T) {
	requireFFmpeg(t)
	if out := ffmpegToJPEG(context.Background(), bytes.Repeat([]byte{0xAB}, 1000)); len(out) != 0 {
		t.Errorf("纯垃圾不该转出东西，得到 %d 字节", len(out))
	}
	if out := ffmpegToJPEG(context.Background(), nil); len(out) != 0 {
		t.Error("空输入不该转出东西")
	}
}

// TestFFmpegPathIsCachedAndStable：路径只探一次。
// 每转一张图都去 LookPath 会把请求拖垮（Python 那边的理由是 static-ffmpeg
// 首次调用可能现场下载二进制，这里理由弱一些，但 sync.Once 本来就该这么写）。
func TestFFmpegPathIsCachedAndStable(t *testing.T) {
	first := ffmpegPath()
	for i := 0; i < 5; i++ {
		if ffmpegPath() != first {
			t.Fatal("ffmpegPath 每次返回值应一致")
		}
	}
}

// makeSilentWAV 造一段 0.1 秒的静音 WAV（44.1kHz 单声道 16bit）。
// 用它而不是随便一段字节：必须是 ffmpeg 真能解开的**音频**，
// 才测得出「能解码 ≠ 是图片」这件事。
func makeSilentWAV() []byte {
	const (
		sampleRate = 44100
		numSamples = 4410
		dataBytes  = numSamples * 2
	)
	var b bytes.Buffer
	le32 := func(v uint32) { b.Write([]byte{byte(v), byte(v >> 8), byte(v >> 16), byte(v >> 24)}) }
	le16 := func(v uint16) { b.Write([]byte{byte(v), byte(v >> 8)}) }

	b.WriteString("RIFF")
	le32(36 + dataBytes)
	b.WriteString("WAVE")
	b.WriteString("fmt ")
	le32(16) // fmt 段长
	le16(1)  // PCM
	le16(1)  // 单声道
	le32(sampleRate)
	le32(sampleRate * 2) // 字节率
	le16(2)              // 块对齐
	le16(16)             // 位深
	b.WriteString("data")
	le32(dataBytes)
	b.Write(make([]byte, dataBytes))

	return b.Bytes()
}

// TestFFmpegRespectsParentContext 锁住设计偏离清单第「庚」条：
// 子进程必须挂在传进来的 ctx 上，上层一取消就立刻收尾。
//
// ⚠️ 这个用例红了别改断言 —— 多半是有人把 runFFmpegOnBytes 里那句
// context.WithTimeout(ctx, ...) 改回了 context.Background()。
// 那样批量预算到点后 detached 的 ffmpeg 会继续跑满自己那 15s。
func TestFFmpegRespectsParentContext(t *testing.T) {
	requireFFmpeg(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 先取消再调用

	start := time.Now()
	out := ffmpegToJPEG(ctx, load(t, "plain.heic"))
	elapsed := time.Since(start)

	if len(out) != 0 {
		t.Errorf("ctx 已取消时不该转出东西，得到 %d 字节", len(out))
	}
	// 没挂 ctx 的话这里会正常转码成功（HEIC 是 ffmpeg 转得动的），根本不会为空；
	// 就算失败也要等子进程自己跑完。1s 这条线把两者分得很开。
	if elapsed > time.Second {
		t.Errorf("耗时 %v —— ctx 取消应立刻返回，说明子进程没挂上 ctx", elapsed)
	}
}
