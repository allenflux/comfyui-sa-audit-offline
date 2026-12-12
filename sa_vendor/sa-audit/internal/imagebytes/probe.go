package imagebytes

import (
	"bytes"
	"crypto/sha1"
	"encoding/binary"
	"math"
)

// JpegInfo 是一张 JPEG 的结构摘要。能构造出来就代表「解码所必需的段」齐全。
type JpegInfo struct {
	Width       int
	Height      int
	Progressive bool
	Components  int
	QuantTables [][]byte
	// PixelFingerprint 是决定画面长什么样的那部分内容的指纹（不含 APPn / 注释这些元数据段）。
	// 两个还原结果指纹相同，就代表画面完全一致，只是元数据有出入 —— 歧义护栏靠它区分
	// 「候选画面真的不同」与「只是 Exif 有差别」。
	//
	// ⚠️ 它只覆盖各段长度 + 前 MaxObfuscatedPrefix 字节的内容（原因见 fingerprint），
	// 所以**只在同一份输入的各个还原候选之间**有意义，不是通用的「两张图是不是同一张」。
	PixelFingerprint [20]byte
}

// isSOF 判断是不是 SOF 系列标记（帧头，带图像尺寸）：
// C0~CF 去掉 C4(DHT) / C8(保留) / CC(DAC)。
func isSOF(m byte) bool {
	return m >= 0xC0 && m <= 0xCF && m != 0xC4 && m != 0xC8 && m != 0xCC
}

// isProgressiveSOF：渐进式 JPEG 的帧头。
// 旧代码只认 C0，才会在线上那张 SOF2 的图上一路切到 DHT。
func isProgressiveSOF(m byte) bool {
	return m == 0xC2 || m == 0xC6 || m == 0xCA || m == 0xCE
}

// isStandalone：后面不跟长度字段的独立标记（TEM + RST0~7）。
func isStandalone(m byte) bool {
	return m == 0x01 || (m >= 0xD0 && m <= 0xD7)
}

// isMetadata：只承载元数据、不影响像素的段（APP0~APP15 与注释）。
// 算 PixelFingerprint 时要排除它们 —— 加密区只盖住这些段时，
// 加密长度猜偏也只是 Exif 有出入，画面一模一样。
func isMetadata(m byte) bool {
	return (m >= 0xE0 && m <= 0xEF) || m == 0xFE
}

// ProbeJPEG 扫描 JPEG 的段结构，确认解码所必需的段齐全：
// SOI + DQT + 霍夫曼表 + SOF + SOS + EOI。返回 nil 表示这堆字节不是一张能解码的 JPEG。
//
// 旧代码只看「开头是不是 FFD8、结尾有没有 FFD9」，于是 SOI+DHT+SOS 这种缺了量化表
// 和帧头的残片也能骗过检查，上传上去就是一张谁都打不开的图。
func ProbeJPEG(data []byte) *JpegInfo {
	n := len(data)
	if n < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return nil
	}

	i := 2
	var (
		sofW, sofH, sofComp int
		sofProgressive      bool
		haveSOF             bool
		seenHuffman         bool          // DHT，或算术编码的 DAC
		quantDefined        [4]bool       // 已定义的量化表，按表号 Tq（0..3）
		compQuant           map[byte]byte // 帧头各分量 Ci -> 它引用的量化表号 Tq
		quantTables         [][]byte
		pixelParts          [][]byte
	)

	for i < n-1 {
		if data[i] != 0xFF {
			return nil
		}
		markerStart := i
		// 标记前允许多个 FF 填充
		for i < n && data[i] == 0xFF {
			i++
		}
		if i >= n {
			return nil
		}

		marker := data[i]
		i++

		if marker == 0xD9 { // 还没到 SOS 就 EOI，说明没有图像数据
			return nil
		}
		if isStandalone(marker) {
			continue
		}

		if i+1 >= n {
			return nil
		}
		segLen := int(data[i])<<8 | int(data[i+1])
		// 长度字段把自己算在内，且不能越界 —— 这一条能挡掉大量「解错了」的候选
		if segLen < 2 || i+segLen > n {
			return nil
		}
		payload := data[i+2 : i+segLen]

		switch {
		case marker == 0xDB:
			for _, table := range parseDQT(payload) {
				if table.id > 3 {
					return nil // Tq 只有 0..3（T.81 B.2.4.1），Go 的解码器同样拒
				}
				quantDefined[table.id] = true
				if table.values != nil {
					quantTables = append(quantTables, table.values)
				}
			}
		case marker == 0xC4 || marker == 0xCC:
			seenHuffman = true
		case isSOF(marker):
			if len(payload) < 6 {
				return nil
			}
			precision := payload[0]
			h := int(payload[1])<<8 | int(payload[2])
			w := int(payload[3])<<8 | int(payload[4])
			comp := int(payload[5])
			if (precision != 8 && precision != 12 && precision != 16) || w == 0 || h == 0 || comp == 0 {
				return nil
			}
			// 分量表：每个分量 3 字节（Ci, Hi/Vi, Tqi），记下各分量引用哪张量化表
			if len(payload) < 6+3*comp {
				return nil
			}
			compQuant = make(map[byte]byte, comp)
			for c := range comp {
				tq := payload[6+3*c+2]
				if tq > 3 {
					return nil
				}
				compQuant[payload[6+3*c]] = tq
			}
			sofW, sofH, sofComp = w, h, comp
			sofProgressive = isProgressiveSOF(marker)
			haveSOF = true
		case marker == 0xDA:
			// SOS 之后是熵编码数据，不再逐段扫描
			if !haveSOF || !seenHuffman {
				return nil
			}
			// 这趟扫描里每个分量引用的量化表都必须真的定义过（T.81 B.2.4.1）——
			// 「出现过 DQT 段」不算数。缺表的图 libjpeg / Pillow 直接拒收，
			// 而 Go 的 image/jpeg **不查这一条**：没定义的表按全零参与反量化，
			// 那个分量整片变成平灰、解码器却报成功。所以这里得自己拦，
			// 指望不上后面的真解码器。
			//
			// 不是纸上谈兵：混淆图的加密边界恰好落在首个 DQT 标记之后时
			// （线上 2026-09-11 那张，JFIF + 78 字节 Exif，边界 100），少解一字节的候选
			// 把 FF DB 留成 FF EB —— 一个段长与 DQT 完全相同的 APP11，把亮度量化表
			// 整段吞进元数据。它段结构自洽、只剩更平滑的色度表所以平滑度反而更优、
			// Go 解码器又放行，三道关一道都拦不住，线上就传上去一张亮度全灰的图。
			if !scanQuantTablesDefined(payload, compQuant, quantDefined) {
				return nil
			}
			// 要求 SOS 之后能找到 EOI，但不强求它正好落在末尾：
			// 真实世界的 JPEG 后面常跟着填充字节或尾巴，那不影响图片本身可用。
			if !bytes.Contains(data[i+segLen:], []byte{0xFF, 0xD9}) {
				return nil
			}
			// SOS 段连同后面的熵数据，全都算进画面指纹
			pixelParts = append(pixelParts, data[markerStart:])

			return &JpegInfo{
				Width:            sofW,
				Height:           sofH,
				Progressive:      sofProgressive,
				Components:       sofComp,
				QuantTables:      quantTables,
				PixelFingerprint: fingerprint(pixelParts),
			}
		}

		if !isMetadata(marker) {
			pixelParts = append(pixelParts, data[markerStart:i+segLen])
		}

		i += segLen
	}

	return nil
}

// fingerprint 把各像素段喂给 sha1：先写段长（锁住结构），再写内容，
// 内容总共只写前 MaxObfuscatedPrefix 字节。
//
// 两处刻意为之，都是被 DeobfuscateXOR 的开销逼出来的 —— 它每个**通过结构校验**的
// 候选都要算一次指纹，线上那张 2.2MB 的图有 551 个候选：
//
//  1. 流式写，不先 bytes.Join 拼成一整份。拼一次就是一份整图，551 份就是 1.2GB 白搭的缓冲。
//  2. 内容截断到 MaxObfuscatedPrefix。指纹唯一的用途是在**同一份输入的各个还原候选**
//     之间做相等比较，而那些候选共享 [MaxObfuscatedPrefix, end) 那一段（那里从来没被
//     异或过）—— 哈希它一点分辨力都不增加，只是按文件大小白烧 CPU。截断前后
//     那 551 个候选的指纹分布完全一样（都只有 1 种），耗时却从 377ms 掉到几毫秒。
//     段长照写，是为了不让「结构不同但前 4096 字节内容凑巧相同」的两个候选撞在一起。
//
// ⚠️ 因此它**不是**「两张图是不是同一张」的通用判据。别拿它去做别的判断。
func fingerprint(parts [][]byte) [20]byte {
	h := sha1.New()
	var lenBuf [8]byte
	budget := MaxObfuscatedPrefix
	for _, p := range parts {
		binary.BigEndian.PutUint64(lenBuf[:], uint64(len(p)))
		h.Write(lenBuf[:])
		if budget > 0 {
			h.Write(p[:min(budget, len(p))])
			budget -= len(p)
		}
	}

	var out [20]byte
	copy(out[:], h.Sum(nil))

	return out
}

// scanQuantTablesDefined 检查 SOS 段列出的每个分量引用的量化表是否都已定义。
// sos 是 SOS 的载荷：Ns(1) + Ns × (Cs, Td/Ta) + Ss/Se/Ah-Al(3)。
func scanQuantTablesDefined(sos []byte, compQuant map[byte]byte, defined [4]bool) bool {
	if len(sos) < 1 {
		return false
	}
	ns := int(sos[0])
	if ns < 1 || ns > 4 || len(sos) < 1+2*ns {
		return false
	}
	for k := range ns {
		tq, ok := compQuant[sos[1+2*k]]
		if !ok || !defined[tq] {
			return false // 扫描引用了帧头没有的分量，或分量引用的量化表没定义
		}
	}

	return true
}

// quantTable 是 DQT 段里的一张表：表号 + 表值。只有 8 位精度的表才带值
// （平滑度打分只用 8 位表），16 位的 values 为 nil，但表号照样算「已定义」。
type quantTable struct {
	id     byte
	values []byte
}

// parseDQT 从 DQT 段里取出各张量化表。
func parseDQT(payload []byte) []quantTable {
	var tables []quantTable
	p := 0
	for p < len(payload) {
		precision := payload[p] >> 4 // 0=8位, 1=16位
		id := payload[p] & 0x0F
		p++
		size := 64
		if precision != 0 {
			size = 128
		}
		if p+size > len(payload) {
			break
		}
		table := quantTable{id: id}
		if precision == 0 {
			table.values = payload[p : p+size]
		}
		tables = append(tables, table)
		p += size
	}

	return tables
}

// quantRoughness 是量化表的「毛刺程度」：相邻两项差值的平均绝对值。
//
// 真实量化表是一条平滑递增的曲线（典型值 8,8,8,9,10,13,...），而残留密文或被过度解密
// 的字节接近随机，跳变会大一个数量级。定位混淆前缀长度时，光靠段结构分不出来 ——
// 因为解密长度偏差几十字节时，坏掉的只是表内数据，段结构照样自洽。这个指标才能分出来。
//
// 没有 8 位表可比时返回 +Inf。这个取值本身有意义：歧义护栏的绝对裕度就是为了堵住
// inf 这一端（相对裕度在 inf 上会退化成「阈值等于自身」，护栏永远不触发）。
func quantRoughness(tables [][]byte) float64 {
	total, count := 0, 0
	for _, table := range tables {
		for i := 1; i < len(table); i++ {
			d := int(table[i]) - int(table[i-1])
			if d < 0 {
				d = -d
			}
			total += d
			count++
		}
	}
	if count == 0 {
		return math.Inf(1)
	}

	return float64(total) / float64(count)
}

// prefixEntropy 是头部的香农熵，用作平滑度分不出高下时的次级判据。
//
// 加密边界如果落在 APPn 这类元数据段里，各个候选解出来的量化表是同一张、平滑度完全并列，
// 这时靠它来分：没解干净的那截残留密文接近随机（熵高），完整解开的头部全是结构化字节（熵低）。
func prefixEntropy(data []byte, window int) float64 {
	chunk := data[:min(len(data), window)]
	if len(chunk) == 0 {
		return 0
	}
	var counts [256]int
	for _, b := range chunk {
		counts[b]++
	}
	total := float64(len(chunk))
	entropy := 0.0
	for _, c := range counts {
		if c == 0 {
			continue
		}
		p := float64(c) / total
		entropy -= p * math.Log2(p)
	}

	return entropy
}
