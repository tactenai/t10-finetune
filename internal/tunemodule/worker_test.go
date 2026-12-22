package tunemodule

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/projectcfg"
	"t10-finetune/internal/providers"
)

// workerFixture is project sales on a volume (from the order-management template, so it has
// quality settings), with approved records, and a worker over it.
type workerFixture struct {
	t    *testing.T
	root *curation.Store
	p    *curation.Store
	w    *Worker
	ids  []string
}

func newWorkerFixture(t *testing.T, models func(projectcfg.Settings, string, bool, float64) (*llm.Client, error)) *workerFixture {
	t.Helper()
	t.Chdir(t.TempDir()) // the worker changes directory; give it back where it was
	root := openDB(t)
	vol := artifacts.Volume{Root: t.TempDir()}
	s := New(root, vol, module.Fake{Caller: admin}, "")
	if _, err := s.createProject(t.Context(), admin, "sales", "order-management"); err != nil {
		t.Fatal(err)
	}
	root.For(curation.Scope{Tenant: admin.TenantID}).SetProjectMembers(t.Context(), "sales", []string{"usr_r"}, []string{"usr_o"})
	p := root.For(curation.Scope{Tenant: admin.TenantID, Project: "sales"})
	p.SetReviewers([]string{"usr_r"})
	sys := curation.Author{Name: "importer", Kind: curation.System}
	rev := curation.Author{Name: "usr_r", Kind: curation.Human}
	var ids []string
	for i := range 12 {
		r, err := p.CreateRecord(t.Context(), sys, curation.NewRecord{Category: "returns", Provenance: curation.Provenance{Origin: curation.OriginImport},
			Messages: []curation.Message{{Role: "user", Content: "How long do refunds take, case " + string(rune('a'+i)) + "?"}, {Role: "assistant", Content: "Within fourteen days."}}})
		if err != nil {
			t.Fatal(err)
		}
		p.SetState(t.Context(), sys, r.ID, curation.StateNeedsReview, "checked")
		if err := p.SetState(t.Context(), rev, r.ID, curation.StateApproved, ""); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
	}
	w := &Worker{Root: root, Files: vol, ID: "w-test", Models: models, Heartbeat: 50 * time.Millisecond, Poll: 10 * time.Millisecond, NoFollowUps: true}
	return &workerFixture{t: t, root: root, p: p, w: w, ids: ids}
}

func (f *workerFixture) start(kind string, inputs any) *curation.Job {
	f.t.Helper()
	j, err := f.p.CreateJob(f.t.Context(), kind, kind, inputs, nil, curation.Author{Name: "usr_o", Kind: curation.Human})
	if err != nil {
		f.t.Fatal(err)
	}
	return j
}

func (f *workerFixture) runOne() {
	f.t.Helper()
	if ran, err := f.w.RunOnce(f.t.Context()); err != nil || !ran {
		f.t.Fatalf("run once: %v %v", ran, err)
	}
}

func (f *workerFixture) job(id string) *curation.Job {
	j, err := f.p.Job(f.t.Context(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return j
}

func TestWorkerBuildsADataset(t *testing.T) {
	f := newWorkerFixture(t, nil)
	j := f.start("dataset.build", map[string]any{"seed": 1})
	f.runOne()
	got := f.job(j.ID)
	if got.State != curation.JobSucceeded || !strings.Contains(got.Log, "dataset version") {
		t.Fatalf("%s: %s %s", got.State, got.Error, got.Log)
	}
	if es, _ := f.p.Artifacts(t.Context(), curation.ArtifactDataset); len(es) != 1 {
		t.Fatalf("index: %d", len(es))
	}
}

func TestPaidJobWaitsForConfirmation(t *testing.T) {
	f := newWorkerFixture(t, nil)
	for _, q := range []string{"Can I return opened items?", "Do you ship abroad?", "How do I reset my password?"} {
		f.p.CreateRecord(t.Context(), curation.Author{Name: "importer", Kind: curation.System}, curation.NewRecord{Provenance: curation.Provenance{Origin: curation.OriginImport},
			Messages: []curation.Message{{Role: "user", Content: q}, {Role: "assistant", Content: "Yes, within the policy."}}})
	}
	j := f.start("quality.run", map[string]any{"fake": true})
	f.runOne()
	got := f.job(j.ID)
	var est curation.JobEstimate
	json.Unmarshal(got.Estimate, &est)
	if got.State != curation.JobAwaiting || est.Confirmed || est.What == "" {
		t.Fatalf("estimate pass: %s %+v (%s)", got.State, est, got.Error)
	}
	if err := f.p.ConfirmJob(t.Context(), j.ID, est); err != nil {
		t.Fatal(err)
	}
	f.runOne()
	got = f.job(j.ID)
	if got.State != curation.JobSucceeded || got.CostUSD <= 0 || !strings.Contains(got.Log, "judged") {
		t.Fatalf("confirmed pass: %s cost %v: %s %s", got.State, got.CostUSD, got.Error, got.Log)
	}
	if spent, _ := f.p.LLMSpend(t.Context(), ""); spent <= 0 {
		t.Fatal("model calls not recorded")
	}
}

func TestWorkerRecordsAFailure(t *testing.T) {
	f := newWorkerFixture(t, nil)
	j := f.start("run.refresh", map[string]any{"run_id": "run_missing"})
	f.runOne()
	if got := f.job(j.ID); got.State != curation.JobFailed || got.Error == "" {
		t.Fatalf("%s %q", got.State, got.Error)
	}
}

// slowModels answer after a pause, so a job is still running when it is cancelled.
func slowModels(pause time.Duration, pricing llm.Pricing, limit float64) func(projectcfg.Settings, string, bool, float64) (*llm.Client, error) {
	return func(projectcfg.Settings, string, bool, float64) (*llm.Client, error) {
		m := &llm.Fake{ModelName: "slow", Respond: func(req llm.Request) (string, error) {
			time.Sleep(pause)
			return llm.DryRunResponder(req)
		}}
		return &llm.Client{Model: m, Pricing: pricing, MaxTokens: 200, Budget: &llm.Budget{LimitUSD: limit}}, nil
	}
}

func TestCancelStopsARunningJob(t *testing.T) {
	f := newWorkerFixture(t, slowModels(100*time.Millisecond, llm.Pricing{InputPerM: 1, OutputPerM: 1}, 0))
	j := f.start("source.generate.seeds", map[string]any{"seed_ids": f.ids[:2], "n": 200, "seeds_per_call": 1})
	f.runOne() // the estimate pass
	var est curation.JobEstimate
	json.Unmarshal(f.job(j.ID).Estimate, &est)
	f.p.ConfirmJob(t.Context(), j.ID, est)
	done := make(chan struct{})
	go func() { f.w.RunOnce(context.Background()); close(done) }()
	time.Sleep(400 * time.Millisecond)
	asked := time.Now()
	if err := f.p.CancelJob(t.Context(), j.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("job still running 10s after cancel")
	}
	got := f.job(j.ID)
	if got.State != curation.JobCancelled || time.Since(asked) > 10*time.Second {
		t.Fatalf("%s after %s: %s", got.State, time.Since(asked), got.Error)
	}
	if drafts, _ := f.p.List(t.Context(), curation.Filter{States: []curation.State{curation.StateDraft}}); len(drafts) == 0 || len(drafts) >= 200 {
		t.Fatalf("%d drafts kept", len(drafts))
	}
}

func TestSpendLimitStopsAJob(t *testing.T) {
	f := newWorkerFixture(t, slowModels(0, llm.Pricing{InputPerM: 2000, OutputPerM: 2000}, 0.5))
	j := f.start("source.generate.seeds", map[string]any{"seed_ids": f.ids[:2], "n": 100, "seeds_per_call": 1})
	f.runOne()
	var est curation.JobEstimate
	json.Unmarshal(f.job(j.ID).Estimate, &est)
	f.p.ConfirmJob(t.Context(), j.ID, est)
	f.runOne()
	got := f.job(j.ID)
	if got.State != curation.JobSucceeded || !strings.Contains(got.Log, "stopped early") || got.CostUSD > 0.5+1e-9 {
		t.Fatalf("%s cost %v: %s", got.State, got.CostUSD, got.Log)
	}
}

// A run submitted before the worker restarted keeps its provider job: the next worker polls it
// to the end and never submits another.
func TestRunPollingResumesAfterRestart(t *testing.T) {
	f := newWorkerFixture(t, nil)
	build := f.start("dataset.build", map[string]any{"seed": 1, "train": 0.8, "val": 0.1, "test": 0.1})
	f.runOne()
	if got := f.job(build.ID); got.State != curation.JobSucceeded {
		t.Fatalf("build: %s %s", got.State, got.Error)
	}
	sub := f.start("run.submit", map[string]any{"settings": "example-fake"})
	f.runOne()
	var est curation.JobEstimate
	json.Unmarshal(f.job(sub.ID).Estimate, &est)
	if f.job(sub.ID).State != curation.JobAwaiting {
		t.Fatalf("submit wasn't held for confirmation: %s %s", f.job(sub.ID).State, f.job(sub.ID).Error)
	}
	f.p.ConfirmJob(t.Context(), sub.ID, est)
	f.runOne()
	got := f.job(sub.ID)
	var res struct {
		RunID       string `json:"run_id"`
		ProviderJob string `json:"provider_job"`
	}
	json.Unmarshal(got.Result, &res)
	if got.State != curation.JobSucceeded || res.ProviderJob == "" {
		t.Fatalf("submit: %s %s %s", got.State, got.Error, got.Log)
	}

	// The worker restarts: a new one, which only polls.
	w2 := &Worker{Root: f.root, Files: f.w.Files, ID: "w-after-restart"}
	for range 6 {
		w2.RefreshRuns(t.Context())
	}
	runs, _ := f.p.Artifacts(t.Context(), curation.ArtifactRun)
	if len(runs) != 1 {
		t.Fatalf("%d runs indexed", len(runs))
	}
	var sum map[string]any
	json.Unmarshal(runs[0].Summary, &sum)
	if sum["status"] != "succeeded" || sum["job_id"] != res.ProviderJob {
		t.Fatalf("after restart: %v (job %s)", sum, res.ProviderJob)
	}
	if ms, _ := f.p.Artifacts(t.Context(), curation.ArtifactModel); len(ms) != 1 {
		t.Fatalf("the finished run wasn't registered: %d", len(ms))
	}
	dir, _ := f.w.Files.Dir(admin.TenantID, "sales", artifacts.FakeProvider)
	if jobs := countJobs(t, dir); jobs != 1 {
		t.Fatalf("%d provider jobs", jobs)
	}
}

func countJobs(t *testing.T, dir string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		Jobs map[string]json.RawMessage `json:"jobs"`
	}
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	return len(st.Jobs)
}

func TestJobsAPIAndEstimateConfirmation(t *testing.T) {
	f := newWorkerFixture(t, nil)
	for _, q := range []string{"Can I return opened items?", "Do you ship abroad?", "How do I reset my password?"} {
		f.p.CreateRecord(t.Context(), curation.Author{Name: "importer", Kind: curation.System}, curation.NewRecord{Provenance: curation.Provenance{Origin: curation.OriginImport},
			Messages: []curation.Message{{Role: "user", Content: q}, {Role: "assistant", Content: "Yes, within the policy."}}})
	}
	h := New(f.root, f.w.Files, module.Fake{Caller: admin}, "").Handler()
	op := "person@usr_o:tune:read,tune:operate"
	if code, _ := call(t, h, "POST", "/v1/projects/sales/jobs", "person@usr_r:tune:read,tune:review", `{"kind":"quality.run","inputs":{"fake":true}}`); code != 403 {
		t.Fatalf("a reviewer started a job: %d", code)
	}
	code, body := call(t, h, "POST", "/v1/projects/sales/jobs", op, `{"kind":"quality.run","inputs":{"fake":true}}`)
	if code != 202 {
		t.Fatalf("start %d %s", code, body)
	}
	var started struct{ ID string }
	json.Unmarshal([]byte(body), &started)
	if code, body := call(t, h, "POST", "/v1/projects/sales/jobs", op, `{"kind":"quality.run","inputs":{}}`); code != 409 || !strings.Contains(body, started.ID) {
		t.Fatalf("second quality run: %d %s", code, body)
	}
	f.runOne() // estimate pass
	_, body = call(t, h, "GET", "/v1/projects/sales/jobs/"+started.ID, op, "")
	var j struct {
		State    string                `json:"state"`
		Token    string                `json:"confirm_token"`
		Estimate struct{ USD float64 } `json:"estimate"`
	}
	json.Unmarshal([]byte(body), &j)
	if j.State != "awaiting_confirmation" || j.Token == "" {
		t.Fatalf("job %s", body)
	}
	confirm := func(payload string) (int, string) {
		return call(t, h, "POST", "/v1/projects/sales/jobs/"+started.ID+"/confirm", op, payload)
	}
	if code, body := confirm(`{"token":"` + j.Token + `","inputs":{"fake":true,"no_judge":true}}`); code != 409 || !strings.Contains(body, "inputs changed") {
		t.Fatalf("changed inputs: %d %s", code, body)
	}
	if code, _ := confirm(`{"token":"0000"}`); code != 409 {
		t.Fatalf("wrong token: %d", code)
	}
	if code, body := confirm(`{"token":"` + j.Token + `","inputs":{"fake":true}}`); code != 202 {
		t.Fatalf("confirm %d %s", code, body)
	}
	if code, _ := confirm(`{"token":"` + j.Token + `"}`); code < 400 {
		t.Fatal("a token was used twice")
	}
	f.runOne()
	if got := f.job(started.ID); got.State != curation.JobSucceeded {
		t.Fatalf("%s %s", got.State, got.Error)
	}
	// Pages: the operator sees the start form; a reader sees jobs but no form.
	if code, page := call(t, h, "GET", "/t/ten_acme/p/sales/jobs", op, ""); code != 200 || !strings.Contains(page, `href="/t/ten_acme/p/sales/start/quality.run"`) {
		t.Fatalf("operator jobs page %d", code)
	}
	if code, page := call(t, h, "GET", "/t/ten_acme/p/sales/jobs", "person@usr_v:tune:read", ""); code != 200 || strings.Contains(page, "Start a job") {
		t.Fatalf("reader jobs page %d", code)
	}
}

func TestOntologyBuildActionQueuesAJob(t *testing.T) {
	f := newWorkerFixture(t, nil)
	h := New(f.root, f.w.Files, module.Fake{Caller: module.Caller{TenantID: admin.TenantID, UserID: "usr_o", Permissions: []string{"tune:read", "tune:operate"}}}, "").Handler()
	if code, body := call(t, h, "POST", "/v1/actions/dataset.build/apply", "person", `{"object":"tune:project:sales","revision":1,"params":{}}`); code != 200 {
		t.Fatalf("apply %d %s", code, body)
	}
	js, _ := f.p.Jobs(t.Context(), 10)
	if len(js) != 1 || js[0].Kind != "dataset.build" || js[0].StartedBy != "usr_o" {
		t.Fatalf("jobs %+v", js)
	}
	f.runOne()
	if got := f.job(js[0].ID); got.State != curation.JobSucceeded {
		t.Fatalf("%s %s", got.State, got.Error)
	}
}

func TestNotifications(t *testing.T) {
	f := newWorkerFixture(t, nil)
	h := New(f.root, f.w.Files, module.Fake{Caller: admin}, "").Handler()
	// A batch of agent edits waits for usr_r, who reviews sales.
	agent := curation.Author{Name: "usr_admin", Kind: curation.Agent, Via: "acc_bot"}
	b, _ := f.p.CreateBatch(t.Context(), agent, "shorter", "m", f.ids[:2])
	for _, id := range f.ids[:2] {
		r, _ := f.p.Get(t.Context(), id)
		msgs := append([]curation.Message(nil), r.Messages...)
		msgs[1].Content = "Fourteen days."
		f.p.CreateProposal(t.Context(), agent, curation.ProposalInput{RecordID: id, BatchID: b.ID, Messages: msgs})
	}
	_, body := call(t, h, "GET", "/v1/notifications", "person@usr_r:tune:read,tune:review", "")
	if !strings.Contains(body, "2 proposed edits wait in sales") || !strings.Contains(body, "review/batches/"+b.ID) {
		t.Fatalf("reviewer's bell: %s", body)
	}
	// usr_o's dataset build finishes.
	j := f.start("dataset.build", map[string]any{})
	f.runOne()
	op := "person@usr_o:tune:read,tune:operate"
	_, body = call(t, h, "GET", "/v1/notifications", op, "")
	if !strings.Contains(body, "Build a dataset version succeeded in sales") || !strings.Contains(body, "jobs/"+j.ID) || !strings.Contains(body, `"read_at":null`) {
		t.Fatalf("operator's bell: %s", body)
	}
	if strings.Contains(body, "proposed edits") {
		t.Fatal("an operator who doesn't review got the batch")
	}
	id := "job:sales:" + j.ID
	if code, _ := call(t, h, "POST", "/v1/notifications/read", op, `{"ids":["`+id+`"]}`); code >= 300 {
		t.Fatalf("mark read %d", code)
	}
	if _, body = call(t, h, "GET", "/v1/notifications", op, ""); strings.Contains(body, `"read_at":null`) {
		t.Fatalf("still unread: %s", body)
	}
}

// operator is usr_o's handler, as Workbench calls it.
func (f *workerFixture) operator() func(method, path, body string) (int, string) {
	h := New(f.root, f.w.Files, module.Fake{Caller: module.Caller{TenantID: admin.TenantID, UserID: "usr_o", Permissions: []string{"tune:read", "tune:operate"}}}, "").Handler()
	return func(method, path, body string) (int, string) { return call(f.t, h, method, path, "person", body) }
}

// confirm confirms a job's estimate and runs it.
func (f *workerFixture) confirm(id string) {
	f.t.Helper()
	var est curation.JobEstimate
	json.Unmarshal(f.job(id).Estimate, &est)
	if err := f.p.ConfirmJob(f.t.Context(), id, est); err != nil {
		f.t.Fatalf("%v (%s)", err, f.job(id).Error)
	}
	f.runOne()
}

// newest is the newest job of a kind.
func (f *workerFixture) newest(kind string) *curation.Job {
	f.t.Helper()
	js, _ := f.p.Jobs(f.t.Context(), 100)
	for _, j := range js {
		if j.Kind == kind {
			return j
		}
	}
	f.t.Fatalf("no %s job", kind)
	return nil
}

// awaiting starts a paid job and runs its estimate pass.
func (f *workerFixture) awaiting() *curation.Job {
	f.t.Helper()
	for _, q := range []string{"Can I return opened items?", "Do you ship abroad?", "How do I reset my password?"} {
		f.p.CreateRecord(f.t.Context(), curation.Author{Name: "importer", Kind: curation.System}, curation.NewRecord{Provenance: curation.Provenance{Origin: curation.OriginImport},
			Messages: []curation.Message{{Role: "user", Content: q}, {Role: "assistant", Content: "Yes, within the policy."}}})
	}
	j := f.start("quality.run", map[string]any{"fake": true})
	f.runOne()
	if got := f.job(j.ID); got.State != curation.JobAwaiting {
		f.t.Fatalf("%s %s", got.State, got.Error)
	}
	return j
}

// "Fine-tune on it" trains on the version it was pressed on, not the one the config names.
func TestSubmitActionTrainsOnTheChosenDataset(t *testing.T) {
	f := newWorkerFixture(t, nil)
	f.start("dataset.build", map[string]any{"seed": 1})
	f.runOne()
	ds, _ := f.p.Artifacts(t.Context(), curation.ArtifactDataset)
	old := ds[0].Key
	f.start("dataset.build", map[string]any{"seed": 2}) // now "latest", which the config names
	f.runOne()
	if ds, _ = f.p.Artifacts(t.Context(), curation.ArtifactDataset); len(ds) != 2 {
		t.Fatalf("%d dataset versions", len(ds))
	}
	if code, body := f.operator()("POST", "/v1/actions/run.submit/apply", `{"object":"tune:dataset:sales.`+old+`","revision":1,"params":{"config":"configs/example-fake.yaml"}}`); code != 200 {
		t.Fatalf("apply %d %s", code, body)
	}
	j := f.newest("run.submit")
	f.runOne()
	f.confirm(j.ID)
	if got := f.job(j.ID); got.State != curation.JobSucceeded {
		t.Fatalf("%s %s", got.State, got.Error)
	}
	runs, _ := f.p.Artifacts(t.Context(), curation.ArtifactRun)
	var sum map[string]any
	if len(runs) == 1 {
		json.Unmarshal(runs[0].Summary, &sum)
	}
	if sum["dataset_version"] != old {
		t.Fatalf("trained on %v, asked for %s", sum["dataset_version"], old)
	}
}

// Cancel and Evaluate act on the run they were pressed on.
func TestRunActionsActOnTheirRun(t *testing.T) {
	f := newWorkerFixture(t, slowModels(0, llm.Pricing{InputPerM: 1, OutputPerM: 1}, 0)) // the judge
	op := f.operator()
	seed := 0
	submit := func() string {
		// Splits follow the records' random IDs: build until the latest version has a test split.
		for tests := 0; tests == 0; {
			seed++
			b := f.start("dataset.build", map[string]any{"seed": seed, "train": 0.5, "val": 0.2, "test": 0.3})
			f.runOne()
			var res struct{ Counts map[string]int }
			if err := json.Unmarshal(f.job(b.ID).Result, &res); err != nil || seed > 50 {
				t.Fatalf("no dataset with a test split: %v %s", err, f.job(b.ID).Result)
			}
			tests = res.Counts["test"]
		}
		j := f.start("run.submit", map[string]any{"settings": "example-fake"})
		f.runOne()
		f.confirm(j.ID)
		var res struct {
			RunID string `json:"run_id"`
		}
		json.Unmarshal(f.job(j.ID).Result, &res)
		if res.RunID == "" {
			t.Fatalf("submit: %s", f.job(j.ID).Error)
		}
		return res.RunID
	}
	act := func(action, run string) *curation.Job {
		if code, body := op("POST", "/v1/actions/"+action+"/apply", `{"object":"tune:run:sales.`+run+`","revision":1,"params":{}}`); code != 200 {
			t.Fatalf("%s: %d %s", action, code, body)
		}
		j := f.newest(action)
		f.runOne()
		if f.job(j.ID).State == curation.JobAwaiting {
			f.confirm(j.ID)
		}
		return f.job(j.ID)
	}
	cancelled := submit()
	if j := act("run.cancel", cancelled); j.State != curation.JobSucceeded || !strings.Contains(string(j.Result), cancelled) || !strings.Contains(string(j.Result), "cancelled") {
		t.Fatalf("cancel: %s %s %s", j.State, j.Error, j.Result)
	}
	finished := submit()
	for range 6 {
		f.w.RefreshRuns(t.Context())
	}
	if j := act("evaluation.run", finished); j.State != curation.JobSucceeded || !strings.Contains(string(j.Result), finished) {
		t.Fatalf("evaluate: %s %s %s", j.State, j.Error, j.Result)
	}
}

func TestAwaitingJobIsToldAndCancelled(t *testing.T) {
	f := newWorkerFixture(t, nil)
	op := f.operator()
	j := f.awaiting()
	if _, body := op("GET", "/v1/notifications", ""); !strings.Contains(body, "Check quality in sales waits for you to confirm $") || !strings.Contains(body, "jobs/"+j.ID) {
		t.Fatalf("bell: %s", body)
	}
	if code, body := op("POST", "/v1/projects/sales/jobs/"+j.ID+"/cancel", `{}`); code != 202 {
		t.Fatalf("cancel %d %s", code, body)
	}
	if got := f.job(j.ID); got.State != curation.JobCancelled || got.FinishedAt.IsZero() {
		t.Fatalf("%s, finished %s", got.State, got.FinishedAt)
	}
	if _, body := op("GET", "/v1/notifications", ""); strings.Contains(body, j.ID) {
		t.Fatalf("a cancelled job is still in the bell: %s", body)
	}
}

func TestExpiredEstimateSaysSo(t *testing.T) {
	f := newWorkerFixture(t, nil)
	op := f.operator()
	j := f.start("quality.run", map[string]any{"fake": true})
	if _, err := f.root.ClaimJob(t.Context(), "w"); err != nil {
		t.Fatal(err)
	}
	if err := f.root.AwaitConfirmation(t.Context(), j.ID, curation.JobEstimate{What: "judge", USD: 1, At: time.Now().Add(-EstimateLife - time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if _, body := op("GET", "/v1/notifications", ""); !strings.Contains(body, "its estimate expired") {
		t.Fatalf("bell: %s", body)
	}
	if _, page := op("GET", "/t/ten_acme/p/sales/jobs/"+j.ID, ""); !strings.Contains(page, "This estimate expired") || strings.Contains(page, "Confirm and run") || !strings.Contains(page, "/cancel") {
		t.Fatalf("page: %s", page)
	}
}

// A worker that restarts before its old job's heartbeat is stale still frees the job.
func TestQuickRestartFreesTheJob(t *testing.T) {
	f := newWorkerFixture(t, nil)
	j := f.start("dataset.build", map[string]any{"seed": 1})
	if _, err := f.root.ClaimJob(t.Context(), "w-dead"); err != nil { // its worker dies here
		t.Fatal(err)
	}
	w := &Worker{Root: f.root, Files: f.w.Files, ID: "w-new", Stale: 500 * time.Millisecond, Poll: 10 * time.Millisecond}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	for end := time.Now().Add(10 * time.Second); f.job(j.ID).State == curation.JobRunning && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	if got := f.job(j.ID); got.State != curation.JobInterrupted {
		t.Fatalf("still %s", got.State)
	}
	f.start("dataset.build", map[string]any{"seed": 1}) // fails if the old job still holds the lock
}

// seedWithTest is a split seed that puts at least one of the fixture's approved records in the
// test split at these shares. Record IDs are random, so a fixed seed's split varies between runs,
// and a version with no test examples can't be evaluated.
func (f *workerFixture) seedWithTest(train, val, test float64) int {
	f.t.Helper()
	r := datasets.Ratios{Train: train, Val: val, Test: test}
	for seed := 1; seed < 1000; seed++ {
		for _, id := range f.ids {
			if datasets.SplitOf(id, int64(seed), r) == datasets.Test {
				return seed
			}
		}
	}
	f.t.Fatal("no seed gives a test split")
	return 0
}

// The bell tells reviewers of records waiting for review, and the project's reviewers and
// operators of failed runs and verdicts, each told once and again only when it changes.
func TestTeamNotifications(t *testing.T) {
	f := newWorkerFixture(t, nil)
	bell := func(as string) string {
		_, body := call(t, f.handler(), "GET", "/v1/notifications", as, "")
		return body
	}
	sys := curation.Author{Name: "checks", Kind: curation.System}
	for _, id := range f.ids[:3] {
		if err := f.p.SetState(t.Context(), sys, id, curation.StateNeedsReview, "checked"); err != nil {
			t.Fatal(err)
		}
	}
	first := bell(asReviewer)
	if !strings.Contains(first, "3 records wait for review in sales") || !strings.Contains(first, `"to":"p/sales/review/queue"`) {
		t.Fatalf("reviewer's bell: %s", first)
	}
	if strings.Contains(bell(asOperator), "wait for review") {
		t.Fatal("an operator who doesn't review was told of the review queue")
	}
	id := regexp.MustCompile(`"id":"(review:sales:[^"]+)"`).FindStringSubmatch(first)[1]
	if err := f.p.SetState(t.Context(), sys, f.ids[3], curation.StateNeedsReview, "checked"); err != nil {
		t.Fatal(err)
	}
	if again := bell(asReviewer); strings.Contains(again, id) || !strings.Contains(again, "4 records wait for review") {
		t.Fatalf("more records waiting aren't told again: %s", again)
	}

	run := f.finishedRun()
	f.copyRun(run, "run-failed00001", "", providers.StatusFailed, time.Now())
	f.verdict(run, false)
	for _, as := range []string{asReviewer, asOperator} {
		b := bell(as)
		if !strings.Contains(b, "Run run-failed00001 failed in sales") || !strings.Contains(b, `"to":"p/sales/runs/run-failed00001"`) {
			t.Errorf("%s: no failed run: %s", as, b)
		}
		if !strings.Contains(b, "Run "+run+" was rejected in sales") || !strings.Contains(b, `"to":"p/sales/evaluations/`+run+`"`) || !strings.Contains(b, `"kind":"evaluation.reject"`) {
			t.Errorf("%s: no verdict: %s", as, b)
		}
	}
	if b := bell("person@usr_x:tune:read"); strings.Contains(b, "was rejected") {
		t.Errorf("someone outside the project was told: %s", b)
	}
}
