package plan

import (
	"embed"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"text/template"
)

// 本文件是 v6 审核协议：模型只填事实，结论由程序算。
//
//  1. 模型不下结论。让模型自己写「违规/类型」会出现「理由说不成立、结论却是违规」，
//     同一条重跑还会翻。v6 让模型按审核项填证据，是否违规由 V6Decide 按固定规则算，
//     同样的事实永远得同样的结论。
//  2. minor 拆成「人物逐个估龄」与「是否性化」两栏分开填，年龄只看画面：
//     同时判两件事时，性化语境一强，模型就会把萝莉、学妹这类词反推成年龄证据。
//     文本里的年龄证据由程序判（ScanMinorText 与 selfClaimWords），不交给模型。
//  3. 输出用 JSON Schema 约束解码（vLLM response_format），不会有解不出的正文。
//  4. 待审文本放 user 消息、system 提示词只随检查项组合变：同一组检查项的请求
//     共用一段前缀，vLLM 前缀缓存能省掉大半 prefill。
//
// 未启用的检查项连说明都不下发：实测提示词里多了水印规则，同一张图的年龄判断会变。

//go:embed prompts/v6/*.md prompts/v6/mode_desc.json
var v6FS embed.FS

var v6Tpl = template.Must(template.New("v6").ParseFS(v6FS, "prompts/v6/*.md"))

// modeDesc 是外链检测三档强度（strict / standard / loose）的说明，写进 external_link 那一节。
var modeDesc = func() map[string]string {
	raw, err := v6FS.ReadFile("prompts/v6/mode_desc.json")
	if err != nil {
		panic("提示词资产缺失 prompts/v6/mode_desc.json：" + err.Error())
	}

	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		panic("提示词资产 mode_desc.json 解析失败：" + err.Error())
	}

	return m
}()

func joinOrNone(ss []string) string {
	if len(ss) == 0 {
		return "（无）"
	}

	return strings.Join(ss, "、")
}

// V6MaxTokens 是一次输出的上限。最长的情形是 8 个人物 + 200 字图中文字 + 五项证据，
// 约 900 token；截断会让 JSON 不完整、整路回 error=1，所以留了余量。
const V6MaxTokens = 1536

// V6Input 是拼一次 v6 请求需要的输入。
type V6Input struct {
	Text   string
	Checks Checks
	// HasImages 是业务方传进来的原始图片数（不是还原后的数），见 runImageText 的说明。
	HasImages bool
	// Frames 是视频路的帧数；图文路为 0。
	Frames int
}

// V6Spec 是拼好的请求，以及解析结果时要用的上下文。
type V6Spec struct {
	System string
	User   string
	Schema map[string]any

	// 以下是判定用的上下文，不进请求。
	Checks   Checks
	Minor    bool // minor 本次是否参与判定（启用且有图或文本有证据）
	Evidence MinorTextEvidence
	// SelfClaim 是标题里「自称学生 / 未成年」的字眼，见 selfClaimWords。
	SelfClaim []string
	Items     []string // 除 minor 外参与判定的检查项，顺序同 Checks.Enabled
}

// Request 拼出这次要发给模型的请求。
func (s V6Spec) Request(images []string) AnalyzeRequest {
	return AnalyzeRequest{System: s.System, Prompt: s.User, Images: images, Schema: s.Schema, MaxTokens: V6MaxTokens}
}

// Empty 表示本次没有任何要查的项，不必调模型，直接通过。
func (s V6Spec) Empty() bool { return !s.Minor && len(s.Items) == 0 }

var v6ItemOrder = []string{"qrcode", "ad", "blood_violence", "contact", "external_link"}

// BuildV6 拼 v6 请求。
func BuildV6(in V6Input) (V6Spec, error) {
	c := in.Checks
	spec := V6Spec{Checks: c}

	if c.Minor {
		spec.Evidence = ScanMinorText(reJuniorSchoolmate.ReplaceAllString(in.Text, "$1"), c.AgeLimit)
		spec.SelfClaim = selfClaimWords(in.Text, c.AgeLimit)
		// 纯文本且文本没有年龄证据时 minor 不下发：A 不可能成立，
		// 下发了模型只会拿色情语境去猜年龄。
		spec.Minor = in.HasImages || in.Frames > 0 || spec.Evidence.Found() || len(spec.SelfClaim) > 0
	}

	on := map[string]bool{
		"qrcode": c.QRCode, "ad": c.Ad, "blood_violence": c.BloodViolence,
		"contact": c.Contact, "external_link": c.ExternalLink,
	}
	for _, name := range v6ItemOrder {
		if on[name] {
			spec.Items = append(spec.Items, name)
		}
	}

	if spec.Empty() {
		return spec, nil
	}

	var blocks []string

	add := func(name string, data any) error {
		var b strings.Builder
		if err := v6Tpl.ExecuteTemplate(&b, name, data); err != nil {
			return fmt.Errorf("渲染 v6 提示词 %s: %w", name, err)
		}

		blocks = append(blocks, b.String())

		return nil
	}

	needOCR := c.QRCode || c.Ad || c.Contact || c.ExternalLink
	if needOCR {
		if err := add("image_text.md", nil); err != nil {
			return spec, err
		}
	}

	if spec.Minor {
		if err := add("minor.md", map[string]any{"AgeLimit": c.AgeLimit}); err != nil {
			return spec, err
		}
	}

	for _, name := range spec.Items {
		var data any

		if name == "external_link" {
			lp := c.LinkPolicy

			desc, ok := modeDesc[lp.Mode]
			if !ok {
				desc = modeDesc["standard"]
			}

			data = map[string]any{
				"Mode": lp.Mode, "ModeDesc": desc,
				"Whitelist": joinOrNone(lp.Whitelist), "Blacklist": joinOrNone(lp.Blacklist),
			}
		}

		if err := add(name+".md", data); err != nil {
			return spec, err
		}
	}

	var sys, user strings.Builder
	if err := v6Tpl.ExecuteTemplate(&sys, "system.md", map[string]any{"Blocks": blocks}); err != nil {
		return spec, fmt.Errorf("渲染 v6 提示词 system.md: %w", err)
	}

	if err := v6Tpl.ExecuteTemplate(&user, "user.md", map[string]any{"Text": in.Text, "Frames": in.Frames}); err != nil {
		return spec, fmt.Errorf("渲染 v6 提示词 user.md: %w", err)
	}

	spec.System = strings.TrimSpace(sys.String())
	spec.User = strings.TrimSpace(user.String())
	spec.Schema = v6Schema(needOCR, spec.Minor, spec.Items)

	return spec, nil
}

// v6Schema 拼约束解码用的 JSON Schema。
//
// ⚠️ 属性顺序就是生成顺序：证据（evidence）排在结论（hit/present）前面，
// 让模型先写看到了什么再表态。map 序列化会按键名排序打乱顺序，所以这里用 orderedProps。
func v6Schema(ocr, minor bool, items []string) map[string]any {
	str := map[string]any{"type": "string"}
	boolean := map[string]any{"type": "boolean"}

	var top orderedProps

	if ocr {
		top = append(top, prop{"image_text", map[string]any{"type": "string", "maxLength": 200}})
	}

	if minor {
		age := map[string]any{"type": "integer", "minimum": 0, "maximum": 99}
		person := object(orderedProps{
			{"who", str}, {"adult", str}, {"child", str},
			{"age_low", age}, {"age_high", age}, {"sexualized", boolean},
		})
		top = append(top,
			prop{"people", map[string]any{"type": "array", "maxItems": 4, "items": person}},
			prop{"sexual", object(orderedProps{{"evidence", str}, {"present", boolean}})},
		)
	}

	if len(items) > 0 {
		// 出处不单开字段（每项都写一遍太费 token）：命中时 evidence 以「图：」或「文：」开头，见 Source。
		var checks orderedProps
		for _, name := range items {
			checks = append(checks, prop{name, object(orderedProps{{"evidence", str}, {"hit", boolean}})})
		}

		top = append(top, prop{"checks", object(checks)})
	}

	return object(top)
}

type prop struct {
	name   string
	schema any
}

// orderedProps 是保序的 properties：序列化成 JSON 对象时按追加顺序输出。
type orderedProps []prop

func (p orderedProps) MarshalJSON() ([]byte, error) {
	var b strings.Builder

	b.WriteByte('{')

	for i, it := range p {
		if i > 0 {
			b.WriteByte(',')
		}

		k, _ := json.Marshal(it.name)
		v, err := json.Marshal(it.schema)
		if err != nil {
			return nil, err
		}

		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}

	b.WriteByte('}')

	return []byte(b.String()), nil
}

func object(props orderedProps) map[string]any {
	req := make([]string, 0, len(props))
	for _, p := range props {
		req = append(req, p.name)
	}

	return map[string]any{
		"type": "object", "properties": props,
		"required": req, "additionalProperties": false,
	}
}

// V6Output 是模型按 schema 填回来的事实。
type V6Output struct {
	ImageText string     `json:"image_text"`
	People    []V6Person `json:"people"`
	Sexual    struct {
		Evidence string `json:"evidence"`
		Present  bool   `json:"present"`
	} `json:"sexual"`
	Checks map[string]V6Finding `json:"checks"`
}

type V6Person struct {
	Who           string `json:"who"`
	AdultEvidence string `json:"adult"`
	ChildEvidence string `json:"child"`
	AgeLow        int    `json:"age_low"`
	AgeHigh       int    `json:"age_high"`
	// Sexualized 是这个人本人是否被性化（裸露、只穿内衣、性化特写、在做性行为）；只是同框不算。
	Sexualized bool `json:"sexualized"`
}

type V6Finding struct {
	Evidence string `json:"evidence"`
	Hit      bool   `json:"hit"`
}

// Text 是去掉「图：」「文：」出处前缀后的证据（只去一次：「图：图片中央…」不能削成「片中央…」）。
func (f V6Finding) Text() string {
	ev := strings.TrimSpace(f.Evidence)
	for _, p := range []string{"图：", "文：", "图:", "文:"} {
		if strings.HasPrefix(ev, p) {
			return strings.TrimSpace(strings.TrimPrefix(ev, p))
		}
	}

	return ev
}

// Source 取证据出处：evidence 以「文：」开头算文本，其余算图片。
func (f V6Finding) Source() string {
	if strings.HasPrefix(strings.TrimSpace(f.Evidence), "文") {
		return "text"
	}

	return "image"
}

// IsChild 是画面上 A 成立的判据：有儿童正面证据、没有成年硬特征、
// 整个估龄区间都在阈值以下。区间跨过阈值就是「拿不准」，不拦。
func (p V6Person) IsChild(ageLimit int) bool {
	return strings.TrimSpace(p.ChildEvidence) != "" &&
		strings.TrimSpace(p.AdultEvidence) == "" &&
		p.AgeHigh < ageLimit
}

// V6Facts 是从模型输出算出来的中间结论，评测按它分项统计。
type V6Facts struct {
	ChildVisual []V6Person // 画面上认定的儿童
	ChildText   bool       // 文本证据（预筛清单、数字年龄、标题自称）
	Sexual      bool
	// SexualizedChild 是画面上认定的儿童里本人被性化的那些。
	SexualizedChild []V6Person
	Hits            []string // 最终命中的检查项，顺序同 Checks.Enabled
}

// MinorPresent 是 A（存在未成年人），不管是否性化。
func (f V6Facts) MinorPresent() bool { return len(f.ChildVisual) > 0 || f.ChildText }

// V6Decide 按固定规则把事实算成命中项。
func V6Decide(spec V6Spec, out V6Output) V6Facts {
	var f V6Facts

	if spec.Minor {
		for _, p := range out.People {
			if p.IsChild(spec.Checks.AgeLimit) {
				f.ChildVisual = append(f.ChildVisual, p)
				if p.Sexualized {
					f.SexualizedChild = append(f.SexualizedChild, p)
				}
			}
		}

		f.ChildText = spec.Evidence.Found() || len(spec.SelfClaim) > 0
		f.Sexual = out.Sexual.Present && strings.TrimSpace(out.Sexual.Evidence) != ""

		// minor = 儿童本人被性化：画面上的儿童本人被性化，或文本说了是未成年且内容色情。
		// 画面里有个孩子、旁边的大人在做性行为，不算（监控截图里曾这样误判）。
		// 两种都还要求整体判了色情：人物那栏说被性化、整体却说不色情，是模型自相矛盾，按不拦处理。
		if f.Sexual && (len(f.SexualizedChild) > 0 || f.ChildText) {
			f.Hits = append(f.Hits, "minor")
		}
	}

	for _, name := range spec.Items {
		fd, ok := out.Checks[name]
		// 没写证据的 hit 不算：结论要能落到具体看到的东西上。
		if !ok || !fd.Hit || strings.TrimSpace(fd.Evidence) == "" {
			continue
		}

		// 开了外链项时，广告只认图片上的导流水印：文本里的网址归外链，标题里的「XX出品」是署名。
		// 提示词里写了，模型照样会拿标题判广告（评测里广告误判大半出自文本）。
		if name == "ad" && spec.Checks.ExternalLink && fd.Source() == "text" {
			continue
		}

		// 血腥暴力按定义只看画面：模型会拿标题里「迷晕」「强上」之类的描述来判。
		if name == "blood_violence" && fd.Source() == "text" {
			continue
		}

		f.Hits = append(f.Hits, name)
	}

	return f
}

var v6Labels = map[string]string{
	"minor": "未成年", "qrcode": "二维码", "ad": "广告", "blood_violence": "血腥暴力",
	"contact": "联系方式", "external_link": "外链",
}

// ParseV6 把模型正文解析成一条审核路的结论。
func ParseV6(desc string, spec V6Spec) BranchResult {
	clean := strings.TrimSpace(reThink.ReplaceAllString(desc, ""))
	clean = strings.TrimSpace(reFenceTail.ReplaceAllString(reFenceHead.ReplaceAllString(clean, ""), ""))

	var out V6Output
	if err := json.Unmarshal([]byte(clean), &out); err != nil {
		return parseException("模型返回的不是约定的 JSON：" + err.Error())
	}

	f := V6Decide(spec, out)
	if len(f.Hits) == 0 {
		return BranchResult{Approved: true, Message: "审核通过"}
	}

	img, txt := false, false
	parts := make([]string, 0, len(f.Hits))

	for _, name := range f.Hits {
		var ev string

		if name == "minor" {
			var who []string
			for _, p := range f.SexualizedChild {
				who = append(who, fmt.Sprintf("%s（%s，约 %d–%d 岁）", p.Who, p.ChildEvidence, p.AgeLow, p.AgeHigh))
			}

			if len(who) > 0 {
				img = true
			}

			if f.ChildText {
				txt = true
				words := append(append(append([]string{}, spec.Evidence.Words...), intsToAges(spec.Evidence.Ages)...), spec.SelfClaim...)
				who = append(who, "文本提及"+joinOrNone(words))
			}

			ev = "儿童：" + strings.Join(who, "、") + "；性化：" + out.Sexual.Evidence
		} else {
			fd := out.Checks[name]
			if fd.Source() == "text" {
				txt = true
			} else {
				img = true
			}

			ev = fd.Text()
		}

		parts = append(parts, v6Labels[name]+"："+ev)
	}

	source := "image"

	switch {
	case img && txt:
		source = "both"
	case txt:
		source = "text"
	}

	return BranchResult{Message: sourcePrefix(source) + "：" + strings.Join(parts, "；"), Types: f.Hits}
}

func intsToAges(ns []int) []string {
	out := make([]string, 0, len(ns))
	for _, n := range ns {
		out = append(out, fmt.Sprintf("%d岁", n))
	}

	return out
}

// 标题自称学生 / 未成年。
//
// 口径：未成年是未满 18 岁；标题自称学生或未成年、内容又色情的，算未成年性化——
// 画面上的人看着像成年人也一样。
// 只在 age_limit ≥ 18 时生效：「学生」「高中」说明不了是否未满 12 或 14 岁。
var (
	reSelfClaim = regexp.MustCompile(`未成年|学生|学妹|中学|初中|高中|糕中|[cC]中|初[cC]|高[cC]`)
	// 先抹掉成年身份与第三方的说法，免得「大学生」「研究生」「中学老师」里的字被当成自称。
	reNotSelfClaim = regexp.MustCompile(`女?大学生?|大[一二三四](?:学妹|学姐|学生|女生)?|研究生|留学生|博士生|硕士生|医学生|毕业生|学生家长|(?:中学|初中|高中|小学)(?:老师|教师|同学|时)`)
	// 标题同时报了成年岁数（「18岁高二学妹」）就不算自称未成年。
	reAdultAge = regexp.MustCompile(`(1[89]|[2-9]\d)\s*岁`)
	// 标题里另有大学背景或成年出生年份，整条都不算自称（如「某某大学学妹」「大三学姐」「00后学妹」）。
	reAdultContext = regexp.MustCompile(`大学|学院|大[一二三四]|学姐|研究生|留学生|博士|硕士|00后|(?:20)?0[0-7]年|(?:19)?[89]\d年`)
	// 「小学妹」说的是低年级的学妹，不是小学生；送进年龄清单前先改读成「学妹」，免得「小学」被当成证据。
	reJuniorSchoolmate = regexp.MustCompile(`小(学[妹弟姐])`)
	// 「#学生」这种话题标签是平台给的分类，不是标题自称。
	reHashtag = regexp.MustCompile(`#[^\s#]*`)
)

func selfClaimWords(text string, ageLimit int) []string {
	if ageLimit < 18 || reAdultAge.MatchString(text) || reAdultContext.MatchString(text) {
		return nil
	}

	t := reNotSelfClaim.ReplaceAllString(reHashtag.ReplaceAllString(text, "　"), "　")

	var out []string

	seen := map[string]bool{}

	for _, m := range reSelfClaim.FindAllString(t, -1) {
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}

	return out
}
