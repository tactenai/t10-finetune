package runs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/providers"
	"t10-finetune/internal/providers/fake"
)

var ctx = context.Background()

const validYAML = `
name: returns-v1
provider: fake
base_model: fake/llama-3.1-8b-instruct
method: lora
hyperparameters: {epochs: 2, learning_rate: 0.0002, lora_rank: 16}
dataset: %s
spend_cap_usd: 5
seed: 1
eval:
  metrics:
    - {name: exact, type: exact_match}
  sanity_set: sanity.jsonl
gate: {metric: exact, min_improvement: 0.05, max_sanity_drop: 0.05}
`

func TestConfigReportsEveryBadField(t *testing.T) {
	_, err := ParseConfig([]byte(`
name: ""
provider: nope
method: qlora
hyperparameters: {epochs: -1, learning_rate: 3}
spend_cap_usd: 0
typo_field: 1
eval:
  metrics: [{name: m, type: bleu}]
gate: {metric: other}
`))
	var ce *ConfigError
	if !errors.As(err, &ce) {
		t.Fatalf("got %v", err)
	}
	msg := err.Error()
	for _, want := range []string{"name: required", "unknown provider", "base_model: required", "dataset: required", `method: "qlora"`,
		"epochs", "learning_rate", "spend_cap_usd", "typo_field", "unknown metric type", "sanity_set", "gate.metric"} {
		if !strings.Contains(msg, want) {
			t.Errorf("missing problem %q in:\n%s", want, msg)
		}
	}
}

func TestConfigValid(t *testing.T) {
	if _, err := ParseConfig([]byte(fmt.Sprintf(validYAML, "abc"))); err != nil {
		t.Fatal(err)
	}
}

type env struct {
	cfg  *Config
	prov *fake.Provider
	opts Options
}

// setup builds a dataset version from approved records and a valid config pointing at it.
func setup(t *testing.T, texts ...string) env {
	t.Helper()
	dir := t.TempDir()
	s, err := curation.Open(filepath.Join(dir, "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(texts) == 0 {
		for i := 0; i < 30; i++ {
			texts = append(texts, fmt.Sprintf("question %d", i))
		}
	}
	for _, q := range texts {
		r, _ := s.CreateRecord(ctx, curation.Author{Name: "imp", Kind: curation.System}, curation.NewRecord{
			Messages: []curation.Message{{Role: "user", Content: q}, {Role: "assistant", Content: "answer to " + q}}, Provenance: curation.Provenance{Origin: curation.OriginImport}})
		s.SetState(ctx, curation.Author{Name: "quality", Kind: curation.System}, r.ID, curation.StateNeedsReview, "passed automatic checks")
		if err := s.SetState(ctx, curation.Author{Name: "alice", Kind: curation.Human}, r.ID, curation.StateApproved, ""); err != nil {
			t.Fatalf("approve %q: %v", q, err)
		}
	}
	root := filepath.Join(dir, "canonical")
	v, err := datasets.Build(ctx, s, datasets.BuildOptions{OutDir: root})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseConfig([]byte(fmt.Sprintf(validYAML, v.Manifest.Version[:8])))
	if err != nil {
		t.Fatal(err)
	}
	return env{cfg: cfg, prov: fake.New(filepath.Join(dir, "fake")), opts: Options{RunsDir: filepath.Join(dir, "runs"), DatasetRoot: root}}
}

func refusal(t *testing.T, err error, want string) {
	t.Helper()
	var re *RefusalError
	if !errors.As(err, &re) || !strings.Contains(err.Error(), want) {
		t.Fatalf("want refusal containing %q, got %v", want, err)
	}
}

func TestRefusals(t *testing.T) {
	e := setup(t)
	c := *e.cfg
	c.BaseModel = "fake/does-not-exist"
	_, err := Prepare(ctx, &c, e.prov, 0, e.opts)
	refusal(t, err, "does not offer base model")

	c = *e.cfg
	c.SpendCapUSD = 0.0000001
	_, err = Prepare(ctx, &c, e.prov, 0, e.opts)
	refusal(t, err, "exceeds spend_cap_usd")

	c = *e.cfg
	c.Dataset = "ffffffff"
	_, err = Prepare(ctx, &c, e.prov, 0, e.opts)
	refusal(t, err, "no dataset version")

	plan, err := Prepare(ctx, e.cfg, e.prov, 0, e.opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Submit(ctx, plan, false); !errors.Is(err, ErrNotConfirmed) {
		t.Fatalf("unconfirmed submit: %v", err)
	}
	if e.prov.CreateCalls() != 0 {
		t.Fatal("a job was created during refused submits")
	}
}

func TestSensitiveDatasetRefused(t *testing.T) {
	// Every record carries a key, so the uploaded splits certainly do.
	var texts []string
	for i := 0; i < 10; i++ {
		texts = append(texts, fmt.Sprintf("q%d: my key is sk-proj-abcdefghijklmnopqrstuvwx%04d", i, i))
	}
	e := setup(t, texts...)
	_, err := Prepare(ctx, e.cfg, e.prov, 0, e.opts)
	refusal(t, err, "secrets or personal data")
	o := e.opts
	o.AllowSensitive = true
	if _, err := Prepare(ctx, e.cfg, e.prov, 0, o); err != nil {
		t.Fatalf("explicitly allowed: %v", err)
	}
}

func TestFullRunAndIdempotency(t *testing.T) {
	e := setup(t)
	plan, err := Prepare(ctx, e.cfg, e.prov, 0, e.opts)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Estimate.USD <= 0 || plan.Stats.TrainExamples == 0 {
		t.Fatalf("plan %+v", plan)
	}
	m, created, err := Submit(ctx, plan, true)
	if err != nil || !created || m.Job.ID == "" {
		t.Fatalf("submit %+v %v", m, err)
	}
	// One file per non-empty split: validation can be empty since record ids are random.
	wantFiles := 1
	if m.Stats.ValTokens > 0 {
		wantFiles = 2
	}
	if m.DatasetVersion == "" || m.Config.Dataset != m.DatasetVersion || len(m.Files) != wantFiles || m.Config.Seed != 1 {
		t.Fatalf("manifest %+v", m)
	}
	// Accidental double submit reuses the job.
	plan2, _ := Prepare(ctx, e.cfg, e.prov, 0, e.opts)
	m2, created2, err := Submit(ctx, plan2, true)
	if err != nil || created2 || m2.Job.ID != m.Job.ID || e.prov.CreateCalls() != 1 {
		t.Fatalf("double submit created a job: %v %v %d", created2, err, e.prov.CreateCalls())
	}
	for i := 0; i < 5 && !m.Job.Status.Terminal(); i++ {
		if err := Refresh(ctx, e.prov, e.opts.RunsDir, m); err != nil {
			t.Fatal(err)
		}
	}
	if m.Job.Status != providers.StatusSucceeded || m.Result == nil || m.Result.ModelID == "" {
		t.Fatalf("final %+v", m)
	}
	loaded, _ := Load(e.opts.RunsDir, m.RunID)
	if loaded.Job.Status != providers.StatusSucceeded || loaded.FinishedAt.IsZero() {
		t.Fatalf("manifest not updated: %+v", loaded.Job)
	}
	// Reproduce from the manifest: same config, dataset and seed, new job.
	rep, _ := NextReplica(e.opts.RunsDir, loaded)
	plan3, err := Prepare(ctx, &loaded.Config, e.prov, rep, e.opts)
	if err != nil {
		t.Fatal(err)
	}
	m3, created3, err := Submit(ctx, plan3, true)
	if err != nil || !created3 || m3.RunID == m.RunID || m3.DatasetVersion != m.DatasetVersion || m3.Config.Seed != m.Config.Seed {
		t.Fatalf("reproduce: %v %+v", err, m3)
	}
}

func TestCancel(t *testing.T) {
	e := setup(t)
	plan, _ := Prepare(ctx, e.cfg, e.prov, 0, e.opts)
	m, _, err := Submit(ctx, plan, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := Cancel(ctx, e.prov, e.opts.RunsDir, m); err != nil {
		t.Fatal(err)
	}
	loaded, _ := Load(e.opts.RunsDir, m.RunID)
	if loaded.Job.Status != providers.StatusCancelled {
		t.Fatalf("status %s", loaded.Job.Status)
	}
	// A cancelled run can be submitted again with the same inputs.
	plan2, _ := Prepare(ctx, e.cfg, e.prov, 0, e.opts)
	if _, created, err := Submit(ctx, plan2, true); err != nil || !created {
		t.Fatalf("resubmit after cancel: %v %v", created, err)
	}
}

func TestManifestNeverHoldsCredentials(t *testing.T) {
	e := setup(t)
	c := *e.cfg
	c.ProviderOptions = map[string]any{"api_key": "sk-proj-abcdefghijklmnopqrstuvwx1234"}
	plan, err := Prepare(ctx, &c, e.prov, 0, e.opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Submit(ctx, plan, true); err == nil || !strings.Contains(err.Error(), "credential") {
		t.Fatalf("got %v", err)
	}
	if e.prov.CreateCalls() != 0 {
		t.Fatal("job created despite unsavable manifest")
	}
	filepath.Walk(e.opts.RunsDir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasSuffix(p, ".json") {
			b, _ := os.ReadFile(p)
			if strings.Contains(string(b), "sk-proj-") {
				t.Errorf("%s contains the key", p)
			}
		}
		return nil
	})
}

// sessionsEnv is setup plus approved agent sessions, all in the train split.
func sessionsEnv(t *testing.T) env {
	t.Helper()
	dir := t.TempDir()
	s, _ := curation.Open(filepath.Join(dir, "c.db"))
	defer s.Close()
	sys, alice := curation.Author{Name: "imp", Kind: curation.System}, curation.Author{Name: "alice", Kind: curation.Human}
	ts, _ := s.PutToolSet(ctx, sys, "h", "", []curation.ToolDef{{Name: "get_record"}})
	for i := 0; i < 12; i++ {
		msgs := []curation.Message{{Role: "user", Content: fmt.Sprintf("question %d", i)}, {Role: "assistant", Content: "answer"}}
		set := ""
		if i%3 == 0 {
			set = ts.Hash
			msgs = []curation.Message{{Role: "user", Content: fmt.Sprintf("look up r_%d", i)},
				{Role: "assistant", ToolCalls: []curation.ToolCall{{ID: "c", Name: "get_record", Arguments: []byte(`{"id":"r"}`)}}},
				{Role: "tool", ToolCallID: "c", Content: "{}"}, {Role: "assistant", Content: "It's a draft."}}
		}
		r, err := s.CreateRecord(ctx, sys, curation.NewRecord{Messages: msgs, ToolSet: set, Provenance: curation.Provenance{Origin: curation.OriginImport}})
		if err != nil {
			t.Fatal(err)
		}
		s.SetState(ctx, sys, r.ID, curation.StateNeedsReview, "checked")
		s.SetState(ctx, alice, r.ID, curation.StateApproved, "")
	}
	root := filepath.Join(dir, "canonical")
	v, err := datasets.Build(ctx, s, datasets.BuildOptions{OutDir: root, Ratios: datasets.Ratios{Train: 1}})
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := ParseConfig([]byte(fmt.Sprintf(validYAML, v.Manifest.Version[:8])))
	return env{cfg: cfg, prov: fake.New(filepath.Join(dir, "fake")), opts: Options{RunsDir: filepath.Join(dir, "runs"), DatasetRoot: root}}
}

// chatOnly is the fake provider with tool training removed from one model.
type chatOnly struct{ *fake.Provider }

func (p chatOnly) Capabilities(c context.Context) (providers.Capabilities, error) {
	caps, err := p.Provider.Capabilities(c)
	for i := range caps.BaseModels {
		if caps.BaseModels[i].ID == "fake/llama-3.1-8b-instruct" {
			caps.BaseModels[i].ToolTraining = false
		}
	}
	return caps, err
}

func TestSessionRunsNeedToolTraining(t *testing.T) {
	e := sessionsEnv(t)
	_, err := Prepare(ctx, e.cfg, chatOnly{e.prov}, 0, e.opts)
	refusal(t, err, "has 4 agent sessions, and fake can't train fake/llama-3.1-8b-instruct on tool calls (models that can: fake/qwen2.5-7b-instruct)")
	if entries, _ := os.ReadDir(e.opts.RunsDir); len(entries) != 0 {
		t.Fatal("something was exported or uploaded before the refusal")
	}
	plan, err := Prepare(ctx, e.cfg, e.prov, 0, e.opts)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Sessions != 4 || plan.ExportFormat != "openai-chat-tools" || !strings.HasSuffix(plan.Export.Files["train"], "train.openai-chat-tools.jsonl") {
		t.Fatalf("plan: %d sessions, format %s, files %v", plan.Sessions, plan.ExportFormat, plan.Export.Files)
	}
}

func TestSessionStatsInPreview(t *testing.T) {
	e := sessionsEnv(t)
	plan, err := Prepare(ctx, e.cfg, e.prov, 0, e.opts)
	if err != nil {
		t.Fatal(err)
	}
	st := plan.Stats
	// 4 sessions with 2 assistant turns each; none masked in this fixture.
	if st.Sessions != 4 || st.TrainedTurns != 8 || st.MaskedTurns != 0 || st.TrainedTokens <= 0 || st.TrainedTokens >= st.TrainTokens {
		t.Fatalf("%+v", st)
	}
	// The estimate is based on all tokens processed, not only the trained ones.
	if !strings.Contains(plan.Estimate.Basis, fmt.Sprint(st.TrainTokens*2)) && !strings.Contains(plan.Estimate.Basis, fmt.Sprint(st.TrainTokens)) {
		t.Fatalf("estimate basis %q doesn't use total tokens %d", plan.Estimate.Basis, st.TrainTokens)
	}
}

func TestSessionStatsCountMaskedTurns(t *testing.T) {
	var st providers.DatasetStats
	line := `{"tools":[{"type":"function","function":{"name":"get_record"}}],"messages":[{"role":"user","content":"q"},{"role":"assistant","content":"looking twice","tool_calls":[{"id":"c","type":"function","function":{"name":"get_record","arguments":"{}"}}],"weight":0},{"role":"tool","tool_call_id":"c","content":"{}"},{"role":"assistant","content":"It is a draft.","weight":1}]}`
	sessionStats(&st, []byte(line), datasets.CharEstimator{})
	sessionStats(&st, []byte(`{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"hello"}]}`), datasets.CharEstimator{})
	if st.Sessions != 1 || st.TrainedTurns != 1 || st.MaskedTurns != 1 || st.TrainedTokens != int64(datasets.CharEstimator{}.Count("It is a draft.")) {
		t.Fatalf("%+v", st)
	}
}
