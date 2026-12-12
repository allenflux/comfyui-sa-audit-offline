package plan

import (
	"encoding/json"
	"net/url"
	"path"
	"strings"
)

// 本文件是旧版 `提取信息` 节点里「把业务方送来的松散 JSON 收成确定形状」那一段。
// checks 的归一化不在这里，在 checks.go。

// Request 是一次审核请求，字段名对齐对外契约里的 query 对象。
type Request struct {
	Text   string
	Images []string
	Video  string
	Checks map[string]any

	// CallbackURL 是审核完成后要回调的地址，调用方自带，只对异步生效。
	// ⚠️ 这是一个**出站到调用方给定 URL** 的动作，SSRF 面在这里，
	// 真正的防护在异步那半的投递器里，不在本包。
	CallbackURL string

	// RequestID 是调用方自己的幂等/追踪标识，原样回带。
	RequestID string
}

// ⚠️ 2026-09-23 去掉了 channel 与 user 两个字段。
//
// 它们是旧版链路的遗留：channel 由网关按凭据注入用来选渠道规则，
// user 拿去查白名单。现在只有一个调用方，两个字段恒定同一个值，留着只会让留痕多两列永远相同的数据、
// 让调用方以为填了能改变什么。
//
// 要再加回来得先回答「谁来填、填错了怎么发现」——前一版就是因为没有答案，
// 填错时按缺省渠道静默处理，这一侧看不出异常。

// ParseRequest 把请求体里的 query 对象收成 Request。
//
// ⚠️ 要能吃**任意层嵌套的 query**。旧版那段是 `while "query" in data`，不是写着玩的：
// 网关重建请求体时会包一层 {"inputs": {"query": {...}}}，而有的调用方自己又包了一层
// {"query": {"query": {...}}}。少剥一层的后果是所有字段都取不到、
// 变成一次「无内容需要审核，默认通过」——静默放行，没有任何报错。
func ParseRequest(raw map[string]any) Request {
	data := raw

	for {
		inner, ok := data["query"].(map[string]any)
		if !ok {
			break
		}

		data = inner
	}

	req := Request{
		Text:   strings.TrimSpace(asString(data["text"])),
		Images: parseImages(data["images"]),
		Video:  parseVideo(data["video"]),

		// 两个字段各有两种拼法，新名在前、旧名兜底：
		//   callback_url ← notice_url   request_id ← requestId
		// 新契约只写新名（蛇形、与其余字段一致）；旧名是旧版的拼法，
		// 留着是因为已经有调用方在用——删掉它们不会报错，只会让回调**静默不发**
		// 以及对账标识**静默丢失**，两样都要到出问题很久以后才有人发现。
		CallbackURL: firstNonEmpty(asString(data["callback_url"]), asString(data["notice_url"])),
		RequestID:   firstNonEmpty(asString(data["request_id"]), asString(data["requestId"])),
	}

	if c, ok := data["checks"].(map[string]any); ok {
		req.Checks = c
	}

	return req
}

// parseImages 把 images 收成 URL 数组。
//
// 三种形状都要吃，都是真实出现过的：字符串数组、{"url": …} 对象数组、
// 以及**整个数组被序列化成一个字符串**（某些调用方把 JSON 当查询串传）。
func parseImages(v any) []string {
	switch t := v.(type) {
	case []any:
		return collectImageURLs(t)
	case string:
		var arr []any
		if err := json.Unmarshal([]byte(t), &arr); err != nil {
			return nil
		}

		return collectImageURLs(arr)
	}

	return nil
}

func collectImageURLs(arr []any) []string {
	out := make([]string, 0, len(arr))

	for _, it := range arr {
		switch v := it.(type) {
		case string:
			out = append(out, v)
		case map[string]any:
			if u, ok := v["url"].(string); ok {
				out = append(out, u)
			}
		}
	}

	if len(out) == 0 {
		return nil
	}

	return out
}

// parseVideo 收视频地址。传数组时取第一个——旧版就是这么兜的，
// 而且确实有调用方按 images 的形状传 video。
func parseVideo(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		if len(t) > 0 {
			if s, ok := t[0].(string); ok {
				return s
			}
		}
	}

	return ""
}

// ⚠️ **旧版有两套后缀集，不是一套。** 这一点很容易被当成重复而合并掉：
//
//	convertExtensions（14 项）—— 旧版 `图文信息` 的 check_images_have_extension，
//	  决定这一批图**要不要**走还原转换；
//	feedExtensions（8 项）—— 旧版 `汇总图片` 的 is_image_url，
//	  决定还原/合并之后**哪些能喂给模型**。
//
// 差的 6 项（avif/heic/heif/tiff/tif/jfif）造成一个真实分叉：一张 .avif 原图，
// 旧版认为「带后缀」→ 跳过转换 → 到了汇总那步又被 8 项过滤丢掉 → 模型收到 0 张图；
// 合成一套的话 Go 会把它送进模型 → 1 张。有图没图会翻转 minor 的下发与裁决。
//
// 所以两套都留着，各用各的。也别去「修」这个不对称——它是旧版行为，
// 改之前要先量影响。
var convertExtensions = map[string]struct{}{
	".jpg": {}, ".jpeg": {}, ".png": {}, ".gif": {}, ".bmp": {}, ".webp": {},
	".svg": {}, ".ico": {}, ".tiff": {}, ".tif": {}, ".heic": {}, ".heif": {},
	".avif": {}, ".jfif": {},
}

var feedExtensions = map[string]struct{}{
	".jpg": {}, ".jpeg": {}, ".png": {}, ".gif": {},
	".webp": {}, ".bmp": {}, ".svg": {}, ".ico": {},
}

// HasImageExtension 复刻旧版 check_images_have_extension：
// **任意一张**图的 URL 带图片后缀就算 true。
//
// ⚠️ 是「任意一张」不是「每一张」。后果是：一批图里只要有一张带 .jpg，
// 另外几张不带后缀的就**不会**走还原转换，会被直接丢弃（见 MergeImageLists）。
// 这是旧版行为，照抄；要改得先量影响。
func HasImageExtension(images []string) bool {
	for _, u := range images {
		if hasExt(u, convertExtensions) {
			return true
		}
	}

	return false
}

// MergeImageLists 复刻旧版 `汇总图片`：转换产物在前、原图在后，
// 且两边都只留「URL 带图片后缀」的。
//
// 于是「没带后缀又没被转换」的图会被静默丢掉。看着像 bug，但它同时是
// 一道护栏：喂给模型的地址必须是我们认得出的图片，否则模型那侧会去拉一个
// 不知道是什么的东西。
//
// 还原产物在 sa-audit 里是 data URL（不再传对象存储），没有路径可取后缀，
// 改按 MIME 推出对象存储当年会起的后缀再筛（见 dataURLExt），留下的是同一批格式。
// 只对还原产物这样认：业务方原图传 data URL 仍按原规则处理。
func MergeImageLists(converted, original []string) []string {
	out := make([]string, 0, len(converted)+len(original))

	// ⚠️ 用的是 feedExtensions（8 项）不是 convertExtensions（14 项）。
	// 两者的差别会改变模型收到几张图，见上面那段说明。
	for _, u := range converted {
		if ext, ok := dataURLExt(u); ok {
			if _, feed := feedExtensions[ext]; feed {
				out = append(out, u)
			}

			continue
		}

		if hasExt(u, feedExtensions) {
			out = append(out, u)
		}
	}

	for _, u := range original {
		if hasExt(u, feedExtensions) {
			out = append(out, u)
		}
	}

	return out
}

// mimeToExt / knownExtensions 与原先对象存储起文件名用的两张表逐字相同
// （objstore.extensionFromMIME），dataURLExt 照它推后缀。
var (
	mimeToExt = map[string]string{
		"image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif",
		"image/webp": ".webp", "image/bmp": ".bmp", "image/tiff": ".tiff",
		"image/svg+xml": ".svg", "image/x-icon": ".ico",
		"image/heic": ".heic", "image/avif": ".avif", "application/pdf": ".pdf",
	}
	knownExtensions = map[string]string{
		".jpg": ".jpg", ".jpeg": ".jpg", ".png": ".png", ".gif": ".gif",
		".webp": ".webp", ".bmp": ".bmp", ".tiff": ".tiff", ".tif": ".tif",
		".svg": ".svg", ".ico": ".ico", ".heic": ".heic", ".avif": ".avif",
		".pdf": ".pdf",
	}
)

// dataURLExt 从 data:<mime>;base64,… 推出对象存储当年会给的后缀；不是 data URL 回 false。
func dataURLExt(u string) (string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(u), "data:")
	if !ok {
		return "", false
	}

	mime := rest
	if i := strings.IndexAny(rest, ";,"); i >= 0 {
		mime = rest[:i]
	}

	mime = strings.ToLower(strings.TrimSpace(mime))
	if ext, ok := mimeToExt[mime]; ok {
		return ext, true
	}

	main, sub, found := strings.Cut(mime, "/")
	if !found || main == "" || sub == "" {
		return ".bin", true
	}

	if i := strings.LastIndex(sub, "."); i >= 0 {
		if ext, ok := knownExtensions["."+sub[i+1:]]; ok {
			return ext, true
		}
	}

	if strings.ContainsAny(sub, "./+ ") {
		return ".bin", true
	}

	return "." + sub, true
}

// dedupImageURLs 去空格、去空、按首次出现去重——与 urlconvert.dedupePreservingOrder
// 逐字等价。
//
// 把去重放在决策层，与注入的 Converter 是否去重无关（urlconvert.Service 的 ConvertBatch
// 内部也会去重，返回条数可能少于入参；再去一次是无操作）。
func dedupImageURLs(urls []string) []string {
	seen := make(map[string]struct{}, len(urls))
	out := make([]string, 0, len(urls))

	for _, u := range urls {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}

		if _, dup := seen[u]; dup {
			continue
		}

		seen[u] = struct{}{}
		out = append(out, u)
	}

	return out
}

// hasExt 判 URL 路径部分的后缀是否在给定集合里，忽略 query 与 fragment。
func hasExt(rawURL string, set map[string]struct{}) bool {
	s := strings.TrimSpace(rawURL)
	if s == "" {
		return false
	}

	// 先按裸字符串切掉 ?# 再看后缀。用 url.Parse 的话，带中文或空格的脏 URL
	// 会直接解析失败，而那些 URL 在旧版是能正常送进模型的。
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}

	if u, err := url.Parse(s); err == nil && u.Path != "" {
		s = u.Path
	}

	_, ok := set[strings.ToLower(path.Ext(s))]

	return ok
}

// firstNonEmpty 取第一个非空串，用来实现「新名优先、旧名兜底」。
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}

	return ""
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}

	return ""
}
