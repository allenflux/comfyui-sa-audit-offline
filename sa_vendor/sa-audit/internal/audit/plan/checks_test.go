package plan

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// 金标是旧版实现的原始输出，跑的是旧版缺省，所以 Go 侧必须用 PolicyLegacy 对照。
func TestParseChecksMatchesLegacy(t *testing.T) {
	var cases []struct {
		Name   string         `json:"name"`
		Checks map[string]any `json:"checks"`
		Want   struct {
			Minor         bool       `json:"minor"`
			AgeLimit      int        `json:"age_limit"`
			QRCode        bool       `json:"qrcode"`
			Ad            bool       `json:"ad"`
			BloodViolence bool       `json:"blood_violence"`
			Contact       bool       `json:"contact"`
			ExternalLink  bool       `json:"external_link"`
			LinkPolicy    LinkPolicy `json:"link_policy"`
		} `json:"want_checks"`
		WantSummary  string    `json:"want_summary"`
		WantWarnings []Warning `json:"want_warnings"`
	}

	raw, err := os.ReadFile("testdata/checks_gold.json")
	if err != nil {
		t.Fatalf("读 checks 金标: %v", err)
	}

	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("解析 checks 金标: %v", err)
	}

	if len(cases) == 0 {
		t.Fatal("checks 金标为空——生成脚本没跑或跑空了")
	}

	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			got := ParseChecks(c.Checks, PolicyLegacy)

			if got.Minor != c.Want.Minor || got.AgeLimit != c.Want.AgeLimit ||
				got.QRCode != c.Want.QRCode || got.Ad != c.Want.Ad ||
				got.BloodViolence != c.Want.BloodViolence || got.Contact != c.Want.Contact ||
				got.ExternalLink != c.Want.ExternalLink {
				t.Errorf("检查项不一致\n  得到 %+v\n  旧版 %+v", got, c.Want)
			}

			if got.LinkPolicy.Mode != c.Want.LinkPolicy.Mode ||
				got.LinkPolicy.Action != c.Want.LinkPolicy.Action ||
				!sameStrings(got.LinkPolicy.Whitelist, c.Want.LinkPolicy.Whitelist) ||
				!sameStrings(got.LinkPolicy.Blacklist, c.Want.LinkPolicy.Blacklist) {
				t.Errorf("外链策略不一致\n  得到 %+v\n  旧版 %+v", got.LinkPolicy, c.Want.LinkPolicy)
			}

			if s := got.Summary(); s != c.WantSummary {
				t.Errorf("审核摘要不一致\n  得到 %q\n  旧版 %q", s, c.WantSummary)
			}

			if !sameWarnings(got.Warnings, c.WantWarnings) {
				t.Errorf("warnings 不一致（含顺序）\n  得到 %+v\n  旧版 %+v", got.Warnings, c.WantWarnings)
			}
		})
	}
}

// PolicyExplicit 是本包刻意与旧版不同的地方：没显式传的项一律不查。
// 这条测试就是那个差异的定义，它和上面那条金标测试必须同时存在——
// 只留金标会让人以为「对齐旧版」是全部目标，从而把缺省改回全开。
func TestParseChecksPolicies(t *testing.T) {
	cases := []struct {
		name    string
		raw     map[string]any
		policy  DefaultPolicy
		enabled []string
	}{
		{"显式：空 checks 什么都不查", map[string]any{}, PolicyExplicit, nil},
		{"显式：只传 minor 就只查 minor", map[string]any{"minor": true}, PolicyExplicit, []string{"minor"}},
		{"旧版：空 checks 也查四项", map[string]any{}, PolicyLegacy,
			[]string{"qrcode", "ad", "blood_violence", "contact"}},
		{"旧版：只传 minor 实际跑五项", map[string]any{"minor": true}, PolicyLegacy,
			[]string{"minor", "qrcode", "ad", "blood_violence", "contact"}},
		// 这条盯的是 defaultedBool：legacy 下显式传 false 必须关得掉。
		// 写成 `toBool(raw[k]) || on` 的话这里会挂——那不是「缺省开」而是「关不掉」。
		{"旧版：显式 false 要关得掉", map[string]any{"qrcode": false}, PolicyLegacy,
			[]string{"ad", "blood_violence", "contact"}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ParseChecks(c.raw, c.policy).Enabled(); !sameStrings(got, c.enabled) {
				t.Errorf("得到 %v，想要 %v", got, c.enabled)
			}
		})
	}
}

// Python 的 round 在半数点上进位到偶数，Go 的「+0.5 取整」不是。
// age_limit 差一岁就是一批边界样本判定不同，所以单独钉一下。
func TestClampAgeLimitRoundsLikePython(t *testing.T) {
	cases := []struct {
		in   any
		want int
	}{
		{nil, 18},
		{true, 18},  // bool 当没传
		{14, 14},    //
		{14.6, 15},  // round(14.6)=15
		{14.5, 14},  // round(14.5)=14 ← 进位到偶数
		{15.5, 16},  // round(15.5)=16 ← 同样是偶数
		{3, 10},     // 夹到下界
		{99, 25},    // 夹到上界
		{"16", 16},  // 字符串数字
		{"abc", 18}, // 解不出来回缺省
	}

	for _, c := range cases {
		if got := clampAgeLimit(c.in); got != c.want {
			t.Errorf("clampAgeLimit(%v)：得到 %d，想要 %d", c.in, got, c.want)
		}
	}
}

func sameWarnings(a, b []Warning) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}

	return reflect.DeepEqual(a, b)
}
