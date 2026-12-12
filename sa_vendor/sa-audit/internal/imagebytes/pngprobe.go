package imagebytes

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
)

// pngSignature 是 PNG 的 8 字节文件签名。
var pngSignature = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}

// pngMaxChunkLen 是 PNG 规范给块长度定的上限（2^31-1）。
// 拿它挡住「解错了的 4 字节被当成长度」——不挡的话一个 0xFFFFFFFF 就能让
// p+12+length 在 32 位上回绕，越界判断跟着失效。
const pngMaxChunkLen = 0x7FFFFFFF

// probePNG 判断这堆字节是不是一份**每个块 CRC 都对**的完整 PNG。
//
// 与 ProbeJPEG 有本质区别，别照着那边的样子改这里：
// JPEG 没有任何校验和，所以那边只能靠段结构自洽 + 量化表平滑度打分 + 歧义护栏
// 去「猜」哪个还原结果是对的；PNG 每个块自带 CRC32，对就是对，
// 不需要打分、不需要护栏、也不需要再拿真解码器把关。
//
// 逐块校验，**遇到第一个对不上的块立刻返回** —— 还原时要试几千个候选，
// 错的候选基本都在 IHDR（30 字节）就被挡掉，单次代价可以忽略。
func probePNG(data []byte) bool {
	if len(data) < len(pngSignature)+12 {
		return false
	}
	if !bytes.Equal(data[:len(pngSignature)], pngSignature) {
		return false
	}

	p := len(pngSignature)
	first := true
	for p+12 <= len(data) {
		length := int(binary.BigEndian.Uint32(data[p : p+4]))
		if length > pngMaxChunkLen || p+12+length > len(data) {
			return false
		}
		typ := data[p+4 : p+8]
		if !isPNGChunkType(typ) {
			return false
		}
		// 第一个块必须是 13 字节的 IHDR。这一条几乎不花钱，却能让绝大多数
		// 错误候选在 30 字节内出局，是整条试探循环跑得动的关键。
		if first {
			if !bytes.Equal(typ, []byte("IHDR")) || length != 13 {
				return false
			}
			first = false
		}
		// CRC 覆盖「块类型 + 块数据」，不含长度字段本身。
		want := binary.BigEndian.Uint32(data[p+8+length : p+12+length])
		if crc32.ChecksumIEEE(data[p+4:p+8+length]) != want {
			return false
		}

		p += 12 + length
		// 走到 IEND 且一路 CRC 全对 —— 证毕。
		// 后面还有尾巴不算问题：真实世界的图后面常跟着填充字节，
		// 这一点与 ProbeJPEG 对 EOI 的处理保持一致。
		if string(typ) == "IEND" {
			return true
		}
	}

	return false
}

// isPNGChunkType 判断这 4 个字节是不是合法的块类型（PNG 规范：四个 ASCII 字母，
// 大小写各自承载语义位）。
func isPNGChunkType(typ []byte) bool {
	for _, c := range typ {
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') {
			return false
		}
	}

	return true
}
