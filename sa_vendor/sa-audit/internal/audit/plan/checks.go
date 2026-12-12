package plan

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// DefaultPolicy 决定「业务方没传的检查项」按开还是按关处理。
//
// 这个开关本不该存在——缺省行为应当只有一种。它存在是因为旧版那一种是**错的**，
// 而错的那一种又必须留着，否则没法量一致率：
//
//   - 旧版（PolicyLegacy）：qrcode / ad / blood_violence / contact **缺省开**。
//     于是业务方只传 {"minor": true}，实际跑的是五项；实测大部分拒绝来自没人要求查的水印（ad）。
//   - 本包默认（PolicyExplicit）：没传就是不查，一个都不默认开。这是对外接口的契约。
//
// ⚠️ 切到 PolicyLegacy 只应该发生在**跑一致率对照**的时候。对外接口一律用
// PolicyExplicit——把缺省改回全开等于把那 75% 的误杀重新装回来。
type DefaultPolicy string

const (
	// PolicyExplicit：没显式传的项一律不查。对外接口用这个。
	PolicyExplicit DefaultPolicy = "explicit"
	// PolicyLegacy：复刻旧版的缺省（四项默认开）。只给一致率对照用。
	PolicyLegacy DefaultPolicy = "legacy"
)

// 年龄阈值的边界与缺省，逐字照抄旧版 `提取信息` 节点。
//
// 夹取而不是报错，是旧版行为：age_limit 传 3 会被夹成 10、传 99 被夹成 25，
// 业务方看不出自己传错了。本包保留这个行为但把夹取结果回报在 audit_summary 里，
// 让「我传了 8 岁怎么按 10 岁判」至少在响应里有迹可循。
const (
	ageLimitDefault = 18
	ageLimitMin     = 10
	ageLimitMax     = 25
)

// LinkPolicy 是 external_link 的策略三件套。
//
// 名单在旧版是三处并集：env 全局、渠道级（env 里的一坨 JSON）、请求级。
// 本包只收**已经并好**的结果——并集怎么算是调用方/配置层的事，
// 判定这一层不该知道名单是从哪儿来的。
type LinkPolicy struct {
	// Mode 取 strict / standard / loose，非法值回落 standard（旧版行为）。
	Mode string `json:"mode"`
	// Action 取 reject / review / pass_with_tag，非法值回落 reject（旧版行为）。
	Action string `json:"action"`
	// Whitelist / Blacklist 命中判据在提示词里，本包不做匹配——
	// 匹配交给模型是旧版的选择，不是遗漏：这两个名单是拿去**喂提示词**的，
	// 真要在 Go 里做域名匹配是另一件事（也确实更可靠），但那会立刻偏离旧版，
	// 先照做、等一致率达标后再单独立项换掉。
	Whitelist []string `json:"whitelist"`
	Blacklist []string `json:"blacklist"`
}

var (
	validModes   = []string{"strict", "standard", "loose"}
	validActions = []string{"reject", "review", "pass_with_tag"}
)

// Checks 是归一化之后的检查项配置。
//
// 归一化的意思是：业务方送进来的是松散 JSON（bool 可能是字符串 "true"、
// age_limit 可能是浮点 14.6），到了这个结构就全是确定类型，
// 后面拼提示词、拼摘要、落库都只认这个结构。
type Checks struct {
	Minor         bool
	AgeLimit      int
	QRCode        bool
	Ad            bool
	BloodViolence bool
	Contact       bool
	ExternalLink  bool
	LinkPolicy    LinkPolicy

	// Policy 记下这次归一化用的是哪套缺省。
	//
	// 留它是为了让留痕能回答「这条记录是按哪套缺省跑的」——一致率对照时
	// 两套会混在同一张表里，不记下来就分不开，而两套的通过率差着一大截。
	Policy DefaultPolicy

	// Warnings 是归一化过程中产生的「你传了但不生效」提示，逐条带 code/field/message。
	// 旧版把它算进 `提取信息` 的输出却从来没往响应里放过——本包把它放进响应，
	// 因为「minor=false 时 age_limit 不生效」这类事业务方只有被告知才可能改对。
	Warnings []Warning
}

// Warning 与旧版 `提取信息` 节点里拼的那个 dict 同名同形，方便对账。
type Warning struct {
	Code    string `json:"code"`
	Field   string `json:"field"`
	Message string `json:"message"`
}

// ParseChecks 把业务方传来的 checks 原始 JSON 归一成 Checks。
//
// raw 为 nil 或空对象是合法的——那表示「什么都没显式要求」，
// 结果取决于 policy：PolicyExplicit 下就是一项都不查。
func ParseChecks(raw map[string]any, policy DefaultPolicy) Checks {
	on := policy == PolicyLegacy

	c := Checks{
		Policy: policy,
		Minor:  toBool(raw["minor"]),
		// 这四项是 policy 的全部分歧所在。写成 defaultedBool 而不是
		// `toBool(raw[k]) || on` ——后者会让业务方显式传 false 也被 legacy 顶成 true，
		// 那不是「缺省开」，那是「关不掉」。
		QRCode:        defaultedBool(raw, "qrcode", on),
		Ad:            defaultedBool(raw, "ad", on),
		BloodViolence: defaultedBool(raw, "blood_violence", on),
		Contact:       defaultedBool(raw, "contact", on),
		ExternalLink:  toBool(raw["external_link"]),
	}

	ageRaw, ageKeyPresent := raw["age_limit"]
	// ⚠️ 判据是「键存在**且值不是 null**」。旧版是
	// `age_limit_raw = checks.get("age_limit", None); passed = age_limit_raw is not None`
	// —— 显式传 null 与没传取到的是同一个 None，所以**不算传了**。
	// 写成「键存在即算传了」会让 {"age_limit": null} 多报一条 PARAM_IGNORED。
	agePassed := ageKeyPresent && ageRaw != nil
	c.AgeLimit = clampAgeLimit(ageRaw)

	// ⚠️ 顺序：link_policy 的 warning 在前、age_limit 的在后。旧版就是这么攒的
	// （link 那段在函数中部、age_limit 那段在收尾处）。warnings 是要进响应的数组，
	// 顺序变了就是契约变了。
	c.LinkPolicy, c.Warnings = parseLinkPolicy(raw["link_policy"], c.ExternalLink, c.Warnings)

	// minor 关着却传了 age_limit：旧版会静默吞掉，本包回一条 warning。
	// 判据用「键存在」而不是「值非零」——传 age_limit=0 也是传了。
	if !c.Minor && agePassed {
		c.Warnings = append(c.Warnings, Warning{
			Code: "PARAM_IGNORED", Field: "age_limit",
			Message: "minor=false 时 age_limit 不生效",
		})
	}

	return c
}

// parseLinkPolicy 复刻旧版对请求级 link_policy 的校验：非法枚举值不静默回落，
// 而是**回落 + 报一条 warning**。旧版只报 warning 不回落会让 mode 变成空串，
// 提示词里那段「当前检测强度」就印了个空——所以这里两件事都做。
func parseLinkPolicy(raw any, externalLink bool, warns []Warning) (LinkPolicy, []Warning) {
	p := LinkPolicy{Mode: "standard", Action: "reject"}

	m, ok := raw.(map[string]any)
	if !ok || len(m) == 0 {
		return p, warns
	}

	// external_link 没开时 link_policy 整个不生效。旧版也是这么判的，
	// 且**先判这个再校验字段**——否则会对一个根本不会被用到的配置报枚举错误。
	if !externalLink {
		return p, append(warns, Warning{
			Code: "PARAM_IGNORED", Field: "link_policy",
			Message: "external_link=false 时 link_policy 不生效",
		})
	}

	if v, has := m["mode"]; has && v != nil {
		if s, okk := v.(string); okk && contains(validModes, s) {
			p.Mode = s
		} else {
			warns = append(warns, Warning{
				Code: "PARAM_ERROR", Field: "link_policy.mode",
				Message: "非法枚举值，合法取值：strict/standard/loose",
			})
		}
	}

	if v, has := m["action"]; has && v != nil {
		if s, okk := v.(string); okk && contains(validActions, s) {
			p.Action = s
		} else {
			warns = append(warns, Warning{
				Code: "PARAM_ERROR", Field: "link_policy.action",
				Message: "非法枚举值，合法取值：reject/review/pass_with_tag",
			})
		}
	}

	p.Whitelist = stringList(m["whitelist"])
	p.Blacklist = stringList(m["blacklist"])

	return p, warns
}

// Enabled 返回本次实际启用的检查项名，顺序固定。
//
// 顺序写死而不是按 map 迭代：这个列表会原样出现在响应的 message 里，
// 顺序抖动会让业务方以为执行范围变了（他们确实拿这串做过断言）。
func (c Checks) Enabled() []string {
	var out []string

	for _, it := range []struct {
		name string
		on   bool
	}{
		{"minor", c.Minor},
		{"qrcode", c.QRCode},
		{"ad", c.Ad},
		{"blood_violence", c.BloodViolence},
		{"contact", c.Contact},
		{"external_link", c.ExternalLink},
	} {
		if it.on {
			out = append(out, it.name)
		}
	}

	return out
}

// Summary 是缀在 message 尾巴上那段「执行审核项：…；age_limit=…」。
//
// 它是对外文档里唯一能让业务方看出「我没要求查的项也被查了」的地方，
// 所以恒印、不因为「都是缺省值」就省略。旧版 `提取信息` 节点也是恒印。
func (c Checks) Summary() string {
	items := "无"
	if e := c.Enabled(); len(e) > 0 {
		items = strings.Join(e, "、")
	}

	tail := "age_limit不生效（minor=false）"
	if c.Minor {
		tail = "age_limit=" + strconv.Itoa(c.AgeLimit)
	}

	return "执行审核项：" + items + "；" + tail
}

// clampAgeLimit 复刻旧版 to_age_limit + 夹取。
//
// ⚠️ **bool 要当成「没传」处理**。Python 那边写的是 `isinstance(val, bool)` 先判，
// 因为在 Python 里 True 也是 int，不先挡住的话 checks 里写 age_limit=true
// 会被 int(round(True)) 算成 1、再夹成 10。Go 没有这个坑，但行为要一致——
// 传 true 得到 18（缺省）而不是 10。
func clampAgeLimit(v any) int {
	n, ok := toNumber(v)
	if !ok {
		return ageLimitDefault
	}

	// ⚠️ 用 RoundToEven 而不是「+0.5 取整」：旧版是 Python 的 int(round(x))，
	// 而 Python 的 round 在半数点上是**进位到偶数**——round(14.5) 得 14 不是 15。
	// age_limit 传 14.5 这种值看着荒唐，但它会落进提示词里的年龄阈值，
	// 两边差一岁就是一批边界样本判定不同。
	i := int(math.RoundToEven(n))

	if i < ageLimitMin {
		return ageLimitMin
	}

	if i > ageLimitMax {
		return ageLimitMax
	}

	return i
}

// toBool 复刻旧版 code 节点里的 to_bool：只有明确的真值才是 true。
//
// 字符串那三个取值（"true"/"1"/"yes"）不是随手写的兼容——业务方确实有把
// checks 整个当查询串传过来的，值全是字符串。去掉它们会让那些调用方的
// minor 静默失效。
func toBool(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "true", "1", "yes":
			return true
		}

		return false
	case json.Number:
		f, err := t.Float64()

		return err == nil && f != 0
	case float64:
		return t != 0
	case float32:
		return t != 0
	case int:
		return t != 0
	case int64:
		return t != 0
	}

	return false
}

// defaultedBool 是「键不存在才吃缺省」。见 ParseChecks 里为什么不能用 || 。
//
// ⚠️ **显式 null 不吃缺省**。旧版是 `to_bool(checks.get(k, 默认))`：键在而值为
// None 时 get 取到的是 None 而不是默认值，to_bool(None) 是 False——也就是**关掉**。
// 把 null 当「没传」会让 {"qrcode": null} 在 legacy 缺省下变成开，与旧版相反。
func defaultedBool(raw map[string]any, key string, def bool) bool {
	v, has := raw[key]
	if !has {
		return def
	}

	return toBool(v)
}

func toNumber(v any) (float64, bool) {
	switch t := v.(type) {
	case nil, bool:
		// bool 当没传，见 clampAgeLimit 的说明。
		return 0, false
	case json.Number:
		f, err := t.Float64()

		return f, err == nil
	case float64:
		return t, true
	case float32:
		return float64(t), true
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)

		return f, err == nil
	}

	return 0, false
}

// stringList 把 whitelist/blacklist 这类字段收成去空去重后的字符串切片。
// 去重是必要的：三处名单取并集时重复项会被原样印进提示词，白白占 token。
func stringList(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}

	seen := make(map[string]struct{}, len(arr))

	var out []string

	for _, it := range arr {
		s := strings.TrimSpace(fmt.Sprint(it))
		if s == "" {
			continue
		}

		if _, dup := seen[s]; dup {
			continue
		}

		seen[s] = struct{}{}
		out = append(out, s)
	}

	return out
}

func contains(list []string, s string) bool {
	for _, it := range list {
		if it == s {
			return true
		}
	}

	return false
}
