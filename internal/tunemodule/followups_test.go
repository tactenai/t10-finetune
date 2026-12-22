package tunemodule

import (
	"encoding/json"
	"sync/atomic"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/projectcfg"
)

// counting is a model that counts its calls.
func counting(calls *atomic.Int32) func(projectcfg.Settings, string, bool, float64) (*llm.Client, error) {
	return func(_ projectcfg.Settings, _ string, _ bool, limit float64) (*llm.Client, error) {
		return &llm.Client{Model: &llm.Fake{ModelName: "m", Respond: func(r llm.Request) (string, error) {
			calls.Add(1)
			return llm.DryRunResponder(r)
		}}, Pricing: llm.Pricing{InputPerM: 1, OutputPerM: 2}, Budget: &llm.Budget{LimitUSD: limit}}, nil
	}
}

func (f *workerFixture) importCSV(name, body string) *curation.Job {
	f.t.Helper()
	up := f.upload(name, body)
	return f.start("source.import", map[string]any{"upload": up, "format": "csv", "user_field": "question", "assistant_field": "answer"})
}

func TestChecksFollowAnImport(t *testing.T) {
	var calls atomic.Int32
	f := newWorkerFixture(t, counting(&calls))
	f.w.NoFollowUps = false
	imp := f.importCSV("faq.csv", "question,answer\nHow long is the return window?,You can return items within thirty days of delivery.\nDo you ship abroad?,\"Yes, to forty countries in Europe and Asia.\"\n")
	f.runOne()
	q := f.newest("quality.run")
	var in map[string]any
	json.Unmarshal(q.Inputs, &in)
	if q.After != imp.ID || q.StartedBy != "usr_o" || in["no_judge"] != true {
		t.Fatalf("the follow-up: after %q by %q inputs %s", q.After, q.StartedBy, q.Inputs)
	}
	if p := f.page("/jobs/"+imp.ID, asOperator); !contains(p, "The module queued next:") || !contains(p, `href="`+salesPages+`/jobs/`+q.ID+`"`) {
		t.Fatal("the import's page doesn't link to its checks")
	}
	if log := f.job(imp.ID).Log; !contains(log, "queued the free quality checks: job "+q.ID) {
		t.Fatalf("the import's log doesn't say so:\n%s", log)
	}
	f.runOne()
	if got := f.job(q.ID); got.State != curation.JobSucceeded {
		t.Fatalf("checks: %s %s", got.State, got.Error)
	}
	waiting, _ := f.p.List(t.Context(), curation.Filter{States: []curation.State{curation.StateNeedsReview}})
	if len(waiting) != 2 || calls.Load() != 0 {
		t.Fatalf("%d records wait for review, %d model calls", len(waiting), calls.Load())
	}
}

func TestNoChecksWithoutNewDrafts(t *testing.T) {
	f := newWorkerFixture(t, nil)
	f.w.NoFollowUps = false
	f.importCSV("empty.csv", "question,answer\n,\n")
	f.runOne()
	js, _ := f.p.Jobs(t.Context(), 100)
	for _, j := range js {
		if j.Kind == "quality.run" {
			t.Fatal("checks were queued though nothing was added")
		}
	}
}

func TestOneCheckForJobsCloseTogether(t *testing.T) {
	f := newWorkerFixture(t, nil)
	f.w.NoFollowUps = false
	// An import and a generation queued together; the generation finishes while the checks
	// queued after the import still wait.
	imp := f.importCSV("a.csv", "question,answer\nWhere is it?,On its way.\n")
	gen := f.start("source.generate.brief", map[string]any{"brief": "An order-tracking assistant", "n": 2, "fake": true})
	f.runOne() // the import, which queues checks
	f.runOne() // the generation's estimate
	f.confirm(gen.ID)
	if got := f.job(gen.ID); got.State != curation.JobSucceeded {
		t.Fatalf("generation: %s %s", got.State, got.Error)
	}
	var checks []*curation.Job
	js, _ := f.p.Jobs(t.Context(), 100)
	for _, j := range js {
		if j.Kind == "quality.run" {
			checks = append(checks, j)
		}
	}
	if len(checks) != 1 || checks[0].After != imp.ID || checks[0].State != curation.JobQueued {
		t.Fatalf("%d quality jobs: %+v", len(checks), checks)
	}
	// Once it runs, it checks the generation's drafts too.
	f.runOne()
	drafts, _ := f.p.List(t.Context(), curation.Filter{States: []curation.State{curation.StateDraft}})
	if len(drafts) != 0 {
		t.Fatalf("%d drafts left unchecked", len(drafts))
	}
}

// trainedRun builds a dataset version with the given test share and fine-tunes on it with the
// fake provider, without polling it to the end. It answers the run and the submit job.
func (f *workerFixture) trainedRun(test float64, fake bool) (string, *curation.Job) {
	f.t.Helper()
	seed := 1
	if test > 0 {
		seed = f.seedWithTest(0.9-test, 0.1, test)
	}
	f.start("dataset.build", map[string]any{"seed": seed, "train": 0.9 - test, "val": 0.1, "test": test})
	f.runOne()
	in := map[string]any{"settings": "example-fake"}
	if fake {
		in["fake"] = true
	}
	j := f.start("run.submit", in)
	f.runOne()
	f.confirm(j.ID)
	var res struct {
		RunID string `json:"run_id"`
	}
	json.Unmarshal(f.job(j.ID).Result, &res)
	if res.RunID == "" {
		f.t.Fatalf("submit: %s %s", f.job(j.ID).State, f.job(j.ID).Error)
	}
	return res.RunID, j
}

func (f *workerFixture) kinds(kind string) []*curation.Job {
	js, _ := f.p.Jobs(f.t.Context(), 1000)
	var out []*curation.Job
	for _, j := range js {
		if j.Kind == kind {
			out = append(out, j)
		}
	}
	return out
}

func TestEvaluationFollowsAFinishedRun(t *testing.T) {
	f := newWorkerFixture(t, nil)
	f.w.NoFollowUps = false
	f.access(llm.AccessRefused) // a dry run needs no model access
	run, sub := f.trainedRun(0.4, true)
	// The worker polls the run in the background until it finishes.
	for range 6 {
		f.w.RefreshRuns(t.Context())
	}
	evs := f.kinds("evaluation.run")
	if len(evs) != 1 {
		t.Fatalf("%d evaluation jobs", len(evs))
	}
	var in struct {
		RunID string `json:"run_id"`
		Fake  bool   `json:"fake"`
	}
	json.Unmarshal(evs[0].Inputs, &in)
	if in.RunID != run || !in.Fake || evs[0].StartedBy != sub.StartedBy || evs[0].After != sub.ID {
		t.Fatalf("the evaluation: %s by %s", evs[0].Inputs, evs[0].StartedBy)
	}
	// It waits for its estimate to be confirmed, like any evaluation.
	f.runOne()
	if got := f.job(evs[0].ID); got.State != curation.JobAwaiting {
		t.Fatalf("evaluation: %s %s", got.State, got.Error)
	}
	if w, _ := f.p.AwaitingJobs(t.Context(), sub.StartedBy, 10); len(w) != 1 || w[0].ID != evs[0].ID {
		t.Fatalf("the run's starter isn't told it waits: %v", w)
	}
	f.confirm(evs[0].ID)
	if got := f.job(evs[0].ID); got.State != curation.JobSucceeded {
		t.Fatalf("evaluation: %s %s", got.State, got.Error)
	}
	// Polling again, or a person refreshing the run, queues no second one.
	for range 3 {
		f.w.RefreshRuns(t.Context())
	}
	f.start("run.refresh", map[string]any{"run_id": run})
	f.runOne()
	if n := len(f.kinds("evaluation.run")); n != 1 {
		t.Fatalf("%d evaluation jobs after refreshing again", n)
	}
}

func TestEvaluationFollowsARefreshJob(t *testing.T) {
	f := newWorkerFixture(t, nil)
	f.w.NoFollowUps = false
	run, _ := f.trainedRun(0.4, true)
	var last *curation.Job
	for range 6 {
		last = f.start("run.refresh", map[string]any{"run_id": run})
		f.runOne()
		if len(f.kinds("evaluation.run")) > 0 {
			break
		}
	}
	evs := f.kinds("evaluation.run")
	if len(evs) != 1 || evs[0].After != last.ID {
		t.Fatalf("%d evaluation jobs (after %q, the refresh was %s)", len(evs), evs[0].After, last.ID)
	}
	if !contains(f.job(last.ID).Log, "queued the evaluation of run "+run) {
		t.Fatalf("the refresh's log:\n%s", f.job(last.ID).Log)
	}
	// A person cancelling it isn't overruled by the next refresh.
	f.p.CancelJob(t.Context(), evs[0].ID)
	f.start("run.refresh", map[string]any{"run_id": run})
	f.runOne()
	if n := len(f.kinds("evaluation.run")); n != 1 {
		t.Fatalf("%d evaluation jobs after cancelling", n)
	}
}

func TestNoEvaluationWithoutTestExamples(t *testing.T) {
	f := newWorkerFixture(t, nil)
	f.w.NoFollowUps = false
	run, _ := f.trainedRun(0, true)
	var last *curation.Job
	for range 6 {
		last = f.start("run.refresh", map[string]any{"run_id": run})
		f.runOne()
	}
	if n := len(f.kinds("evaluation.run")); n != 0 {
		t.Fatalf("%d evaluation jobs for a version without a test split", n)
	}
	if !contains(f.job(last.ID).Log, "has no test examples") {
		t.Fatalf("the refresh's log doesn't say why:\n%s", f.job(last.ID).Log)
	}
	p := f.page("/runs/"+run, asOperator)
	if !contains(p, "Not evaluated: its dataset version has no test examples") || contains(p, `action="`+salesPages+`/start/evaluation.run"`) {
		t.Fatal("the run page offers an evaluation that can't run")
	}
}
