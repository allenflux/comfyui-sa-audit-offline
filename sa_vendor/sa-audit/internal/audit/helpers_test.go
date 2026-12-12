package audit

import "time"

// goldDate 原先定义在 prompt_test.go，随提示词纯逻辑一起搬进了 plan 包。
// 门面这边的编排测试（pipeline_test、逐字节测试）仍需要一个钉死的日期，
// 值与 plan 侧金标日期保持一致：提示词正文里印的「当前日期」两边不同就恒不相等。
var goldDate = time.Date(2026, 9, 22, 0, 0, 0, 0, time.UTC)

// truncate 原是 engine.go 里的小工具，随引擎搬进 plan（不导出）后门面这边取不到；
// pipeline_test 只拿它把断言里的 data URI 截短，故在测试侧留一份等价实现。
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}

	return s[:n] + "…"
}
