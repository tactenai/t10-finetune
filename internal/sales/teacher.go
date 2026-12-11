package sales

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// TeacherPromptVersion names the prompt templates below in provenance.
const TeacherPromptVersion = "sales-utterance@1"

// StyleCard is how a Henan field rep talks.
const StyleCard = `写法：河南一线销售对着手机随口说的话。短，口语，常省略主语，可以带"那个""就是"之类的口头禅，一句话里可以说两件事，可以说到一半改口。不要书面语，不要客套，不要解释。人名用称呼（张主任、王校、老李），不用全名。`

// TeacherSystem is the scenario-first teacher's system prompt.
func TeacherSystem(p *Pack) string {
	var voc []string
	for _, k := range sortedKeys(p.Vocabulary) {
		voc = append(voc, k+"="+p.Vocabulary[k])
	}
	return "你帮忙为销售助手写训练用的原话。每个场景给出这句话必须表达的内容，你只负责把它说成销售会说的样子，并为每一项摘出原话里对应的那一段（必须逐字出现在原话里）。\n" +
		StyleCard + "\n方法包词汇：" + strings.Join(voc, "，") + "\n" +
		`只回 JSON 数组，每个场景一个对象：[{"id": "...", "utterance": "...", "evidence": ["...", "..."]}]。evidence 的条数和顺序与场景里标了"需要摘出"的项一致。`
}

// TeacherUser describes scenarios in plain words for one batch.
func TeacherUser(scs []*Scenario) string {
	var b strings.Builder
	for _, sc := range scs {
		fmt.Fprintf(&b, "场景 %s（记录时间 %s %s；说话位置 %s）\n", sc.ID, sc.RecordedAt.In(CST).Format("2006-01-02 15:04"), WeekdayName(sc.RecordedAt), scopeWords(sc.Scope))
		for i, it := range sc.Items {
			need := "需要摘出"
			if it.Mutation == nil {
				need = "不摘出"
			}
			fmt.Fprintf(&b, "  %d. [%s] %s", i+1, need, it.Brief)
			if it.Mention != "" {
				fmt.Fprintf(&b, "；必须说出称呼 %q", it.Mention)
			}
			if it.DatePhrase != "" {
				fmt.Fprintf(&b, "；必须原样说 %q", it.DatePhrase)
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

func scopeWords(s Scope) string {
	switch s.Kind {
	case "deal":
		return "打开了商机 " + s.DealID + "（可以不说是哪个单子）"
	case "meeting":
		return "会议卡片（对象已知，可以只说'他'）"
	}
	return "首页，没有指定对象"
}

// Draft is a teacher's utterance for a scenario.
type Draft struct {
	ID        string   `json:"id"`
	Utterance string   `json:"utterance"`
	Evidence  []string `json:"evidence"`
}

// ParseDrafts reads a teacher reply.
func ParseDrafts(text string) ([]Draft, error) {
	text = strings.TrimSpace(text)
	text = strings.TrimPrefix(text, "```json")
	text = strings.TrimPrefix(text, "```")
	text = strings.TrimSuffix(strings.TrimSpace(text), "```")
	var out []Draft
	if err := json.Unmarshal([]byte(strings.TrimSpace(text)), &out); err != nil {
		var one Draft
		if json.Unmarshal([]byte(text), &one) == nil && one.Utterance != "" {
			return []Draft{one}, nil
		}
		return nil, err
	}
	return out, nil
}

// CheckDraft says why a draft can't be used for its scenario ("" when it can): every evidence
// span must be in the utterance, and every required name and date phrase must be said.
func CheckDraft(sc *Scenario, d Draft) string {
	u := strings.TrimSpace(d.Utterance)
	if u == "" {
		return "empty utterance"
	}
	want := 0
	for _, it := range sc.Items {
		if it.Mutation != nil {
			want++
		}
		if it.Mention != "" && !strings.Contains(u, it.Mention) {
			return fmt.Sprintf("does not say %q", it.Mention)
		}
		if it.DatePhrase != "" && !strings.Contains(u, it.DatePhrase) {
			return fmt.Sprintf("does not say %q", it.DatePhrase)
		}
	}
	if len(d.Evidence) != want {
		return fmt.Sprintf("%d evidence spans for %d items", len(d.Evidence), want)
	}
	for _, e := range d.Evidence {
		if strings.TrimSpace(e) == "" || !strings.Contains(u, e) {
			return fmt.Sprintf("evidence %q is not in the utterance", e)
		}
	}
	// A date phrase must sit inside the evidence of the item that needs it.
	i := 0
	for _, it := range sc.Items {
		if it.Mutation == nil {
			continue
		}
		if it.DatePhrase != "" && !strings.Contains(d.Evidence[i], it.DatePhrase) {
			return fmt.Sprintf("evidence %q does not include %q", d.Evidence[i], it.DatePhrase)
		}
		i++
	}
	return ""
}

// FreeformSystem / FreeformUser ask a teacher for an utterance about a snapshot, without a
// scenario (the teacher-labelled path).
const FreeformSystem = "你帮忙为销售助手写训练用的原话。根据给出的客户和商机，写一句销售刚见完客户或在路上随口说的话。" + StyleCard + "\n只回这句话本身。"

// FreeformUser lists a few people and deals for the teacher to talk about.
func FreeformUser(s *Snapshot, seed int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "记录时间 %s %s\n", s.AsOf.Format("2006-01-02 15:04"), s.Weekday)
	n := len(s.Deals)
	for i := 0; i < 3 && i < n; i++ {
		d := s.Deals[(seed+i)%n]
		fmt.Fprintf(&b, "- %s（%s）\n", d.Name, d.Summary)
		for _, id := range sortedKeys(d.Roles) {
			if p, ok := s.Person(id); ok {
				fmt.Fprintf(&b, "  %s，%s%s\n", p.CallName, p.Account, p.Dept)
			}
		}
	}
	return b.String()
}

// LabelInstruction asks a model for the propose_mutations arguments as JSON (teacher labels
// and the blind cross-check, for endpoints without native tool calls).
const LabelInstruction = "\n\n只回 propose_mutations 的参数 JSON：{\"mutations\": [...], \"question\": {...}}（question 可省略）。"

// ParseArgs reads a model's propose_mutations arguments.
func ParseArgs(text string) (json.RawMessage, error) {
	text = strings.TrimSpace(text)
	if i := strings.Index(text, "{"); i >= 0 {
		text = text[i:]
	}
	if i := strings.LastIndex(text, "}"); i >= 0 {
		text = text[:i+1]
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		return nil, err
	}
	return json.RawMessage(text), nil
}

var (
	reClose    = regexp.MustCompile(`改到|办完|不弄了|取消了`)
	reNew      = regexp.MustCompile(`新来`)
	reFact     = regexp.MustCompile(`没预算|也进来了|调走`)
	reCollab   = regexp.MustCompile(`要个`)
	reCorrect  = regexp.MustCompile(`不是.+，是`)
	reDim      = regexp.MustCompile(`知道个大概|摸清楚`)
	reMet      = regexp.MustCompile(`见了|聊了|吃了个饭|过了一遍|打听|碰了个面|催了|对了下|确认了`)
	reAsk      = regexp.MustCompile(`[？?]`)
	reChitChat = regexp.MustCompile(`^(你好|在吗|辛苦了|早上好)`)
)

// Resolver tells which known people a name can mean.
type Resolver interface {
	// Names lists every name, call name and alias that refers to someone.
	Names() []string
	// People returns the ids a name refers to.
	People(name string) []string
}

// SnapshotResolver resolves names against a snapshot's roster.
type SnapshotResolver struct{ S *Snapshot }

// Names implements Resolver.
func (r SnapshotResolver) Names() []string {
	var out []string
	for _, p := range r.S.People {
		out = append(out, p.CallName, p.Name)
		out = append(out, p.Aliases...)
	}
	return out
}

// People implements Resolver.
func (r SnapshotResolver) People(name string) []string {
	var out []string
	for _, p := range r.S.Mentions(name) {
		out = append(out, p.ID)
	}
	return out
}

// RosterResolver resolves names from the roster lines of a rendered extractor context, so an
// offline model sees exactly what a real model sees.
type RosterResolver map[string][]string

var rosterLine = regexp.MustCompile(`^- (p_\w+) (\S+?)（([^，]+)，[^）]*）(?: 别名 (\S+))?`)

// ParseRoster reads the roster section of a context.
func ParseRoster(context string) RosterResolver {
	r := RosterResolver{}
	add := func(name, id string) {
		if name != "" && !contains(r[name], id) {
			r[name] = append(r[name], id)
		}
	}
	for _, line := range strings.Split(context, "\n") {
		m := rosterLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		add(m[2], m[1])
		add(m[3], m[1])
		for _, a := range strings.Split(m[4], "、") {
			add(a, m[1])
		}
	}
	return r
}

// Names implements Resolver.
func (r RosterResolver) Names() []string { return sortedKeys(r) }

// People implements Resolver.
func (r RosterResolver) People(name string) []string { return r[name] }

// BlindExtract is the offline stand-in for a second model in the cross-check: keyword rules
// for intents and name matching against the snapshot for targets. It never sees the label.
func BlindExtract(p *Pack, s *Snapshot, utterance string) Label {
	return BlindExtractWith(p, SnapshotResolver{s}, utterance)
}

// BlindExtractWith is BlindExtract with any name resolver.
func BlindExtractWith(p *Pack, res Resolver, utterance string) Label {
	var l Label
	add := func(intent string, sid string) {
		l.Mutations = append(l.Mutations, Mutation{Intent: intent, StakeholderID: sid, Evidence: utterance})
	}
	person, ambiguous := "", ""
	for _, n := range res.Names() {
		if n == "" || !strings.Contains(utterance, n) {
			continue
		}
		switch ids := res.People(n); len(ids) {
		case 1:
			person = ids[0]
		case 0:
		default:
			ambiguous = n
		}
	}
	stage := false
	for _, st := range p.Stages {
		if st.EnteredBy == "event" && strings.Contains(utterance, "已经"+st.Label) {
			stage = true
		}
	}
	switch {
	case reChitChat.MatchString(utterance):
		add("ChitChat_NoOp", "")
	case reAsk.MatchString(utterance):
		add("Ask", "")
	case reCorrect.MatchString(utterance):
		add("Correct", person)
	default:
		if reClose.MatchString(utterance) {
			add("CloseTask", person)
		}
		if reNew.MatchString(utterance) {
			add("UpsertStakeholder", "")
		}
		if reFact.MatchString(utterance) {
			add("FactChange", "")
		}
		if reCollab.MatchString(utterance) {
			add("DraftCollabTicket", "")
		}
		if stage {
			add("StageEvent", "")
		}
		if reDim.MatchString(utterance) {
			add("UpdateDimension", "")
		}
		if reMet.MatchString(utterance) {
			add("LogAction", person)
		}
		if len(l.Mutations) == 0 && ambiguous == "" {
			if person != "" {
				add("UpdatePerson", person)
			} else {
				add("CreateTodo", "")
			}
		}
	}
	if ambiguous != "" && person == "" {
		// Ask instead of guessing: drop what needed the person.
		var keep []Mutation
		for _, m := range l.Mutations {
			if m.Intent != "LogAction" && m.Intent != "UpdatePerson" && m.Intent != "FactChange" && m.Intent != "CreateTodo" {
				keep = append(keep, m)
			}
		}
		l.Mutations = keep
		l.Question = &Question{Text: "你说的" + ambiguous + "是哪位？", Reason: "ambiguous_person"}
	}
	return l
}

// Disagreement compares a blind extraction with a label on intents and named people. It
// returns "" when they agree.
func Disagreement(label, blind Label) string {
	li, bi := label.SortedIntents(), blind.SortedIntents()
	if strings.Join(li, ",") != strings.Join(bi, ",") {
		return fmt.Sprintf("intents: label %s, blind %s", strings.Join(li, "+"), strings.Join(bi, "+"))
	}
	people := func(l Label) []string {
		var out []string
		for _, m := range l.Mutations {
			if m.StakeholderID != "" {
				out = append(out, m.StakeholderID)
			}
		}
		sort.Strings(out)
		return out
	}
	lp, bp := people(label), people(blind)
	for _, id := range bp {
		if !contains(lp, id) {
			return fmt.Sprintf("people: label %v, blind %v", lp, bp)
		}
	}
	return ""
}
