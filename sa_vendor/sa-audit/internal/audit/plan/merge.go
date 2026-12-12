package plan

import "strings"

// 本文件是旧版 `结果信息合并` 节点的等价实现。

// Verdict 是一次审核的最终结论，字段与对外响应的 data.outputs 一一对应。
type Verdict struct {
	Approved     bool     `json:"approved"`
	Message      string   `json:"message"`
	Error        int      `json:"error"`
	ErrorMessage string   `json:"error_message"`
	Reasons      []string `json:"reasons"`

	// Labels 是两路命中项的并集，去重、保持出现顺序。
	//
	// ⚠️ 它是旧版**没有**的字段：旧版把模型自报的 types 收下就丢了，
	// 业务方只拿得到一句话术。加它不影响 approved/message/reasons 的逐字一致，
	// 只是多回一个键——JSON 多一个键不会打碎任何按契约解析的调用方。
	Labels []string `json:"labels,omitempty"`
}

// MergeInput 是归并两条审核路需要的东西。
//
// Video / ImageText 为 nil 表示那条路**没跑**（没传视频、或没传图文）。
// nil 与「跑了并且通过了」在归并里是两回事：前者不进 reasons，
// 也不参与 error 的计算。
type MergeInput struct {
	Video     *BranchResult
	ImageText *BranchResult

	// HasPermission 为 false 时直接短路成一条权限错误，两条路的结论全部丢弃。
	HasPermission bool
	// User 只用来拼那句权限错误的话术。
	User string
	// Summary 是 Checks.Summary()，缀在 message 尾巴的括号里。
	Summary string
}

// Merge 把两条路的结论合成一个。
//
// ⚠️ 两处顺序照抄旧版，改了就与旧版不逐字相同：
//
//  1. **视频路在前、图文路在后**。reasons 是按这个顺序排的
//     （旧版 `结果信息合并` 的入参 message 接的是视频路、message2 接的是图文路）。
//  2. reasons 收的是**两条路各自的 message，不论通过与否**。所以通过时 reasons
//     不是 ["审核通过"] 而是各路的原话。对外文档里那个 ["审核通过"] 的例子
//     与旧版对不上，别照着文档改这里。
func Merge(in MergeInput) Verdict {
	if !in.HasPermission {
		msg := "用户无权限访问此服务"
		if in.User != "" {
			msg = "用户 " + in.User + " 无权限访问此服务"
		}

		return Verdict{
			Approved:     false,
			Error:        1,
			ErrorMessage: msg,
			Message:      "审核失败：" + msg,
			Reasons:      []string{msg},
		}
	}

	var reasons []string

	for _, b := range []*BranchResult{in.Video, in.ImageText} {
		if b != nil && b.Message != "" {
			reasons = append(reasons, b.Message)
		}
	}

	labels := mergeLabels(in.Video, in.ImageText)

	// valid 的定义里「没跑」算通过。这不是宽松，是「这条路本来就不该有结论」——
	// 只传了图的请求不该因为视频路没跑而被拒。
	valid := func(b *BranchResult) bool { return b == nil || (b.Approved && b.Error == 0) }

	if valid(in.Video) && valid(in.ImageText) {
		return Verdict{
			Approved: true,
			Message:  withSummary("审核没问题", in.Summary),
			Reasons:  reasons,
			Labels:   labels,
		}
	}

	var failMsgs, errMsgs []string

	for _, b := range []*BranchResult{in.Video, in.ImageText} {
		if b == nil || valid(b) {
			continue
		}

		if !b.Approved {
			failMsgs = append(failMsgs, b.Message)
		}

		if b.Error != 0 {
			errMsgs = append(errMsgs, b.ErrorMessage)
		}
	}

	// ⚠️ 判据是「有没有失败的路」而不是「拼出来的串空不空」。
	// 旧版是 "；".join(...) if fail_msgs else "审核不通过" —— fail_msgs 里装着一个
	// 空 message 时它**非空**，于是走 join 得到空串，最终 message 只剩一个括号。
	// 看着像 bug（确实是），但改成回落「审核不通过」就与旧版不一致了。
	finalMessage := "审核不通过"
	if len(failMsgs) > 0 {
		finalMessage = joinNonEmpty(failMsgs)
	}

	// error 只在**真的有执行错误**时才是 1。内容不通过是一次成功的审核，
	// error 恒 0——业务方按 error 判成败，把内容拒绝算成 error 会引来无意义的重试。
	errCode := 0
	if branchErr(in.Video) || branchErr(in.ImageText) {
		errCode = 1
	}

	return Verdict{
		Approved:     false,
		Error:        errCode,
		ErrorMessage: joinNonEmpty(errMsgs),
		Message:      withSummary(finalMessage, in.Summary),
		Reasons:      reasons,
		Labels:       labels,
	}
}

// mergeLabels 取两路命中项的并集，去重且保持出现顺序（视频路在前，同 reasons）。
func mergeLabels(branches ...*BranchResult) []string {
	seen := make(map[string]struct{})

	var out []string

	for _, b := range branches {
		if b == nil {
			continue
		}

		for _, t := range b.Types {
			if t == "" {
				continue
			}

			if _, dup := seen[t]; dup {
				continue
			}

			seen[t] = struct{}{}
			out = append(out, t)
		}
	}

	return out
}

func branchErr(b *BranchResult) bool { return b != nil && b.Error != 0 }

// withSummary 把「执行审核项：…」缀在括号里。summary 为空就不缀——
// 但正常路径上它永远非空（Checks.Summary() 恒印），空只会出现在测试里。
func withSummary(msg, summary string) string {
	if summary == "" {
		return msg
	}

	return msg + "（" + summary + "）"
}

// joinNonEmpty 用「；」连接非空项。旧版是 "；".join([m for m in msgs if m])，
// 即空串会被滤掉而不是留出一个空段。
func joinNonEmpty(msgs []string) string {
	out := make([]string, 0, len(msgs))

	for _, m := range msgs {
		if m != "" {
			out = append(out, m)
		}
	}

	return strings.Join(out, "；")
}
