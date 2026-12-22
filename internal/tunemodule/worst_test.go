package tunemodule

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/eval"
	"t10-finetune/internal/runs"
)

// answer is one saved test answer's scores: base and tuned.
type answer struct {
	id          string
	base, tuned float64
}

// saveAnswers writes a run's saved evaluation answers, scored on metric, with one sanity answer
// that must not count.
func (f *workerFixture) saveAnswers(run, metric string, as ...answer) {
	f.t.Helper()
	outs := []eval.Output{{ID: "sanity-1", Set: "sanity", BaseScores: map[string]float64{metric: 1}, TunedScores: map[string]float64{metric: -5}}}
	for _, a := range as {
		outs = append(outs, eval.Output{ID: a.id, Set: "test", BaseScores: map[string]float64{metric: a.base, "other": 1}, TunedScores: map[string]float64{metric: a.tuned, "other": 1}})
	}
	dir := filepath.Join(f.dir(), "runs", run, "eval")
	os.MkdirAll(dir, 0o755)
	if err := eval.SaveOutputs(filepath.Join(dir, "outputs.jsonl"), outs); err != nil {
		f.t.Fatal(err)
	}
}

// categorized adds an approved record in category, answering its ID.
func (f *workerFixture) categorized(category string) string {
	f.t.Helper()
	r, err := f.p.CreateRecord(f.t.Context(), curation.Author{Name: "importer", Kind: curation.System}, curation.NewRecord{Category: category,
		Provenance: curation.Provenance{Origin: curation.OriginImport},
		Messages:   []curation.Message{{Role: "user", Content: "Where is my parcel, " + category + "?"}, {Role: "assistant", Content: "On its way."}}})
	if err != nil {
		f.t.Fatal(err)
	}
	return r.ID
}

func TestWorstCategories(t *testing.T) {
	f := newWorkerFixture(t, nil)
	run := f.finishedRun() // its settings name the gate's metric
	m, err := runs.Load(filepath.Join(f.dir(), "runs"), run)
	if err != nil || m.Config.Gate.Metric == "" {
		t.Fatalf("the run's gate metric: %v", err)
	}
	gate := m.Config.Gate.Metric
	returns := f.ids[:6] // the fixture's records are all returns
	var as []answer
	for _, id := range returns {
		as = append(as, answer{id, 0.8, 0.4}) // −0.4 each
	}
	for range 4 {
		as = append(as, answer{f.categorized("shipping"), 0.5, 0.6}) // +0.1
	}
	as = append(as, answer{f.categorized(""), 0.5, 0.5}, answer{"r_deleted_since", 0.6, 0.4}) // no category: 0 and −0.2
	as = append(as, answer{f.categorized("billing"), 0.5, 0.55})
	f.saveAnswers(run, gate, as...)

	got, n, err := worstCategories(t.Context(), f.p, f.dir(), run)
	if err != nil {
		t.Fatal(err)
	}
	want := []categoryScore{{"returns", -0.4, 6}, {"", -0.1, 2}, {"billing", 0.05, 1}}
	if n != 13 || len(got) != 3 {
		t.Fatalf("%d answers, %+v", n, got)
	}
	for i, w := range want {
		if got[i].Category != w.Category || got[i].N != w.N || got[i].Mean-w.Mean > 1e-9 || w.Mean-got[i].Mean > 1e-9 {
			t.Errorf("%d: %+v, want %+v", i, got[i], w)
		}
	}

	// A run without a manifest has no gate metric: the mean of every measure, as the examples
	// page does. Here "other" is the same for both, so the change halves.
	f.saveAnswers("run-nomanifest", gate, answer{returns[0], 0.8, 0.4})
	if got, _, err := worstCategories(t.Context(), f.p, f.dir(), "run-nomanifest"); err != nil || len(got) != 1 || got[0].Mean > -0.19 || got[0].Mean < -0.21 {
		t.Fatalf("without a gate metric: %+v %v", got, err)
	}
	// Unreadable answers are an error, for the step to fall back on the reasons.
	if _, _, err := worstCategories(t.Context(), f.p, f.dir(), "run-missing"); err == nil {
		t.Fatal("no error for answers that aren't there")
	}
}

// verdict indexes an evaluation of run with the gate's verdict.
func (f *workerFixture) verdict(run string, promote bool) {
	f.t.Helper()
	d := &eval.Decision{Promote: promote, Verdict: "reject", Reasons: []string{"judge: tuned 0.400 vs base 0.700 is short of the required +0.050"}}
	if promote {
		d.Verdict, d.Reasons = "promote", []string{"judge: tuned 0.800 vs base 0.700"}
	}
	f.putEvaluation(&eval.Results{RunID: run, BaseModel: "base-m", TunedModel: "tuned-m", At: time.Now(),
		Test: map[string]eval.Comparison{"judge": {Base: 0.7, Tuned: 0.4, N: 10}}, Decision: d})
}

func TestNextStepAfterAVerdict(t *testing.T) {
	f := newWorkerFixture(t, nil)
	run := f.finishedRun()
	m, _ := runs.Load(filepath.Join(f.dir(), "runs"), run)
	var as []answer
	for _, id := range f.ids[:6] {
		as = append(as, answer{id, 0.8, 0.4})
	}
	for range 4 {
		as = append(as, answer{f.categorized("shipping"), 0.5, 0.6})
	}
	f.saveAnswers(run, m.Config.Gate.Metric, as...)
	f.verdict(run, false)

	// Rejected, for an operator: returns first, generating in returns, the worst answers.
	p := f.page("", asOperator)
	for _, want := range []string{"Run " + run + " was rejected.", "did worst on: returns -0.40 (6 answers); shipping +0.10 (4 answers)",
		"Only 10 test answers were compared", `<a class="button primary" href="` + salesPages + `/start/source.generate.brief?category=returns">Generate more in returns</a>`,
		`href="` + salesPages + `/evaluations/` + run + `/examples">Read the worst answers`} {
		if !contains(p, want) {
			t.Errorf("the operator's step lacks %q", want)
		}
	}
	// For a reviewer: the approved returns records, and who adds records.
	p = f.page("", asReviewer)
	if !contains(p, `<a class="button primary" href="`+salesPages+`/review/queue?state=approved&category=returns">Review approved returns records</a>`) ||
		!contains(p, "An operator of this project adds records.") || contains(p, "source.generate.brief") {
		t.Fatalf("the reviewer's step:\n%s", regexp.MustCompile(`(?s)<h2>Next step</h2>.*?</div>`).FindString(p))
	}
	// The link opens the brief form with the category filled in.
	if form := f.page("/start/source.generate.brief?category=returns", asOperator); !regexp.MustCompile(`<input name="category" value="returns"`).MatchString(form) {
		t.Fatal("the brief form doesn't fill in the category")
	}
	// In Chinese.
	if zh := f.pageIn("", asOperator, "zh-CN"); !contains(zh, "微调模型表现最差的类别：returns -0.40（6 条回答）") || !contains(zh, "在 returns 中生成更多") {
		t.Fatal("the step in Chinese")
	}
	// Answers that can't be read: the verdict's reasons.
	os.Remove(filepath.Join(f.dir(), "runs", run, "eval", "outputs.jsonl"))
	if p := f.page("", asOperator); !contains(p, "Run "+run+" was rejected. judge: tuned 0.400 vs base 0.700 is short of the required +0.050") ||
		!contains(p, `href="`+salesPages+`/evaluations/`+run+`">See the evaluation`) {
		t.Fatal("no fallback to the reasons")
	}
	// Promoted: passed, deployment not available, and adding data to improve further.
	f.verdict(run, true)
	p = f.page("", asOperator)
	if !contains(p, "Run "+run+" passed the gate. Deploying it isn't available yet.") || !contains(p, `href="`+salesPages+`/uploads">Add data`) {
		t.Fatal("the promoted step")
	}
	if !regexp.MustCompile(`(?s)Deploy</h3>\s*<div class="mut wrap">Not available yet`).MatchString(p) {
		t.Fatal("the Deploy stage isn't marked not available")
	}
}

func TestTrainAgainOnANewerVersion(t *testing.T) {
	f := newWorkerFixture(t, nil)
	run := f.finishedRun()
	f.verdict(run, false)
	m, _ := runs.Load(filepath.Join(f.dir(), "runs"), run)
	// Rebuilding the same records with the same seed gives the same version: no new step.
	seed := f.seedWithTest(0.8, 0.1, 0.1)
	f.start("dataset.build", map[string]any{"seed": seed})
	f.runOne()
	if p := f.page("", asOperator); contains(p, "is newer than") || !contains(p, "was rejected") {
		t.Fatal("the same version offers training again")
	}
	// A person adds records and builds a new version.
	for range 3 {
		id := f.categorized("returns")
		f.p.SetState(t.Context(), curation.Author{Name: "importer", Kind: curation.System}, id, curation.StateNeedsReview, "checked")
		f.p.SetState(t.Context(), curation.Author{Name: "usr_r", Kind: curation.Human}, id, curation.StateApproved, "")
	}
	f.start("dataset.build", map[string]any{"seed": seed})
	f.runOne()
	vs := f.versions()
	if len(vs) != 2 {
		t.Fatalf("%d versions", len(vs))
	}
	newest := vs[0]
	p := f.page("", asOperator)
	link := salesPages + "/start/run.submit?dataset=" + newest + "&settings=example-fake"
	if !contains(p, "Dataset version "+newest[:12]+" is newer than "+m.DatasetVersion[:12]+", which run "+run+" trained on.") ||
		!contains(p, `<a class="button primary" href="`+link+`">Fine-tune on it</a>`) {
		t.Fatalf("the train-again step:\n%s", regexp.MustCompile(`(?s)<h2>Next step</h2>.*?</div>`).FindString(p))
	}
	// The form opens with the version and the settings chosen.
	form := f.page(strings.TrimPrefix(link, salesPages), asOperator)
	if !contains(form, `<option value="example-fake" selected>`) || !contains(form, `<option value="`+newest+`" selected>`) {
		t.Fatal("the fine-tune form isn't filled in")
	}
	// Reviewers are told, without the button.
	if p := f.page("", asReviewer); !contains(p, "is newer than") || contains(p, "/start/run.submit") {
		t.Fatal("the reviewer's step")
	}
}

// versions are the project's dataset versions, newest first.
func (f *workerFixture) versions() []string {
	f.t.Helper()
	vs, err := datasets.List(filepath.Join(f.dir(), artifacts.Datasets.Rel()))
	if err != nil {
		f.t.Fatal(err)
	}
	slices.SortFunc(vs, func(a, b *datasets.Version) int { return b.Manifest.CreatedAt.Compare(a.Manifest.CreatedAt) })
	var out []string
	for _, v := range vs {
		out = append(out, v.Manifest.Version)
	}
	return out
}
