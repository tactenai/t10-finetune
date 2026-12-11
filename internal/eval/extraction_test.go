package eval

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/sales"
)

const packsDir = "../../templates/sales-extractor/configs/packs"

// goldItems makes n gold items for a pack from a fresh eval world written under dir.
func goldItems(t *testing.T, dir, pack string, n int) []ExtractionItem {
	t.Helper()
	packs, err := sales.LoadPacks(packsDir)
	if err != nil {
		t.Fatal(err)
	}
	p := packs[pack]
	w, err := sales.GenerateWorld(p, sales.WorldOptions{Seed: 5, Split: sales.SplitEval})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, w.ID+".json")
	os.WriteFile(path, w.Encode(), 0o644)
	s := sales.NewSampler(p, w, 2, sales.ScenarioOptions{AmbiguousRate: 0.3})
	var out []ExtractionItem
	for i := 0; i < n; i++ {
		sc, _ := s.Next()
		u, ev := sc.TemplateUtterance()
		l, _ := sc.LabelFor(ev)
		at := sc.RecordedAt.Format(time.RFC3339)
		it := sales.GoldItem{ID: sc.ID, Pack: p.ID, PackVersion: p.Version, World: w.ID, AsOf: at, RecordedAt: at, Scope: sc.Scope, Utterance: u,
			Expected: l, Ambiguous: sc.Expected.Ambiguous, Dates: sc.Expected.Dates}
		out = append(out, ExtractionItem{File: "gold/" + pack + ".jsonl", Item: it, Pack: p, World: w, WorldPath: path})
	}
	return out
}

// scripted answers from a table keyed by utterance, and records the tools it was offered.
type scripted struct {
	name    string
	answers map[string]json.RawMessage // utterance → args; missing: text answer
	mu      sync.Mutex
	tools   map[string]string // utterance → tool description
}

func (s *scripted) Name() string { return s.name }

func (s *scripted) Step(_ context.Context, req harness.StepRequest) (harness.StepResult, error) {
	_, u, _ := sales.ParseUserMessage(req.Messages[1].Content)
	s.mu.Lock()
	s.tools[u] = req.Tools[0].Description
	s.mu.Unlock()
	if a, ok := s.answers[u]; ok {
		return harness.StepResult{Message: curation.Message{Role: "assistant", ToolCalls: []curation.ToolCall{{ID: "c", Name: sales.ToolName, Arguments: a}}}}, nil
	}
	return harness.StepResult{Message: curation.Message{Role: "assistant", Content: "我觉得是这样"}}, nil
}

func TestExtractionRunner(t *testing.T) {
	dir := t.TempDir()
	c := goldItems(t, dir, "c74111", 4)
	m := goldItems(t, dir, "meddicc-demo", 2)
	items := append(c, m...)
	perfect := map[string]json.RawMessage{}
	for _, it := range items {
		perfect[it.Item.Utterance] = it.Item.Expected.Args()
	}
	tuned := &scripted{name: "tuned", answers: perfect, tools: map[string]string{}}
	partial := map[string]json.RawMessage{}
	for k, v := range perfect {
		partial[k] = v
	}
	count := map[string]int{}
	for _, it := range items {
		count[it.Item.Utterance]++
	}
	var dropped ExtractionItem
	for _, it := range c {
		if len(it.Item.Expected.Mutations) > 0 && count[it.Item.Utterance] == 1 {
			dropped = it
			break
		}
	}
	delete(partial, dropped.Item.Utterance) // text only: no call
	base := &scripted{name: "base", answers: partial, tools: map[string]string{}}
	r := &ExtractionRunner{Base: base, Tuned: tuned, Items: items, OutDir: dir,
		Sandbox: harness.SandboxConfig{Name: "sales", Builtin: "sales", Packs: packsDir}}
	outs, stopped, err := r.Run(context.Background())
	if err != nil || stopped != "" || len(outs) != 12 {
		t.Fatalf("%d outputs, %q, %v", len(outs), stopped, err)
	}
	// (template sentences like 你好 can repeat across packs; check a sentence only one pack has)
	seen := map[string]int{}
	for _, it := range items {
		seen[it.Item.Utterance]++
	}
	var held ExtractionItem
	for _, it := range m {
		if seen[it.Item.Utterance] == 1 {
			held = it
		}
	}
	if held.Pack == nil || !strings.Contains(tuned.tools[held.Item.Utterance], "meddicc-demo@1") || seen[dropped.Item.Utterance] == 1 && !strings.Contains(tuned.tools[dropped.Item.Utterance], "c74111@3") {
		t.Fatal("items were not offered their own pack's tool")
	}
	saved, err := LoadExtractionOutputs(filepath.Join(dir, "extraction", "outputs.jsonl"))
	if err != nil || len(saved) != 12 {
		t.Fatalf("%d %v", len(saved), err)
	}
	var noCall int
	for _, o := range saved {
		if o.Model == "base" && o.Args == nil {
			noCall++
			if o.Raw != "我觉得是这样" {
				t.Fatalf("raw text not saved: %+v", o)
			}
		}
	}
	if noCall != 1 {
		t.Fatalf("%d no-call outputs", noCall)
	}
	x := ScoreExtraction(items, saved, []string{"meddicc-demo"}, nil)
	if x.Tuned.Overall.ExactMatch != 1 || x.TrainingTuned.F1 != 1 || x.Base.Overall.NoCallRate == 0 || x.TrainingBase.F1 >= 1 {
		t.Fatalf("tuned %+v base %+v", x.Tuned.Overall, x.TrainingBase)
	}
	if _, ok := x.Tuned.ByPack["meddicc-demo"]; !ok || x.TrainingTuned.Items != 4 {
		t.Fatalf("pack split: %+v", x.TrainingTuned)
	}
}

func TestOfflineExtractorUsesOnlyTheContext(t *testing.T) {
	dir := t.TempDir()
	items := goldItems(t, dir, "c74111", 6)
	packs, _ := sales.LoadPacks(packsDir)
	byRef := map[string]*sales.Pack{}
	for _, p := range packs {
		byRef[p.Ref()] = p
	}
	run := func(sub string) []ExtractionOutput {
		r := &ExtractionRunner{Base: harness.OfflineExtractor{Label: "base", Packs: byRef}, Tuned: harness.OfflineExtractor{Label: "tuned", Packs: byRef},
			Items: items, OutDir: filepath.Join(dir, sub), Sandbox: harness.SandboxConfig{Name: "sales", Builtin: "sales", Packs: packsDir}}
		outs, _, err := r.Run(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return outs
	}
	a, b := run("a"), run("b")
	for i := range a {
		if a[i].Args == nil || string(a[i].Args) != string(b[i].Args) {
			t.Fatalf("offline extractor differs between runs or made no call: %s vs %s", a[i].Args, b[i].Args)
		}
	}
	x := ScoreExtraction(items, a, nil, nil)
	if x.Base.Overall.F1 != x.Tuned.Overall.F1 {
		t.Fatal("same extractor, different scores")
	}
	var res Results
	res.Extraction = x
	res.Sanity = map[string]Comparison{"exact": {Base: 1, Tuned: 1, N: 1}}
	if d := Decide(&res, Gate{MinF1Improvement: 0.05}); d.Promote {
		t.Fatalf("no improvement promoted: %v", d.Reasons)
	}
}

func TestExtractorGate(t *testing.T) {
	m := func(f1, guess, invalid float64, amb int) sales.Metrics {
		return sales.Metrics{Items: 10, F1: f1, GuessedRate: guess, InvalidRate: invalid, AmbiguousItems: amb}
	}
	res := func(train [2]sales.Metrics, held [2]sales.Metrics, overall [2]sales.Metrics) *Results {
		return &Results{Sanity: map[string]Comparison{"exact": {Base: 0.8, Tuned: 0.8, N: 5}},
			Extraction: &ExtractionResults{HeldOutPacks: []string{"meddicc-demo"}, TrainingBase: train[0], TrainingTuned: train[1],
				Base:  sales.ExtractionMetrics{Overall: overall[0], ByPack: map[string]sales.Metrics{"meddicc-demo": held[0]}},
				Tuned: sales.ExtractionMetrics{Overall: overall[1], ByPack: map[string]sales.Metrics{"meddicc-demo": held[1]}}}}
	}
	g := Gate{MinF1Improvement: 0.05, HeldOutFloor: 0.3, MaxHeldOutDrop: 0.05, MaxSanityDrop: 0.05}
	ok := res([2]sales.Metrics{m(0.5, 0, 0, 0), m(0.7, 0, 0, 0)}, [2]sales.Metrics{m(0.5, 0, 0, 0), m(0.52, 0, 0, 0)}, [2]sales.Metrics{m(0.5, 0.1, 0.1, 5), m(0.7, 0.1, 0.05, 5)})
	if d := Decide(ok, g); !d.Promote || len(d.Reasons) != 5 {
		t.Fatalf("%v %v", d.Verdict, d.Reasons)
	}
	held := res([2]sales.Metrics{m(0.5, 0, 0, 0), m(0.7, 0, 0, 0)}, [2]sales.Metrics{m(0.5, 0, 0, 0), m(0.35, 0, 0, 0)}, [2]sales.Metrics{m(0.5, 0.1, 0.1, 5), m(0.7, 0.1, 0.1, 5)})
	d := Decide(held, g)
	if d.Promote || !strings.Contains(strings.Join(d.Reasons, "\n"), "held-out pack meddicc-demo: tuned F1 0.350 vs base 0.500 drops 0.150") {
		t.Fatalf("%v", d.Reasons)
	}
	guess := res([2]sales.Metrics{m(0.5, 0, 0, 0), m(0.7, 0, 0, 0)}, [2]sales.Metrics{m(0.5, 0, 0, 0), m(0.5, 0, 0, 0)}, [2]sales.Metrics{m(0.5, 0.1, 0.1, 5), m(0.7, 0.3, 0.1, 5)})
	d = Decide(guess, g)
	if d.Promote || !strings.Contains(strings.Join(d.Reasons, "\n"), "guessed-when-should-ask: tuned 0.300 vs base 0.100") {
		t.Fatalf("%v", d.Reasons)
	}
	none := res([2]sales.Metrics{m(0.5, 0, 0, 0), m(0.7, 0, 0, 0)}, [2]sales.Metrics{}, [2]sales.Metrics{m(0.5, 0, 0, 0), m(0.7, 0, 0, 0)})
	none.Extraction.Base.ByPack, none.Extraction.Tuned.ByPack = nil, nil
	if d := Decide(none, g); !strings.Contains(strings.Join(d.Reasons, "\n"), "held-out pack meddicc-demo: no gold items, unchecked") {
		t.Fatalf("%v", d.Reasons)
	}
}
