package sales

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"
)

// scoreFixture: a snapshot, a known person on one deal, and a gold item expecting a
// LogAction for them and a CreateTodo due next Tuesday.
func scoreFixture(t *testing.T) (*Pack, *Snapshot, GoldItem, Mutation, Mutation) {
	t.Helper()
	p, w := world(t, "c74111", 11, SplitEval)
	at := w.Start.AddDate(0, 0, 37).Add(10 * time.Hour)
	snap := TakeSnapshot(w, at)
	var per PersonView
	for _, x := range snap.People {
		if len(snap.Mentions(x.CallName)) == 1 && len(x.Deals) > 0 {
			per = x
			break
		}
	}
	var deal string
	for d := range per.Deals {
		deal = d
	}
	u := "今天见了" + per.CallName + "，下周二送方案"
	log := Mutation{Intent: "LogAction", DealID: deal, StakeholderID: per.ID, Fields: map[string]string{"action_type": "需求挖掘"}, Evidence: "今天见了" + per.CallName}
	todo := Mutation{Intent: "CreateTodo", DealID: deal, Fields: map[string]string{"task": "送方案"}, Evidence: "下周二送方案", DueDate: "2026-11-24"}
	it := GoldItem{ID: "g1", Pack: p.ID, PackVersion: p.Version, World: w.ID, Utterance: u, Expected: Label{Mutations: []Mutation{log, todo}}}
	return p, snap, it, log, todo
}

func TestScorePartlyRight(t *testing.T) {
	p, snap, it, log, todo := scoreFixture(t)
	wrong := todo
	wrong.DueDate = "2026-11-25"
	s := ScoreItem(p, snap, it, Label{Mutations: []Mutation{log, wrong}}.Args())
	if s.Correct != 1 || s.Expected != 2 || s.Predicted != 2 || s.DateItems != 1 || s.DateOK != 0 || s.Exact || s.IntentMatched != 2 || s.EntityOK != 2 {
		t.Fatalf("%+v", s)
	}
	m := Summarize([]ItemScore{s})
	if m.Precision != 0.5 || m.Recall != 0.5 || m.F1 != 0.5 || m.DateAccuracy != 0 || m.ByIntent["LogAction"].F1 != 1 || m.ByIntent["CreateTodo"].F1 != 0 {
		t.Fatalf("%+v", m)
	}
	if m.TierAgreement != 1 {
		t.Fatalf("a wrong date keeps the tiers: %v", m.TierAgreement)
	}
	if exact := ScoreItem(p, snap, it, it.Expected.Args()); !exact.Exact || exact.Correct != 2 || exact.EvidenceOverlap != 2 {
		t.Fatalf("%+v", exact)
	}
}

func TestScoreNoCallAndInvalid(t *testing.T) {
	p, snap, it, log, _ := scoreFixture(t)
	s := ScoreItem(p, snap, it, nil)
	if !s.NoCall || s.Correct != 0 || s.ByIntent["LogAction"].FN != 1 || !s.Invalid() {
		t.Fatalf("%+v", s)
	}
	bad := log
	bad.StakeholderID = "p_999"
	s = ScoreItem(p, snap, it, Label{Mutations: []Mutation{bad}}.Args())
	if !s.UnknownEntity || s.EntityOK != 0 || s.TierOK != 0 {
		t.Fatalf("%+v", s)
	}
	raw := json.RawMessage(`{"mutations":[{"intent":"LogAction","tier":"write","evidence":"x"}]}`)
	if s := ScoreItem(p, snap, it, raw); !s.TierInLabel || !s.SchemaInvalid {
		t.Fatalf("%+v", s)
	}
}

func TestScoreAskedInsteadOfGuessing(t *testing.T) {
	p, w := world(t, "c74111", 11, SplitEval)
	s := NewSampler(p, w, 9, ScenarioOptions{AmbiguousRate: 1})
	sc, _ := s.Next()
	u, ev := sc.TemplateUtterance()
	l, _ := sc.LabelFor(ev)
	snap := TakeSnapshot(w, sc.RecordedAt)
	it := GoldItem{ID: "g2", Pack: p.ID, Utterance: u, Expected: l, Ambiguous: sc.Expected.Ambiguous}
	asked := ScoreItem(p, snap, it, l.Args())
	if !asked.Asked || asked.Guessed {
		t.Fatalf("%+v", asked)
	}
	guess := l
	guess.Question = nil
	cand := sc.Expected.Ambiguous[0].Candidates[0]
	pv, _ := snap.Person(cand)
	var deal string
	for d := range pv.Deals {
		deal = d
	}
	guess.Mutations = append(guess.Mutations, Mutation{Intent: "LogAction", DealID: deal, StakeholderID: cand, Fields: map[string]string{"action_type": p.ActionTypes[0]}, Evidence: u})
	g := ScoreItem(p, snap, it, guess.Args())
	if g.Asked || !g.Guessed {
		t.Fatalf("%+v", g)
	}
	m := Summarize([]ItemScore{asked, g})
	if m.AmbiguousItems != 2 || m.AskedRate != 0.5 || m.GuessedRate != 0.5 {
		t.Fatalf("%+v", m)
	}
}

func TestAggregateByPack(t *testing.T) {
	p, snap, it, _, _ := scoreFixture(t)
	a := ScoreItem(p, snap, it, it.Expected.Args())
	b := ScoreItem(p, snap, it, nil)
	b.Pack = "meddicc-demo"
	agg := Aggregate([]ItemScore{a, b})
	if agg.ByPack["c74111"].F1 != 1 || agg.ByPack["meddicc-demo"].F1 != 0 || agg.Overall.Items != 2 {
		t.Fatalf("%+v", agg)
	}
	if got := Pooled([]ItemScore{a, b}, []string{"c74111"}); got.F1 != 1 || got.Items != 1 {
		t.Fatalf("%+v", got)
	}
}

// TestRosterResolverMatchesSnapshot: names parsed from the rendered context resolve to the same
// people as the snapshot, so the offline extractor needs only the context.
func TestRosterResolverMatchesSnapshot(t *testing.T) {
	p, w := world(t, "c74111", 11, SplitTrain)
	at := w.Start.AddDate(0, 0, 40).Add(9 * time.Hour)
	snap := TakeSnapshot(w, at)
	cx, err := BuildContext(context.Background(), SnapshotCaller{p, snap}, p, Scope{Kind: "none"})
	if err != nil {
		t.Fatal(err)
	}
	roster, snapR := ParseRoster(cx.System), SnapshotResolver{snap}
	if len(roster) == 0 {
		t.Fatal("no roster parsed")
	}
	for _, n := range snapR.Names() {
		a, b := roster.People(n), snapR.People(n)
		sort.Strings(a)
		sort.Strings(b)
		if strings.Join(a, ",") != strings.Join(b, ",") {
			t.Fatalf("%s: roster %v, snapshot %v", n, a, b)
		}
	}
	u := "今天见了" + snap.People[0].CallName + "，聊得挺好"
	if a, b := BlindExtractWith(p, roster, u), BlindExtract(p, snap, u); string(a.Args()) != string(b.Args()) {
		t.Fatalf("%s\n%s", a.Args(), b.Args())
	}
}
