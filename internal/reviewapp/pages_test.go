package reviewapp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/eval"
	"t10-finetune/internal/providers"
	"t10-finetune/internal/registry"
	"t10-finetune/internal/runs"
	"t10-finetune/internal/sales"
)

// local is the app serving a project folder, for the runs, registry, sales and checks pages.
func local(t *testing.T) (*fixture, string) {
	t.Helper()
	f := setup(t, nil)
	f.srv.Dir = t.TempDir()
	return f, f.srv.Dir
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	b, _ := json.MarshalIndent(v, "", "  ")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// rejectedExtractor writes a fake extraction run whose held-out pack fell below its floor.
func rejectedExtractor(t *testing.T, dir string) *runs.Manifest {
	t.Helper()
	m := &runs.Manifest{RunID: "r_20261207_a", Provider: "fake", DatasetVersion: "ds-1234", SubmittedAt: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC),
		Config: runs.Config{Name: "sales-extractor", BaseModel: "qwen-7b", Method: "lora"},
		Job:    providers.Job{ID: "ftjob-1", Status: providers.StatusSucceeded}, Result: &providers.Result{Type: "hosted", ModelID: "fake:tuned-1"}}
	writeJSON(t, filepath.Join(dir, "runs", m.RunID, "manifest.json"), m)
	x := &eval.ExtractionResults{HeldOutPacks: []string{"meddicc-demo"},
		Gold: []eval.GoldFile{{Path: "data/gold/eval-c74111-2.jsonl", SHA256: "aa11", Items: 8, Pack: "c74111", PackVersion: 1},
			{Path: "data/gold/eval-meddicc-demo-2.jsonl", SHA256: "bb22", Items: 6, Pack: "meddicc-demo", PackVersion: 1, HeldOut: true}},
		Base:          sales.ExtractionMetrics{ByPack: map[string]sales.Metrics{"c74111": {Items: 8, F1: 0.40}, "meddicc-demo": {Items: 6, F1: 0.50}}},
		Tuned:         sales.ExtractionMetrics{ByPack: map[string]sales.Metrics{"c74111": {Items: 8, F1: 0.80}, "meddicc-demo": {Items: 6, F1: 0.30}}},
		TrainingBase:  sales.Metrics{Items: 8, F1: 0.40},
		TrainingTuned: sales.Metrics{Items: 8, F1: 0.80}}
	res := &eval.Results{RunID: m.RunID, BaseModel: "qwen-7b", TunedModel: "fake:tuned-1", Extraction: x, At: time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)}
	d := eval.Decide(res, eval.Gate{MinF1Improvement: 0.05, HeldOutFloor: 0.45, MaxHeldOutDrop: 0.5})
	res.Decision = &d
	writeJSON(t, filepath.Join(dir, "runs", m.RunID, "eval", "results.json"), res)
	return m
}

func TestRunsPages(t *testing.T) {
	f, dir := local(t)
	m := rejectedExtractor(t, dir)
	code, body := f.get(t, "/runs")
	if code != 200 || !strings.Contains(body, m.RunID) || !strings.Contains(body, `tag bad">reject`) || !strings.Contains(body, "succeeded") {
		t.Fatalf("runs page %d:\n%s", code, body)
	}
	code, body = f.get(t, "/runs/"+m.RunID)
	if code != 200 {
		t.Fatalf("run page %d", code)
	}
	for _, want := range []string{
		`tag bad">reject`,
		`tag bad">failed</span> held-out pack meddicc-demo: tuned F1 0.300 is below the floor 0.450`,
		`tag good">passed</span> mutation F1 (training packs): tuned 0.800 vs base 0.400`,
		`tag good">passed</span> invalid calls`,
		`tag warn">unchecked</span> guessed-when-should-ask`,
		`meddicc-demo <span class="tag warn">held out</span>`,
		"bb22", "data/gold/eval-meddicc-demo-2.jsonl", "ftjob-1", "ds-1234",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("run page lacks %q", want)
		}
	}
	if code, _ := f.get(t, "/runs/..%2f..%2fetc"); code != 404 {
		t.Errorf("a path as a run id: %d", code)
	}
	if code, _ := f.get(t, "/runs/r_missing"); code != 404 {
		t.Errorf("missing run: %d", code)
	}
	// Without a project folder (the module embeds the app) the pages aren't there.
	f.srv.Dir = ""
	if code, _ := f.get(t, "/runs"); code != 404 {
		t.Errorf("runs without a project folder: %d", code)
	}
	if _, body := f.get(t, "/queue"); strings.Contains(body, `href="/runs"`) {
		t.Error("runs link shown without a project folder")
	}
}

// Results saved before gate rules had outcomes still show every reason.
func TestRunPageOlderResults(t *testing.T) {
	f, dir := local(t)
	m := rejectedExtractor(t, dir)
	p := filepath.Join(dir, "runs", m.RunID, "eval", "results.json")
	res, _ := eval.LoadResults(filepath.Dir(p))
	res.Decision.Checks = nil
	writeJSON(t, p, res)
	_, body := f.get(t, "/runs/"+m.RunID)
	if !strings.Contains(body, "held-out pack meddicc-demo: tuned F1 0.300 is below the floor 0.450") || strings.Contains(body, `tag good">passed`) {
		t.Fatalf("older results:\n%s", body)
	}
}

// registered builds a dataset from two approved records, points a run at it and registers it.
func registered(t *testing.T, f *fixture, dir string, m *runs.Manifest, chat bool) string {
	t.Helper()
	for _, q := range []string{"How do refunds work?", "Can I return a gift?"} {
		r := f.queued(t, q, "Within 14 days.", 0)
		if err := f.s.SetState(ctx, alice, r.ID, curation.StateApproved, ""); err != nil {
			t.Fatal(err)
		}
	}
	f.srv.DatasetsDir = filepath.Join(dir, "data", "canonical")
	v, err := datasets.Build(ctx, f.s, datasets.BuildOptions{OutDir: f.srv.DatasetsDir, Ratios: datasets.Ratios{Train: 1}})
	if err != nil {
		t.Fatal(err)
	}
	m.DatasetVersion = v.Manifest.Version
	writeJSON(t, filepath.Join(dir, "runs", m.RunID, "manifest.json"), m)
	if chat {
		res := &eval.Results{RunID: m.RunID, Test: map[string]eval.Comparison{"exact_match": {Base: 0.5, Tuned: 0.7, N: 20}},
			Sanity: map[string]eval.Comparison{"sanity": {Base: 0.9, Tuned: 0.88, N: 10}}}
		d := eval.Decide(res, eval.Gate{Metric: "exact_match", MinImprovement: 0.1, MaxSanityDrop: 0.05})
		res.Decision = &d
		writeJSON(t, filepath.Join(dir, "runs", m.RunID, "eval", "results.json"), res)
	}
	rec, err := registry.FromRun(filepath.Join(dir, "runs"), m.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.Save(filepath.Join(dir, "registry"), rec); err != nil {
		t.Fatal(err)
	}
	return v.Manifest.Version
}

func TestRegistryLineagePage(t *testing.T) {
	f, dir := local(t)
	m := rejectedExtractor(t, dir)
	version := registered(t, f, dir, m, false)
	code, body := f.get(t, "/registry/"+m.RunID)
	if code != 200 {
		t.Fatalf("lineage page %d:\n%s", code, body)
	}
	for _, want := range []string{
		"ftjob-1", `href="/datasets/` + version + `"`, `href="/datasets/` + version + `/runs"`,
		"data/gold/eval-meddicc-demo-2.jsonl", "bb22", "aa11", // gold files with their hashes
		`meddicc-demo <span class="tag warn">held out</span></td><td>6</td><td>0.500</td><td>0.300</td>`, // per-pack F1, held out marked
		"alice · 2", `href="/records/`, "train 2",
		"held-out pack meddicc-demo: tuned F1 0.300 is below the floor 0.450",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("lineage page lacks %q", want)
		}
	}
	if strings.Contains(body, "couldn't be traced") {
		t.Error("lineage not traced")
	}
	_, body = f.get(t, "/registry")
	if !strings.Contains(body, m.RunID) {
		t.Errorf("registry list lacks the run")
	}
	if _, body = f.get(t, "/registry/promoted"); strings.Contains(body, m.RunID) {
		t.Error("a rejected run listed as promoted")
	}
	if _, body = f.get(t, "/datasets/"+version+"/runs"); !strings.Contains(body, m.RunID) {
		t.Error("runs on the dataset lack the run")
	}
	if _, body = f.get(t, "/datasets/0000/runs"); strings.Contains(body, m.RunID) {
		t.Error("another dataset lists the run")
	}
}

// A chat-mode record shows its metrics and gate, and is listed as promoted.
func TestRegistryChatRecord(t *testing.T) {
	f, dir := local(t)
	m := &runs.Manifest{RunID: "r_chat", Provider: "fake", Config: runs.Config{Name: "support", BaseModel: "qwen-7b"}, Job: providers.Job{ID: "ftjob-9", Status: providers.StatusSucceeded}}
	registered(t, f, dir, m, true)
	code, body := f.get(t, "/registry/r_chat")
	for _, want := range []string{"exact_match", "0.700", "sanity", `tag good">promote`, "exact_match: tuned 0.700 vs base 0.500"} {
		if !strings.Contains(body, want) {
			t.Errorf("chat record (%d) lacks %q", code, want)
		}
	}
	if strings.Contains(body, "Mutation F1") || strings.Contains(body, "couldn't be traced") {
		t.Errorf("chat record:\n%s", body)
	}
	if _, body := f.get(t, "/registry/promoted"); !strings.Contains(body, "r_chat") {
		t.Error("promoted list lacks the chat run")
	}
}

// salesProject points the app at the template's packs and writes a world.
func salesProject(t *testing.T, f *fixture, dir string) *sales.World {
	t.Helper()
	packs := filepath.Join("..", "..", "templates", "sales-extractor", "configs", "packs")
	abs, _ := filepath.Abs(packs)
	f.srv.Quality.Extraction.Packs = abs
	f.srv.Quality.Extraction.Worlds = filepath.Join(dir, "data", "worlds")
	p, err := sales.LoadPack(filepath.Join(abs, "c74111.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	w, err := sales.GenerateWorld(p, sales.WorldOptions{Seed: 1, Split: sales.SplitTrain})
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(f.srv.Quality.Extraction.Worlds, 0o755)
	if err := os.WriteFile(filepath.Join(f.srv.Quality.Extraction.Worlds, w.ID+".json"), w.Encode(), 0o644); err != nil {
		t.Fatal(err)
	}
	return w
}

func TestSalesPages(t *testing.T) {
	f, dir := local(t)
	if code, _ := f.get(t, "/sales"); code != 404 {
		t.Fatalf("sales page for a project without packs: %d", code)
	}
	w := salesProject(t, f, dir)
	code, body := f.get(t, "/sales")
	if code != 200 {
		t.Fatalf("sales page %d", code)
	}
	for _, want := range []string{"LogAction", "ask_first", "c74111.yaml", `tag good">ok`, "meddicc-demo.yaml", `href="/sales/worlds/` + w.ID + `"`, `href="/sales"`} {
		if !strings.Contains(body, want) {
			t.Errorf("sales page lacks %q", want)
		}
	}

	// The world as of a time: someone met later is absent; collisions are listed.
	var added sales.LedgerRecord
	var who string
	for _, r := range w.Ledger {
		for _, fa := range r.Facts {
			if fa.Kind == "person_added" && r.RecordedAt.After(w.Start.Add(72*time.Hour)) && who == "" {
				added, who = r, fa.StakeholderID
			}
		}
	}
	if who == "" {
		t.Fatal("no one is added during the history")
	}
	before := added.RecordedAt.Add(-time.Minute).In(sales.CST).Format("2006-01-02T15:04")
	after := added.RecordedAt.Add(time.Minute).In(sales.CST).Format("2006-01-02T15:04")
	person := `<span class="muted small">` + who + `</span>`
	_, body = f.get(t, "/sales/worlds/"+w.ID+"?as_of="+before)
	if strings.Contains(body, person) || strings.Contains(body, `id="`+added.ID+`"`) {
		t.Errorf("%s (added %s) is shown as of %s", who, added.RecordedAt, before)
	}
	_, body = f.get(t, "/sales/worlds/"+w.ID+"?as_of="+after)
	if !strings.Contains(body, person) || !strings.Contains(body, `id="`+added.ID+`"`) {
		t.Errorf("%s is missing as of %s", who, after)
	}
	if len(w.Collisions) == 0 {
		t.Fatal("the world has no collisions")
	}
	for _, c := range w.Collisions {
		if !strings.Contains(body, c.Kind+`</span> `+c.Name) {
			t.Errorf("collision %s %s not listed", c.Kind, c.Name)
		}
	}
	// The page renders what the sandbox's snapshot holds.
	asOf, _ := parseAsOf(after)
	if snap := sales.TakeSnapshot(w, asOf); !strings.Contains(body, fmt.Sprintf("%d people · %d records", len(snap.People), len(snap.Records))) {
		t.Errorf("counts differ from the snapshot's")
	}
	if code, _ := f.get(t, "/sales/worlds/nope"); code != 404 {
		t.Errorf("missing world: %d", code)
	}
	if _, body := f.get(t, "/sales/worlds/"+w.ID+"?as_of=yesterday"); !strings.Contains(body, "as_of is a day") {
		t.Error("a bad as_of isn't explained")
	}
}

func TestChecksPages(t *testing.T) {
	f, dir := local(t)
	w := salesProject(t, f, dir)
	p, _ := sales.LoadPack(filepath.Join(f.srv.Quality.Extraction.Packs, "c74111.yaml"))
	ev, err := sales.GenerateWorld(p, sales.WorldOptions{Seed: 2, Split: sales.SplitEval})
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(f.srv.Quality.Extraction.Worlds, ev.ID+".json"), ev.Encode(), 0o644)
	f.srv.Quality.Extraction.Gold = filepath.Join(dir, "data", "gold")
	at := ev.Start.AddDate(0, 0, ev.Days-1).Format(time.RFC3339)
	bad := sales.GoldItem{ID: "g_bad", Pack: p.ID, PackVersion: p.Version, World: ev.ID, RecordedAt: at, AsOf: at, Scope: sales.Scope{Kind: "none"},
		Utterance: "他女儿今年高考", Expected: sales.Label{Mutations: []sales.Mutation{{Intent: "UpdatePerson", StakeholderID: "p_999",
			Fields: map[string]string{"person_field": "family", "value": "女儿今年高考"}, Evidence: "他女儿今年高考"}}}}
	b, _ := json.Marshal(bad)
	os.MkdirAll(f.srv.Quality.Extraction.Gold, 0o755)
	os.WriteFile(filepath.Join(f.srv.Quality.Extraction.Gold, "c74111-1.jsonl"), append(b, '\n'), 0o644)

	_, body := f.get(t, "/gold")
	if !strings.Contains(body, "c74111-1.jsonl") || !strings.Contains(body, `href="/gold/c74111-1.jsonl/check"`) {
		t.Fatalf("gold page:\n%s", body)
	}
	code, body := f.get(t, "/gold/c74111-1.jsonl/check")
	if code != 200 || !strings.Contains(body, "<code>g_bad</code>") || !strings.Contains(body, "unknown_entity") || !strings.Contains(body, "p_999") {
		t.Fatalf("gold check %d:\n%s", code, body)
	}
	if code, _ := f.get(t, "/gold/..%2fsecret.jsonl/check"); code != 404 {
		t.Errorf("a path as a gold file: %d", code)
	}
	_ = w

	// Dataset validation: a clean version passes, with what the command prints.
	m := &runs.Manifest{RunID: "r_chat", Config: runs.Config{Name: "support"}}
	version := registered(t, f, dir, m, true)
	code, body = f.get(t, "/datasets/"+version+"/validate")
	if code != 200 || !strings.Contains(body, `tag good">valid`) || !strings.Contains(body, version+" is valid") {
		t.Fatalf("validate %d:\n%s", code, body)
	}
	if _, body := f.get(t, "/datasets/"+version); !strings.Contains(body, "/datasets/"+version+"/validate") {
		t.Error("the dataset page doesn't link its validation")
	}
	if code, _ := f.get(t, "/datasets/nope/validate"); code != 404 {
		t.Errorf("validate a missing version: %d", code)
	}
}
