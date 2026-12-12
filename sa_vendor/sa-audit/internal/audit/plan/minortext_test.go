package plan

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// testdata/minortext_gold.json 里的期望值**不是人推出来的，是旧版实现跑出来的**。
// 不手写期望值，是因为这段预筛里至少有四条规则的实际行为与直觉相反：
//
//   - 「画面里有小孩在哭」命中不了「小孩」——「有…小孩」被生育/家庭那条规则吃掉了。
//     这是旧版的**误放行**，本包保持一致；要改得单独立项并量影响。
//   - 「幼儿园老师的女儿八岁」两项都空：「幼儿园」被职业词连坐剔掉，
//     「八岁」的前一个字是「儿」（汉字且不在白名单）被当成人名跳过。
//   - 「差三年满十八岁」不算命中：差值那条只认阿拉伯数字。
//   - 「小学生放学了」会同时命中「小学生」和「小学」——清单里两个词互为子串，
//     不去重。
func TestScanMinorTextMatchesLegacy(t *testing.T) {
	raw, err := os.ReadFile("testdata/minortext_gold.json")
	if err != nil {
		t.Fatalf("读金标用例: %v", err)
	}

	var cases []struct {
		Text string   `json:"text"`
		Age  int      `json:"age"`
		Word []string `json:"words"`
		Ages []int    `json:"ages"`
	}

	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("解析金标用例: %v", err)
	}

	if len(cases) == 0 {
		t.Fatal("金标用例为空——生成脚本没跑或跑空了")
	}

	for _, c := range cases {
		got := ScanMinorText(c.Text, c.Age)

		// nil 与空切片在这里等价：Python 回的是空 list，Go 回 nil，
		// 两者对调用方（拼提示词）没有区别，不值得为它在实现里塞一次分配。
		if !sameStrings(got.Words, c.Word) {
			t.Errorf("文本 %q（age_limit=%d）清单词：得到 %v，旧版是 %v", c.Text, c.Age, got.Words, c.Word)
		}

		if !sameInts(got.Ages, c.Ages) {
			t.Errorf("文本 %q（age_limit=%d）数字年龄：得到 %v，旧版是 %v", c.Text, c.Age, got.Ages, c.Ages)
		}
	}
}

// Found 的语义是「文本能不能作为 A 的证据」，它决定提示词末尾印哪一段，
// 所以单独断一次：只要两个列表有一个非空就该是 true。
func TestMinorTextEvidenceFound(t *testing.T) {
	cases := []struct {
		name string
		e    MinorTextEvidence
		want bool
	}{
		{"两空", MinorTextEvidence{}, false},
		{"只有清单词", MinorTextEvidence{Words: []string{"儿童"}}, true},
		{"只有数字年龄", MinorTextEvidence{Ages: []int{8}}, true},
		{"都有", MinorTextEvidence{Words: []string{"儿童"}, Ages: []int{8}}, true},
	}

	for _, c := range cases {
		if got := c.e.Found(); got != c.want {
			t.Errorf("%s：得到 %v，想要 %v", c.name, got, c.want)
		}
	}
}

// cn2int 只认「十」一个位。写这条测试是因为「加上百/千看起来只是几行」——
// 加了之后「一千零八岁」会被算成有效年龄，而旧版算不出来、直接放行。
func TestCN2IntOnlyHandlesTens(t *testing.T) {
	cases := []struct {
		in   string
		want int
		ok   bool
	}{
		{"八", 8, true},
		{"两", 2, true},
		{"十", 10, true},
		{"十二", 12, true},
		{"二十", 20, true},
		{"二十三", 23, true},
		{"零", 0, true},
		{"八八", 0, false},
		{"一千", 0, false},
		{"", 0, false},
	}

	for _, c := range cases {
		got, ok := cn2int(c.in)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("cn2int(%q)：得到 (%d,%v)，想要 (%d,%v)", c.in, got, ok, c.want, c.ok)
		}
	}
}

func sameStrings(a, b []string) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}

	return reflect.DeepEqual(a, b)
}

func sameInts(a, b []int) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}

	return reflect.DeepEqual(a, b)
}
