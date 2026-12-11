package eval

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
)

var ctx = context.Background()

func rec(id, q, a string) Record {
	return Record{ID: id, Messages: []curation.Message{{Role: "user", Content: q}, {Role: "assistant", Content: a}}}
}

var (
	testRecs = []Record{
		rec("t1", "How long do refunds take?", "Refunds are issued within 14 days of receiving the return."),
		rec("t2", "Do you refund shipping?", "Shipping is refunded only if the item arrived damaged or was wrong."),
	}
	sanityRecs = []Record{rec("s1", "What is 12 times 7?", "84"), rec("s2", "Capital of France?", "Paris")}
	cfg        = Config{Metrics: []MetricConfig{{Name: "exact", Type: "exact_match"}, {Name: "days", Type: "regex", Pattern: `\d+ days`}, {Name: "judge", Type: "judge"}},
		SanitySet: "x", SanityMetric: "exact"}
)

func judge() *llm.Client {
	return &llm.Client{Model: &llm.Fake{ModelName: "judge-m", Respond: llm.DryRunResponder}, Pricing: llm.Pricing{InputPerM: 1, OutputPerM: 1}}
}

func runEval(t *testing.T, tuned *FakeModel) (*Results, string) {
	t.Helper()
	dir := t.TempDir()
	r := &Runner{Config: cfg, Base: NewFakeModel("base", sanityRecs), Tuned: tuned, Judge: judge(), OutDir: dir}
	res, err := r.Run(ctx, "run-x", ExamplesFrom("test", testRecs), ExamplesFrom("sanity", sanityRecs))
	if err != nil {
		t.Fatal(err)
	}
	return res, dir
}

func TestBaseVsTunedSameExamplesAndSettings(t *testing.T) {
	tuned := NewFakeModel("tuned", sanityRecs, testRecs)
	res, dir := runEval(t, tuned)
	ex := res.Test["exact"]
	if ex.N != 2 || ex.Base != 0 || ex.Tuned != 1 {
		t.Fatalf("exact %+v", ex)
	}
	if res.Test["days"].Tuned != 0.5 || res.Sanity["exact"].Base != 1 || res.Sanity["exact"].Tuned != 1 {
		t.Fatalf("results %+v / %+v", res.Test, res.Sanity)
	}
	if res.Judge == nil || res.Judge.Model != "judge-m" || res.Judge.PromptVersion != "eval-judge@v1" || res.Judge.Rubric == "" {
		t.Fatalf("judge info %+v", res.Judge)
	}
	outs, err := LoadOutputs(filepath.Join(dir, "outputs.jsonl"))
	if err != nil || len(outs) != 4 || outs[0].Base == "" || outs[0].Tuned == "" {
		t.Fatalf("saved outputs %+v %v", outs, err)
	}
}

func TestMetrics(t *testing.T) {
	RegisterMetric("starts_with_yes", func(out, _ string) float64 {
		if strings.HasPrefix(strings.ToLower(out), "yes") {
			return 1
		}
		return 0
	})
	o := &Output{Reference: "Within 14 days."}
	s := &Scorer{}
	for _, c := range []struct {
		m    MetricConfig
		text string
		want float64
	}{
		{MetricConfig{Type: "exact_match"}, "within 14 days", 1},
		{MetricConfig{Type: "exact_match"}, "within 15 days", 0},
		{MetricConfig{Type: "contains"}, "Refunds arrive within 14 days, usually.", 1},
		{MetricConfig{Type: "regex", Pattern: `^\d`}, "14 days", 1},
		{MetricConfig{Type: "starts_with_yes"}, "Yes, within 14 days", 1},
	} {
		got, err := s.one(ctx, c.m, o, c.text)
		if err != nil || got != c.want {
			t.Errorf("%s on %q: %v %v", c.m.Type, c.text, got, err)
		}
	}
	if _, err := s.one(ctx, MetricConfig{Type: "judge"}, o, "x"); err == nil {
		t.Error("judge without a judge model should fail")
	}
}

func TestRecomputeWithoutModelCalls(t *testing.T) {
	tuned := NewFakeModel("tuned", sanityRecs, testRecs)
	_, dir := runEval(t, tuned)
	c := Config{Metrics: []MetricConfig{{Name: "mentions_refund", Type: "regex", Pattern: `(?i)refund`}}, SanityMetric: "mentions_refund"}
	res, _, err := Recompute(ctx, filepath.Join(dir, "outputs.jsonl"), c, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Test["mentions_refund"].Tuned != 1 || res.Test["mentions_refund"].Base != 0 {
		t.Fatalf("recomputed %+v", res.Test)
	}
}

func TestGate(t *testing.T) {
	g := Gate{Metric: "exact", MinImprovement: 0.1, MaxSanityDrop: 0.05}
	good := &Results{Test: map[string]Comparison{"exact": {Base: 0.2, Tuned: 0.6, N: 10}}, Sanity: map[string]Comparison{"exact": {Base: 0.9, Tuned: 0.88, N: 10}}}
	if d := Decide(good, g); !d.Promote || d.Verdict != "promote" || !strings.Contains(strings.Join(d.Reasons, ";"), "+0.400") {
		t.Fatalf("promote case: %+v", d)
	}
	short := &Results{Test: map[string]Comparison{"exact": {Base: 0.5, Tuned: 0.55, N: 10}}, Sanity: good.Sanity}
	if d := Decide(short, g); d.Promote || !strings.Contains(strings.Join(d.Reasons, ";"), "short of the required +0.100 by 0.050") {
		t.Fatalf("insufficient case: %+v", d)
	}
	forgot := &Results{Test: good.Test, Sanity: map[string]Comparison{"exact": {Base: 0.9, Tuned: 0.7, N: 10}}}
	if d := Decide(forgot, g); d.Promote || !strings.Contains(strings.Join(d.Reasons, ";"), "forgetting") {
		t.Fatalf("regression case: %+v", d)
	}
}

func TestFeedbackSeedsCannotBeApproved(t *testing.T) {
	s, err := curation.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	outs := []Output{
		{ID: "t1", Set: "test", Prompt: []llm.Message{{Role: "user", Content: "hard q"}}, Reference: "ref", TunedScores: map[string]float64{"exact": 0}},
		{ID: "t2", Set: "test", Prompt: []llm.Message{{Role: "user", Content: "easy q"}}, Reference: "ref", TunedScores: map[string]float64{"exact": 1}},
		{ID: "s1", Set: "sanity", Prompt: []llm.Message{{Role: "user", Content: "q"}}, Reference: "r", TunedScores: map[string]float64{"exact": 0}},
	}
	ids, err := Feedback(ctx, s, outs, "exact", 0.5, "run-x", "abc123")
	if err != nil || len(ids) != 1 {
		t.Fatalf("%v %v", ids, err)
	}
	r, _ := s.Get(ctx, ids[0])
	if r.Provenance.Origin != curation.OriginEvalFail || r.State != curation.StateDraft {
		t.Fatalf("record %+v", r)
	}
	if err := s.SetState(ctx, curation.Author{Name: "alice", Kind: curation.Human}, r.ID, curation.StateApproved, ""); err == nil {
		t.Fatal("a test case was approved for training")
	}
}

func TestConfigValidation(t *testing.T) {
	errs := Validate(Config{Metrics: []MetricConfig{{Name: "a", Type: "regex"}}}, Gate{Metric: "b", MinImprovement: 2})
	joined := strings.Join(errs, "\n")
	for _, want := range []string{"pattern", "sanity_set", `"b" is not one of`, "min_improvement"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}
}
