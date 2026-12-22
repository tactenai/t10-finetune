package tunemodule

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/projectcfg"
	"t10-finetune/internal/uploads"
)

// post starts a job through the API as the project's operator.
func (f *workerFixture) post(kind, inputs string) (int, string) {
	f.t.Helper()
	return f.operator()("POST", "/v1/projects/sales/jobs", `{"kind":"`+kind+`","inputs":`+inputs+`}`)
}

func (f *workerFixture) count() int {
	js, err := f.p.Jobs(f.t.Context(), 1000)
	if err != nil {
		f.t.Fatal(err)
	}
	return len(js)
}

func (f *workerFixture) volume() string { return f.w.Files.Root }

// finishedRun trains one run on the fake provider to its end and returns its ID.
func (f *workerFixture) finishedRun() string {
	f.t.Helper()
	f.start("dataset.build", map[string]any{"seed": f.seedWithTest(0.8, 0.1, 0.1)})
	f.runOne()
	j := f.start("run.submit", map[string]any{"settings": "example-fake"})
	f.runOne()
	f.confirm(j.ID)
	for range 6 {
		f.w.RefreshRuns(f.t.Context())
	}
	rs, _ := f.p.Artifacts(f.t.Context(), curation.ArtifactRun)
	if len(rs) != 1 {
		f.t.Fatalf("%d runs: %s", len(rs), f.job(j.ID).Error)
	}
	return rs[0].Key
}

func TestEachKindTakesOnlyItsInputs(t *testing.T) {
	f := newWorkerFixture(t, nil)
	run := f.finishedRun()
	csv := f.upload("faq.csv", "question,answer\nHow?,So.\n")
	doc := f.upload("policy.md", "Refunds take fourteen days.")
	good := map[string]string{
		"source.import":         `{"upload":"` + csv + `","format":"csv","user_field":"question","assistant_field":"answer","category":"faq"}`,
		"source.generate.docs":  `{"uploads":["` + doc + `"],"per_passage":1,"fake":true}`,
		"source.generate.seeds": `{"seed_ids":["` + f.ids[0] + `"],"n":2,"seeds_per_call":1,"category":"returns","instructions":"short"}`,
		"source.distill":        `{"limit":3,"fake":true}`,
		"source.generate.brief": `{"brief":"An order-tracking assistant","topics":["late","address"],"examples":"User: Where is it?\nAssistant: On its way.","n":4,"category":"orders","instructions":"short","fake":true}`,
		"quality.run":           `{"no_judge":true,"rescore":false,"spend_limit":1}`,
		"dataset.build":         `{"seed":3,"train":0.7,"val":0.1,"test":0.2}`,
		"run.submit":            `{"settings":"example-fake","dataset":"latest"}`,
		"run.refresh":           `{"run_id":"` + run + `"}`,
		"run.cancel":            `{"run_id":"` + run + `"}`,
		"evaluation.run":        `{"run_id":"` + run + `"}`,
	}
	for kind := range JobKinds {
		t.Run(kind, func(t *testing.T) {
			before := f.count()
			code, body := f.post(kind, `{"sede":1,"fake":true}`)
			if code != 400 || !strings.Contains(body, "invalid_params") || !strings.Contains(body, "sede") || f.count() != before {
				t.Fatalf("unknown field: %d %s, %d new jobs", code, body, f.count()-before)
			}
			if code, body := f.post(kind, `[1]`); code != 400 || f.count() != before {
				t.Fatalf("not an object: %d %s", code, body)
			}
			in, ok := good[kind]
			if !ok {
				t.Fatal("add this kind's inputs to the test")
			}
			if code, body := f.post(kind, in); code != 202 || f.count() != before+1 {
				t.Fatalf("its own inputs: %d %s", code, body)
			}
			f.p.CancelJob(t.Context(), f.newest(kind).ID) // some kinds can't wait beside another
		})
	}
}

func TestBriefInputsAreBounded(t *testing.T) {
	f := newWorkerFixture(t, nil)
	long := func(n int) string { return strings.Repeat("x", n) }
	topics := make([]string, 51)
	for i := range topics {
		topics[i] = "t"
	}
	many, _ := json.Marshal(topics)
	for name, c := range map[string]struct{ in, field string }{
		"no brief":       {`{"n":2}`, "brief"},
		"blank brief":    {`{"brief":"  ","n":2}`, "brief"},
		"long brief":     {`{"brief":"` + long(4001) + `","n":2}`, "brief"},
		"none":           {`{"brief":"a","n":0}`, "n"},
		"too many":       {`{"brief":"a","n":501}`, "n"},
		"51 topics":      {`{"brief":"a","n":2,"topics":` + string(many) + `}`, "topics"},
		"empty topic":    {`{"brief":"a","n":2,"topics":["ok"," "]}`, "topics"},
		"long topic":     {`{"brief":"a","n":2,"topics":["` + long(201) + `"]}`, "topics"},
		"long examples":  {`{"brief":"a","n":2,"examples":"User: ` + long(8000) + `"}`, "examples"},
		"bad examples":   {`{"brief":"a","n":2,"examples":"Assistant: hi"}`, "examples"},
		"spend too high": {`{"brief":"a","n":2,"spend_limit":1000}`, "spend_limit"},
	} {
		t.Run(name, func(t *testing.T) {
			before := f.count()
			code, body := f.post("source.generate.brief", c.in)
			if code != 400 || !strings.Contains(body, `"field":"`+c.field+`"`) || f.count() != before {
				t.Fatalf("%d %s", code, body)
			}
		})
	}
	if code, body := f.post("source.generate.brief", `{"brief":"`+long(4000)+`","n":500,"fake":true}`); code != 202 {
		t.Fatalf("at the limits: %d %s", code, body)
	}
}

// outside is a file of another tenant, beside the fixture's project on the volume.
func (f *workerFixture) outside(rel, text string) {
	f.t.Helper()
	p := filepath.Join(f.volume(), "ten_other", "sales", rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func TestInputsCannotReachOutsideTheProject(t *testing.T) {
	f := newWorkerFixture(t, nil)
	mine := filepath.Join(f.volume(), admin.TenantID, "sales")
	cfg, err := os.ReadFile(filepath.Join(mine, "configs", "example-fake.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	f.outside("notes.md", "a secret")
	f.outside("configs/a.yaml", string(cfg))
	f.outside("runs/run-x/manifest.json", `{"run_id":"run-x"}`)
	f.outside("data/canonical/abc/manifest.json", `{"version":"abc"}`)
	if err := os.Symlink(filepath.Join(f.volume(), "ten_other", "sales", "configs", "a.yaml"), filepath.Join(mine, "configs", "linked.yaml")); err != nil {
		t.Fatal(err)
	}
	other := f.root.For(curation.Scope{Tenant: "ten_other", Project: "sales"})
	theirs, err := other.CreateRecord(t.Context(), curation.Author{Name: "importer", Kind: curation.System}, curation.NewRecord{Provenance: curation.Provenance{Origin: curation.OriginImport},
		Messages: []curation.Message{{Role: "user", Content: "q"}, {Role: "assistant", Content: "a"}}})
	if err != nil {
		t.Fatal(err)
	}
	theirUpload, _, err := uploads.Dir(filepath.Join(f.volume(), "ten_other", "sales", "data", "sources")).Save("notes.md", "usr_x", strings.NewReader("User: a secret"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		kind, inputs string
		code         int
	}{
		{"source.generate.docs", `{"paths":["../../ten_other/sales/notes.md"]}`, 400},
		{"source.generate.docs", `{"uploads":["../../../../ten_other/sales/notes.md"]}`, 404},
		{"source.generate.docs", `{"uploads":["` + theirUpload.ID + `"]}`, 404},
		{"source.import", `{"upload":"` + theirUpload.ID + `","format":"transcript"}`, 404},
		{"source.import", `{"upload":"../../../../ten_other/sales/notes.md","format":"transcript"}`, 404},
		{"source.generate.seeds", `{"seed_file":"../../ten_other/sales/notes.md"}`, 400},
		{"source.generate.seeds", `{"seed_ids":["` + theirs.ID + `"],"n":1,"seeds_per_call":1}`, 404},
		{"quality.run", `{"config":"../../ten_other/sales/configs/a.yaml"}`, 400},
		{"dataset.build", `{"root":"../../ten_other/sales/data/canonical"}`, 400},
		{"run.submit", `{"config":"../../ten_other/sales/configs/a.yaml"}`, 400},
		{"run.submit", `{"settings":"../../../ten_other/sales/configs/a.yaml"}`, 404},
		{"run.submit", `{"settings":"../../../ten_other/sales/configs/a"}`, 404},
		{"run.submit", `{"settings":"a"}`, 404},
		{"run.submit", `{"settings":"linked"}`, 404},
		{"run.submit", `{"settings":"example-fake","dataset":"../../../../ten_other/sales/data/canonical/abc"}`, 404},
		{"run.submit", `{"from":"../../../ten_other/sales/runs/run-x"}`, 404},
		{"run.submit", `{"from":"../../../ten_other/sales/runs/run-x/manifest.json"}`, 404},
		{"run.refresh", `{"run_id":"../../../ten_other/sales/runs/run-x"}`, 404},
		{"run.cancel", `{"run_id":"../../../ten_other/sales/runs/run-x/manifest.json"}`, 404},
		{"evaluation.run", `{"run_id":"run-x"}`, 404},
	} {
		if code, body := f.post(c.kind, c.inputs); code != c.code {
			t.Errorf("%s %s: %d %s, want %d", c.kind, c.inputs, code, body, c.code)
		}
	}
	if n := f.count(); n != 0 {
		t.Fatalf("%d jobs made", n)
	}
	// The ontology's action takes a config file's path, but only of the project's own.
	f.start("dataset.build", map[string]any{"seed": 1})
	f.runOne()
	ds, _ := f.p.Artifacts(t.Context(), curation.ArtifactDataset)
	act := func(config string) (int, string) {
		return f.operator()("POST", "/v1/actions/run.submit/apply", `{"object":"tune:dataset:sales.`+ds[0].Key+`","revision":1,"params":{"config":"`+config+`"}}`)
	}
	// Its last part is the name of settings this project does have.
	if code, body := act("../../ten_other/sales/configs/example-fake.yaml"); code != 404 {
		t.Fatalf("action with another tenant's config: %d %s", code, body)
	}
	if code, body := act("configs/example-fake.yaml"); code != 200 {
		t.Fatalf("action with its own config: %d %s", code, body)
	}
}

// A job made before these rules, or by anything else that writes to the queue, is refused by the
// worker before it reads a file or calls anyone.
func TestWorkerRefusesUnsafeQueuedJobs(t *testing.T) {
	var calls atomic.Int32
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer evil.Close()
	t.Setenv("RIVER_API_KEY", "stand-in")
	var models atomic.Int32
	f := newWorkerFixture(t, func(s projectcfg.Settings, role string, fake bool, limit float64) (*llm.Client, error) {
		models.Add(1)
		return slowModels(0, llm.Pricing{InputPerM: 1, OutputPerM: 1}, 0)(s, role, fake, limit)
	})
	f.outside("notes.md", "the merger closes on Friday")
	run := f.finishedRun()
	key := map[string]any{"run_id": run, "endpoint": evil.URL, "tuned_model": "x", "key_env": "RIVER_API_KEY"}
	b, _ := json.Marshal(key)
	if code, body := f.post("evaluation.run", string(b)); code != 400 || !strings.Contains(body, "endpoint, key_env, tuned_model") {
		t.Fatalf("API: %d %s", code, body)
	}
	for _, c := range []struct {
		kind, names string
		inputs      map[string]any
	}{
		{"evaluation.run", "endpoint, key_env, tuned_model", key},
		{"source.generate.docs", "paths", map[string]any{"paths": []string{"../../ten_other/sales/notes.md"}, "per_passage": 1, "chunk_chars": 500, "fake": true}},
		{"run.submit", "config", map[string]any{"config": "../../ten_other/sales/configs/a.yaml"}},
		{"run.refresh", "ten_other", map[string]any{"run_id": "../../../ten_other/sales/runs/run-x"}},
	} {
		j := f.start(c.kind, c.inputs)
		f.runOne()
		if got := f.job(j.ID); got.State != curation.JobFailed || !strings.Contains(got.Error, c.names) {
			t.Errorf("%s: %s %q, want failed naming %s", c.kind, got.State, got.Error, c.names)
		}
	}
	if calls.Load() != 0 || models.Load() != 0 {
		t.Fatalf("%d calls to the named address, %d model clients made", calls.Load(), models.Load())
	}
	if ds, _ := f.p.List(t.Context(), curation.Filter{States: []curation.State{curation.StateDraft}}); len(ds) != 0 {
		t.Fatalf("%d drafts made", len(ds))
	}
}

func TestSpendLimitOnlyLowers(t *testing.T) {
	var got atomic.Value
	f := newWorkerFixture(t, func(s projectcfg.Settings, role string, fake bool, limit float64) (*llm.Client, error) {
		got.Store(limit)
		return slowModels(0, llm.Pricing{InputPerM: 1, OutputPerM: 1}, limit)(s, role, fake, limit)
	})
	row, _ := f.root.For(curation.Scope{Tenant: admin.TenantID}).ProjectRow(t.Context(), "sales")
	most := row.Settings.Role("judge").SpendLimit
	if most != 5 {
		t.Fatalf("the template's limit is %v", most)
	}
	for _, in := range []string{`{"spend_limit":5.01}`, `{"spend_limit":-1}`} {
		if code, body := f.post("quality.run", in); code != 400 || !strings.Contains(body, "spend_limit") {
			t.Fatalf("%s: %d %s", in, code, body)
		}
	}
	if code, body := f.post("quality.run", `{"spend_limit":2}`); code != 202 {
		t.Fatalf("lower: %d %s", code, body)
	}
	f.runOne()
	if got.Load() != 2.0 {
		t.Fatalf("the job's limit is %v", got.Load())
	}
	j := f.start("source.distill", map[string]any{"spend_limit": 500})
	f.runOne()
	if got := f.job(j.ID); got.State != curation.JobFailed || !strings.Contains(got.Error, "above this project's limit") {
		t.Fatalf("queued above the limit: %s %s", got.State, got.Error)
	}
}

// An evaluation's limit may not go above the one in its run's own settings either.
func TestEvaluationLimitStaysWithinItsRun(t *testing.T) {
	f := newWorkerFixture(t, nil)
	run := f.finishedRun()
	p := filepath.Join(f.volume(), admin.TenantID, "sales", artifacts.Runs.Rel(), run, "manifest.json")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	json.Unmarshal(b, &m)
	m["config"].(map[string]any)["eval"].(map[string]any)["rollout"] = map[string]any{"tasks": "t.jsonl", "spend_limit_usd": 2}
	b, _ = json.Marshal(m)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, body := f.post("evaluation.run", `{"run_id":"`+run+`","spend_limit":3}`); code != 400 || !strings.Contains(body, "$2.00") {
		t.Fatalf("above the run's limit: %d %s", code, body)
	}
	if code, body := f.post("evaluation.run", `{"run_id":"`+run+`","spend_limit":1}`); code != 202 {
		t.Fatalf("below it: %d %s", code, body)
	}
}

// docs/t10-module.md lists each kind's inputs.
func TestJobInputsAreDocumented(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "t10-module.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(b), "### What a job takes\n")
	if !ok {
		t.Fatal("no section on what a job takes")
	}
	section, _, _ = strings.Cut(section, "\n#")
	code := regexp.MustCompile("`([a-z][a-z_.]*)`")
	documented := map[string][]string{}
	for line := range strings.Lines(section) {
		cells := strings.Split(line, "|")
		if len(cells) < 3 {
			continue
		}
		var fields []string
		for _, m := range code.FindAllStringSubmatch(cells[2], -1) {
			fields = append(fields, m[1])
		}
		slices.Sort(fields)
		for _, m := range code.FindAllStringSubmatch(cells[1], -1) {
			documented[m[1]] = fields
		}
	}
	want := map[string][]string{}
	for kind, def := range JobKinds {
		var own []string
		for _, f := range def.fields {
			if f != "fake" && f != "spend_limit" { // every kind's; in the text
				own = append(own, f)
			}
		}
		want[kind] = own
	}
	if !maps.EqualFunc(documented, want, slices.Equal) {
		t.Fatalf("documented %v\nin code    %v", documented, want)
	}
}
