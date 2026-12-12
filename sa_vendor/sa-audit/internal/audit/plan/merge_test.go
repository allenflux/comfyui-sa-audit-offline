package plan

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// 金标是旧版实现「结果合并」那一步的原始输出。
func TestMergeMatchesLegacy(t *testing.T) {
	var cases []struct {
		Name string `json:"name"`
		Args struct {
			// 不带后缀的是**视频路**，带 2 的是图文路——旧版入参就是这么接的。
			// 指针是为了表达 Python 的 None（那条路没跑）。
			Approved      *bool   `json:"approved"`
			Message       string  `json:"message"`
			Error         *int    `json:"error"`
			ErrorMessage  *string `json:"error_message"`
			Approved2     *bool   `json:"approved2"`
			Message2      string  `json:"message2"`
			Error2        *int    `json:"error2"`
			ErrorMessage2 *string `json:"error_message2"`
			HasPermission bool    `json:"has_permission"`
			User          string  `json:"user"`
			AuditSummary  string  `json:"audit_summary"`
		} `json:"args"`
		Want Verdict `json:"want"`
	}

	raw, err := os.ReadFile("testdata/merge_gold.json")
	if err != nil {
		t.Fatalf("读归并金标: %v", err)
	}

	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("解析归并金标: %v", err)
	}

	if len(cases) == 0 {
		t.Fatal("归并金标为空——生成脚本没跑或跑空了")
	}

	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			got := Merge(MergeInput{
				Video:         branch(c.Args.Approved, c.Args.Message, c.Args.Error, c.Args.ErrorMessage),
				ImageText:     branch(c.Args.Approved2, c.Args.Message2, c.Args.Error2, c.Args.ErrorMessage2),
				HasPermission: c.Args.HasPermission,
				User:          c.Args.User,
				Summary:       c.Args.AuditSummary,
			})

			if got.Approved != c.Want.Approved || got.Error != c.Want.Error ||
				got.Message != c.Want.Message || got.ErrorMessage != c.Want.ErrorMessage ||
				!sameStrings(got.Reasons, c.Want.Reasons) {
				t.Errorf("与旧版不一致\n  得到 %+v\n  旧版 %+v", got, c.Want)
			}
		})
	}
}

// 通过时 reasons 不是 ["审核通过"]，而是两条路各自的 message。
// 单独断一次是因为对外文档写的恰好是前者——照文档改这里会静默改掉旧版行为。
func TestMergeReasonsAreBranchMessagesNotLiteral(t *testing.T) {
	got := Merge(MergeInput{
		Video:         &BranchResult{Approved: true, Message: "审核通过：合规，估计年龄 25-32 岁"},
		ImageText:     &BranchResult{Approved: true, Message: "审核通过"},
		HasPermission: true,
	})

	want := []string{"审核通过：合规，估计年龄 25-32 岁", "审核通过"}
	if !reflect.DeepEqual(got.Reasons, want) {
		t.Errorf("reasons 得到 %v，想要 %v（视频路在前）", got.Reasons, want)
	}
}

// 「没跑」的那条路不能把请求拖垮：只传图的请求，视频路是 nil，应当照常通过。
func TestMergeNilBranchCountsAsValid(t *testing.T) {
	got := Merge(MergeInput{
		ImageText:     &BranchResult{Approved: true, Message: "审核通过"},
		HasPermission: true,
	})

	if !got.Approved || got.Error != 0 || len(got.Reasons) != 1 {
		t.Errorf("只跑图文路却没通过：%+v", got)
	}
}

func branch(approved *bool, message string, errCode *int, errMsg *string) *BranchResult {
	if approved == nil {
		return nil
	}

	b := &BranchResult{Approved: *approved, Message: message}
	if errCode != nil {
		b.Error = *errCode
	}

	if errMsg != nil {
		b.ErrorMessage = *errMsg
	}

	return b
}
