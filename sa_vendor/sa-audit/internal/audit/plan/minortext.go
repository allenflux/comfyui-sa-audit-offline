package plan

import (
	"regexp"
	"strings"
)

// 本文件是旧版 `图文信息` 节点里那段 minor 文本预筛的逐行等价实现。
//
// 为什么这件事要用程序做、而不是交给模型：2026-09-17 之前的版本把「文本里有没有
// 未成年证据」也交给模型判，结果是模型拿 B（性化语境）反推 A（存在未成年人）——
// 标题里出现「萝莉」「少女」「学妹」这类**成人内容常见营销词**就被当成年龄证据，
// 同一条内容跑三次能翻一次。改成程序先扫、结论写死进提示词（「不可推翻」），
// 模型就只剩判 B 这一件事。所以这里每一条规则都是在挡一类具体的误判，
// 不是在做通用的文本理解——不要「顺手优化」成更聪明的匹配。
//
// ⚠️ 提示词正文里写的是「以下**八个**词」，而清单实际有 13 个。这是旧版就有的
// 不一致（加词时没改正文），本包照抄清单、不照抄那个数字，见 prompt.go。

// minorListWords 是构成 A 的封闭清单。顺序有意义：命中结果会原样印进提示词，
// 顺序抖动会让同一条输入的提示词逐字不同，一致率对照就没法做逐字比对。
var minorListWords = []string{
	"小学生", "儿童", "初中生", "初中", "小学", "幼儿园", "小孩",
	"红领巾", "小学校服", "幼儿园书包", "幼女", "女童", "男童",
}

// minorJobWords 是「清单词指的是场所/职业/节日/第三方，不是被性化的人物本人」。
//
// 命中其一时只剔掉下面 minorJobStripped 那五个词，而不是把整个 hits 清空——
// 「幼儿园老师的女儿八岁」里，「幼儿园」该剔，数字年龄不该剔。
var minorJobWords = []string{
	"幼师", "幼儿园老师", "幼儿园教师", "幼儿园园长",
	"小学老师", "小学教师", "初中老师", "初中教师",
	"儿童节", "儿童医院", "儿童医生",
	"幼儿园旧识", "幼儿园同学", "小学同学", "小学旧识",
	"初中同学", "初中旧识", "小学时", "初中时",
}

// minorJobStripped 是被职业/场所词连坐剔掉的那几个。
// 「小学生」「小孩」「红领巾」不在其中：它们指人不指场所，
// 「幼儿园老师」并不能让「小学生」失去指向。
var minorJobStripped = map[string]bool{
	"幼儿园": true, "儿童": true, "小学校服": true, "小学": true, "初中": true,
}

var (
	// 「怀/生/要/有/养/带 + （最多四个非句读字符）+ 小孩」说的是生育与家庭，
	// 不是「内容里出现了儿童」。中间那段限长四字是为了不跨句吃到无关的「小孩」。
	reBearChild = regexp.MustCompile(`[怀生要有养带][^，。！？,.!?]{0,4}小孩`)
	// 「小孩他爸」「小孩的妈」同理，主语是成年人。
	reChildParent = regexp.MustCompile(`小孩(他|她|的)?(爸|妈|父|母)`)

	// 「差 X 年满 Y 岁」必须做减法。不做的话「差三年满十八岁」会被读成 18、放行。
	reAgeDiff = regexp.MustCompile(`差\s*(\d{1,2})\s*年\s*满\s*(\d{1,2})\s*岁`)
	// 阿拉伯数字年龄。Python 那边前面还有个 (?<![\d.]) 的逆序环视，
	// Go 的 RE2 没有环视，改成匹配后手工看前一个字符，见 arabicAges。
	reAgeArabic = regexp.MustCompile(`(\d{1,2})\s*岁`)
	// 中文数字年龄，最多三字（「二十三」）。
	reAgeCN = regexp.MustCompile(`([一二两三四五六七八九十]{1,3})岁`)
)

// cnDigits 只收 0-9 与「两」。不含「零」以外的大写数字（壹贰叁）——
// 旧版没有，加了就是本包单方面比旧版更敏感，一致率会掉。
var cnDigits = map[rune]int{
	'零': 0, '一': 1, '二': 2, '两': 2, '三': 3, '四': 4,
	'五': 5, '六': 6, '七': 7, '八': 8, '九': 9,
}

// agePrefixOK 是「中文数字年龄前面可以出现的汉字」白名单。
//
// 它挡的是人名与作品名：「鹿八岁」里的「八岁」是名字的一部分，不是年龄陈述。
// 判据是「前一个字是汉字且不在这个白名单里就跳过」——非汉字（空格、标点、
// 英文、行首）一律放行，因为那些位置上的「八岁」基本都是真在说年龄。
var agePrefixOK = map[rune]bool{}

func init() {
	for _, r := range "年满仅才刚是有到足未着妹女姐弟男孩童生的，, （(【[" {
		agePrefixOK[r] = true
	}
}

// MinorTextEvidence 是文本预筛的结论。
//
// 两个字段都空 = 文本不能作为 A 的证据。这个「空」是有意义的信息，会以
// 「程序已扫描文本：没有清单词、没有 < N 的数字年龄」的形式写进提示词，
// 而不是什么都不说——什么都不说的话模型会自己去文本里找证据，那正是要挡的。
type MinorTextEvidence struct {
	// Words 是命中的清单词，顺序同 minorListWords。
	Words []string
	// Ages 是小于 age_limit 的数字年龄，按在文本中出现的先后。
	Ages []int
}

// Found 表示文本给出了 A 的证据。
func (e MinorTextEvidence) Found() bool { return len(e.Words) > 0 || len(e.Ages) > 0 }

// ScanMinorText 扫描文本，返回可作为 A 的证据。ageLimit 是已经夹取过的阈值。
//
// ⚠️ 只在 checks.minor 为 true 时才该调用它。旧版也是这么做的：minor 关着时
// 连扫都不扫，免得白扫一遍还把结论印进提示词。
func ScanMinorText(text string, ageLimit int) MinorTextEvidence {
	if strings.TrimSpace(text) == "" {
		return MinorTextEvidence{}
	}

	var words []string

	for _, w := range minorListWords {
		if strings.Contains(text, w) {
			words = append(words, w)
		}
	}

	if hasAny(text, minorJobWords) {
		words = filterOut(words, func(w string) bool { return minorJobStripped[w] })
	}

	if reBearChild.MatchString(text) || reChildParent.MatchString(text) {
		words = filterOut(words, func(w string) bool { return w == "小孩" })
	}

	return MinorTextEvidence{Words: words, Ages: scanAges(text, ageLimit)}
}

// scanAges 按旧版的三条规则收年龄，顺序也照抄：先「差X年满Y岁」、
// 再阿拉伯数字、最后中文数字。顺序会影响印进提示词的列表顺序。
func scanAges(text string, ageLimit int) []int {
	var ages []int

	for _, m := range reAgeDiff.FindAllStringSubmatch(text, -1) {
		v := atoiSafe(m[2]) - atoiSafe(m[1])
		if v >= 0 && v < ageLimit {
			ages = append(ages, v)
		}
	}

	ages = append(ages, arabicAges(text, ageLimit)...)
	ages = append(ages, cnAges(text, ageLimit)...)

	return ages
}

// arabicAges 手工复刻 Python 的 (?<![\d.]) ：匹配到之后回头看前一个字节，
// 是数字或小数点就丢弃。
//
// 它挡两类东西：「123岁」这种明显不是年龄的长数字（RE2 会从中截出「23岁」），
// 以及「1.5岁」这种小数（截出「5岁」）。两者都不该被当成 5 或 23。
func arabicAges(text string, ageLimit int) []int {
	var ages []int

	for _, loc := range reAgeArabic.FindAllStringSubmatchIndex(text, -1) {
		start := loc[2] // 捕获组的起点，不是整段匹配的起点

		if start > 0 {
			prev := text[start-1]
			if prev == '.' || (prev >= '0' && prev <= '9') {
				continue
			}
		}

		if v := atoiSafe(text[loc[2]:loc[3]]); v < ageLimit {
			ages = append(ages, v)
		}
	}

	return ages
}

// cnAges 处理中文数字年龄，外加「前一个汉字是否在白名单里」那条防人名规则。
func cnAges(text string, ageLimit int) []int {
	var ages []int

	for _, loc := range reAgeCN.FindAllStringSubmatchIndex(text, -1) {
		v, ok := cn2int(text[loc[2]:loc[3]])
		if !ok || v >= ageLimit {
			continue
		}

		if start := loc[2]; start > 0 {
			prev := lastRune(text[:start])
			// 只审查汉字前缀；其它字符（标点、空格、英文、行首）一律放行。
			if isCJK(prev) && !agePrefixOK[prev] {
				continue
			}
		}

		ages = append(ages, v)
	}

	return ages
}

// cn2int 把「八」「十二」「二十三」这类读成整数。
//
// 只认「十」这一个位，不认百千万——年龄用不上，而支持了反倒会把
// 「一千零八岁」这种玩笑话算成有效年龄。
func cn2int(s string) (int, bool) {
	rs := []rune(s)

	idx := -1

	for i, r := range rs {
		if r == '十' {
			idx = i

			break
		}
	}

	if idx < 0 {
		if len(rs) != 1 {
			return 0, false
		}

		v, ok := cnDigits[rs[0]]

		return v, ok
	}

	tens := 1

	if idx > 0 {
		if len(rs[:idx]) != 1 {
			return 0, false
		}

		v, ok := cnDigits[rs[0]]
		if !ok {
			return 0, false
		}

		tens = v
	}

	ones := 0

	if idx < len(rs)-1 {
		if len(rs[idx+1:]) != 1 {
			return 0, false
		}

		v, ok := cnDigits[rs[idx+1]]
		if !ok {
			return 0, false
		}

		ones = v
	}

	return tens*10 + ones, true
}

func hasAny(text string, words []string) bool {
	for _, w := range words {
		if strings.Contains(text, w) {
			return true
		}
	}

	return false
}

func filterOut(words []string, drop func(string) bool) []string {
	out := words[:0]

	for _, w := range words {
		if !drop(w) {
			out = append(out, w)
		}
	}

	return out
}

func atoiSafe(s string) int {
	n := 0

	for _, r := range s {
		if r < '0' || r > '9' {
			return n
		}

		n = n*10 + int(r-'0')
	}

	return n
}

func lastRune(s string) rune {
	rs := []rune(s)
	if len(rs) == 0 {
		return 0
	}

	return rs[len(rs)-1]
}

// isCJK 对齐 Python 里那条 `"一" <= prev <= "鿿"`，即 U+4E00–U+9FFF。
func isCJK(r rune) bool { return r >= 0x4E00 && r <= 0x9FFF }
