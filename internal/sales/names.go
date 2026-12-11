package sales

// Bundled lists for synthetic worlds. Every name a world contains is built from these: no
// real roster, CRM export or transcript is ever read.

var surnames = []string{"张", "王", "李", "刘", "陈", "杨", "赵", "黄", "周", "吴", "徐", "孙", "马", "朱", "胡", "郭", "何", "高", "林", "罗", "郑", "梁", "谢", "宋", "唐", "许", "韩", "冯", "邓", "曹"}

var givenNames = []string{"建国", "伟", "芳", "海涛", "丽", "志强", "敏", "军", "静", "磊", "红梅", "勇", "艳", "超", "晓东", "霞", "明", "婷", "鹏", "涛", "秀英", "斌", "宇", "华", "峰", "玲", "国庆", "建华", "春生", "文博"}

var henanCities = []string{"郑州", "洛阳", "开封", "新乡", "焦作", "安阳", "南阳", "濮阳", "许昌", "平顶山", "商丘", "信阳", "周口", "驻马店", "漯河", "三门峡", "鹤壁"}

// institution is an account template: its name pattern (with {city}), the titles its people
// hold and the department words reps use.
type institution struct {
	Pattern string
	Kind    string
	Titles  []string
	Depts   []string
}

var institutions = []institution{
	{"{city}市大数据局", "bureau", []string{"局长", "副局长", "科长", "主任"}, []string{"信息中心", "数据科", "办公室"}},
	{"{city}市卫健委", "bureau", []string{"主任", "副主任", "处长", "科长"}, []string{"信息科", "规划科", "财务科"}},
	{"{city}市教育局", "bureau", []string{"局长", "副局长", "科长", "主任"}, []string{"电教馆", "计财科", "办公室"}},
	{"{city}职业技术学院", "school", []string{"院长", "副院长", "处长", "主任"}, []string{"信息中心", "教务处", "财务处"}},
	{"{city}市人民医院", "hospital", []string{"院长", "副院长", "主任", "科长"}, []string{"信息科", "设备科", "医务处"}},
	{"{city}市政务服务中心", "bureau", []string{"主任", "副主任", "科长"}, []string{"技术科", "综合科"}},
	{"河南{city}理工学院", "school", []string{"校长", "副校长", "处长", "主任"}, []string{"网络中心", "资产处", "科研处"}},
}

// similarPairs are account-name templates reps confuse (河南理工大学 vs 河南农业大学).
var similarPairs = [][2]string{
	{"河南理工大学", "河南农业大学"},
	{"{city}市大数据局", "{city}市大数据中心"},
	{"{city}市第一人民医院", "{city}市第二人民医院"},
}

// shortTitle is how reps shorten a title in an alias (王校长 → 王校).
var shortTitle = map[string]string{"校长": "校", "副校长": "校", "局长": "局", "副局长": "局", "院长": "院", "副院长": "院", "处长": "处", "科长": "科"}

// Fact values the history and scenarios draw from, per person field kind.
var personFacts = map[string][]string{
	"family":     {"女儿今年高考", "孩子在郑州上初中", "爱人在医院工作", "家在洛阳，周末回去"},
	"occupation": {"刚从区里调上来", "在这个位置干了八年", "明年可能提拔", "以前做过技术"},
	"recreation": {"喜欢打羽毛球", "爱看足球", "周末钓鱼", "喜欢喝茶"},
	"motivation": {"最在意年底审计", "怕出安全事故", "想做出亮点工程", "不喜欢太多技术名词"},
	"other":      {"说话直接", "喜欢先看材料再见面", "下午一般在开会"},
}

// fieldKind maps person field ids and labels to fact kinds.
func fieldKind(f PersonField) string {
	switch f.Label {
	case "家庭":
		return "family"
	case "职业", "背景":
		return "occupation"
	case "爱好":
		return "recreation"
	case "动机", "关注点":
		return "motivation"
	}
	return "other"
}

var dimensionFacts = []string{"预算批了，{amount}万", "说今年三季度挂网", "拍板人最怕年底审计出问题", "集成商是本地的华信", "奇安信也在跑", "立项报告已经报上去了", "评标专家从省里抽", "采购走公开招标"}

var collabTasks = []string{"售前讲等保方案", "出一版报价单", "法务看合同条款", "技术支持做演示环境", "出一份案例材料"}

var todoTasks = []string{"再去趟{account}", "给{person}送方案", "约{person}吃饭", "整理会议纪要发给{person}", "打电话问挂网时间"}

var askQuestions = []string{"这单还缺什么？", "{person}上次怎么说的？", "这单还有戏吗？", "今天还有几个会？"}

var chitChat = []string{"你好", "在吗", "辛苦了", "早上好"}
