package sales

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

const packDir = "../../templates/sales-extractor/configs/packs/"

func loadPack(t *testing.T, name string) *Pack {
	t.Helper()
	p, err := LoadPack(packDir + name + ".yaml")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestShippedPacks(t *testing.T) {
	c := loadPack(t, "c74111")
	if got := c.Summary(); !strings.Contains(got, "pack c74111 version 3") || !strings.Contains(got, "7 stages, 4 roles, 4 person fields, 12 dimensions, 2 markers (12 criteria), 8 action types") {
		t.Fatal(got)
	}
	m := loadPack(t, "meddicc-demo")
	if m.Roles[0].ID == c.Roles[0].ID || len(m.Dimensions) == len(c.Dimensions) || m.Stages[0].ID == c.Stages[0].ID {
		t.Fatal("the held-out pack is not structurally different")
	}
	if ex := c.Excluded(); len(ex) != 1 || !strings.Contains(ex[0], "指导目标报价") {
		t.Fatal(ex)
	}
}

func TestPackValidation(t *testing.T) {
	valid := `pack:
  id: x
  version: 1
  vocabulary: {deal: 单子}
  stages: [{id: a, label: A}]
  roles: [{id: D, label: 拍板人}]
  person_fields: [{id: F, label: 家庭}]
  dimensions:
    - {id: C1, label: one, group: k, points: 5, rubric: {half: h, full: f}}
  markers: [{id: plus, label: 内线, needs: 1, criteria: [{id: c1, label: x}]}]
  action_types: [拜访]
`
	if _, err := ParsePack("ok", []byte(valid)); err != nil {
		t.Fatal(err)
	}
	for _, section := range []string{"vocabulary", "stages", "roles", "person_fields", "dimensions", "markers", "action_types"} {
		var kept []string
		skip := false
		for _, line := range strings.Split(valid, "\n") {
			if strings.HasPrefix(line, "  "+section+":") {
				skip = true
				continue
			}
			if skip && strings.HasPrefix(line, "    ") {
				continue
			}
			skip = false
			kept = append(kept, line)
		}
		_, err := ParsePack("p", []byte(strings.Join(kept, "\n")))
		if err == nil || !strings.Contains(err.Error(), "missing section "+section) {
			t.Errorf("without %s: %v", section, err)
		}
	}
	dup := strings.Replace(valid, "    - {id: C1,", "    - {id: C2, label: a, group: k, points: 5, rubric: {half: h, full: f}}\n    - {id: C2,", 1)
	_, err := ParsePack("p", []byte(dup))
	var pe *PackError
	if !errors.As(err, &pe) || !strings.Contains(err.Error(), "dimensions: duplicate id C2") {
		t.Fatalf("duplicate: %v", err)
	}
	tier := strings.Replace(valid, "  action_types:", "  tiers: {StageEvent: write}\n  action_types:", 1)
	if _, err := ParsePack("p", []byte(tier)); err == nil || !strings.Contains(err.Error(), "`tiers` is not a pack setting") {
		t.Fatalf("tiers: %v", err)
	}
	if _, err := ParsePack("p", []byte(strings.Replace(valid, "  action_types:", "  colour: red\n  action_types:", 1))); err == nil {
		t.Fatal("unknown field accepted")
	}
}

func TestIntentTable(t *testing.T) {
	if len(Intents) != 12 {
		t.Fatalf("%d intents", len(Intents))
	}
	want := map[string]Tier{"LogAction": TierWrite, "UpsertStakeholder": TierAskFirst, "StageEvent": TierAskFirst, "DraftCollabTicket": TierAlwaysConfirm, "Ask": TierNoWrite}
	for n, tier := range want {
		if in, _ := IntentByName(n); in.Tier != tier {
			t.Errorf("%s tier %s", n, in.Tier)
		}
	}
}

func TestToolSchema(t *testing.T) {
	c := loadPack(t, "c74111")
	ok := `{"mutations":[{"intent":"UpdateDimension","deal_id":"deal_001","fields":{"dimension":"C3","dimension_state":"half"},"evidence":"立项报告报上去了"}]}`
	if err := ValidateArgs(c, json.RawMessage(ok)); err != nil {
		t.Fatal(err)
	}
	if err := ValidateArgs(c, json.RawMessage(strings.Replace(ok, `"C3"`, `"C9"`, 1))); err == nil {
		t.Fatal("unknown dimension accepted")
	}
	if err := ValidateArgs(c, json.RawMessage(strings.Replace(ok, `"evidence"`, `"tier":"write","evidence"`, 1))); err == nil {
		t.Fatal("tier accepted")
	}
	if strings.Contains(string(ToolDef(c).InputSchema), "tier") {
		t.Fatal("schema mentions a tier")
	}
}

func world(t *testing.T, pack string, seed int64, split string) (*Pack, *World) {
	t.Helper()
	p := loadPack(t, pack)
	w, err := GenerateWorld(p, WorldOptions{Seed: seed, Split: split})
	if err != nil {
		t.Fatal(err)
	}
	return p, w
}

func TestWorldDeterministicWithCollisions(t *testing.T) {
	p, a := world(t, "c74111", 7, SplitTrain)
	b, _ := GenerateWorld(p, WorldOptions{Seed: 7, Split: SplitTrain})
	if !bytes.Equal(a.Encode(), b.Encode()) || a.Hash() != b.Hash() {
		t.Fatal("same seed, different world")
	}
	c, _ := GenerateWorld(p, WorldOptions{Seed: 7, Split: SplitEval})
	if c.Hash() == a.Hash() || c.ID != "eval-c74111-7" {
		t.Fatal("eval world equals train world")
	}
	same, similar := 0, 0
	for _, col := range a.Collisions {
		switch col.Kind {
		case "same_call_name":
			same++
		case "similar_account":
			similar++
		}
	}
	if same < 1 || similar < 1 || !strings.Contains(a.Summary(), "same_call_name") {
		t.Fatalf("collisions: %+v", a.Collisions)
	}
	multi := map[string]int{}
	for _, d := range a.Deals {
		multi[d.AccountID]++
	}
	ok := false
	for _, n := range multi {
		ok = ok || n > 1
	}
	if !ok || !a.Synthetic {
		t.Fatal("no multi-deal account or not synthetic")
	}
}

func TestLedgerCorrectionsAppendOnly(t *testing.T) {
	var w *World
	for seed := int64(1); seed < 30; seed++ {
		_, w = world(t, "c74111", seed, SplitTrain)
		for _, r := range w.Ledger {
			if r.Corrects != "" {
				goto found
			}
		}
	}
	t.Fatal("no correction in 30 worlds")
found:
	ids := map[string]LedgerRecord{}
	for _, r := range w.Ledger {
		if _, dup := ids[r.ID]; dup {
			t.Fatalf("record %s twice", r.ID)
		}
		ids[r.ID] = r
	}
	for _, r := range w.Ledger {
		if r.Corrects == "" {
			continue
		}
		orig, ok := ids[r.Corrects]
		if !ok || !orig.RecordedAt.Before(r.RecordedAt) || orig.StakeholderID == r.StakeholderID {
			t.Fatalf("correction %+v of %+v", r, orig)
		}
		// The original is unchanged and still in every later snapshot's records.
		snap := TakeSnapshot(w, r.RecordedAt.Add(time.Minute))
		seen := false
		for _, rv := range snap.Records {
			seen = seen || rv.ID == orig.ID && rv.StakeholderID == orig.StakeholderID
		}
		if !seen {
			t.Fatal("the corrected record disappeared from the snapshot")
		}
	}
}

func TestSnapshotNoFutureFacts(t *testing.T) {
	_, w := world(t, "c74111", 3, SplitTrain)
	// Find a dimension fact and look just before and just after it was recorded.
	for _, r := range w.Ledger {
		for _, f := range r.Facts {
			if f.Kind != "dimension" {
				continue
			}
			before := TakeSnapshot(w, r.RecordedAt)
			after := TakeSnapshot(w, r.RecordedAt.Add(time.Second))
			db, _ := before.Deal(f.DealID)
			da, _ := after.Deal(f.DealID)
			if da.Dimensions[f.Key] != f.Value {
				t.Fatalf("after: %v", da.Dimensions)
			}
			if f.Value == "half" && db.Dimensions[f.Key] != "" {
				t.Fatalf("known before it was recorded: %v", db.Dimensions)
			}
			for _, rv := range before.Records {
				if rv.ID == r.ID {
					t.Fatal("record visible before its recorded_at")
				}
			}
			again := TakeSnapshot(w, r.RecordedAt)
			b1, _ := json.Marshal(before)
			b2, _ := json.Marshal(again)
			if !bytes.Equal(b1, b2) {
				t.Fatal("snapshot not deterministic")
			}
			return
		}
	}
	t.Fatal("no dimension fact")
}

func TestResolveDate(t *testing.T) {
	wed := time.Date(2026, 11, 18, 9, 30, 0, 0, CST)
	if wed.Weekday() != time.Wednesday {
		t.Fatal(wed.Weekday())
	}
	for ph, want := range map[string]string{"下周二": "2026-11-24", "今天": "2026-11-18", "明天": "2026-11-19", "这周五": "2026-11-20", "周五": "2026-11-20", "周一": "2026-11-23", "下周日": "2026-11-29", "月底": "2026-11-30", "25号": "2026-11-25", "5号": "2026-12-05"} {
		got, ok := ResolveDate(ph, wed)
		if !ok || Day(got) != want {
			t.Errorf("%s: %s %v, want %s", ph, Day(got), ok, want)
		}
	}
}

func TestTemplateScenariosPassTheirChecks(t *testing.T) {
	for _, pack := range []string{"c74111", "meddicc-demo"} {
		p, w := world(t, pack, 11, SplitTrain)
		s := NewSampler(p, w, 5, ScenarioOptions{AmbiguousRate: 0.3})
		intents, amb := map[string]bool{}, 0
		for i := 0; i < 150; i++ {
			sc, err := s.Next()
			if err != nil {
				t.Fatal(err)
			}
			u, ev := sc.TemplateUtterance()
			l, err := sc.LabelFor(ev)
			if err != nil {
				t.Fatal(err)
			}
			snap := TakeSnapshot(w, sc.RecordedAt)
			probs := CheckLabel(CheckInput{Pack: p, Snapshot: snap, Utterance: u, RecordedAt: sc.RecordedAt, Args: l.Args(), Expected: &sc.Expected, MinChars: 2, MaxChars: 200})
			if len(probs) > 0 {
				t.Fatalf("%s %q %s: %v", pack, u, l.Args(), probs)
			}
			for _, m := range l.Mutations {
				intents[m.Intent] = true
			}
			if len(sc.Expected.Ambiguous) > 0 {
				amb++
				if l.Question == nil || len(l.Question.Options) < 2 {
					t.Fatalf("ambiguous scenario without a question: %+v", sc)
				}
			}
		}
		if len(intents) < 10 || amb == 0 {
			t.Fatalf("%s: intents %v, ambiguous %d", pack, intents, amb)
		}
	}
}

// TestAmbiguousTargetAsksAndGuessIsFlagged: the label asks one question; naming one of the
// people instead is flagged guessed_ambiguous.
func TestAmbiguousTargetAsksAndGuessIsFlagged(t *testing.T) {
	p, w := world(t, "c74111", 11, SplitTrain)
	s := NewSampler(p, w, 9, ScenarioOptions{AmbiguousRate: 1})
	sc, err := s.Next()
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.Expected.Ambiguous) != 1 || sc.Expected.Label.Question == nil || sc.Expected.Label.Question.Reason != "ambiguous_person" {
		t.Fatalf("%+v", sc.Expected)
	}
	u, ev := sc.TemplateUtterance()
	l, _ := sc.LabelFor(ev)
	a := sc.Expected.Ambiguous[0]
	snap := TakeSnapshot(w, sc.RecordedAt)
	pv, _ := snap.Person(a.Candidates[0])
	var deal string
	for d := range pv.Deals {
		deal = d
	}
	guess := l
	guess.Question = nil
	guess.Mutations = append(guess.Mutations, Mutation{Intent: "LogAction", DealID: deal, StakeholderID: a.Candidates[0], Fields: map[string]string{"action_type": p.ActionTypes[0]}, Evidence: strings.Split(u, "，")[0]})
	probs := CheckLabel(CheckInput{Pack: p, Snapshot: snap, Utterance: u, RecordedAt: sc.RecordedAt, Args: guess.Args(), Expected: &sc.Expected})
	if !contains(Flags(probs), FlagGuessed) {
		t.Fatalf("%v", probs)
	}
}

func TestEachFlag(t *testing.T) {
	p, w := world(t, "c74111", 11, SplitTrain)
	at := w.Start.AddDate(0, 0, 37).Add(10 * time.Hour) // a Wednesday
	snap := TakeSnapshot(w, at)
	person, deal := snap.People[0], ""
	for d := range person.Deals {
		deal = d
	}
	u := "今天见了" + person.CallName + "，聊得挺好，下周二再约"
	good := Mutation{Intent: "LogAction", DealID: deal, StakeholderID: person.ID, Fields: map[string]string{"action_type": "需求挖掘"}, Evidence: "今天见了" + person.CallName}
	due, _ := ResolveDate("下周二", at)
	todo := Mutation{Intent: "CreateTodo", DealID: deal, Fields: map[string]string{"task": "再约"}, Evidence: "下周二再约", DueDate: Day(due)}
	exp := &Expected{Label: Label{Mutations: []Mutation{good, todo}}, Dates: map[string]string{"下周二": Day(due)}}
	run := func(l Label, raw string) []string {
		args := l.Args()
		if raw != "" {
			args = json.RawMessage(raw)
		}
		return Flags(CheckLabel(CheckInput{Pack: p, Snapshot: snap, Utterance: u, RecordedAt: at, Args: args, Expected: exp, MinChars: 6, MaxChars: 200}))
	}
	if f := run(Label{Mutations: []Mutation{good, todo}}, ""); len(f) != 0 {
		t.Fatalf("good label flagged %v", f)
	}
	mod := func(f func(*Mutation)) Label {
		m := good
		m.Fields = map[string]string{"action_type": "需求挖掘"}
		f(&m)
		return Label{Mutations: []Mutation{m, todo}}
	}
	cases := map[string]Label{
		FlagUnknownEntity: mod(func(m *Mutation) { m.StakeholderID = "p_999" }),
		FlagEvidence:      mod(func(m *Mutation) { m.Evidence = "他说预算批了" }),
		FlagUnknownIntent: mod(func(m *Mutation) { m.Intent = "Gossip" }),
		FlagPackID:        mod(func(m *Mutation) { m.Fields["action_type"] = "喝茶" }),
		FlagMissingField:  mod(func(m *Mutation) { m.DealID = "" }),
		FlagExcluded:      mod(func(m *Mutation) { m.Fields["criterion"] = "star-5" }),
		FlagMismatch:      mod(func(m *Mutation) { m.Fields["action_type"] = "关系加强" }),
		FlagWrongDate:     {Mutations: []Mutation{good, func() Mutation { x := todo; x.DueDate = "2026-11-25"; return x }()}},
	}
	for flag, l := range cases {
		if f := run(l, ""); !contains(f, flag) {
			t.Errorf("%s: got %v", flag, f)
		}
	}
	tiered := strings.Replace(string(Label{Mutations: []Mutation{good, todo}}.Args()), `"evidence"`, `"tier":"write","evidence"`, 1)
	if f := run(Label{}, tiered); !contains(f, FlagHasTier) {
		t.Errorf("tier: %v", f)
	}
	two := `{"mutations":[],"question":{"text":"a","reason":"unclear"},"question":{"text":"b","reason":"unclear"}}`
	if f := run(Label{}, two); !contains(f, FlagQuestions) {
		t.Errorf("questions: %v", f)
	}
	short := CheckLabel(CheckInput{Pack: p, Snapshot: snap, Utterance: "嗯", Args: Label{Mutations: []Mutation{}}.Args(), MinChars: 6})
	if !contains(Flags(short), FlagUtteranceLength) {
		t.Error("length")
	}
}

func TestDryRunAndContext(t *testing.T) {
	p, w := world(t, "c74111", 11, SplitTrain)
	at := w.Start.AddDate(0, 0, 30).Add(15 * time.Hour)
	snap := TakeSnapshot(w, at)
	before, _ := json.Marshal(snap)
	d := snap.Deals[0]
	args := Label{Mutations: []Mutation{
		{Intent: "StageEvent", DealID: d.ID, Fields: map[string]string{"stage": "won_unsigned"}, Evidence: "中标了"},
		{Intent: "UpdatePerson", StakeholderID: "p_999", Fields: map[string]string{"person_field": "R", "value": "钓鱼"}, Evidence: "钓鱼"},
	}}.Args()
	v, err := HandleTool(p, snap, ToolName, args)
	if err != nil {
		t.Fatal(err)
	}
	res := v.(*DryRunResult)
	if res.Mutations[0].Tier != TierAskFirst || res.Mutations[0].Error != "" || res.Mutations[1].Error != FlagUnknownEntity || res.Written {
		t.Fatalf("%+v", res)
	}
	after, _ := json.Marshal(snap)
	if !bytes.Equal(before, after) {
		t.Fatal("dry run changed the snapshot")
	}
	c, err := BuildContext(context.Background(), SnapshotCaller{p, snap}, p, Scope{Kind: "deal", DealID: d.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"方法包 c74111@3", "C2 拍板人的燃眉之急", snap.People[0].ID, d.ID, "说话位置：打开的商机 " + d.ID, "记录时间 " + at.Format(time.RFC3339)} {
		if !strings.Contains(c.System, want) {
			t.Fatalf("context lacks %q:\n%s", want, c.System)
		}
	}
	if strings.Contains(c.System, "指导目标报价") || strings.Contains(c.System, "write") {
		t.Fatal("context shows an excluded criterion or a tier")
	}
}
