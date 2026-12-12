package imagebytes

import (
	"bytes"
	"sort"
	"sync"
)

const (
	// MaxObfuscatedPrefix 是混淆前缀的试探上限。线上见过 96 字节，留足余量即可；
	// 这个上限同时决定了下面试探的次数，防止被超大响应体拖垮。
	MaxObfuscatedPrefix = 4096

	// MaxKeyPeriod 是推导密钥时尝试的周期上限（已知明文头只有 12 字节，
	// 周期再长就推不全了）。
	MaxKeyPeriod = 12

	// 最优候选至少要比次优好这么多，否则判为「分不出来」，放弃还原。
	//
	// 两道裕度缺一不可：相对裕度负责平滑度较大时给出足够的容差，绝对裕度负责堵住
	// 平滑度为 0（量化表整表恒定）或为 +Inf（没有 8 位表可比）的两端 ——
	// 那两种情况下相对裕度会退化成「阈值等于自身」，护栏永远不触发。
	ambiguityMargin    = 0.05
	ambiguityAbsMargin = 0.05
)

// knownHeads 是已知明文头：位置 -> 字节值，用来反推 XOR 密钥。
var knownHeads = []map[int]byte{
	// 标准 JFIF：FFD8 FFE0 0010 "JFIF\0" 01 —— 线上样本就是这种
	{0: 0xFF, 1: 0xD8, 2: 0xFF, 3: 0xE0, 4: 0x00, 5: 0x10,
		6: 0x4A, 7: 0x46, 8: 0x49, 9: 0x46, 10: 0x00, 11: 0x01},
	// Exif 直接开头（手机照片绝大多数是这个形态）：FFD8 FFE1 ???? "Exif\0\0" + TIFF 头。
	// APP1 的段长那两字节是变的，光靠 "Exif\0\0" 只能盖住密钥的 10 个槽位；
	// 再往后的 TIFF 头是固定的 —— 字节序标记、魔数 0x2A、以及恒为 8 的首个 IFD 偏移，
	// 其中偏移那四字节在周期 12 时正好落在缺的两个槽位上，缺口就补上了。
	// 大端（MM）：
	{0: 0xFF, 1: 0xD8, 2: 0xFF, 3: 0xE1,
		6: 0x45, 7: 0x78, 8: 0x69, 9: 0x66, 10: 0x00, 11: 0x00,
		12: 0x4D, 13: 0x4D, 14: 0x00, 15: 0x2A,
		16: 0x00, 17: 0x00, 18: 0x00, 19: 0x08},
	// 小端（II）：
	{0: 0xFF, 1: 0xD8, 2: 0xFF, 3: 0xE1,
		6: 0x45, 7: 0x78, 8: 0x69, 9: 0x66, 10: 0x00, 11: 0x00,
		12: 0x49, 13: 0x49, 14: 0x2A, 15: 0x00,
		16: 0x08, 17: 0x00, 18: 0x00, 19: 0x00},
	// Adobe APP14（Photoshop 导出，常见于 CMYK 图）：FFD8 FFEE 000E "Adobe" + 版本
	{0: 0xFF, 1: 0xD8, 2: 0xFF, 3: 0xEE, 4: 0x00, 5: 0x0E,
		6: 0x41, 7: 0x64, 8: 0x6F, 9: 0x62, 10: 0x65, 11: 0x00},
	// 无 APP 段，SOI 后直接 DQT：FFD8 FFDB 00 ?? 00。
	// 段长那字节随表数量变（单表 0x43、双表 0x84），所以只锚定到偏移 4；
	// 周期一长就凑不满密钥，这类图主要靠 observedKeys 兜底。
	{0: 0xFF, 1: 0xD8, 2: 0xFF, 3: 0xDB, 4: 0x00},
	// PNG：8 字节签名 + IHDR 的块长(恒为 13)与块类型。业务方那套混淆不分格式，
	// 同一把密钥底下既有 JPEG 也有 PNG（线上样本 1993161624727199744）。
	//
	// 这是所有已知头里最宽裕的一条 —— 16 字节全固定，稳稳盖满 12 字节的周期，
	// 不像 JPEG 那几条要靠 Exif 的 TIFF 头去凑缺口。
	{0: 0x89, 1: 0x50, 2: 0x4E, 3: 0x47, 4: 0x0D, 5: 0x0A, 6: 0x1A, 7: 0x0A,
		8: 0x00, 9: 0x00, 10: 0x00, 11: 0x0D,
		12: 0x49, 13: 0x48, 14: 0x44, 15: 0x52},
}

// observedKeys 是线上已经观测到的混淆密钥。它只是「多给一个候选」——
// 仍旧要过结构校验、平滑度、歧义护栏、真解码器那几关才会被采用，
// 上游换了密钥也不影响主路径（照样按已知明文反推）。
//
// 是变量而不是常量，为的是测试能清空它，逼着用例走反推那条主路径。
var observedKeys = [][]byte{[]byte("2020-zq3-888")}

// learnedKeys 是本进程内成功还原过的密钥，同样只作为额外候选。
//
// ⚠️ 必须真加锁。Python 那边是个裸 set，5 个工作线程并发写靠 GIL 兜着；
// Go 没有 GIL，不加锁就是 data race（`go test -race` 会当场抓到）。
var learnedKeys = newKeyPool()

type keyPool struct {
	mu sync.RWMutex
	m  map[string]struct{}
}

func newKeyPool() *keyPool { return &keyPool{m: make(map[string]struct{})} }

func (p *keyPool) add(key []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.m[string(key)] = struct{}{}
}

func (p *keyPool) has(key []byte) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	_, ok := p.m[string(key)]

	return ok
}

func (p *keyPool) all() [][]byte {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([][]byte, 0, len(p.m))
	for k := range p.m {
		out = append(out, []byte(k))
	}

	return out
}

func (p *keyPool) reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.m = make(map[string]struct{})
}

// deriveKey 按给定周期反推密钥。同一个相位上出现两个不同取值就说明周期猜错了，
// 直接判负 —— 这个自洽性检查本身就是最好的过滤器。
func deriveKey(data []byte, known map[int]byte, period int) []byte {
	key := make([]byte, period)
	filled := make([]bool, period)
	for pos, plain := range known {
		if pos >= len(data) {
			return nil
		}
		k := data[pos] ^ plain
		slot := pos % period
		if !filled[slot] {
			key[slot] = k
			filled[slot] = true
		} else if key[slot] != k {
			return nil // 相位冲突，周期不对
		}
	}
	for _, ok := range filled {
		if !ok {
			return nil // 已知明文没能盖满一个完整周期
		}
	}

	return key
}

func xorPrefix(data []byte, length int, key []byte) []byte {
	out := make([]byte, len(data))
	copy(out, data)
	xorPrefixInPlace(out, length, key)

	return out
}

// xorPrefixInPlace 就地异或前 length 字节。
//
// XOR 是对合运算：同一组 (length, key) 连做两次就回到原样。试探循环靠这一点
// 复用同一个工作缓冲 —— 异或过去打分、再异或回来，全程零复制。
func xorPrefixInPlace(buf []byte, length int, key []byte) {
	for i := 0; i < length && i < len(buf); i++ {
		buf[i] ^= key[i%len(key)]
	}
}

// xorCandidate 只留打分用得上的标量，**刻意不存还原后的字节**。
// 存了的话，46 个候选就是 46 份整图常驻（2.2MB 的图 ≈ 100MB，20MB 的图 ≈ 900MB）。
// 最优候选在选定之后现算一次就够了。
type xorCandidate struct {
	roughness   float64
	entropy     float64
	key         []byte
	length      int
	fingerprint [20]byte
}

// candidateKeys 凑出一批候选密钥：按已知明文反推是主路径，再加上已经见过的那些 ——
// 有些图（比如 SOI 后直接跟 DQT 的）固定明文太少，凑不满一个完整周期，
// 反推不出来，只能靠见过的密钥兜底。
//
// JPEG 与 PNG 两条还原路共用这一份：密钥是同一把（业务方那套混淆不分格式），
// 各条路自己用「解出来是不是本格式的魔术字节」把不属于自己的候选早退掉。
func candidateKeys(data []byte) []string {
	keySet := make(map[string]struct{})
	for _, k := range observedKeys {
		keySet[string(k)] = struct{}{}
	}
	for _, k := range learnedKeys.all() {
		keySet[string(k)] = struct{}{}
	}
	for _, known := range knownHeads {
		for period := 1; period <= MaxKeyPeriod; period++ {
			key := deriveKey(data, known, period)
			if key == nil || allZero(key) {
				continue
			}
			keySet[string(key)] = struct{}{}
		}
	}

	// ⚠️ 排序后再遍历。Python 那边遍历的是 set，顺序不确定 ——
	// 打分完全并列时选中哪个候选是随机的。Go 这里固定顺序，
	// 让同一份输入永远得到同一个结果（可复现，出问题才查得动）。
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	return keys
}

// DeobfuscateXOR 还原「前 N 字节被短密钥循环 XOR」的 JPEG，还原不出来返回 nil。
// PNG 走 deobfuscateXORPNG，两条路的入口都是 RecoverImage。
func DeobfuscateXOR(data []byte) []byte {
	return deobfuscateXORJPEG(data, candidateKeys(data))
}

func deobfuscateXORJPEG(data []byte, keys []string) []byte {
	if len(data) < 16 || len(keys) == 0 {
		return nil
	}
	// 本来就是明文的不归这里管，交给正常的魔术字节检测
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return nil
	}

	// 分两轮枚举加密长度，**逐字节那轮在前，只试整数倍的那轮兜底**。
	//
	// 逐字节是更完整的搜索，加密长度本来也不保证是密钥周期的整数倍（线上见过 100）。
	// 它给得出答案时就该采信 —— 那答案已经过了护栏与真解码器两道关。
	//
	// 但它有个失败模式：候选一多，「段结构自洽、量化表还特别平滑、可就是解错了」的
	// 假候选就跟着变多（线上真实图能凑出 4073 个，本地合成图只有几十个），其中一部分
	// 平滑度比正确答案还低，把正确的那个挤下第一名，最后不是护栏判歧义就是选中的那个
	// 根本解不开 —— 2026-09-03 /api/url/convert 改道后线上三分之一的图报
	// 「图片格式无法解析」，就是卡在这里。
	//
	// 这种时候退回只试整数倍：搜索空间从几千缩到几十，正确答案不再被淹没。
	// 它靠的是先验（线上绝大多数图就是 96，旧版 Python 实现那版只试整数倍所以一直没踩雷），
	// 不是更强的判据，所以**只能兜底、不能抢先** —— 抢在前面它会在真实加密长度不是
	// 整数倍的图上凑出一个自洽的错答案并直接返回（实测 plain_baseline.jpg 混淆 100
	// 字节就是这样），那种错法比还不出来更难发现。
	if got := pickXORCandidate(data, keys, false); got != nil {
		return got
	}

	return pickXORCandidate(data, keys, true)
}

// pickXORCandidate 枚举加密长度、打分、过歧义护栏，选出并物化最优候选，选不出返回 nil。
// multiplesOnly 决定长度以密钥周期为步长还是逐字节试 —— 两轮的分工见 deobfuscateXORJPEG。
//
// 「放弃」类日志只在逐字节那一轮（multiplesOnly == false）打：它带着候选数与护栏的
// 具体数值，是真正有诊断价值的那条；兜底轮再打一遍只是重复刷屏。
func pickXORCandidate(data []byte, keys []string, multiplesOnly bool) []byte {
	limit := min(len(data), MaxObfuscatedPrefix)
	var candidates []xorCandidate

	// 整轮枚举只复制这一次。候选之间只差前 length 字节，而 XOR 是对合运算，
	// 于是可以在同一个缓冲上「异或过去 → 打分 → 异或回来」，work 始终等于 data。
	//
	// 这一步不是微优化：原先每个候选都 xorPrefix 一次整份 data，而候选枚举约 1500 次
	// （几个密钥 × 各自的长度枚举）—— 2MB 的图搬 3.2GB，20MB 的上游错误页搬 29GB，
	// 还要乘以在途并发数。MaxObfuscatedPrefix 只压住了迭代次数，压不住每次的体量。
	work := make([]byte, len(data))
	copy(work, data)

	for _, ks := range keys {
		key := []byte(ks)

		// 解不出 SOI 的密钥直接跳过，省掉它那一整轮 length 枚举与 ProbeJPEG。
		//
		// 位置 0/1 一定落在加密区内（length >= len(key) >= 1），所以「这个密钥能不能
		// 解出 FFD8」与加密长度无关，判断可以整个提到 length 循环外面。
		// ⚠️ 这一步**纯属省功、不改变任何输出** —— 被它挡掉的候选，ProbeJPEG 第一行
		// （data[0] != 0xFF || data[1] != 0xD8）一样会拒。
		//
		// ⚠️ 别指望它挡下派生密钥：knownHeads 每一条都以 FF D8 开头，所以按已知明文
		// 反推出来的密钥**按构造必然**满足这里的条件。它能挡的只有 observedKeys /
		// learnedKeys 里跟这张图对不上的那几个。省内存那笔账得靠上面的 work 缓冲，
		// 不是靠这一行（实测：纯随机 20MB 的输入照样跑满 1501 轮）。
		if data[0]^key[0] != 0xFF || data[1]^key[1%len(key)] != 0xD8 {
			continue
		}

		// 加密长度**不保证是密钥周期的整数倍**：线上两张图一张 96（12 的整数倍）、
		// 一张 100（不是）。逐字节那一轮就是为后者留的 —— 但它同时会在别的长度上凑出
		// 结构自洽、护栏也拦不住的候选，**静默返回一张颜色全错的图**（实测
		// plain_baseline.jpg 混淆 100 字节后就是这样），所以它排在整数倍轮之后。
		stride := 1
		if multiplesOnly {
			stride = len(key)
		}

		for length := stride; length <= limit; length += stride {
			xorPrefixInPlace(work, length, key)
			if info := ProbeJPEG(work); info != nil {
				// 打分必须在这一格里做完：下一行就把 work 异或回去了，
				// 而 info.QuantTables 是 work 上的切片，还原之后内容就变了。
				candidates = append(candidates, xorCandidate{
					roughness:   quantRoughness(info.QuantTables),
					entropy:     prefixEntropy(work, 256),
					key:         key,
					length:      length,
					fingerprint: info.PixelFingerprint,
				})
			}
			xorPrefixInPlace(work, length, key) // 对合：再异或一次，work 回到 data
		}
	}
	if len(candidates) == 0 {
		return nil
	}

	// 先比量化表平滑度；并列时再比头部熵 —— 后者能分出「元数据段里还残着密文」的候选。
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].roughness != candidates[j].roughness {
			return candidates[i].roughness < candidates[j].roughness
		}

		return candidates[i].entropy < candidates[j].entropy
	})
	// 平滑度最优不等于解得开：ProbeJPEG 只验到段结构，验不了熵编码数据，
	// 于是「段结构自洽、量化表还特别平滑，但解码器根本打不开」的假候选照样排得进来，
	// 而且正因为平滑度低，往往就排在第一个。沿排序找出第一个真解得开的，它才算 best。
	//
	// ⚠️ 假候选既不该被物化，也不该占着护栏的基准位 —— 拿一张打不开的图当基准去
	// 判「画面是否有歧义」，判出来的结论没有意义。所以护栏从 bestIdx 之后才开始比。
	//
	// 原先这里是「只拿 candidates[0] 去 goDecodable，一失败就整个 return nil」——
	// 正确答案明明还排在后面却不再往下试，而且那条 return 连一行日志都不打，
	// 线上只看得到「图片格式无法解析」，看不出是卡在哪一关。
	//
	// ⚠️ 它**不是** 2026-09-03 那次三成失败的主因（主因是上面两轮枚举那一处），
	// 别把两件事记成一件：合成样本 plain_baseline.jpg 混淆 88 字节就只靠这条回退才还得回来，
	// 见 TestRecoverFallsBackWhenBestCandidateCannotDecode。
	bestIdx := -1
	for i := range candidates {
		xorPrefixInPlace(work, candidates[i].length, candidates[i].key)
		decodable := goDecodable(work)
		xorPrefixInPlace(work, candidates[i].length, candidates[i].key) // 对合：work 回到 data

		if decodable {
			bestIdx = i

			break
		}
	}
	if bestIdx < 0 {
		if !multiplesOnly {
			logger.Errorf("[图片还原] 放弃：%d 个候选没有一个解得开 | key数=%d",
				len(candidates), len(keys))
		}

		return nil
	}
	best := candidates[bestIdx]

	// 加密长度猜偏时，段结构照样自洽、解码器照样打得开，坏掉的只是量化表 ——
	// 出来是一张颜色全错的图，这种错法比彻底打不开更难被发现，所以要设护栏。
	// 但只跟「画面真的不一样」的候选较劲：加密区只盖住 APPn 这类元数据段时，
	// 各候选解出来的画面完全一致、差别只在 Exif 上，挑哪个都不会出错图，
	// 那种情况判成歧义就等于白白把一张好图毙掉。
	for _, c := range candidates[bestIdx+1:] {
		if c.fingerprint == best.fingerprint {
			continue
		}
		threshold := max(best.roughness*(1+ambiguityMargin), best.roughness+ambiguityAbsMargin)
		// 写成 !(x > threshold) 而不是 x < threshold，这样 Inf 之间的比较
		// 也会落到「放弃」这一侧
		if !(c.roughness > threshold) {
			if !multiplesOnly {
				logger.Errorf("[图片还原] 放弃：画面不同的候选难分伯仲 | 最优=%.3f 次优=%.3f | 候选数=%d",
					best.roughness, c.roughness, len(candidates))
			}

			return nil
		}

		break // candidates 已排序，第一个画面不同的就是次优
	}

	// 走到这里才物化最优候选：把 work 异或成它。选 best 时已经用真解码器验过一遍，
	// 这里不必再验 —— 那一步现在是选 best 的准入条件，不再是事后补的一道关。
	xorPrefixInPlace(work, best.length, best.key)

	// 记下这个密钥，供后面那些反推不出密钥的图（如 SOI 后直接跟 DQT 的）使用
	learnedKeys.add(best.key)
	logger.Infof("[图片还原] 成功 | key=%q 加密长度=%d 平滑度=%.3f 熵=%.3f 候选数=%d 跳过=%d 整数倍轮=%v",
		best.key, best.length, best.roughness, best.entropy, len(candidates), bestIdx, multiplesOnly)

	return work
}

// deobfuscateXORPNG 是 PNG 那条还原路，还原不出来返回 nil。
//
// 结构上比 JPEG 那条**短得多**，因为 PNG 每个块自带 CRC32：
// 不收集候选、不打分、不设歧义护栏、也不再拿真解码器把关 ——
// 全块 CRC 对上就是证毕（每块 2^-32，还要求整条链一路对到 IEND）。
// JPEG 那边那套「平滑度 + 熵 + 护栏」是没有校验和才不得已发明的，别搬过来。
//
// 按 length 升序找到第一个就收工：更小的 length 会漏掉一截还没解开的密文、
// 更大的会把本该是明文的字节多异或一遍，两种都过不了 CRC。
func deobfuscateXORPNG(data []byte, keys []string) []byte {
	if len(data) < len(pngSignature)+12 {
		return nil
	}
	// 本来就是明文的不归这里管，交给正常的魔术字节检测
	if bytes.Equal(data[:len(pngSignature)], pngSignature) {
		return nil
	}

	limit := min(len(data), MaxObfuscatedPrefix)
	work := make([]byte, len(data))
	copy(work, data)

	for _, ks := range keys {
		key := []byte(ks)

		// 解不出 PNG 签名的密钥直接跳过，省掉它那一整轮 length 枚举。
		// 签名那 8 字节一定落在加密区内（只要 length >= 8），所以判断与 length 无关。
		if !keyYieldsPNGSignature(data, key) {
			continue
		}

		for length := 1; length <= limit; length++ {
			xorPrefixInPlace(work, length, key)
			if probePNG(work) {
				learnedKeys.add(key)
				logger.Infof("[图片还原] 成功(PNG) | key=%q 加密长度=%d | %d B", key, length, len(work))

				return work
			}
			xorPrefixInPlace(work, length, key) // 对合：再异或一次，work 回到 data
		}
	}

	return nil
}

// keyYieldsPNGSignature 判断这把密钥能不能把开头解成 PNG 签名。
func keyYieldsPNGSignature(data []byte, key []byte) bool {
	for i, want := range pngSignature {
		if data[i]^key[i%len(key)] != want {
			return false
		}
	}

	return true
}

// RecoverImage 是「看着不像图片」的字节的总还原入口，
// 成功返回（还原后的字节, mime），失败返回 (nil, "")。
//
// 目前只有 XOR 去混淆一种手段，底下按目标格式分两条路。将来要加别的还原方式挂在这里。
//
// 两条路谁先谁后无所谓：各自开头就用「解出来是不是本格式的魔术字节」把
// 不属于自己的密钥早退掉，走错门的代价是常数级的。
func RecoverImage(data []byte) ([]byte, string) {
	keys := candidateKeys(data) // 两条路共用同一份，别各推一次
	if recovered := deobfuscateXORJPEG(data, keys); recovered != nil {
		return recovered, "image/jpeg"
	}
	if recovered := deobfuscateXORPNG(data, keys); recovered != nil {
		return recovered, "image/png"
	}

	return nil, ""
}

func allZero(b []byte) bool {
	for _, x := range b {
		if x != 0 {
			return false
		}
	}

	return true
}
