package tunemodule

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
)

func TestNextStepFollowsTheOrder(t *testing.T) {
	v := module.View{Lang: "en"}
	now := time.Now()
	held := map[string]int64{}
	for i := range 30 {
		held[fmt.Sprintf("r_%d", i)] = 1
	}
	ver := []*datasets.Version{{Manifest: datasets.Manifest{Version: "41bc4007fa8c2e57aa", Counts: map[string]int{"train": 24, "val": 3, "test": 3}, Revisions: held}}}
	run := func(id, status string) []stageRun {
		return []stageRun{{ID: id, Status: status, Dataset: "41bc4007fa8c2e57aa"}}
	}
	job := func(kind string, state curation.JobState, inputs string) *curation.Job {
		return &curation.Job{ID: "job_" + strings.ReplaceAll(kind, ".", "_"), Kind: kind, State: state, Inputs: []byte(inputs), StartedBy: "usr_o", FinishedAt: now}
	}
	counts := func(d, w, a int) map[curation.State]int {
		return map[curation.State]int{curation.StateDraft: d, curation.StateNeedsReview: w, curation.StateApproved: a}
	}
	type want struct{ stage, text, href string }
	cases := []struct {
		name     string
		st       projectState
		operator want
		reviewer want // href "" means no button, and a note on who acts
	}{
		{"no data", projectState{},
			want{stageData, "No data yet", "/uploads"}, want{stageData, "No data yet", ""}},
		{"uploaded, not imported", projectState{Unimported: []string{"abc"}},
			want{stageData, "not imported yet", "/uploads/abc"}, want{stageData, "not imported yet", ""}},
		{"importing", projectState{Jobs: []*curation.Job{job("source.import", curation.JobRunning, "{}")}},
			want{stageData, "is running", "/jobs/job_source_import"}, want{stageData, "is running", "/jobs/job_source_import"}},
		{"drafts unchecked", projectState{Records: 5, Counts: counts(5, 0, 0)},
			want{stageCheck, "5 drafts haven't been checked", "/start/quality.run?no_judge=on"}, want{stageCheck, "haven't been checked", ""}},
		{"checks running", projectState{Records: 5, Counts: counts(5, 0, 0), Jobs: []*curation.Job{job("quality.run", curation.JobQueued, "{}")}},
			want{stageCheck, "is queued", "/jobs/job_quality_run"}, want{stageCheck, "is queued", "/jobs/job_quality_run"}},
		{"waiting for review", projectState{Records: 19, Counts: counts(0, 19, 0)},
			want{stageReview, "19 records wait for review", ""}, want{stageReview, "19 records wait for review", "/review/queue"}},
		{"too few approved", projectState{Records: 12, Counts: counts(0, 0, 12)},
			want{stageDataset, "50 approved records give 5. Add data first", "/uploads"}, want{stageDataset, "Add data first", ""}},
		{"approved, no dataset", projectState{Records: 60, Counts: counts(0, 0, 60)},
			want{stageDataset, "60 approved records, and no dataset version yet.", "/start/dataset.build"}, want{stageDataset, "no dataset version yet", ""}},
		{"no run settings", projectState{Records: 30, Counts: counts(0, 0, 30), Datasets: ver},
			want{stageTrain, "No run settings yet", "/run-settings/new"}, want{stageTrain, "No run settings", ""}},
		{"dataset, no run", projectState{Records: 30, Counts: counts(0, 0, 30), Datasets: ver, Settings: 1},
			want{stageTrain, "41bc4007fa8c is ready to fine-tune on.", "/start/run.submit?dataset=41bc4007fa8c2e57aa"}, want{stageTrain, "ready to fine-tune on", ""}},
		{"training", projectState{Records: 30, Counts: counts(0, 0, 30), Datasets: ver, Settings: 1, Runs: run("run-1", "running")},
			want{stageTrain, "A run is training (running)", "/runs/run-1"}, want{stageTrain, "A run is training", "/runs/run-1"}},
		{"finished, not evaluated", projectState{Records: 30, Counts: counts(0, 0, 30), Datasets: ver, Settings: 1, Runs: run("run-1", "succeeded"), Verdicts: map[string]string{}},
			want{stageEvaluate, "hasn't been evaluated", "/start/evaluation.run?run_id=run-1"}, want{stageEvaluate, "hasn't been evaluated", ""}},
		{"evaluation waits", projectState{Records: 30, Counts: counts(0, 0, 30), Datasets: ver, Settings: 1, Runs: run("run-1", "succeeded"), Verdicts: map[string]string{},
			Jobs: []*curation.Job{job("evaluation.run", curation.JobAwaiting, `{"run_id":"run-1"}`)}},
			want{stageEvaluate, "waits for usr_o to confirm", "/jobs/job_evaluation_run"}, want{stageEvaluate, "waits for usr_o to confirm", "/jobs/job_evaluation_run"}},
		{"evaluated", projectState{Records: 30, Counts: counts(0, 0, 30), Datasets: ver, Settings: 1, Runs: run("run-1", "succeeded"), Verdicts: map[string]string{"run-1": "reject"}},
			want{stageEvaluate, "Run run-1 was rejected.", "/evaluations/run-1"}, want{stageEvaluate, "was rejected", "/evaluations/run-1"}},
		{"finished on a version with no test examples", projectState{Records: 30, Counts: counts(0, 0, 30), Datasets: ver, Settings: 1,
			Runs: []stageRun{{ID: "run-1", Status: "succeeded", NoTest: true}}, Verdicts: map[string]string{}},
			want{stageDataset, "has no test examples", "/start/dataset.build"}, want{stageDataset, "has no test examples", ""}},
		{"approved since the version", projectState{Records: 34, Counts: counts(0, 0, 34), Datasets: ver, Settings: 1, Runs: run("run-1", "succeeded"), Verdicts: map[string]string{"run-1": "reject"}, Approved: approvedSince(held, 4, 2, 1)},
			want{stageDataset, "The approved records changed since dataset version 41bc4007fa8c: 4 newly approved, 2 edited, 1 no longer approved.", "/start/dataset.build"}, want{stageDataset, "changed since dataset version", ""}},
		{"failed after the verdict", projectState{Records: 30, Counts: counts(0, 0, 30), Datasets: ver, Settings: 1, Runs: append(run("run-2", "failed"), run("run-1", "succeeded")...), Verdicts: map[string]string{"run-1": "reject"}, Approved: approvedSince(held, 0, 0, 0)},
			want{stageTrain, "Run run-2 failed.", "/runs/run-2"}, want{stageTrain, "Run run-2 failed.", "/runs/run-2"}},
		{"the viewer must confirm", projectState{Records: 30, Counts: counts(0, 0, 30), Waiting: []*curation.Job{job("evaluation.run", curation.JobAwaiting, `{"run_id":"run-1"}`)}},
			want{stageEvaluate, "waits for you to confirm its estimate", "/jobs/job_evaluation_run"}, want{stageEvaluate, "waits for you", "/jobs/job_evaluation_run"}},
	}
	for _, c := range cases {
		for _, who := range []struct {
			name  string
			roles Roles
			want  want
		}{{"operator", Roles{See: true, Operate: true}, c.operator}, {"reviewer", Roles{See: true, Review: true}, c.reviewer}} {
			t.Run(c.name+"/"+who.name, func(t *testing.T) {
				q := &Req{Caller: module.Caller{TenantID: "ten_acme"}, Project: &curation.ProjectRow{Name: "p"}, Roles: who.roles}
				got := c.st.next(v, q)
				if got.Stage != who.want.stage || !strings.Contains(got.Text, who.want.text) {
					t.Fatalf("got %+v", got)
				}
				if who.want.href == "" {
					if got.Href != "" || got.Who == "" {
						t.Fatalf("offered %q to someone who can't act (%+v)", got.Href, got)
					}
				} else if got.Href != "/t/ten_acme/p/p"+who.want.href {
					t.Fatalf("href %q, want %q", got.Href, who.want.href)
				}
			})
		}
	}
}

func TestProjectStateCountsOnTheStore(t *testing.T) {
	f := newWorkerFixture(t, nil)
	q := &Req{Caller: admin, Project: &curation.ProjectRow{Name: "sales"}, Store: f.p, Author: curation.Author{Name: "usr_o"}}
	st := (&Server{}).readProjectState(t.Context(), q, f.scope())
	if st.Records != 12 || st.Counts[curation.StateApproved] != 12 || st.Settings == 0 || len(st.Datasets) != 0 {
		t.Fatalf("%+v", st)
	}
}

func TestJobsLinkToWhatTheyFollow(t *testing.T) {
	f := newWorkerFixture(t, nil)
	first := f.start("dataset.build", map[string]any{"seed": 1})
	f.runOne()
	after, err := f.p.CreateJobAfter(t.Context(), "quality.run", "quality", map[string]any{"no_judge": true}, nil, curation.Author{Name: "usr_o", Kind: curation.Human}, first.ID)
	if err != nil || after.After != first.ID {
		t.Fatalf("%+v %v", after, err)
	}
	if p := f.page("/jobs/"+after.ID, asOperator); !strings.Contains(p, "Queued by the module after job") || !strings.Contains(p, `href="`+salesPages+`/jobs/`+first.ID+`"`) {
		t.Fatal("the job page doesn't link back")
	}
	if p := f.page("/jobs", asOperator); !strings.Contains(p, "queued after") {
		t.Fatal("the Jobs list doesn't say it was queued after another")
	}
	if code, body := f.operator()("GET", "/v1/projects/sales/jobs/"+after.ID, ""); code != 200 || !strings.Contains(body, `"after":"`+first.ID+`"`) {
		t.Fatalf("the API: %d %s", code, body)
	}
}

func TestGuessSplits(t *testing.T) {
	for _, c := range []struct {
		n                     int
		train, val, test      float64
		wantTrain, wVal, wTst int
		few                   bool
		enough                int
	}{
		{12, 0.8, 0.1, 0.1, 10, 1, 1, true, 50},
		{200, 0.8, 0.1, 0.1, 160, 20, 20, false, 0},
		{30, 0.7, 0.1, 0.2, 21, 3, 6, false, 0},
		{12, 0.9, 0.1, 0, 11, 1, 0, true, 0},
		{40, 0.5, 0.1, 0.4, 20, 4, 16, false, 0},
		{10, 0.8, 0.05, 0.15, 8, 1, 2, true, 34},
	} {
		g := guessSplits(c.n, c.train, c.val, c.test)
		if g.Train != c.wantTrain || g.Val != c.wVal || g.Test != c.wTst || g.Few != c.few || g.Enough != c.enough {
			t.Errorf("%d at %v/%v/%v: %+v", c.n, c.train, c.val, c.test, g)
		}
	}
}

func TestBuildFormSaysWhatTheDatasetWillHold(t *testing.T) {
	f := newWorkerFixture(t, nil)
	// 12 approved records at the default shares.
	p := f.page("/start/dataset.build", asOperator)
	if !contains(p, "about 10 training, 1 validation and 1 test examples") || !contains(p, "At these shares, 50 approved records give 5") {
		t.Fatalf("the build form for 12 records:\n%s", p)
	}
	// Other shares, given in the address.
	if p := f.page("/start/dataset.build?train=0.4&val=0.1&test=0.5", asOperator); !contains(p, "about 5 training, 1 validation and 6 test examples") || contains(p, "Few test examples") {
		t.Fatal("the build form ignores the shares given")
	}
	if p := f.page("/start/dataset.build?train=0.9&val=0.1&test=0", asOperator); !contains(p, "No test share") {
		t.Fatal("no warning for a version without a test split")
	}
	// A version with no test examples is marked on Datasets, and can still be trained on.
	f.start("dataset.build", map[string]any{"seed": 1, "train": 0.9, "val": 0.1, "test": 0})
	f.runOne()
	_, list := call(t, f.handler(), "GET", "/t/ten_acme/datasets", asOperator, "")
	if !contains(list, "No test examples: can&#39;t be evaluated.") || !contains(list, "/start/run.submit?dataset=") {
		t.Fatalf("Datasets:\n%s", list)
	}
}

func TestBuildFormWithManyRecordsDoesNotWarn(t *testing.T) {
	f := newWorkerFixture(t, nil)
	sys := curation.Author{Name: "importer", Kind: curation.System}
	rev := curation.Author{Name: "usr_r", Kind: curation.Human}
	for i := range 188 {
		r, err := f.p.CreateRecord(t.Context(), sys, curation.NewRecord{Provenance: curation.Provenance{Origin: curation.OriginImport},
			Messages: []curation.Message{{Role: "user", Content: fmt.Sprintf("Where is order %d?", i)}, {Role: "assistant", Content: "It ships tomorrow."}}})
		if err != nil {
			t.Fatal(err)
		}
		f.p.SetState(t.Context(), sys, r.ID, curation.StateNeedsReview, "checked")
		f.p.SetState(t.Context(), rev, r.ID, curation.StateApproved, "")
	}
	p := f.page("/start/dataset.build", asOperator)
	if !contains(p, "about 160 training, 20 validation and 20 test examples") || contains(p, "Few test examples") {
		t.Fatalf("the build form for 200 records:\n%s", p)
	}
}

func TestTrainAgainWithoutKnownSettings(t *testing.T) {
	v := module.View{Lang: "en"}
	q := &Req{Caller: module.Caller{TenantID: "ten_acme"}, Project: &curation.ProjectRow{Name: "p"}, Roles: Roles{See: true, Operate: true}}
	newer := &datasets.Version{Manifest: datasets.Manifest{Version: "bbbbbbbbbbbbbbbb", Counts: map[string]int{"test": 0}}}
	st := projectState{Records: 30, Counts: map[curation.State]int{curation.StateApproved: 30}, Settings: 1, Datasets: []*datasets.Version{newer},
		Runs: []stageRun{{ID: "run-cli", Status: "succeeded", Dataset: "aaaaaaaaaaaaaaaa"}}, Verdicts: map[string]string{"run-cli": "reject"}}
	got := st.next(v, q)
	if got.Href != "/t/ten_acme/p/p/start/run.submit?dataset=bbbbbbbbbbbbbbbb" || !strings.Contains(got.Text, "It has no test examples, so the new run can't be evaluated.") {
		t.Fatalf("%+v", got)
	}
	// A newer run still training comes before the older run's verdict.
	st.Datasets[0].Manifest.Version = "aaaaaaaaaaaaaaaa"
	st.Runs = append([]stageRun{{ID: "run-new", Status: "running", Dataset: "aaaaaaaaaaaaaaaa"}}, st.Runs...)
	if got := st.next(v, q); !strings.Contains(got.Text, "A run is training (running)") || !strings.HasSuffix(got.Href, "/runs/run-new") {
		t.Fatalf("%+v", got)
	}
}

func TestQueuedChecksComeFirstWithApprovedRecords(t *testing.T) {
	v := module.View{Lang: "en"}
	q := &Req{Caller: module.Caller{TenantID: "ten_acme"}, Project: &curation.ProjectRow{Name: "p"}, Roles: Roles{See: true, Operate: true}}
	ver := []*datasets.Version{{Manifest: datasets.Manifest{Version: "aaaaaaaaaaaaaaaa", Counts: map[string]int{"test": 3}}}}
	st := projectState{Records: 42, Counts: map[curation.State]int{curation.StateDraft: 12, curation.StateApproved: 30}, Datasets: ver, Settings: 1,
		Runs: []stageRun{{ID: "run-1", Status: "succeeded", Dataset: "aaaaaaaaaaaaaaaa"}}, Verdicts: map[string]string{"run-1": "reject"},
		Jobs: []*curation.Job{{ID: "job_q", Kind: "quality.run", State: curation.JobQueued}}}
	if got := st.next(v, q); got.Stage != stageCheck || !strings.Contains(got.Text, "Check quality is queued.") {
		t.Fatalf("%+v", got)
	}
}

func TestWorstWithoutACategory(t *testing.T) {
	q := &Req{Caller: module.Caller{TenantID: "ten_acme"}, Project: &curation.ProjectRow{Name: "p"}, Roles: Roles{See: true, Operate: true, Review: true}}
	st := projectState{Worst: []categoryScore{{"", -0.5, 6}}, WorstN: 6}
	got := st.afterVerdict(module.View{Lang: "en"}, q, "run-1", "reject")
	if got.Label != "Generate more records" || got.Href != "/t/ten_acme/p/p/start/source.generate.brief" || !strings.Contains(got.Text, "no category -0.50 (6 answers)") {
		t.Fatalf("%+v", got)
	}
	if len(got.Also) == 0 || got.Also[0].Label != "Review approved records" || got.Also[0].Href != "/t/ten_acme/p/p/review/queue?state=approved" {
		t.Fatalf("%+v", got.Also)
	}
}

// approvedSince is what is approved when, of the records a version holds, the first removed
// are no longer approved and the next edited ones are at a newer revision, and added more are
// approved besides.
func approvedSince(held map[string]int64, added, edited, removed int) map[string]int64 {
	ids := make([]string, 0, len(held))
	for id := range held {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	out := map[string]int64{}
	for i, id := range ids {
		switch {
		case i < removed:
		case i < removed+edited:
			out[id] = held[id] + 1
		default:
			out[id] = held[id]
		}
	}
	for i := range added {
		out[fmt.Sprintf("new_%d", i)] = 1
	}
	return out
}
