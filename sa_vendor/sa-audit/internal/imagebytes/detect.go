package imagebytes

import "bytes"

// svgSearchWindow 是找 <svg 标签的搜索范围。
// <?xml 声明后面可能跟着很长的 DOCTYPE / 注释 / 样式表指令，卡太窄会把真 SVG 漏判掉。
const svgSearchWindow = 65536

// DetectMIME 通过文件魔术字节精确检测真实 MIME 类型，认不出返回空串。
//
// 这里只放手写判断，刻意不接 mimetype：本函数的返回值一旦非空，调用方的
// base64 解码 / XOR 还原 / 内嵌图扫描三条还原路径就全被跳过。交给一个
// 「两字节签名也敢下结论」的库来把这个闸，等于让它随手一个 image/wmf
// 就把一张本可还原的图判死。扩面那一步挪到还原链走完之后（见 SniffImageMIME）。
func DetectMIME(data []byte) string {
	if len(data) < 3 {
		return ""
	}

	switch {
	case bytes.HasPrefix(data, []byte{0xFF, 0xD8, 0xFF}):
		return "image/jpeg"
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	// GIF87a / GIF89a 的前四位都是 GIF8
	case bytes.HasPrefix(data, []byte("GIF8")):
		return "image/gif"
	case len(data) >= 12 && bytes.HasPrefix(data, []byte("RIFF")) &&
		bytes.Equal(data[8:12], []byte("WEBP")):
		return "image/webp"
	case bytes.HasPrefix(data, []byte("BM")):
		return "image/bmp"
	case bytes.HasPrefix(data, []byte("II*\x00")), bytes.HasPrefix(data, []byte("MM\x00*")):
		return "image/tiff"
	case bytes.HasPrefix(data, []byte{0x00, 0x00, 0x01, 0x00}):
		return "image/x-icon"
	}

	// SVG：必须真的出现 <svg 标签才算。
	// 只凭 <?xml 就判 SVG，会把上游返回的 XML 错误页（<Error>…）当成图片，
	// 而 SVG 在 LooksLikeValidImage 里是豁免位图解码校验的，等于给垃圾开了一扇后门。
	head := bytes.TrimLeft(data[:min(len(data), 1024)], " \t\r\n\v\f")
	if bytes.HasPrefix(head, []byte("<svg")) {
		return "image/svg+xml"
	}
	if bytes.HasPrefix(head, []byte("<?xml")) &&
		bytes.Contains(data[:min(len(data), svgSearchWindow)], []byte("<svg")) {
		return "image/svg+xml"
	}

	// HEIF / HEIC：ftyp 容器（前 4 字节=长度，5-8=ftyp，9-12=子类型）
	if len(data) >= 12 && bytes.Equal(data[4:8], []byte("ftyp")) {
		switch string(data[8:12]) {
		case "heic", "heix", "hevc", "hevx", "mif1":
			return "image/heic"
		case "avif":
			return "image/avif"
		}
	}

	if bytes.HasPrefix(data, []byte("%PDF")) {
		return "application/pdf"
	}

	return ""
}
