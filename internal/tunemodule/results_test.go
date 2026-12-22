package tunemodule

import (
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/catalog"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/eval"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/providers"
	"t10-finetune/internal/runs"
	"t10-finetune/internal/sales"
)

// evaluatedRun trains a run on the fake provider and evaluates it there, which the gate
// rejects (the fake tuned model's judge score falls). How many examples land in its test set
// depends on the records' IDs; results says.
func (f *workerFixture) evaluatedRun() string {
	f.t.Helper()
	f.start("dataset.build", map[string]any{"seed": f.seedWithTest(0.5, 0.1, 0.4), "train": 0.5, "val": 0.1, "test": 0.4})
	f.runOne()
	j := f.start("run.submit", map[string]any{"settings": "example-fake"})
	f.runOne()
	f.confirm(j.ID)
	for range 6 {
		f.w.RefreshRuns(f.t.Context())
	}
	var res struct {
		RunID string `json:"run_id"`
	}
	json.Unmarshal(f.job(j.ID).Result, &res)
	e := f.start("evaluation.run", map[string]any{"run_id": res.RunID, "fake": true})
	f.runOne()
	f.confirm(e.ID)
	if got := f.job(e.ID); got.State != curation.JobSucceeded {
		f.t.Fatalf("evaluation: %s %s", got.State, got.Error)
	}
	return res.RunID
}

// otherTenant is a handler for a person in another tenant that also has a project sales.
func (f *workerFixture) otherTenant() func(path string) (int, string) {
	other := module.Caller{TenantID: "ten_other", UserID: "usr_x", TenantAdmin: true, Permissions: []string{}}
	s := New(f.root, f.w.Files, module.Fake{Caller: other}, "")
	if _, err := s.createProject(f.t.Context(), other, "sales", "order-management"); err != nil {
		f.t.Fatal(err)
	}
	h := s.Handler()
	return func(path string) (int, string) { return call(f.t, h, "GET", path, "person", "") }
}

// putRun writes a copy of run's manifest under a new ID with another status, and indexes it.
func (f *workerFixture) putRun(from, id string, status providers.JobStatus, message string) {
	f.t.Helper()
	dir := filepath.Join(f.dir(), "runs")
	m, err := runs.Load(dir, from)
	if err != nil {
		f.t.Fatal(err)
	}
	m.RunID, m.Job.Status, m.Job.Message, m.Result, m.FinishedAt = id, status, message, nil, time.Time{}
	if err := runs.Save(dir, m); err != nil {
		f.t.Fatal(err)
	}
	if err := f.p.PutArtifact(f.t.Context(), catalog.RunEntry(m)); err != nil {
		f.t.Fatal(err)
	}
}

// putEvaluation saves results for a run ID and indexes them.
func (f *workerFixture) putEvaluation(res *eval.Results) {
	f.t.Helper()
	if err := eval.SaveResults(filepath.Join(f.dir(), "runs", res.RunID, "eval"), res); err != nil {
		f.t.Fatal(err)
	}
	if err := f.p.PutArtifact(f.t.Context(), catalog.EvaluationEntry(res)); err != nil {
		f.t.Fatal(err)
	}
}

func TestEvaluationsAndModelsSections(t *testing.T) {
	f := newWorkerFixture(t, nil)
	if _, p := call(t, f.handler(), "GET", "/t/ten_acme/evaluations", asReviewer, ""); !strings.Contains(p, "No evaluations yet. An operator evaluates a finished run") {
		t.Fatal("the empty Evaluations page doesn't say what to do")
	}
	run := f.evaluatedRun()
	_, evals := call(t, f.handler(), "GET", "/t/ten_acme/evaluations", asReviewer, "")
	for _, want := range []string{">sales<", salesPages + "/evaluations/" + run, "fake/llama-3.1-8b-instruct:ft-ftjob-0001", "Rejected"} {
		if !strings.Contains(evals, want) {
			t.Errorf("Evaluations lacks %s", want)
		}
	}
	_, models := call(t, f.handler(), "GET", "/t/ten_acme/models", asReviewer, "")
	for _, want := range []string{salesPages + "/models/" + run, "returns-assistant-v1", "fake/llama-3.1-8b-instruct:ft-ftjob-0001", "Rejected"} {
		if !strings.Contains(models, want) {
			t.Errorf("Models lacks %s", want)
		}
	}
	// Navigation: both for everyone who can open the app, in the records group.
	for _, token := range []string{asReviewer, asOperator, "person@usr_v:tune:read"} {
		_, nav := call(t, f.handler(), "GET", "/v1/me/nav", token, "")
		for _, k := range []string{`"key":"evaluations"`, `"key":"models"`, `"label_zh":"评估"`, `"label_zh":"模型"`} {
			if !strings.Contains(nav, k) {
				t.Errorf("%s's navigation lacks %s", token, k)
			}
		}
	}
	// Another tenant's person sees none of it.
	other := f.otherTenant()
	for _, p := range []string{"/t/ten_other/evaluations", "/t/ten_other/models"} {
		if _, body := other(p); strings.Contains(body, run) {
			t.Errorf("%s shows another tenant's %s", p, run)
		}
	}
}

func TestRunPage(t *testing.T) {
	f := newWorkerFixture(t, nil)
	run := f.finishedRun()
	f.putRun(run, "run-failed1", providers.StatusFailed, "training data rejected: 3 examples exceed the context")
	f.putRun(run, "run-going1", providers.StatusRunning, "")
	// Failed: the provider's message, and neither button.
	p := f.page("/runs/run-failed1", asOperator)
	if !strings.Contains(p, "The provider says:</b> training data rejected: 3 examples exceed the context") {
		t.Fatal("the failed run's message isn't shown")
	}
	if strings.Contains(p, ">Evaluate<") || strings.Contains(p, ">Cancel<") {
		t.Fatal("a failed run offers an action")
	}
	// Unfinished: Cancel and not Evaluate.
	p = f.page("/runs/run-going1", asOperator)
	if !strings.Contains(p, ">Cancel<") || strings.Contains(p, ">Evaluate<") {
		t.Fatal("an unfinished run's actions")
	}
	// Succeeded: its settings, links and Evaluate.
	p = f.page("/runs/"+run, asOperator)
	for _, want := range []string{"Settings it used", "base_model: fake/llama-3.1-8b-instruct", "fake", "/models/" + run, ">Evaluate<", "Estimated cost"} {
		if !strings.Contains(p, want) {
			t.Errorf("the run page lacks %s", want)
		}
	}
	if strings.Contains(p, ">Cancel<") {
		t.Error("a succeeded run offers Cancel")
	}
	// Any member opens it from a link, without the buttons.
	if p := f.page("/runs/"+run, asReviewer); !strings.Contains(p, run) || strings.Contains(p, ">Evaluate<") {
		t.Fatal("the reviewer's run page")
	}
	// Evaluate evaluates that run.
	if to, page := f.submit("/start/evaluation.run", asOperator, url.Values{"run_id": {run}}); !strings.Contains(to, "/jobs/") {
		t.Fatalf("Evaluate: %s", page)
	}
	if j := f.newest("evaluation.run"); !strings.Contains(string(j.Inputs), run) {
		t.Fatalf("%s", j.Inputs)
	}
	// The Runs list links to it.
	if _, list := call(t, f.handler(), "GET", "/t/ten_acme/runs", asOperator, ""); !strings.Contains(list, salesPages+"/runs/"+run) {
		t.Fatal("the Runs list doesn't link the run")
	}
}

// results are a run's saved evaluation results.
func (f *workerFixture) results(run string) *eval.Results {
	f.t.Helper()
	res, err := eval.LoadResults(filepath.Join(f.dir(), "runs", run, "eval"))
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

func TestEvaluationPages(t *testing.T) {
	f := newWorkerFixture(t, nil)
	run := f.evaluatedRun()
	n := f.results(run).Test["judge"].N
	if n == 0 || n >= smallSample {
		t.Fatalf("%d test examples", n)
	}
	// Chat, rejected: the verdict first, then why, the sanity scores and the small-sample note.
	p := f.page("/evaluations/"+run, asReviewer)
	rejected, reason := strings.Index(p, ">Rejected</h2>"), strings.Index(p, "judge: tuned 0.000 vs base 0.500")
	if rejected < 0 || reason < rejected {
		t.Fatal("Rejected doesn't come first with its reason")
	}
	for _, want := range []string{"Sanity set", "sanity exact", fmt.Sprintf("Only %d test examples were compared, so small differences may be chance", n), fmt.Sprintf("<td>judge</td><td>0.500</td><td>0.000</td><td>-0.500</td><td>%d</td>", n), "/evaluations/" + run + "/examples"} {
		if !strings.Contains(p, want) {
			t.Errorf("the chat evaluation lacks %s", want)
		}
	}
	// Agent, promoted, enough tasks for no note.
	f.putEvaluation(&eval.Results{RunID: "run-agent1", BaseModel: "base-m", TunedModel: "tuned-m", At: time.Now(),
		Agent:    &eval.AgentResults{Tasks: 40, Attempts: 2, Base: eval.AgentMetrics{Rollouts: 80, Passed: 40, SuccessRate: 0.5}, Tuned: eval.AgentMetrics{Rollouts: 80, Passed: 60, SuccessRate: 0.75, InvalidCallRate: 0.02}},
		Sanity:   map[string]eval.Comparison{"exact": {Base: 0.9, Tuned: 0.9, N: 20}},
		Decision: &eval.Decision{Promote: true, Verdict: "promote", Reasons: []string{"task success: tuned 0.750 vs base 0.500"}}})
	p = f.page("/evaluations/run-agent1", asReviewer)
	for _, want := range []string{">Promoted</h2>", "task success: tuned 0.750 vs base 0.500", "Agent tasks", "75.0% (60/80)", "50.0% (40/80)", "2.0%"} {
		if !strings.Contains(p, want) {
			t.Errorf("the agent evaluation lacks %s", want)
		}
	}
	if strings.Contains(p, "small differences may be chance") {
		t.Error("40 tasks got the small-sample note")
	}
	// Extraction: each pack, the held-out one marked.
	m := func(f1 float64, items int) sales.Metrics { return sales.Metrics{F1: f1, Items: items} }
	f.putEvaluation(&eval.Results{RunID: "run-extract1", BaseModel: "base-m", TunedModel: "tuned-m", At: time.Now(),
		Extraction: &eval.ExtractionResults{HeldOutPacks: []string{"wholesale"},
			Gold:  []eval.GoldFile{{Pack: "retail", Items: 30}, {Pack: "wholesale", Items: 12, HeldOut: true}},
			Base:  sales.ExtractionMetrics{Overall: m(0.41, 42), ByPack: map[string]sales.Metrics{"retail": m(0.4, 30), "wholesale": m(0.43, 12)}},
			Tuned: sales.ExtractionMetrics{Overall: m(0.62, 42), ByPack: map[string]sales.Metrics{"retail": m(0.7, 30), "wholesale": m(0.45, 12)}}},
		Decision: &eval.Decision{Verdict: "reject", Reasons: []string{"held-out packs: F1 rises 0.020, short of 0.050"}}})
	p = f.page("/evaluations/run-extract1", asReviewer)
	for _, want := range []string{">Rejected</h2>", "Sales capture", "Per pack", "<td>retail</td><td>0.400</td><td>0.700</td><td>+0.300</td><td>30</td><td></td>", "<td>wholesale</td><td>0.430</td><td>0.450</td><td>+0.020</td><td>12</td><td><b>held out</b></td>"} {
		if !strings.Contains(p, want) {
			t.Errorf("the extraction evaluation lacks %s", want)
		}
	}
}

func TestExamplesWorstFirst(t *testing.T) {
	outs := []eval.Output{
		{ID: "a", BaseScores: map[string]float64{"judge": 0.5}, TunedScores: map[string]float64{"judge": 0.6}},
		{ID: "b", BaseScores: map[string]float64{"judge": 0.9}, TunedScores: map[string]float64{"judge": 0.1}},
		{ID: "c", BaseScores: map[string]float64{"judge": 0.5}, TunedScores: map[string]float64{"judge": 0.4}},
	}
	got := orderExamples(outs, "judge")
	if got[0].ID != "b" || got[1].ID != "c" || got[2].ID != "a" {
		t.Fatalf("%v %v %v", got[0].ID, got[1].ID, got[2].ID)
	}

	f := newWorkerFixture(t, nil)
	run := f.evaluatedRun()
	saved, err := eval.LoadOutputs(filepath.Join(f.dir(), "runs", run, "eval", "outputs.jsonl"))
	if err != nil || len(saved) <= 20 || len(saved) > 40 {
		t.Fatalf("%d answers: %v", len(saved), err)
	}
	question := regexp.MustCompile(`<p><b>Question</b></p>`)
	p1 := f.page("/evaluations/"+run+"/examples", asReviewer)
	p2 := f.page("/evaluations/"+run+"/examples?page=2", asReviewer)
	if n := len(question.FindAllString(p1, -1)); n != 20 {
		t.Fatalf("page 1 has %d", n)
	}
	if n := len(question.FindAllString(p2, -1)); n != len(saved)-20 || !strings.Contains(p2, "Page 2 / 2") {
		t.Fatalf("page 2 has %d of %d", n, len(saved))
	}
	// The first is the worst on the gate's measure.
	var diffs []float64
	for _, m := range regexp.MustCompile(`\(([+-]\d\.\d{3})\)</p>`).FindAllStringSubmatch(p1+p2, -1) {
		x, _ := strconv.ParseFloat(m[1], 64)
		diffs = append(diffs, x)
	}
	if !slices.IsSorted(diffs) || len(diffs) != len(saved) || diffs[0] != -0.5 {
		t.Fatalf("not worst first: %v", diffs)
	}
	// Record text is escaped.
	dir := filepath.Join(f.dir(), "runs", "run-xss1", "eval")
	if err := eval.SaveOutputs(filepath.Join(dir, "outputs.jsonl"), []eval.Output{{ID: "r1", Set: "test",
		Prompt: []llm.Message{{Role: "user", Content: `<script>alert("q")</script>`}}, Reference: "<b>ref</b>", Base: "<img src=x onerror=alert(1)>", Tuned: "ok",
		BaseScores: map[string]float64{}, TunedScores: map[string]float64{}}}); err != nil {
		t.Fatal(err)
	}
	f.putEvaluation(&eval.Results{RunID: "run-xss1", At: time.Now(), Test: map[string]eval.Comparison{"exact": {N: 1}}})
	_, raw := call(t, f.handler(), "GET", salesPages+"/evaluations/run-xss1/examples", asReviewer, "")
	if strings.Contains(raw, "<script>alert") || strings.Contains(raw, "<img src=x") || !strings.Contains(raw, "&lt;script&gt;") {
		t.Fatal("record text isn't escaped")
	}
}

func TestModelPage(t *testing.T) {
	f := newWorkerFixture(t, nil)
	run := f.evaluatedRun()
	es, _ := f.p.Artifacts(t.Context(), curation.ArtifactDataset)
	var sm struct{ Counts map[string]int }
	json.Unmarshal(es[0].Summary, &sm)
	trained := sm.Counts["train"] + sm.Counts["val"]
	p := f.page("/models/"+run, asReviewer)
	for _, want := range []string{"returns-assistant-v1 · Rejected", "fake/llama-3.1-8b-instruct:ft-ftjob-0001", "fake/llama-3.1-8b-instruct", "/runs/" + run,
		"/evaluations/" + run, fmt.Sprintf("Training records</th><td>%d<", trained), "Who approved its training records", fmt.Sprintf("<td>usr_r</td><td>%d</td>", trained)} {
		if !strings.Contains(p, want) {
			t.Errorf("the evaluated model lacks %s", want)
		}
	}
	// A model whose run was never evaluated.
	g := newWorkerFixture(t, nil)
	never := g.finishedRun()
	p = g.page("/models/"+never, asReviewer)
	if !strings.Contains(p, "· Not evaluated</h2>") || !strings.Contains(p, "hasn't been evaluated") || strings.Contains(p, "Promoted") {
		t.Fatal("the never-evaluated model")
	}
}

func TestResultsFallBackAndStayInTheProject(t *testing.T) {
	f := newWorkerFixture(t, nil)
	run := f.evaluatedRun()
	// The results file is gone: the listed verdict and reasons, and a note.
	if err := os.Remove(filepath.Join(f.dir(), "runs", run, "eval", "results.json")); err != nil {
		t.Fatal(err)
	}
	p := f.page("/evaluations/"+run, asReviewer)
	if !strings.Contains(p, ">Rejected</h2>") || !strings.Contains(p, "judge: tuned 0.000 vs base 0.500") || !strings.Contains(p, "the detailed scores are unavailable") {
		t.Fatal("the evaluation without its file")
	}
	// So is the run's manifest.
	os.Remove(filepath.Join(f.dir(), "runs", run, "manifest.json"))
	if p := f.page("/runs/"+run, asReviewer); !strings.Contains(p, "succeeded") || !strings.Contains(p, "The details are unavailable") {
		t.Fatal("the run without its files")
	}
	// Not found: what isn't in this project's index, and anything from another tenant.
	for _, path := range []string{"/runs/run-nope", "/evaluations/run-nope", "/models/run-nope", "/evaluations/run-nope/examples",
		"/runs/..", "/runs/run..x", "/runs/%2E%2E%2Fconfigs", "/models/..%2F..%2Fregistry"} {
		if code, body := call(t, f.handler(), "GET", salesPages+path, asReviewer, ""); code != 404 && !(code/100 == 3 && !strings.Contains(body, run)) {
			t.Errorf("%s: %d", path, code)
		}
	}
	other := f.otherTenant()
	for _, path := range []string{"/runs/", "/evaluations/", "/models/"} {
		for _, prefix := range []string{"/t/ten_other/p/sales", salesPages} {
			if code, body := other(prefix + path + run); code != 404 || strings.Contains(body, "returns-assistant") {
				t.Errorf("another tenant's %s%s%s: %d", prefix, path, run, code)
			}
		}
	}
}

func TestNotificationsLinkResults(t *testing.T) {
	f := newWorkerFixture(t, nil)
	run := f.evaluatedRun()
	_, body := call(t, f.handler(), "GET", "/v1/notifications", asOperator, "")
	var got struct {
		Notifications []module.Notification `json:"notifications"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	want := map[string]bool{"p/sales/evaluations/" + run: false, "p/sales/runs/" + run: false}
	for _, n := range got.Notifications {
		if _, ok := want[n.To]; ok {
			want[n.To] = true
			if code, page := call(t, f.handler(), "GET", "/t/ten_acme/"+n.To, asOperator, ""); code != 200 || !strings.Contains(html.UnescapeString(page), run) {
				t.Errorf("%s: %d", n.To, code)
			}
		}
	}
	for to, seen := range want {
		if !seen {
			t.Errorf("no notification links %s: %s", to, body)
		}
	}
	if !strings.Contains(body, "Build a dataset version succeeded in sales") || !strings.Contains(body, "p/sales/jobs/") {
		t.Error("a job without a run or evaluation no longer links its job")
	}
}
