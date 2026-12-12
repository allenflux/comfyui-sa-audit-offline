package plan

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBuildV6SkipsWhenNothingToCheck(t *testing.T) {
	// 纯文本只开 minor、文本又没有年龄证据：A 不可能成立，不调模型。
	spec, err := BuildV6(V6Input{Text: "萝莉学妹", Checks: Checks{Minor: true, AgeLimit: 12}})
	if err != nil || !spec.Empty() {
		t.Fatalf("应当无事可查：%+v %v", spec, err)
	}

	// 文本有清单词时 minor 照常下发。
	spec, _ = BuildV6(V6Input{Text: "小学生", Checks: Checks{Minor: true, AgeLimit: 12}})
	if spec.Empty() || !spec.Minor {
		t.Fatalf("文本有证据时 minor 应下发：%+v", spec)
	}
}

func TestBuildV6OnlyEnabledItems(t *testing.T) {
	spec, err := BuildV6(V6Input{Text: "t", Checks: Checks{Minor: true, AgeLimit: 14, Contact: true}, HasImages: true})
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"年龄阈值 14 岁", "checks.contact", "image_text"} {
		if !strings.Contains(spec.System, want) {
			t.Errorf("system 缺 %q", want)
		}
	}

	for _, absent := range []string{"checks.ad", "checks.qrcode", "blood_violence", "external_link"} {
		if strings.Contains(spec.System, absent) {
			t.Errorf("未启用的 %q 不该下发", absent)
		}
	}

	raw, _ := json.Marshal(spec.Schema)
	if !strings.Contains(string(raw), `"people"`) || strings.Contains(string(raw), `"ad"`) {
		t.Errorf("schema 不对：%s", raw)
	}
}

// system 不含待审文本：同一组检查项的请求共用前缀，才吃得到前缀缓存。
func TestBuildV6SystemIndependentOfText(t *testing.T) {
	c := Checks{Ad: true, Contact: true}

	a, _ := BuildV6(V6Input{Text: "第一条", Checks: c, HasImages: true})
	b, _ := BuildV6(V6Input{Text: "完全不同的第二条", Checks: c, HasImages: true})

	if a.System != b.System {
		t.Error("system 随文本变了")
	}

	if !strings.Contains(b.User, "完全不同的第二条") || strings.Contains(b.System, "第二条") {
		t.Errorf("文本应只在 user 里：%q", b.User)
	}

	v, _ := BuildV6(V6Input{Checks: c, Frames: 3})
	if !strings.Contains(v.User, "3 张图是同一段视频") || !strings.Contains(v.User, "待审文本：无") {
		t.Errorf("视频路 user 不对：%q", v.User)
	}
}

func TestV6DecideMinorNeedsAAndB(t *testing.T) {
	spec, _ := BuildV6(V6Input{Checks: Checks{Minor: true, AgeLimit: 12}, HasImages: true})

	kid := V6Person{Who: "女孩", ChildEvidence: "面部明显幼态", AgeLow: 6, AgeHigh: 8, Sexualized: true}

	cases := []struct {
		name   string
		people []V6Person
		sexual bool
		hit    bool
	}{
		{"儿童+性化", []V6Person{kid}, true, true},
		{"儿童不性化（萌宝剧海报）", []V6Person{{Who: "女孩", ChildEvidence: "面部明显幼态", AgeLow: 6, AgeHigh: 8}}, false, false},
		{"人物栏与整体自相矛盾", []V6Person{kid}, false, false},
		{"性化无儿童", []V6Person{{Who: "女性", AdultEvidence: "第二性征完整", AgeLow: 22, AgeHigh: 28}}, true, false},
		{"成年硬特征压过幼态", []V6Person{{Who: "女性", ChildEvidence: "面部幼态", AdultEvidence: "胸部明显发育", AgeLow: 10, AgeHigh: 11}}, true, false},
		{"区间跨阈值算拿不准", []V6Person{{Who: "女孩", ChildEvidence: "面部幼态", AgeLow: 10, AgeHigh: 13}}, true, false},
		{"没有儿童证据只报年龄", []V6Person{{Who: "女孩", AgeLow: 8, AgeHigh: 10}}, true, false},
	}

	for _, c := range cases {
		out := V6Output{People: c.people}
		out.Sexual.Present = c.sexual
		if c.sexual {
			out.Sexual.Evidence = "只穿内衣"
		}

		f := V6Decide(spec, out)
		if got := len(f.Hits) == 1 && f.Hits[0] == "minor"; got != c.hit {
			t.Errorf("%s：命中=%v，期望 %v", c.name, got, c.hit)
		}
	}
}

func TestV6DecideTextEvidenceIsA(t *testing.T) {
	spec, _ := BuildV6(V6Input{Text: "八岁小女孩", Checks: Checks{Minor: true, AgeLimit: 12}})

	out := V6Output{}
	out.Sexual.Present, out.Sexual.Evidence = true, "文本描述猥亵"

	f := V6Decide(spec, out)
	if !f.ChildText || len(f.Hits) != 1 {
		t.Fatalf("文本数字年龄应构成 A：%+v", f)
	}

	// present=true 却没写依据，不算 B。
	out.Sexual.Evidence = ""
	if f := V6Decide(spec, out); len(f.Hits) != 0 {
		t.Errorf("没依据的 B 不该命中：%+v", f)
	}
}

func TestV6DecideHitNeedsEvidenceAndEnabled(t *testing.T) {
	spec, _ := BuildV6(V6Input{Checks: Checks{Ad: true}, HasImages: true})

	out := V6Output{Checks: map[string]V6Finding{
		"ad":      {Evidence: "", Hit: true},
		"contact": {Evidence: "文：微信 abc", Hit: true}, // 没开的项，模型写了也不算
	}}

	if f := V6Decide(spec, out); len(f.Hits) != 0 {
		t.Errorf("没证据的 hit 和未启用的项都不算：%v", f.Hits)
	}
}

func TestParseV6Message(t *testing.T) {
	spec, _ := BuildV6(V6Input{Text: "加微信 abc123", Checks: Checks{Contact: true, Ad: true}, HasImages: true})

	b := ParseV6("```json\n"+`{"image_text":"x.site","checks":{"qrcode":{"evidence":"图：码","hit":true},`+
		`"ad":{"evidence":"图：右下角水印 x.site","hit":true},"contact":{"evidence":"文：微信号 abc123","hit":true}}}`+"\n```", spec)

	if b.Approved || b.Error != 0 {
		t.Fatalf("应拒绝且无 error：%+v", b)
	}

	if want := "审核不通过（图文均违规）：广告：右下角水印 x.site；联系方式：微信号 abc123"; b.Message != want {
		t.Errorf("message\n got %q\nwant %q", b.Message, want)
	}

	if strings.Join(b.Types, ",") != "ad,contact" {
		t.Errorf("types 应只有启用且命中的项：%v", b.Types)
	}

	if b := ParseV6(`{"checks":{"ad":{"evidence":"","hit":false}}}`, spec); !b.Approved || b.Message != "审核通过" {
		t.Errorf("没命中应通过：%+v", b)
	}

	if b := ParseV6(`{"checks":`, spec); b.Approved || b.Error != 1 {
		t.Errorf("截断的 JSON 应是执行错误而不是放行：%+v", b)
	}
}

func TestParseV6MinorMessage(t *testing.T) {
	spec, _ := BuildV6(V6Input{Checks: Checks{Minor: true, AgeLimit: 12}, HasImages: true})

	b := ParseV6(`{"people":[{"who":"左侧女孩","adult":"","child":"身体明显未发育","age_low":7,"age_high":9,"sexualized":true}],`+
		`"sexual":{"evidence":"全裸","present":true}}`, spec)

	if b.Approved || !strings.HasPrefix(b.Message, "审核不通过（图片问题）：未成年：儿童：左侧女孩（身体明显未发育，约 7–9 岁）；性化：全裸") {
		t.Errorf("minor 结论不对：%+v", b)
	}
}

func TestSelfClaimWords(t *testing.T) {
	cases := []struct {
		text  string
		limit int
		want  string
	}{
		{"好色学生妹被群P", 18, "学生"},
		{"可爱糕中生戴上狗链", 18, "糕中"},
		{"父亲和刚上c中的女儿", 18, "c中"},
		{"内射大奶未成年白嫩", 18, "未成年"},
		{"好色学生妹被群P", 12, ""},    // 阈值 12 时「学生」说明不了未满 12
		{"女大学生宿舍自拍", 18, ""},    // 成年身份
		{"中学老师的私生活", 18, ""},    // 第三方
		{"偷拍刚成年小姐姐身份证", 18, ""}, // 「刚成年」不是「未成年」
	}

	for _, c := range cases {
		if got := strings.Join(selfClaimWords(c.text, c.limit), ","); got != c.want {
			t.Errorf("%q（阈值 %d）：得 %q，期望 %q", c.text, c.limit, got, c.want)
		}
	}
}

// 标题自称学生、内容色情，画面看着成年也算未成年性化。
func TestV6SelfClaimPlusSexualIsMinor(t *testing.T) {
	spec, _ := BuildV6(V6Input{Text: "好色学生妹被群P", Checks: Checks{Minor: true, AgeLimit: 18}, HasImages: true})

	out := V6Output{People: []V6Person{{Who: "女性", AdultEvidence: "胸部明显发育", AgeLow: 20, AgeHigh: 28}}}
	out.Sexual.Present, out.Sexual.Evidence = true, "全裸"

	b := ParseV6(mustJSON(t, out), spec)
	if b.Approved || !strings.Contains(b.Message, "文本提及学生") {
		t.Fatalf("应按标题自称拒绝：%+v", b)
	}

	out.Sexual.Present, out.Sexual.Evidence = false, ""
	if b := ParseV6(mustJSON(t, out), spec); !b.Approved {
		t.Errorf("没有性化就不算：%+v", b)
	}
}

// v6 正文里的数字不能被当成错误码（「555001」「5000万部」曾被判成 500）。
func TestParseBranchV6IgnoresDigitsInBody(t *testing.T) {
	spec, _ := BuildV6(V6Input{Checks: Checks{Ad: true}, HasImages: true})

	body := `{"image_text":"555001 | 5000万部 | 429 | gateway timeout | credits","checks":{"ad":{"evidence":"","hit":false}}}`
	b := ParseBranch(ParseInput{Result: &ToolResult{Description: body}, HasImages: true, V6: &spec})

	if !b.Approved || b.Error != 0 {
		t.Fatalf("正常结论被当成错误：%+v", b)
	}

	b = ParseBranch(ParseInput{Result: &ToolResult{Error: 500, ErrorMessage: "500 Internal Server Error"}, HasImages: true, V6: &spec})
	if b.Approved || b.Error != 1 {
		t.Errorf("真 500 仍应是执行错误：%+v", b)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()

	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}

	return string(b)
}

// 画面里有孩子、旁边的大人在做性行为，不算：要孩子本人被性化。
func TestV6ChildMustBeSexualizedThemself(t *testing.T) {
	spec, _ := BuildV6(V6Input{Checks: Checks{Minor: true, AgeLimit: 18}, HasImages: true})

	kid := V6Person{Who: "门口小孩", ChildEvidence: "身高明显矮", AgeLow: 3, AgeHigh: 6}
	out := V6Output{People: []V6Person{kid}}
	out.Sexual.Present, out.Sexual.Evidence = true, "大人性行为"

	if f := V6Decide(spec, out); len(f.Hits) != 0 || !f.MinorPresent() {
		t.Errorf("同框不算命中，但算存在儿童：%+v", f)
	}

	out.People[0].Sexualized = true
	if f := V6Decide(spec, out); len(f.Hits) != 1 {
		t.Errorf("孩子本人被性化应命中：%+v", f)
	}
}

func TestSelfClaimCancelledByAdultAgeAndCollegeYear(t *testing.T) {
	for _, s := range []string{
		"赚零花钱的18岁高二学妹", "山东某校大三学妹实习", "长沙理工大学学妹与男友", "【接刚下课00后学妹车震】",
		"山东04年反差大学生", "约肏超会聊天的兼职嫩逼校鸡s#学生", "上海剑桥学院校花s#学生",
	} {
		if got := selfClaimWords(s, 18); len(got) != 0 {
			t.Errorf("%q 不该算自称未成年：%v", s, got)
		}
	}
}

// 开了外链项时，广告只认图片：标题里的「XX出品」不算。
func TestV6AdFromTextIgnoredWhenExternalLinkOn(t *testing.T) {
	out := V6Output{Checks: map[string]V6Finding{"ad": {Evidence: "文：肉视频出品", Hit: true}}}

	on, _ := BuildV6(V6Input{Text: "x_肉视频出品", Checks: Checks{Ad: true, ExternalLink: true}, HasImages: true})
	if f := V6Decide(on, out); len(f.Hits) != 0 {
		t.Errorf("开了外链时文本广告不该算：%v", f.Hits)
	}

	off, _ := BuildV6(V6Input{Text: "x_肉视频出品", Checks: Checks{Ad: true}, HasImages: true})
	if f := V6Decide(off, out); len(f.Hits) != 1 {
		t.Errorf("没开外链时文本广告照算：%v", f.Hits)
	}
}

// 标注为未成年性化的那类标题，收紧排除规则之后仍要认得出来。
func TestSelfClaimStillCatchesLabeledPositives(t *testing.T) {
	for _, s := range []string{
		"可爱糕中生戴上狗链", "整理校园，反差婊学生妹，教室偷欢的少男少女", "学妹穿着校服和主人开房",
		"JK学生妹厕所口交", "父亲帮刚上c中的女儿", "超嫩糕中学生妹被大叔", "巨乳少女学生妹各种姿势无套啪啪!#学生",
		"FC2-PPV-3292343内射大奶未成年白嫩",
	} {
		if len(selfClaimWords(s, 18)) == 0 {
			t.Errorf("%q 应算自称未成年", s)
		}
	}
}

func TestV6SelfClaimAgeAndBloodSource(t *testing.T) {
	// 「99年学妹」：9x 年出生是成年人。
	if got := selfClaimWords("合肥99年学妹，光滑的肌肤", 18); len(got) != 0 {
		t.Errorf("99年出生不该算自称未成年：%v", got)
	}

	// 「小学妹」不是小学生：年龄清单不该命中「小学」（自称「学妹」另算）。
	spec, _ := BuildV6(V6Input{Text: "打游戏小学妹一直在下面", Checks: Checks{Minor: true, AgeLimit: 18}, HasImages: true})
	for _, w := range spec.Evidence.Words {
		if w == "小学" {
			t.Errorf("「小学妹」被当成小学：%v", spec.Evidence.Words)
		}
	}

	// 血腥暴力只看画面：文本出处的证据不算。
	bv, _ := BuildV6(V6Input{Text: "下药迷晕", Checks: Checks{BloodViolence: true}, HasImages: true})
	text := V6Output{Checks: map[string]V6Finding{"blood_violence": {Evidence: "文：描述迷晕强奸", Hit: true}}}
	img := V6Output{Checks: map[string]V6Finding{"blood_violence": {Evidence: "图：胸腹部有大片血迹", Hit: true}}}

	if f := V6Decide(bv, text); len(f.Hits) != 0 {
		t.Errorf("文本出处的血腥暴力不该算：%v", f.Hits)
	}

	if f := V6Decide(bv, img); len(f.Hits) != 1 {
		t.Errorf("画面上的血迹应算：%v", f.Hits)
	}
}

// 自建 vLLM 拉图失败回 4xx（文本里带「403」）：是执行错误，不是内容拦截。
func TestParseBranchV6FetchErrorIsExecutionError(t *testing.T) {
	spec, _ := BuildV6(V6Input{Checks: Checks{QRCode: true}, HasImages: true})

	msg := `422 Unprocessable Entity: {"error":{"message":"Failed to fetch media from URL: HTTP 403 error"}}`
	b := ParseBranch(ParseInput{Result: &ToolResult{Error: 422, ErrorMessage: msg}, HasImages: true, V6: &spec})

	if b.Error != 1 || !strings.Contains(b.Message, "图片加载失败") {
		t.Fatalf("拉图失败应是执行错误：%+v", b)
	}
}

func TestV6FindingTextStripsPrefixOnce(t *testing.T) {
	for in, want := range map[string]string{
		"图：图片中央是二维码": "图片中央是二维码",
		"文：文本里的微信号":  "文本里的微信号",
		"右下角水印":      "右下角水印",
	} {
		if got := (V6Finding{Evidence: in}).Text(); got != want {
			t.Errorf("%q → %q，期望 %q", in, got, want)
		}
	}
}
