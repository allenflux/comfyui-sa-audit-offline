package imagebytes

import (
	"bytes"
	"sort"
)

// embeddedSignatures 是「垃圾头后面跟着一张完整图」时用来定位起点的魔术字节。
var embeddedSignatures = [][]byte{
	{0xFF, 0xD8, 0xFF},          // JPEG（标准 3 字节 SOI）
	[]byte("\x89PNG\r\n\x1a\n"), // PNG
	[]byte("GIF8"),              // GIF
	[]byte("RIFF"),              // WebP（需额外校验第 8~12 字节是 WEBP）
	// ⚠️ BM 只有 2 字节，是这张表里最弱的签名，且**刻意不加内容校验** ——
	// 与旧版 Python 实现的 magic_patterns 逐条对齐（那边同样只有 (b'BM', b'BM')）。
	//
	// 已知代价：垃圾头里偶然出现 0x42 0x4D 时（96 字节随机前缀约 0.14% 概率），
	// 它会以更早的偏移胜出，把后面那张真图遮蔽掉 —— 而本函数只取最早候选，
	// DetectMIME 失败时**不回退**到下一个候选。
	//
	// 后果不是静默传坏图：伪 BMP 会被 NeedsTranscode → TranscodeToJPEG →
	// LooksLikeValidImage 那条链拦成 error，业务方看到的是「图片格式无法解析」，
	// 而不是一张打不开的图。这是可接受的降级。
	//
	// 想改成「加 BMP 头合理性校验」或「候选失败回退下一个」都是**行为变更**，
	// 要先在设计文档的偏离清单里登记，并连旧版 Python 实现那份一起改。
	[]byte("BM"), // BMP
}

// FindEmbeddedImage 在二进制数据中搜索内嵌的图片（前面挂了一段垃圾头、
// 后面跟着一张完整图片的情况），返回（切出来的字节, mime）。没找到返回 (nil, "")。
//
// 两层搜索策略：
//  1. 标准魔术字节（JPEG 3 字节 SOI / PNG / GIF / WebP / BMP）
//  2. JPEG 2 字节 SOI 降级（SOI 第三字节被破坏），用完整的段结构校验把关
//
// ⚠️ 这里只负责「切出一张本来就完整的图」。曾经有过第 3 层「无 SOI 回退」——
// 直接搜 DQT/SOF0/DHT 然后补 \xff\xd8 前缀，那是错的：从标记处硬切必然把它前面的
// 量化表和帧头一起丢掉，产出的 JPEG 谁都打不开，而它只验「末尾有 EOI」所以照样判成功。
// 头部被混淆的图片走 RecoverImage 还原，不要再往这里加切法。
func FindEmbeddedImage(data []byte) ([]byte, string) {
	if len(data) < 12 {
		return nil, ""
	}

	type match struct {
		offset int
		twoSOI bool
	}
	var candidates []match
	soi3 := make(map[int]struct{})

	for _, sig := range embeddedSignatures {
		for pos := 0; ; {
			idx := bytes.Index(data[pos:], sig)
			if idx < 0 {
				break
			}
			at := pos + idx
			pos = at + 1
			// 偏移 0 不算「内嵌」——那是正常图片，归 DetectMIME 管
			if at == 0 {
				continue
			}
			// WebP 额外校验：RIFF 后 8~12 字节必须是 WEBP
			if bytes.Equal(sig, []byte("RIFF")) {
				if len(data) < at+12 || !bytes.Equal(data[at+8:at+12], []byte("WEBP")) {
					continue
				}
			}
			if len(sig) == 3 && sig[0] == 0xFF && sig[1] == 0xD8 {
				soi3[at] = struct{}{}
			}
			candidates = append(candidates, match{offset: at})
		}
	}

	// ---- 第 2 层：JPEG SOI 降级搜索（2 字节 \xff\xd8）----
	//
	// ⚠️ 这一层**永远不会命中**，是可证明的死代码 —— 但刻意保留，理由见下。
	//
	// 证明：要往 candidates 里加东西，需同时满足
	//   ① data[at:at+2] == FF D8
	//   ② at ∉ soi3（即 data[at+2] != 0xFF，否则第 1 层已经收走了）
	//   ③ ProbeJPEG(data[at:]) != nil
	// 而 ProbeJPEG 的主循环第一件事就是检查 data[2] == 0xFF（不是就 return nil），
	// 所以 ③ 蕴含 data[at+2] == 0xFF，与 ② 直接矛盾。合格位置的集合是空集。
	//
	// 说白了：「SOI 第三字节被破坏」的图，ProbeJPEG 同样解析不了 ——
	// 这一层想救的那种图，它自己的把关者根本不认。
	//
	// 为什么不删掉：
	//   1. 旧版 Python 实现的 _find_embedded_image 有一模一样的死代码（probe_jpeg 同样卡 data[2]），
	//      删了两份实现就不再逐行可比，而这条链路的维护方式就是两边对照着看；
	//   2. 它是**惰性**死代码 —— 不命中就等于不存在，没有静默失败的风险；
	//   3. 那句 ProbeJPEG 把关**不是**死的：删掉它坏残片就会漏出去
	//      （TestFindEmbeddedRejectsRemnant 锁着这条）。整块留着才不会有人只删那一句。
	// 要动它，请连旧版 Python 实现那份一起动，并在设计文档的偏离清单里登记。
	for pos := 0; ; {
		idx := bytes.Index(data[pos:], []byte{0xFF, 0xD8})
		if idx < 0 {
			break
		}
		at := pos + idx
		pos = at + 1
		if at == 0 {
			continue
		}
		if _, covered := soi3[at]; covered {
			continue
		}
		// 用完整的段结构校验把关：光看「末尾有没有 EOI」挡不住残片
		if ProbeJPEG(data[at:]) == nil {
			continue
		}
		logger.Infof("[URL处理] 内嵌扫描: 2字节SOI降级匹配 | 偏移=%d", at)
		candidates = append(candidates, match{offset: at, twoSOI: true})
	}

	if len(candidates) == 0 {
		logger.Infof("[URL处理] 内嵌扫描: 未找到任何图片标记 | len=%d | head16=%x", len(data), data[:min(len(data), 16)])

		return nil, ""
	}

	// 取最早出现的匹配
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].offset < candidates[j].offset })
	best := candidates[0]
	extracted := data[best.offset:]

	mime := DetectMIME(extracted)
	if best.twoSOI && mime == "" {
		// 2 字节 SOI：DetectMIME 要 3 字节才命中，但段结构已经校验过 → 认定为 JPEG
		mime = "image/jpeg"
	}
	if mime == "" {
		logger.Infof("[URL处理] 内嵌扫描: 找到标记但验证失败 | 偏移=%d | head16=%x",
			best.offset, extracted[:min(len(extracted), 16)])

		return nil, ""
	}

	logger.Infof("[URL处理] 扫描到内嵌%s | 偏移=%d | 丢弃前%d字节混淆头", mime, best.offset, best.offset)

	return extracted, mime
}
