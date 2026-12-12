package imagebytes

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"runtime"
	"testing"
)

// withEmptyKeyPool 清空「已观测密钥」与「学习密钥」两个池，逼着用例走
// 按已知明文反推那条主路径。否则内置的那个密钥会让所有用例都轻松通过，
// 反推逻辑坏掉也测不出来。对应 Python 的 _isolate_key_pool fixture。
func withEmptyKeyPool(t *testing.T) {
	t.Helper()
	savedObserved := observedKeys
	observedKeys = nil
	learnedKeys.reset()
	t.Cleanup(func() {
		observedKeys = savedObserved
		learnedKeys.reset()
	})
}

func TestDeobfuscateProgressive(t *testing.T) {
	withEmptyKeyPool(t)
	got := DeobfuscateXOR(load(t, "obfuscated_progressive.bin"))
	if got == nil {
		t.Fatal("渐进式混淆样本应能还原")
	}
	if !bytes.Equal(got, load(t, "plain_progressive.jpg")) {
		t.Error("还原结果与明文样本不逐字节相同")
	}
}

func TestDeobfuscateBaseline(t *testing.T) {
	withEmptyKeyPool(t)
	got := DeobfuscateXOR(load(t, "obfuscated_baseline.bin"))
	if got == nil {
		t.Fatal("基线混淆样本应能还原")
	}
	if !bytes.Equal(got, load(t, "plain_baseline.jpg")) {
		t.Error("还原结果与明文样本不逐字节相同")
	}
}

// TestDeobfuscateLeavesPlainJPEGAlone：本来就是明文的不归这里管，
// 交给正常的魔术字节检测。
func TestDeobfuscateLeavesPlainJPEGAlone(t *testing.T) {
	withEmptyKeyPool(t)
	if DeobfuscateXOR(load(t, "plain_baseline.jpg")) != nil {
		t.Error("明文 JPEG 不该被这条路径处理")
	}
}

func TestDeobfuscateRejectsGarbage(t *testing.T) {
	withEmptyKeyPool(t)
	cases := map[string][]byte{
		"随机垃圾": bytes.Repeat([]byte{0x5A, 0xA5, 0x13}, 400),
		"太短":   {1, 2, 3},
		"空":    nil,
	}
	for name, data := range cases {
		if got := DeobfuscateXOR(data); got != nil {
			t.Errorf("%s 不该被「还原」出东西（得到 %d 字节）", name, len(got))
		}
	}
}

// TestDeobfuscateDoesNotFabricateFromHTML：上游返回 HTML 错误页时，
// 绝不能硬凑出一张「JPEG」来。
func TestDeobfuscateDoesNotFabricateFromHTML(t *testing.T) {
	withEmptyKeyPool(t)
	html := []byte("<!DOCTYPE html><html><head><title>404 Not Found</title></head>" +
		"<body><h1>Not Found</h1><p>The requested URL was not found.</p></body></html>")
	if got := DeobfuscateXOR(html); got != nil {
		t.Errorf("HTML 错误页不该被还原成图片（得到 %d 字节）", len(got))
	}
}

// stripAPP0 剥掉 JFIF 的 APP0 段，让 SOI 后面直接跟 DQT。
//
// 这种头是 observedKeys 兜底路径的**唯一**触发条件：它的已知明文只锚得到偏移 4
// （DQT 段长那字节随表数量变，锚不住）。
//
// ⚠️ 机理不是「deriveKey 判负」—— knownHeads[4] 覆盖位置 0..4，在**周期 5** 下
// 五个槽正好填满，反推得出 "2020-"（真密钥的前 5 字节）。它是个合法推导，只是周期错了：
// 真密钥 12 字节，这个 5 字节的短密钥在任何加密长度上都解不出合法结构，
// 于是一个候选都活不下来。反推救不回来是这个原因，不是推不出密钥。
func stripAPP0(t *testing.T, jpg []byte) []byte {
	t.Helper()
	if len(jpg) < 6 || jpg[0] != 0xFF || jpg[1] != 0xD8 || jpg[2] != 0xFF || jpg[3] != 0xE0 {
		t.Fatalf("样本前提变了：期望 SOI + APP0 开头，得到 % x", jpg[:min(6, len(jpg))])
	}
	segLen := int(jpg[4])<<8 | int(jpg[5])
	out := append([]byte{}, jpg[:2]...)    // SOI
	out = append(out, jpg[2+2+segLen:]...) // 跳过 APP0（marker 2 字节 + segLen）
	if len(out) < 4 || out[2] != 0xFF || out[3] != 0xDB {
		t.Fatalf("剥掉 APP0 后应直接是 DQT，得到 % x", out[2:min(4, len(out))])
	}

	return out
}

// TestObservedKeyRescuesUnderivableHeader：有些图（SOI 后直接跟 DQT 的）固定明文太少，
// 凑不满一个完整周期、反推不出来，只能靠已观测密钥兜底。
//
// ⚠️ 这个用例最初写错过一次，教训值得留着：初版直接拿 plain_baseline.jpg 去混淆，
// 但那是标准 JFIF 头，knownHeads[0] 在周期 12 下能完整反推出密钥 ——
// 于是用例走的是反推主路径，**兜底路径一次都没被执行，而测试全绿**。
// 所以现在分两步：先证明反推确实救不回来，再证明兜底救得回来。
// 少了第 ① 步，这个用例随时会再退化成「又一个 baseline 还原用例」。
func TestObservedKeyRescuesUnderivableHeader(t *testing.T) {
	plain := stripAPP0(t, load(t, "plain_baseline.jpg"))
	obf := xorPrefix(plain, 96, []byte("2020-zq3-888"))

	// ① 前提：清空密钥池后必须还原失败，否则下面那步测的就不是兜底。
	//    用子测试而不是闭包 —— withEmptyKeyPool 靠 t.Cleanup 恢复，
	//    闭包里的 Cleanup 要等整个用例结束才跑，起不到隔离作用。
	t.Run("反推路径救不回来", func(t *testing.T) {
		withEmptyKeyPool(t)
		if got := DeobfuscateXOR(obf); got != nil {
			t.Fatalf("这个头本该反推不出密钥（得到 %d 字节）；前提不成立，兜底路径就测不到了", len(got))
		}
	})

	// ② 密钥池恢复后，observedKeys 应当把它救回来。
	//    先清学习池：上一步万一意外学到了密钥，这里要确保走的真是 observedKeys。
	learnedKeys.reset()
	if got := DeobfuscateXOR(obf); got == nil || !bytes.Equal(got, plain) {
		t.Error("已观测密钥应能兜底还原")
	}
}

// TestWrongObservedKeyIsNotBlindlyTrusted：密钥池里的密钥只是「多给一个候选」，
// 不会因为「在池里」就被采用。
//
// ⚠️ 这个用例也写错过一次，与 TestObservedKeyRescuesUnderivableHeader 同一类错：
// 初版喂的是纯垃圾字节，错误密钥解出来的第一个字节压根不是 0xFF，
// ProbeJPEG 第一行就拒了 —— 注释里吹的「平滑度 / 歧义护栏 / 真解码器」四关一关没跑到，
// 而且把池清空结果完全一样。**断言对池内容不敏感 = 根本没测。**
//
// 现在改成与 TestObservedKeyRescuesUnderivableHeader **共用同一份输入**做对照：
// 那份无 APP0 的混淆图，反推救不回来，成败全看池里的密钥对不对。
//
//	池里放对的 → 还原成功（那个用例证明）
//	池里放错的 → 必须返回 nil（本用例证明）
//
// 两个用例合起来才说明「池密钥确实被用了，但也确实要过关」。
func TestWrongObservedKeyIsNotBlindlyTrusted(t *testing.T) {
	plain := stripAPP0(t, load(t, "plain_baseline.jpg"))
	obf := xorPrefix(plain, 96, []byte("2020-zq3-888"))

	saved := observedKeys
	// 与真密钥等长（都是 12 字节），排除「只是因为长度不对才失败」
	observedKeys = [][]byte{[]byte("wrong-key-xx")}
	learnedKeys.reset()
	t.Cleanup(func() { observedKeys = saved; learnedKeys.reset() })

	if got := DeobfuscateXOR(obf); got != nil {
		t.Errorf("池里只有错误密钥时必须返回 nil，却「还原」出 %d 字节", len(got))
	}
	// 纯垃圾同样不能被硬解出东西
	if got := DeobfuscateXOR(bytes.Repeat([]byte{0x11, 0x22, 0x33, 0x44}, 300)); got != nil {
		t.Errorf("纯垃圾不该被硬解（得到 %d 字节）", len(got))
	}
}

func TestDeriveKeyRejectsPhaseConflict(t *testing.T) {
	// 同一个相位上出现两个不同取值就说明周期猜错了 —— 这个自洽性检查本身
	// 就是最好的过滤器。构造：位置 0 和位置 2 在周期 2 下同相位但异值。
	data := []byte{0x00, 0x00, 0xFF, 0x00}
	known := map[int]byte{0: 0x00, 2: 0x00}
	if k := deriveKey(data, known, 2); k != nil {
		t.Errorf("相位冲突应判负，却推出密钥 %v", k)
	}
	// 周期 4 下两者不同相位，可以共存，但盖不满 4 个槽 -> 仍判负
	if k := deriveKey(data, known, 4); k != nil {
		t.Errorf("已知明文盖不满一个完整周期应判负，却推出 %v", k)
	}
}

func TestRecoverImage(t *testing.T) {
	withEmptyKeyPool(t)
	data, mime := RecoverImage(load(t, "obfuscated_baseline.bin"))
	if data == nil || mime != "image/jpeg" {
		t.Fatalf("RecoverImage 应还原成 image/jpeg，得到 mime=%q data=%d 字节", mime, len(data))
	}
	if d2, m2 := RecoverImage(bytes.Repeat([]byte{7}, 500)); d2 != nil || m2 != "" {
		t.Error("还原不出来时两个返回值都应为零值")
	}
}

// TestLearnedKeyIsRecorded：成功还原过的密钥要进学习池，
// 供后面那些反推不出密钥的图使用。
func TestLearnedKeyIsRecorded(t *testing.T) {
	withEmptyKeyPool(t)
	if DeobfuscateXOR(load(t, "obfuscated_baseline.bin")) == nil {
		t.Fatal("前提失败：样本应能还原")
	}
	if !learnedKeys.has([]byte("2020-zq3-888")) {
		t.Error("还原成功后密钥应进学习池")
	}
}

// TestDeobfuscateDoesNotCopyInputPerCandidate 盯的是内存搬运量，不是功能对错。
//
// xorPrefix 给每个候选复制**整份** data，而候选枚举约 1500 次
// （几个反推密钥 × 各自的长度枚举）——2MB 的输入就要搬 3.2GB，
// 20MB 的上游错误页要搬 29GB，还得乘以在途并发数。
//
// 那道「解不出 SOI 的密钥直接跳过」的早退挡不住这笔账：密钥是按已知明文反推的，
// 而所有已知明文头都以 FF D8 开头，所以推出来的密钥**按构造必然**满足
// data[0]^key[0] == 0xFF —— 早退只能挡掉 observedKeys / learnedKeys 里对不上的那几个，
// 对真正产生开销的派生密钥完全无效（实测：纯随机 20MB 照样 1501 次全量复制）。
//
// 还原一次的分配量应与输入**同量级**，而不是乘以候选数。
func TestDeobfuscateDoesNotCopyInputPerCandidate(t *testing.T) {
	const size = 2 << 20
	data := make([]byte, size)
	// 确定性填充，不用随机数：免得偶发凑出 JPEG 结构让用例飘。
	for i := range data {
		data[i] = byte(i*7 + i/251)
	}

	runtime.GC()

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	DeobfuscateXOR(data)
	runtime.ReadMemStats(&after)

	allocated := after.TotalAlloc - before.TotalAlloc
	const budget = 8 * size
	if allocated > budget {
		t.Errorf("还原 %d B 的输入分配了 %.1f MB（约 %.0f 倍输入），预算 %.1f MB —— 每个候选都在整份复制",
			size, float64(allocated)/1024/1024, float64(allocated)/float64(size),
			float64(budget)/1024/1024)
	}
}

// bigJPEG 现造一张约 1MB 的 JPEG：确定性噪声，JPEG 压不掉，尺寸够大才量得出内存。
// 刻意不进 testdata —— 仓库里不该为一条内存用例塞一个 MB 级的二进制。
func bigJPEG(t *testing.T) []byte {
	t.Helper()
	const side = 900
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	for y := range side {
		for x := range side {
			n := x*7919 + y*104729
			img.Set(x, y, color.RGBA{byte(n), byte(n >> 5), byte(n >> 11), 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 92}); err != nil {
		t.Fatalf("造样本失败: %v", err)
	}

	return buf.Bytes()
}

// TestDeobfuscateDoesNotBufferPixelsPerCandidate 盯的是**通过结构校验**那条路上的内存。
//
// 上面那条用例喂的是垃圾输入，一个候选都不通过 ProbeJPEG，所以盖不到这里：
// 每通过一个候选就要算一次画面指纹，而 ProbeJPEG 是 bytes.Join 把所有像素段
// 拼成一整份再 sha1 —— 一个候选一份整图。线上那张 2.2MB 的混淆图有 46 个候选通过，
// 光这一项就是 114MB（52 倍输入）。
func TestDeobfuscateDoesNotBufferPixelsPerCandidate(t *testing.T) {
	// 不清密钥池：Go 的 jpeg 编码器 SOI 后直接跟 DQT，固定明文只有 5 字节，
	// 凑不满 12 字节的周期、反推不出真密钥 —— 这类图本来就是靠 observedKeys 兜底的。
	plain := bigJPEG(t)
	obf := xorPrefix(plain, 96, []byte("2020-zq3-888"))

	runtime.GC()

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got := DeobfuscateXOR(obf)
	runtime.ReadMemStats(&after)

	if !bytes.Equal(got, plain) {
		t.Fatalf("先得还原对：还原出 %d B，原图 %d B", len(got), len(plain))
	}

	allocated := after.TotalAlloc - before.TotalAlloc
	budget := uint64(8 * len(plain))
	if allocated > budget {
		t.Errorf("还原 %d B 的图分配了 %.1f MB（约 %.0f 倍输入），预算 %.1f MB —— 每个通过的候选都在拼一份整图",
			len(plain), float64(allocated)/1024/1024, float64(allocated)/float64(len(plain)),
			float64(budget)/1024/1024)
	}
}

// smallPNG 现造一张 PNG 当样本。用调色板型（PLTE 紧跟 IHDR），
// 与线上那张业务方的图同一形态。
func smallPNG(t *testing.T) []byte {
	t.Helper()
	pal := make(color.Palette, 0, 16)
	for i := range 16 {
		pal = append(pal, color.RGBA{byte(i * 16), byte(255 - i*16), byte(i * 7), 255})
	}
	img := image.NewPaletted(image.Rect(0, 0, 64, 64), pal)
	for y := range 64 {
		for x := range 64 {
			img.SetColorIndex(x, y, uint8((x*3+y*5)%16))
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("造 PNG 样本失败: %v", err)
	}

	return buf.Bytes()
}

// TestRecoverObfuscatedPNG：业务方 CDN 上同一把密钥混淆的**不止 JPEG**，还有 PNG。
// 线上样本 1993161624727199744：Content-Type 写 text/base64.jpg，内容却是
// 718x404 的调色板 PNG，前 100 字节被 "2020-zq3-888" 循环异或。
//
// 还原链整套只认 JPEG（knownHeads 五条全是 FFD8 开头，校验用 ProbeJPEG），
// PNG 在这条路上连立足点都没有 —— 一路掉到最后报「内容不是可用的图片」。
func TestRecoverObfuscatedPNG(t *testing.T) {
	plain := smallPNG(t)
	obf := xorPrefix(plain, 100, []byte("2020-zq3-888"))

	got, mime := RecoverImage(obf)
	if mime != "image/png" {
		t.Fatalf("应还原成 image/png，得到 mime=%q data=%d 字节", mime, len(got))
	}
	if !bytes.Equal(got, plain) {
		t.Errorf("还原结果与原图不一致：%d B vs %d B", len(got), len(plain))
	}
}

// TestRecoverObfuscatedPNGWithDerivedKey 清空密钥池，逼着走按已知明文反推那条主路径 ——
// 上游哪天换了密钥，PNG 这条路也得自己站得住，不能只靠 observedKeys 兜底。
//
// PNG 的固定明文比任何一条 JPEG 头都宽裕：签名 8 字节 + IHDR 的块长与块类型 8 字节，
// 一共 16 字节，足够盖满 12 字节的周期。
func TestRecoverObfuscatedPNGWithDerivedKey(t *testing.T) {
	withEmptyKeyPool(t)
	plain := smallPNG(t)
	obf := xorPrefix(plain, 96, []byte("krbz-77-qq21"))

	got, mime := RecoverImage(obf)
	if mime != "image/png" || !bytes.Equal(got, plain) {
		t.Fatalf("反推密钥应能还原 PNG，得到 mime=%q data=%d 字节", mime, len(got))
	}
}

// TestObfuscatedLengthNeedNotBeKeyMultiple：加密长度枚举写的是 length += len(key)，
// 只试密钥长度的整数倍。线上两张图一张 96（12 的整数倍，碰巧）、一张 100（不是），
// **加密长度本来就不是固定值**，按周期整数倍枚举保证漏掉一整类图。
func TestObfuscatedLengthNeedNotBeKeyMultiple(t *testing.T) {
	plain := load(t, "plain_baseline.jpg")
	obf := xorPrefix(plain, 100, []byte("2020-zq3-888")) // 100 不是 12 的倍数

	got := DeobfuscateXOR(obf)
	if got == nil || !bytes.Equal(got, plain) {
		t.Fatalf("加密长度 100 应能还原，得到 %d 字节", len(got))
	}
}

// TestPNGPathDoesNotFabricateFromGarbage：PNG 那条路的校验是逐块 CRC32，
// 比 JPEG 那套结构+平滑度强得多，但仍要确认它不会对垃圾数据凭空造出个「PNG」。
func TestPNGPathDoesNotFabricateFromGarbage(t *testing.T) {
	junk := make([]byte, 4096)
	for i := range junk {
		junk[i] = byte(i*11 + i/97)
	}
	if got, mime := RecoverImage(junk); got != nil || mime != "" {
		t.Errorf("垃圾数据不该被还原成图片，得到 mime=%q %d 字节", mime, len(got))
	}
}

// TestRecoverFallsBackWhenBestCandidateCannotDecode：平滑度最优的候选未必解得开。
//
// ProbeJPEG 只验到段结构，验不了熵编码数据，于是「结构自洽、量化表还特别平滑，
// 可解码器根本打不开」的假候选照样能排到第一名。原先的写法只拿第一名去 goDecodable，
// 失败就整个 return nil，而真正对的那个长度还排在后面等着。
//
// ⚠️ 这条**不是** 2026-09-03 线上三成失败的主因（那个在 deobfuscateXORJPEG 的两轮枚举，
// 由 TestRecoverRealWorldDenseCandidates 锁着），两件事别记成一件。
func TestRecoverFallsBackWhenBestCandidateCannotDecode(t *testing.T) {
	withEmptyKeyPool(t)
	plain := load(t, "plain_baseline.jpg")
	obf := xorPrefix(plain, 88, []byte("2020-zq3-888"))

	got := DeobfuscateXOR(obf)
	if got == nil {
		t.Fatal("最优候选解不开时应回退到后面的候选，而不是整个放弃")
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("回退后应还原出原图，得到 %d 字节（原图 %d 字节）", len(got), len(plain))
	}
}

// TestRecoverRealWorldDenseCandidates：线上真实混淆图，加密长度 96、密钥 2020-zq3-888。
//
// 长度枚举改成步长 1（原本只试密钥整数倍）之后，这张图会凑出几千个「段结构自洽、
// 量化表还特别平滑，但其实解错了」的候选，其中一部分平滑度比正确的 96 更低，
// 于是正确答案被挤下第一名 —— 2026-09-03 /api/url/convert 改道后线上三分之一的图
// 报「图片格式无法解析」，根因就在这里。Python 版只试整数倍，反而一直是对的。
//
// 断言写成「逐字节等于用已知密钥按 96 还原的结果」而不只是「还原出了东西」：
// 这条链最危险的失败模式不是还不出来，是**静默还出一张颜色全错的图**。
func TestRecoverRealWorldDenseCandidates(t *testing.T) {
	withEmptyKeyPool(t)
	data := load(t, "obfuscated_many_candidates.bin")
	want := xorPrefix(data, 96, []byte("2020-zq3-888"))

	got, mime := RecoverImage(data)
	if got == nil {
		t.Fatal("线上真实混淆图应能还原，得到 nil")
	}
	if mime != "image/jpeg" {
		t.Errorf("mime = %q，应为 image/jpeg", mime)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("还原结果与已知正确答案（加密长度 96）不一致 —— 还出了一张错图")
	}
}

// TestDeobfuscateBoundaryRightAfterDQTMarker：加密边界恰好落在某个 DQT 标记之后。
//
// 线上 2026-09-11 那张 1920×1080（JFIF + 78 字节 Exif，DQT 标记在 98..99，加密长度 100）
// 就是这样：少解一字节的候选把 FF DB 留成 FF EB —— 一个段长与 DQT 完全相同的 APP11，
// 把亮度量化表整段吞进元数据。它段结构自洽；只剩更平滑的色度表，平滑度 1.032 反而优于
// 正确答案的 1.889；Go 解码器又不查「引用的表定义过没有」，缺表按全零算、亮度整片平灰
// 却报成功。三道关一道都拦不住，护栏也放行（1.889 > 1.032×1.05），线上就传上去一张灰图。
//
// 断言逐字节等于原图，不只是「还原出了东西」—— 这条链最危险的失败模式从来是静默还错。
// 两个边界都测：吞掉亮度表那个候选平滑度**更优**（真会选错），吞掉色度表那个平滑度更差
// （靠排序侥幸选对），结构校验必须两个都拦，不能靠运气。
func TestDeobfuscateBoundaryRightAfterDQTMarker(t *testing.T) {
	plain := load(t, "plain_baseline.jpg")
	offs := markerOffsets(t, plain, 0xDB)
	if len(offs) != 2 {
		t.Fatalf("样本前提变了：应有两个 DQT 段，找到 %d 个", len(offs))
	}
	for _, off := range offs {
		length := off + 2 // 加密区盖住 FF DB 两个标记字节，正好在段长字段前停下
		t.Run(fmt.Sprintf("边界=%d", length), func(t *testing.T) {
			withEmptyKeyPool(t)
			obf := xorPrefix(plain, length, []byte("2020-zq3-888"))
			got := DeobfuscateXOR(obf)
			if got == nil {
				t.Fatal("应能还原，得到 nil")
			}
			if !bytes.Equal(got, plain) {
				t.Errorf("还原结果与原图不一致：偏移 %d 处 = % x（应为 FF DB）", off, got[off:off+2])
			}
		})
	}
}
