package tunemodule

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"t10-finetune/internal/catalog"
	"t10-finetune/internal/eval"
	"t10-finetune/internal/providers"
	"t10-finetune/internal/runs"
)

// copyRun writes a copy of run's manifest as id, on version, submitted at, and indexes it.
func (f *workerFixture) copyRun(from, id, version string, status providers.JobStatus, at time.Time) {
	f.t.Helper()
	dir := filepath.Join(f.dir(), "runs")
	m, err := runs.Load(dir, from)
	if err != nil {
		f.t.Fatal(err)
	}
	m.RunID, m.DatasetVersion, m.Job.Status, m.SubmittedAt = id, version, status, at
	if err := runs.Save(dir, m); err != nil {
		f.t.Fatal(err)
	}
	if err := f.p.PutArtifact(f.t.Context(), catalog.RunEntry(m)); err != nil {
		f.t.Fatal(err)
	}
}

// scored indexes an evaluation of run whose gate metric changed by delta.
func (f *workerFixture) scored(run, metric string, delta float64, verdict string) {
	f.t.Helper()
	f.putEvaluation(&eval.Results{RunID: run, BaseModel: "base-m", TunedModel: "tuned-m", At: time.Now(),
		Test:     map[string]eval.Comparison{metric: {Base: 0.5, Tuned: 0.5 + delta, N: 10}, "exact": {Base: 0.2, Tuned: 0.3, N: 10}},
		Sanity:   map[string]eval.Comparison{"exact": {Base: 1, Tuned: 0.98, N: 5}},
		Decision: &eval.Decision{Verdict: verdict, Promote: verdict == "promote"}})
}

func TestRunsCompared(t *testing.T) {
	f := newWorkerFixture(t, nil)
	// No runs yet: the page says so and gives the next step.
	if p := f.page("/compare", asReviewer); !contains(p, "No runs yet.") || !contains(p, "12 approved records would give about 1 test examples") {
		t.Fatal("the empty comparison")
	}
	first := f.finishedRun()
	m, _ := runs.Load(filepath.Join(f.dir(), "runs"), first)
	gate := m.Config.Gate.Metric
	f.start("dataset.build", map[string]any{"seed": 99, "train": 0.5, "val": 0.1, "test": 0.4})
	f.runOne()
	v2 := f.versions()[0]
	start := m.SubmittedAt
	f.copyRun(first, "run-second00001", v2, providers.StatusSucceeded, start.Add(time.Hour))
	f.copyRun(first, "run-going000001", v2, providers.StatusRunning, start.Add(2*time.Hour))
	f.scored(first, gate, -0.2, "reject")
	f.scored("run-second00001", gate, 0.1, "promote")

	p := f.page("/compare", asReviewer)
	order := regexp.MustCompile(`/runs/(run-[0-9a-z]+)">`).FindAllStringSubmatch(p, -1)
	if len(order) < 3 || order[0][1] != "run-going000001" || order[1][1] != "run-second00001" || order[2][1] != first {
		t.Fatalf("not newest first: %v", order)
	}
	rowOf := func(id string) string {
		return regexp.MustCompile(`(?s)<tr><td class="nowrap"><a href="[^"]*/runs/` + id + `">.*?</tr>`).FindString(p)
	}
	second, older, going := rowOf("run-second00001"), rowOf(first), rowOf("run-going000001")
	for _, want := range []string{"Promoted", "+0.100", "+0.100", "exact -0.020", `<span class="badge ok">better</span>`, "returns-assistant-v1", ">" + v2[:12] + "<"} {
		if !contains(second, want) {
			t.Errorf("the second run's row lacks %q:\n%s", want, second)
		}
	}
	// The first run's settings name comes from the job that submitted it; the copies have none,
	// so theirs come from the settings themselves.
	if !contains(older, "Rejected") || !contains(older, "-0.200") || !contains(older, "<td>example-fake</td>") || contains(older, "than the one before") {
		t.Errorf("the first run's row:\n%s", older)
	}
	if !contains(going, "running") || !contains(going, "not evaluated") || contains(going, "+0.") {
		t.Errorf("the unfinished run's row:\n%s", going)
	}
	if !regexp.MustCompile(`<span class="mut">\d+/\d+/\d+</span>`).MatchString(second) {
		t.Error("no split counts")
	}
	if !contains(p, "Each run is measured on its own dataset version's test split") {
		t.Error("no note about per-version test splits")
	}
	if zh := f.pageIn("/compare", asReviewer, "zh-CN"); !contains(zh, "任务对比") || !contains(zh, "更好") {
		t.Error("the page in Chinese")
	}
	// Another tenant's project of the same name doesn't show these runs.
	if code, body := f.otherTenant()("/t/ten_other/p/sales/compare"); code != 200 || strings.Contains(body, "run-second00001") {
		t.Fatalf("another tenant: %d", code)
	}
	if code, _ := call(t, f.handler(), "GET", salesPages+"/compare", "person@usr_z:", ""); code != 404 {
		t.Fatalf("an outsider got %d", code)
	}
}

func TestComparisonIsLinked(t *testing.T) {
	f := newWorkerFixture(t, nil)
	run := f.finishedRun()
	f.verdict(run, true)
	link := `href="` + salesPages + `/compare"`
	for _, page := range []string{"", "/jobs", "/evaluations/" + run} {
		if !contains(f.page(page, asReviewer), link) {
			t.Errorf("%q doesn't link to the comparison", page)
		}
	}
	if !regexp.MustCompile(`<h3[^>]*><a href="` + salesPages + `/compare">Evaluate</a>`).MatchString(f.page("", asReviewer)) {
		t.Error("the Evaluate stage doesn't link to the comparison")
	}
	if p := f.page("", asReviewer); !contains(p, link+`>Runs compared</a>`) || !contains(p, "passed the gate") {
		t.Error("the passed step doesn't link to the comparison")
	}
}

// A project's pages, its results included, carry its tabs with the current one marked.
func TestProjectTabs(t *testing.T) {
	f := newWorkerFixture(t, nil)
	run := f.finishedRun()
	f.verdict(run, true)
	for page, tab := range map[string]string{"": "Overview", "/compare": "Runs compared", "/start/dataset.build": "Jobs", "/uploads": "Uploads and imports", "/evaluations/" + run: ""} {
		p := f.page(page, asOperator)
		if !contains(p, `<nav class="tabs">`) {
			t.Errorf("%q has no project tabs", page)
		}
		tabs := regexp.MustCompile(`(?s)<nav class="tabs">.*?</nav>`).FindString(p)
		marked := regexp.MustCompile(`aria-current="page">([^<]*)<`).FindStringSubmatch(tabs)
		switch {
		case tab == "" && marked != nil:
			t.Errorf("%q marks %q", page, marked[1])
		case tab != "" && (marked == nil || marked[1] != tab):
			t.Errorf("%q marks %v, want %q", page, marked, tab)
		}
	}
	if p := f.page("/evaluations/"+run, asOperator); !contains(p, "<title>Evaluation "+run+" · ") {
		t.Error("the evaluation's title doesn't name the project")
	}
}
