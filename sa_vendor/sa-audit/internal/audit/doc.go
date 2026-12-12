// Package audit 是内容审核能力的本体：文本 / 图片 / 视频三种输入在这里落地，
// 产出一条审核结论。HTTP 层在 internal/server，判定纯逻辑在子包 internal/audit/plan。
//
// # 一条输入会走两条路
//
// 图文与视频是**两条并行的审核路**，各自产一组 (approved, message, error, error_message)，
// 最后在 plan/merge.go 里归并：
//
//	图文路：text + images  → 下载还原图片 → 拼 v6 请求 → 视觉模型 → 程序判定
//	视频路：video          → 抽帧         → 拼 v6 请求 → 视觉模型 → 程序判定
//
// 两路都有效才算通过。
//
// # v6 判定协议
//
// 模型只按启用的审核项填事实（图中文字、人物估龄与儿童证据、是否性化、各项证据），
// 输出用 JSON Schema 约束；是否违规由程序按固定规则计算，见 plan/v6.go。
//
// # 本包不定义对外契约
//
// Verdict 那几个字段（approved / message / error / error_message / reasons）
// 是**判定层的内部形状**，不是调用方看到的 JSON。对外报文在 internal/server/view.go
// （decision 取代 approved、error 从 0|1 变成对象、reasons 换成带归属的 branches）。
// 要改对外形状改 view.go，别改 Verdict。
package audit
