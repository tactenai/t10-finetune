package sales

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"time"
)

// Scenario is what one extraction example must say, chosen by code from a snapshot: the
// intents, their targets, whether a target is ambiguous, the date phrases. Code builds the
// label; a teacher (or a template) only writes the sentence.
type Scenario struct {
	ID          string    `json:"id"`
	World       string    `json:"world"`
	Pack        string    `json:"pack"`
	PackVersion int       `json:"pack_version"`
	RecordedAt  time.Time `json:"recorded_at"`
	Scope       Scope     `json:"scope"`
	Items       []Item    `json:"items"`
	Expected    Expected  `json:"expected"`
}

// Scope is where the rep spoke from (PRD §6.2: scope first).
type Scope struct {
	Kind          string `json:"kind"` // none, deal, meeting
	DealID        string `json:"deal_id,omitempty"`
	StakeholderID string `json:"stakeholder_id,omitempty"`
}

// Item is one thing the utterance says.
type Item struct {
	Intent     string            `json:"intent"`
	Mention    string            `json:"mention,omitempty"` // how the rep names the person ("" when scope makes it clear)
	Ambiguous  bool              `json:"ambiguous,omitempty"`
	DatePhrase string            `json:"date_phrase,omitempty"`
	Brief      string            `json:"brief"`  // the meaning in plain words, for the teacher
	Clause     string            `json:"clause"` // a template clause, for --fake
	Mutation   *Mutation         `json:"mutation,omitempty"`
	Extra      map[string]string `json:"extra,omitempty"`
}

// ScenarioOptions tune sampling.
type ScenarioOptions struct {
	// Weights per intent (missing: 1). Callers raise the weight of intents short of their
	// coverage targets.
	Weights map[string]float64
	// AmbiguousRate is the share of scenarios with a deliberately ambiguous person (default 0.25).
	AmbiguousRate float64
	// MaxItems per scenario (default 2).
	MaxItems int
}

// Sampler draws scenarios from one world.
type Sampler struct {
	Pack  *Pack
	World *World
	Opts  ScenarioOptions
	r     *rand.Rand
	n     int
}

// NewSampler seeds a sampler; the same seed gives the same scenarios.
func NewSampler(p *Pack, w *World, seed int64, o ScenarioOptions) *Sampler {
	if o.AmbiguousRate == 0 {
		o.AmbiguousRate = 0.25
	}
	if o.MaxItems == 0 {
		o.MaxItems = 2
	}
	return &Sampler{Pack: p, World: w, Opts: o, r: rand.New(rand.NewSource(seed))}
}

// Skip continues scenario numbering after n existing scenarios.
func (s *Sampler) Skip(n int) { s.n = n }

func (s *Sampler) pick(xs []string) string { return xs[s.r.Intn(len(xs))] }

// Next draws one scenario. It returns an error only if the world can't support any.
func (s *Sampler) Next() (*Scenario, error) {
	for tries := 0; tries < 200; tries++ {
		if sc := s.try(); sc != nil {
			s.n++
			sc.ID = fmt.Sprintf("%s-s%04d", s.World.ID, s.n)
			return sc, nil
		}
	}
	return nil, fmt.Errorf("world %s: could not build a scenario", s.World.ID)
}

// RecordedAtFor picks a weekday moment in the world's second half onwards.
func (s *Sampler) recordedAt() time.Time {
	w := s.World
	for {
		day := 7 + s.r.Intn(w.Days-7)
		t := w.Start.AddDate(0, 0, day)
		if t.Weekday() == time.Saturday || t.Weekday() == time.Sunday {
			continue
		}
		return t.Add(time.Duration(8+s.r.Intn(13))*time.Hour + time.Duration(s.r.Intn(4)*15)*time.Minute)
	}
}

func (s *Sampler) chooseIntent(exclude map[string]bool) string {
	total := 0.0
	var names []string
	for _, in := range Intents {
		if exclude[in.Name] {
			continue
		}
		names = append(names, in.Name)
		w, ok := s.Opts.Weights[in.Name]
		if !ok {
			w = 1
		}
		total += w
	}
	x := s.r.Float64() * total
	for _, n := range names {
		w, ok := s.Opts.Weights[n]
		if !ok {
			w = 1
		}
		if x < w {
			return n
		}
		x -= w
	}
	return names[len(names)-1]
}

type build struct {
	s     *Sampler
	snap  *Snapshot
	scope Scope
	sc    *Scenario
	used  map[string]bool // people already mentioned
}

func (s *Sampler) try() *Scenario {
	at := s.recordedAt()
	snap := TakeSnapshot(s.World, at)
	if len(snap.People) < 3 {
		return nil
	}
	b := &build{s: s, snap: snap, used: map[string]bool{}}
	b.sc = &Scenario{World: s.World.ID, Pack: s.Pack.ID, PackVersion: s.Pack.Version, RecordedAt: at, Expected: Expected{Dates: map[string]string{}}}
	ambiguous := s.r.Float64() < s.Opts.AmbiguousRate && len(b.collisions()) > 0
	switch x := s.r.Float64(); {
	case ambiguous || x < 0.6:
		b.scope = Scope{Kind: "none"}
	case x < 0.85:
		d := snap.Deals[s.r.Intn(len(snap.Deals))]
		b.scope = Scope{Kind: "deal", DealID: d.ID}
	default:
		d := snap.Deals[s.r.Intn(len(snap.Deals))]
		ids := sortedKeys(d.Roles)
		if len(ids) == 0 {
			return nil
		}
		b.scope = Scope{Kind: "meeting", DealID: d.ID, StakeholderID: ids[s.r.Intn(len(ids))]}
	}
	b.sc.Scope = b.scope
	n := 1
	if s.Opts.MaxItems > 1 && s.r.Float64() < 0.35 {
		n = 2
	}
	exclude := map[string]bool{}
	if ambiguous {
		it := b.ambiguousItem()
		if it == nil {
			return nil
		}
		b.sc.Items = append(b.sc.Items, *it)
		n--
	}
	for len(b.sc.Items) < n+boolInt(ambiguous) {
		intent := s.chooseIntent(exclude)
		exclude[intent] = true
		if len(b.sc.Items) > 0 && (intent == "ChitChat_NoOp" || intent == "Ask") {
			continue // small talk and questions come alone
		}
		it := b.item(intent)
		if it == nil {
			if len(exclude) >= len(Intents) {
				return nil
			}
			continue
		}
		b.sc.Items = append(b.sc.Items, *it)
	}
	if len(b.sc.Items) == 0 {
		return nil
	}
	for _, it := range b.sc.Items {
		if it.Mutation != nil {
			b.sc.Expected.Label.Mutations = append(b.sc.Expected.Label.Mutations, *it.Mutation)
		}
	}
	return b.sc
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// collisions are call names shared by several known people at different accounts.
func (b *build) collisions() map[string][]PersonView {
	byName := map[string][]PersonView{}
	for _, p := range b.snap.People {
		byName[p.CallName] = append(byName[p.CallName], p)
	}
	out := map[string][]PersonView{}
	for n, ps := range byName {
		accs := map[string]bool{}
		for _, p := range ps {
			accs[p.AccountID] = true
		}
		if len(ps) > 1 && len(accs) > 1 {
			out[n] = ps
		}
	}
	return out
}

// mention is a unique way to name a person in this snapshot: call name, else an alias, else
// the full name. In a meeting scope with that person, the rep just says 他.
func (b *build) mention(p PersonView) string {
	if b.scope.Kind == "meeting" && b.scope.StakeholderID == p.ID {
		return ""
	}
	for _, cand := range append([]string{p.CallName}, append(p.Aliases, p.Name)...) {
		if len(b.snap.Mentions(cand)) == 1 {
			return cand
		}
	}
	return p.Name
}

func say(mention string) string {
	if mention == "" {
		return "他"
	}
	return mention
}

// person picks a known person not yet mentioned, preferring the scope.
func (b *build) person(onDeal bool) (PersonView, DealView, bool) {
	var deals []DealView
	if b.scope.DealID != "" {
		d, _ := b.snap.Deal(b.scope.DealID)
		deals = []DealView{d}
	} else {
		deals = b.snap.Deals
	}
	if b.scope.Kind == "meeting" && !b.used[b.scope.StakeholderID] {
		p, ok := b.snap.Person(b.scope.StakeholderID)
		d, _ := b.snap.Deal(b.scope.DealID)
		return p, d, ok
	}
	for tries := 0; tries < 30; tries++ {
		d := deals[b.s.r.Intn(len(deals))]
		ids := sortedKeys(d.Roles)
		if len(ids) == 0 {
			continue
		}
		p, ok := b.snap.Person(ids[b.s.r.Intn(len(ids))])
		if ok && !b.used[p.ID] {
			return p, d, true
		}
	}
	return PersonView{}, DealView{}, false
}

// dealWords names a deal unambiguously unless the scope already does.
func (b *build) dealWords(d DealView) string {
	if b.scope.DealID == d.ID {
		return ""
	}
	n := 0
	for _, x := range b.snap.Deals {
		if x.AccountID == d.AccountID {
			n++
		}
	}
	if n > 1 {
		return d.Account + d.Product + "那个单子"
	}
	return d.Account
}

func (b *build) date(future bool) (string, string) {
	for tries := 0; tries < 20; tries++ {
		ph := b.s.pick(DatePhrases)
		d, ok := ResolveDate(ph, b.sc.RecordedAt)
		if !ok || future && !d.After(b.sc.RecordedAt) {
			continue
		}
		b.sc.Expected.Dates[ph] = Day(d)
		return ph, Day(d)
	}
	ph := "明天"
	d, _ := ResolveDate(ph, b.sc.RecordedAt)
	b.sc.Expected.Dates[ph] = Day(d)
	return ph, Day(d)
}

var actionPhrase = map[string]string{"情报收集": "打听了一下里面的情况", "需求挖掘": "聊了聊他们的需求", "商机建立": "确认了要立项", "关系加强": "一起吃了个饭",
	"项目推进": "过了一遍方案", "投标签约": "对了下投标文件", "交付回款": "催了下回款", "市场活动": "在行业会上碰了个面"}

var reactions = []string{"聊得挺好", "挺满意的", "态度还可以", "说回去商量一下"}

func (b *build) ambiguousItem() *Item {
	cols := b.collisions()
	names := sortedKeys(cols)
	name := names[b.s.r.Intn(len(names))]
	ps := cols[name]
	var opts, ids []string
	for _, p := range ps {
		opts = append(opts, p.Name+"（"+p.Account+"）")
		ids = append(ids, p.ID)
		b.used[p.ID] = true
	}
	intent := "LogAction"
	clause := name + "那边" + actionPhrase[b.s.pick(sortedKeys(actionPhrase))] + "，" + b.s.pick(reactions)
	brief := fmt.Sprintf("the rep met %s but doesn't say which one (there are %d people called %s at different accounts: %s)", name, len(ps), name, strings.Join(opts, "、"))
	switch x := b.s.r.Float64(); {
	case x < 0.2:
		intent = "FactChange"
		clause = name + "调走了"
		brief = fmt.Sprintf("%s left their post, without saying which %s (there are %d: %s)", name, name, len(ps), strings.Join(opts, "、"))
	case x < 0.5:
		intent = "UpdatePerson"
		v := b.s.pick(personFacts["recreation"])
		clause = name + v
		brief = fmt.Sprintf("a personal fact about %s (%s), without saying which %s (there are %d: %s)", name, v, name, len(ps), strings.Join(opts, "、"))
	}
	b.sc.Expected.Ambiguous = append(b.sc.Expected.Ambiguous, AmbiguousMention{Mention: name, Candidates: ids})
	b.sc.Expected.Label.Question = &Question{Text: "你说的" + name + "是哪位？", Reason: "ambiguous_person", Options: opts}
	return &Item{Intent: intent, Mention: name, Ambiguous: true, Brief: brief, Clause: clause}
}

// item builds one clear item of the given intent, or nil if the snapshot can't support it.
func (b *build) item(intent string) *Item {
	p, s := b.s.Pack, b.s
	today := Day(b.sc.RecordedAt)
	switch intent {
	case "LogAction":
		per, d, ok := b.person(true)
		if !ok {
			return nil
		}
		b.used[per.ID] = true
		action := s.pick(p.ActionTypes)
		ph, ok := actionPhrase[action]
		if !ok {
			ph = "做了" + action
		}
		m := b.mention(per)
		dw := b.dealWords(d)
		clause := "今天见了" + say(m) + "，" + ph + "，" + s.pick(reactions)
		if dw != "" {
			clause = "今天去" + dw + "见了" + say(m) + "，" + ph + "，" + s.pick(reactions)
		}
		return &Item{Intent: intent, Mention: m, Clause: clause,
			Brief:    fmt.Sprintf("today the rep met %s (%s, %s) about the deal %s and did a %s; say how it went", say(m), per.Name, per.Account, d.Name, action),
			Mutation: &Mutation{Intent: intent, DealID: d.ID, StakeholderID: per.ID, Fields: map[string]string{"action_type": action}, OccurredAt: today}}
	case "CloseTask":
		var cands []Task
		for _, d := range b.snap.Deals {
			if b.scope.DealID != "" && d.ID != b.scope.DealID {
				continue
			}
			for _, t := range d.NextSteps {
				if t.StakeholderID != "" && !b.used[t.StakeholderID] {
					cands = append(cands, t)
				}
			}
		}
		if len(cands) == 0 {
			return nil
		}
		t := cands[s.r.Intn(len(cands))]
		per, ok := b.snap.Person(t.StakeholderID)
		if !ok {
			return nil
		}
		b.used[per.ID] = true
		m := b.mention(per)
		mu := &Mutation{Intent: intent, DealID: t.DealID, StakeholderID: per.ID, Fields: map[string]string{}}
		it := &Item{Intent: intent, Mention: m, Extra: map[string]string{"task": t.What}}
		switch s.pick(TaskStatuses) {
		case "done":
			mu.Fields["task_status"] = "done"
			it.Clause = "跟" + say(m) + "约的那件事办完了"
			it.Brief = fmt.Sprintf("the open next step %q with %s is done", t.What, say(m))
		case "rescheduled":
			ph, due := b.date(true)
			mu.Fields["task_status"], mu.DueDate = "rescheduled", due
			it.DatePhrase = ph
			it.Clause = say(m) + "那边又改到" + ph + "了"
			it.Brief = fmt.Sprintf("the open next step %q with %s was moved to %s (say %q)", t.What, say(m), due, ph)
		default:
			mu.Fields["task_status"] = "dropped"
			it.Clause = say(m) + "那个事先不弄了"
			it.Brief = fmt.Sprintf("the open next step %q with %s is dropped", t.What, say(m))
		}
		it.Mutation = mu
		return it
	case "UpdateDimension":
		var d DealView
		if b.scope.DealID != "" {
			d, _ = b.snap.Deal(b.scope.DealID)
		} else {
			d = b.snap.Deals[s.r.Intn(len(b.snap.Deals))]
		}
		var dims []Dimension
		for _, x := range p.Dimensions {
			if d.Dimensions[x.ID] != "full" {
				dims = append(dims, x)
			}
		}
		if len(dims) == 0 {
			return nil
		}
		dim := dims[s.r.Intn(len(dims))]
		state := map[string]string{"": "half", "half": "full"}[d.Dimensions[dim.ID]]
		rub := map[string]string{"half": dim.Rubric.Half, "full": dim.Rubric.Full}[state]
		dw := b.dealWords(d)
		if dw == "" {
			dw = "这个单子"
		}
		word := map[string]string{"half": "知道个大概了", "full": "摸清楚了"}[state]
		return &Item{Intent: intent, Clause: dw + dim.Label + word,
			Brief:    fmt.Sprintf("about the deal %s, the rep learned something that makes dimension %s %s %s: %s", d.Name, dim.ID, dim.Label, state, rub),
			Mutation: &Mutation{Intent: intent, DealID: d.ID, Fields: map[string]string{"dimension": dim.ID, "dimension_state": state}}}
	case "UpdatePerson":
		per, _, ok := b.person(false)
		if !ok {
			return nil
		}
		var fields []PersonField
		for _, f := range p.PersonFields {
			if !f.ExcludeFromTraining {
				fields = append(fields, f)
			}
		}
		if len(fields) == 0 {
			return nil
		}
		f := fields[s.r.Intn(len(fields))]
		v := s.pick(personFacts[fieldKind(f)])
		b.used[per.ID] = true
		m := b.mention(per)
		return &Item{Intent: intent, Mention: m, Clause: say(m) + v,
			Brief:    fmt.Sprintf("a personal fact about %s (%s): %s (profile field %s %s)", say(m), per.Name, v, f.ID, f.Label),
			Mutation: &Mutation{Intent: intent, StakeholderID: per.ID, Fields: map[string]string{"person_field": f.ID, "value": v}}}
	case "UpsertStakeholder":
		var d DealView
		if b.scope.DealID != "" {
			d, _ = b.snap.Deal(b.scope.DealID)
		} else {
			d = b.snap.Deals[s.r.Intn(len(b.snap.Deals))]
		}
		in := institutionOf(d.Account)
		title := s.pick(in.Titles)
		sur := s.pick(surnames)
		call := sur + title
		if len(b.snap.Mentions(call)) > 0 {
			return nil
		}
		dept := s.pick(in.Depts)
		dw := b.dealWords(d)
		clause := dw + dept + "新来个" + call
		if dw == "" {
			clause = dept + "新来个" + call
		}
		return &Item{Intent: intent, Mention: call, Clause: clause,
			Brief:    fmt.Sprintf("a new person %s joined %s at %s (not in the roster yet)", call, dept, d.Account),
			Mutation: &Mutation{Intent: intent, DealID: d.ID, Fields: map[string]string{"name": call, "title": title}}}
	case "FactChange":
		var d DealView
		if b.scope.DealID != "" {
			d, _ = b.snap.Deal(b.scope.DealID)
		} else {
			d = b.snap.Deals[s.r.Intn(len(b.snap.Deals))]
		}
		dw := b.dealWords(d)
		if dw == "" {
			dw = "这个单子"
		}
		switch x := s.r.Float64(); {
		case x < 0.4:
			return &Item{Intent: intent, Clause: dw + "说今年没预算了", Brief: fmt.Sprintf("the budget for %s was cut", d.Name),
				Mutation: &Mutation{Intent: intent, DealID: d.ID, Fields: map[string]string{"change": "budget_cut"}}}
		case x < 0.7 && len(p.Competitors) > 0:
			c := s.pick(p.Competitors)
			return &Item{Intent: intent, Clause: dw + c + "也进来了", Brief: fmt.Sprintf("competitor %s entered the deal %s", c, d.Name),
				Mutation: &Mutation{Intent: intent, DealID: d.ID, Fields: map[string]string{"change": "competitor_entered", "value": c}}}
		default:
			per, _, ok := b.person(true)
			if !ok {
				return nil
			}
			b.used[per.ID] = true
			m := b.mention(per)
			return &Item{Intent: intent, Mention: m, Clause: say(m) + "调走了", Brief: fmt.Sprintf("%s (%s, %s) left their post", say(m), per.Name, per.Account),
				Mutation: &Mutation{Intent: intent, StakeholderID: per.ID, Fields: map[string]string{"change": "person_left"}}}
		}
	case "StageEvent":
		var events []Stage
		for _, st := range p.Stages {
			if st.EnteredBy == "event" {
				events = append(events, st)
			}
		}
		if len(events) == 0 {
			return nil
		}
		var d DealView
		if b.scope.DealID != "" {
			d, _ = b.snap.Deal(b.scope.DealID)
		} else {
			d = b.snap.Deals[s.r.Intn(len(b.snap.Deals))]
		}
		st := events[s.r.Intn(len(events))]
		dw := b.dealWords(d)
		if dw == "" {
			dw = "这个单子"
		}
		return &Item{Intent: intent, Clause: dw + "已经" + st.Label + "了", Brief: fmt.Sprintf("the deal %s entered stage %s (%s)", d.Name, st.ID, st.Label),
			Mutation: &Mutation{Intent: intent, DealID: d.ID, Fields: map[string]string{"stage": st.ID}}}
	case "CreateTodo", "DraftCollabTicket":
		per, d, ok := b.person(true)
		if !ok {
			return nil
		}
		ph, due := b.date(intent == "DraftCollabTicket")
		var task, clause, brief string
		if intent == "CreateTodo" {
			b.used[per.ID] = true
			task = strings.NewReplacer("{account}", d.Account, "{person}", say(b.mention(per))).Replace(s.pick(todoTasks))
			clause = ph + task
			brief = fmt.Sprintf("a new next step for the deal %s: %s, %s", d.Name, task, ph)
		} else {
			task = s.pick(collabTasks)
			clause = ph + "要个" + task
			if dw := b.dealWords(d); dw != "" {
				clause = dw + ph + "要个" + task
			}
			brief = fmt.Sprintf("the rep needs internal support for the deal %s: %s, by %s", d.Name, task, ph)
		}
		return &Item{Intent: intent, DatePhrase: ph, Clause: clause, Brief: brief,
			Mutation: &Mutation{Intent: intent, DealID: d.ID, Fields: map[string]string{"task": task}, DueDate: due}}
	case "Correct":
		for _, r := range b.snap.Records {
			if r.Intent != "LogAction" || r.StakeholderID == "" || b.used[r.StakeholderID] {
				continue
			}
			rt, _ := time.Parse(time.RFC3339, r.RecordedAt)
			if b.sc.RecordedAt.Sub(rt) > 72*time.Hour {
				break
			}
			wrong, ok := b.snap.Person(r.StakeholderID)
			d, ok2 := b.snap.Deal(r.DealID)
			if !ok || !ok2 {
				continue
			}
			for _, id := range sortedKeys(d.Roles) {
				right, ok := b.snap.Person(id)
				if !ok || id == wrong.ID || b.used[id] {
					continue
				}
				mw, mr := b.mention(wrong), b.mention(right)
				if mw == "" || mr == "" {
					continue
				}
				b.used[wrong.ID], b.used[right.ID] = true, true
				return &Item{Intent: intent, Mention: mr, Clause: "刚才那条记错了，不是" + mw + "，是" + mr,
					Brief:    fmt.Sprintf("the last record about %s should have been about %s (%s)", mw, mr, right.Name),
					Mutation: &Mutation{Intent: intent, DealID: d.ID, StakeholderID: right.ID, Fields: map[string]string{"corrects_stakeholder_id": wrong.ID}}}
			}
		}
		return nil
	case "Ask":
		per, _, ok := b.person(false)
		if !ok {
			return nil
		}
		q := strings.ReplaceAll(s.pick(askQuestions), "{person}", say(b.mention(per)))
		return &Item{Intent: intent, Clause: q, Brief: "the rep asks: " + q,
			Mutation: &Mutation{Intent: intent, Fields: map[string]string{"value": q}}}
	case "ChitChat_NoOp":
		c := s.pick(chitChat)
		return &Item{Intent: intent, Clause: c, Brief: "small talk: " + c, Mutation: &Mutation{Intent: intent}}
	}
	return nil
}

func institutionOf(account string) institution {
	for _, in := range institutions {
		suffix := strings.TrimPrefix(in.Pattern, "{city}")
		if strings.HasSuffix(account, strings.TrimPrefix(suffix, "河南{city}")) {
			return in
		}
	}
	if strings.Contains(account, "大学") || strings.Contains(account, "学院") {
		return institutions[6]
	}
	if strings.Contains(account, "医院") {
		return institutions[4]
	}
	return institutions[0]
}

// TemplateUtterance writes the scenario with its template clauses (the --fake teacher):
// every evidence span is exactly a clause.
func (sc *Scenario) TemplateUtterance() (string, []string) {
	var clauses, evidence []string
	for _, it := range sc.Items {
		clauses = append(clauses, it.Clause)
		if it.Mutation != nil {
			evidence = append(evidence, it.Clause)
		}
	}
	return strings.Join(clauses, "，") + "。", evidence
}

// LabelFor is the expected label with each mutation's evidence filled in, in item order.
func (sc *Scenario) LabelFor(evidence []string) (Label, error) {
	l := Label{Question: sc.Expected.Label.Question}
	i := 0
	for _, it := range sc.Items {
		if it.Mutation == nil {
			continue
		}
		if i >= len(evidence) {
			return l, fmt.Errorf("%d evidence spans for %d mutations", len(evidence), len(sc.Expected.Label.Mutations))
		}
		m := *it.Mutation
		m.Evidence = evidence[i]
		i++
		l.Mutations = append(l.Mutations, m)
	}
	if i != len(evidence) {
		return l, fmt.Errorf("%d evidence spans for %d mutations", len(evidence), i)
	}
	if l.Mutations == nil {
		l.Mutations = []Mutation{}
	}
	return l, nil
}

// Category is the coverage cell of a scenario: <primary intent>/<pack>/<ambiguous|clear>.
func (sc *Scenario) Category() string {
	amb := "clear"
	if len(sc.Expected.Ambiguous) > 0 {
		amb = "ambiguous"
	}
	intent := "none"
	for _, it := range sc.Items {
		if it.Ambiguous || intent == "none" {
			intent = it.Intent
			if it.Ambiguous {
				break
			}
		}
	}
	return intent + "/" + sc.Pack + "/" + amb
}

// Args is a label as call arguments.
func (l Label) Args() json.RawMessage {
	if l.Mutations == nil {
		l.Mutations = []Mutation{}
	}
	b, _ := json.Marshal(l)
	return b
}

// SortedIntents returns the intents of a label, sorted.
func (l Label) SortedIntents() []string {
	var out []string
	for _, m := range l.Mutations {
		out = append(out, m.Intent)
	}
	sort.Strings(out)
	return out
}
