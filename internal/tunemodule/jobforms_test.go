package tunemodule

import (
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/projectcfg"
)

func TestEveryJobKindHasAForm(t *testing.T) {
	f := newWorkerFixture(t, nil)
	for kind := range JobKinds {
		jf, ok := formFor(kind)
		if !ok {
			t.Errorf("%s has no form", kind)
			continue
		}
		have := JobKinds[kind].fields
		for _, fl := range jf.fields() {
			if !slices.Contains(have, fl.Key) {
				t.Errorf("%s's form has %s, which the kind doesn't take", kind, fl.Key)
			}
			if fl.En == "" || fl.Zh == "" {
				t.Errorf("%s.%s needs both languages", kind, fl.Key)
			}
		}
		page := f.page("/start/"+kind, asOperator)
		if !strings.Contains(page, `<form method="post" action="`+salesPages+`/start/`+kind+`"`) {
			t.Errorf("no form for %s", kind)
		}
		if strings.Contains(page, `name="inputs"`) || strings.Contains(page, "JSON") {
			t.Errorf("%s still asks for JSON", kind)
		}
	}
	if len(jobForms) != len(JobKinds) {
		t.Errorf("%d forms for %d kinds", len(jobForms), len(JobKinds))
	}
	jobs := f.page("/jobs", asOperator)
	if strings.Contains(jobs, `name="inputs"`) || !strings.Contains(jobs, salesPages+"/start/dataset.build") {
		t.Fatal("the Jobs page doesn't offer the forms")
	}
	// Defaults, and what the project has.
	build := f.page("/start/dataset.build", asOperator)
	for _, want := range []string{`name="train" value="0.8"`, `name="val" value="0.1"`, `name="test" value="0.1"`, "Approved records: <b>12</b>"} {
		if !strings.Contains(build, want) {
			t.Errorf("the build form lacks %s", want)
		}
	}
	// In Chinese.
	req := httptest.NewRequest("GET", salesPages+"/start/dataset.build", nil)
	req.Header.Set("Authorization", "Bearer "+asOperator)
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	rec := httptest.NewRecorder()
	f.handler().ServeHTTP(rec, req)
	if zh := rec.Body.String(); !strings.Contains(zh, "训练集比例") || !strings.Contains(zh, "生成数据集版本") {
		t.Fatal("the form isn't in Chinese")
	}
	// A reviewer sees the jobs and no form.
	if p := f.page("/jobs", asReviewer); strings.Contains(p, "Start a job") || strings.Contains(p, "/start/") {
		t.Fatal("a reviewer is offered forms")
	}
	if p := f.page("/start/dataset.build", asReviewer); strings.Contains(p, "/start/dataset.build") {
		t.Fatal("a reviewer can open a form")
	}
}

func TestRejectedFormKeepsWhatWasEntered(t *testing.T) {
	f := newWorkerFixture(t, nil)
	before := f.count()
	v := f.formOf("/start/dataset.build", asOperator)
	v.Set("train", "0.8")
	v.Set("val", "0.1")
	v.Set("test", "0.2")
	to, page := f.submit("/start/dataset.build", asOperator, v)
	if to != "" || !strings.Contains(page, "must add up to 1 (they add up to 1.1") {
		t.Fatalf("not refused: %q", to)
	}
	for _, want := range []string{`name="train" value="0.8"`, `name="val" value="0.1"`, `name="test" value="0.2"`} {
		if !strings.Contains(page, want) {
			t.Errorf("lost %s", want)
		}
	}
	// Two problems at once, each beside its field.
	v.Set("seed", "abc")
	v.Set("val", "x")
	_, page = f.submit("/start/dataset.build", asOperator, v)
	if !strings.Contains(page, "Give a whole number.") || !strings.Contains(page, "Give a number, such as 0.8.") || !strings.Contains(page, `name="seed" value="abc"`) {
		t.Fatal("problems with the values aren't shown")
	}
	if f.count() != before {
		t.Fatal("a job was made")
	}
	// Fixed, it starts.
	v.Set("seed", "7")
	v.Set("val", "0.1")
	v.Set("test", "0.1")
	if to, page := f.submit("/start/dataset.build", asOperator, v); !strings.Contains(to, "/jobs/") {
		t.Fatalf("not started: %s", page)
	}
	js, _ := f.p.Jobs(t.Context(), 1)
	var in map[string]any
	json.Unmarshal(js[0].Inputs, &in)
	if js[0].Kind != "dataset.build" || in["seed"] != 7.0 || in["train"] != 0.8 {
		t.Fatalf("%s %s", js[0].Kind, js[0].Inputs)
	}
}

func TestSeedsFormUsesTheChosenRecords(t *testing.T) {
	f := newWorkerFixture(t, nil)
	page := f.page("/start/source.generate.seeds", asOperator)
	for _, id := range f.ids {
		if !strings.Contains(page, `value="`+id+`"`) {
			t.Fatalf("seed %s isn't offered", id)
		}
	}
	v := f.formOf("/start/source.generate.seeds", asOperator)
	v["seed_ids"] = []string{f.ids[2], f.ids[5]}
	v.Set("n", "50")
	v.Set("category", "returns")
	v.Set("fake", "on")
	if to, page := f.submit("/start/source.generate.seeds", asOperator, v); !strings.Contains(to, "/jobs/") {
		t.Fatalf("not started: %s", page)
	}
	js, _ := f.p.Jobs(t.Context(), 1)
	var in seedsInputs
	json.Unmarshal(js[0].Inputs, &in)
	if !slices.Equal(in.SeedIDs, []string{f.ids[2], f.ids[5]}) || in.N != 50 || !in.Fake {
		t.Fatalf("%s", js[0].Inputs)
	}
	// None chosen is a problem beside the seeds.
	v.Del("seed_ids")
	if _, page := f.submit("/start/source.generate.seeds", asOperator, v); !strings.Contains(page, "choose at least one record as a seed") {
		t.Fatal("no seeds accepted")
	}
}

func TestFormsSayWhyTheyCantBeUsed(t *testing.T) {
	f := newWorkerFixture(t, nil)
	// No finished run: evaluation can't be used.
	page := f.page("/start/evaluation.run", asOperator)
	if !strings.Contains(page, "A finished run is needed") || !strings.Contains(page, "<fieldset disabled") {
		t.Fatal("the evaluation form doesn't say what it needs")
	}
	if !strings.Contains(f.page("/jobs", asOperator), "A finished run is needed") {
		t.Fatal("the Jobs page doesn't say it")
	}
	before := f.count()
	if to, _ := f.submit("/start/evaluation.run", asOperator, url.Values{"run_id": {"run_nope"}}); to != "" || f.count() != before {
		t.Fatal("an evaluation started anyway")
	}
	// A project with no approved records can't build.
	s := New(f.root, f.w.Files, module.Fake{Caller: admin}, "")
	if _, err := s.createProject(t.Context(), admin, "empty", "order-management"); err != nil {
		t.Fatal(err)
	}
	f.root.For(curation.Scope{Tenant: admin.TenantID}).SetProjectMembers(t.Context(), "empty", nil, []string{"usr_o"})
	_, body := call(t, f.handler(), "GET", "/t/ten_acme/p/empty/start/dataset.build", asOperator, "")
	body = html.UnescapeString(body)
	if !strings.Contains(body, "built from approved records, and this project has none yet") || !strings.Contains(body, "<fieldset disabled") {
		t.Fatal("the build form doesn't say what it needs")
	}
	// Once there is a finished run, it can.
	run := f.finishedRun()
	page = f.page("/start/evaluation.run", asOperator)
	if strings.Contains(page, "<fieldset disabled") || !strings.Contains(page, `value="`+run+`"`) {
		t.Fatal("the finished run isn't offered")
	}
	if strings.Contains(f.page("/start/run.cancel", asOperator), `value="`+run+`"`) {
		t.Fatal("a finished run is offered to cancel")
	}
}

func TestFineTuneOnADataset(t *testing.T) {
	f := newWorkerFixture(t, nil)
	f.start("dataset.build", map[string]any{"seed": 1})
	f.runOne()
	f.start("dataset.build", map[string]any{"seed": 2}) // a newer one, which must not be used
	f.runOne()
	es, _ := f.p.Artifacts(t.Context(), curation.ArtifactDataset)
	if len(es) != 2 {
		t.Fatalf("%d versions", len(es))
	}
	older := es[0].Key
	if es[1].CreatedAt.Before(es[0].CreatedAt) {
		older = es[1].Key
	}
	link := fineTuneLink(admin.TenantID, "sales", older)
	_, list := call(t, f.handler(), "GET", "/t/ten_acme/datasets", asOperator, "")
	if !strings.Contains(html.UnescapeString(list), link) || !strings.Contains(list, "Fine-tune on it") {
		t.Fatal("the dataset row has no Fine-tune on it")
	}
	if _, list := call(t, f.handler(), "GET", "/t/ten_acme/datasets", asReviewer, ""); strings.Contains(list, "Fine-tune on it") {
		t.Fatal("a reviewer is offered it")
	}
	path := strings.TrimPrefix(link, salesPages)
	if page := f.page(path, asOperator); !strings.Contains(page, `<option value="`+older+`" selected>`) {
		t.Fatal("the version isn't chosen")
	}
	v := f.formOf(path, asOperator)
	if v.Get("settings") == "" {
		t.Fatal("no run settings chosen")
	}
	v.Set("settings", "example-fake")
	if to, page := f.submit("/start/run.submit", asOperator, v); !strings.Contains(to, "/jobs/") {
		t.Fatalf("not started: %s", page)
	}
	js, _ := f.p.Jobs(t.Context(), 1)
	var in submitInputs
	json.Unmarshal(js[0].Inputs, &in)
	if in.Dataset != older || in.Fixed == nil || in.Fixed.Dataset != older {
		t.Fatalf("%s", js[0].Inputs)
	}
}

// emptyProject makes a project with no records and no uploads, with usr_o as its operator.
func (f *workerFixture) emptyProject(name, template string) {
	f.t.Helper()
	s := New(f.root, f.w.Files, module.Fake{Caller: admin}, "")
	if _, err := s.createProject(f.t.Context(), admin, name, template); err != nil {
		f.t.Fatal(err)
	}
	f.root.For(curation.Scope{Tenant: admin.TenantID}).SetProjectMembers(f.t.Context(), name, []string{"usr_r"}, []string{"usr_o"})
}

func TestBriefFormWorksOnAnEmptyProject(t *testing.T) {
	f := newWorkerFixture(t, nil)
	f.emptyProject("fresh", "blank")
	at := "/t/ten_acme/p/fresh"
	_, jobs := call(t, f.handler(), "GET", at+"/jobs", asOperator, "")
	jobs = html.UnescapeString(jobs)
	if !strings.Contains(jobs, `href="`+at+`/start/source.generate.brief"`) {
		t.Fatal("the Jobs page doesn't offer the brief")
	}
	if !strings.Contains(jobs, "Seeds are approved records") || !strings.Contains(jobs, "Upload a Markdown or text document first") {
		t.Fatal("the seed and document forms don't say what they need")
	}
	_, page := call(t, f.handler(), "GET", at+"/start/source.generate.brief", asOperator, "")
	if strings.Contains(page, "<fieldset disabled") || !strings.Contains(page, `<textarea name="topics" rows="5">`) || !strings.Contains(page, `name="n" value="20"`) {
		t.Fatalf("the brief form can't be used:\n%s", page)
	}
	// Bad examples come back beside their field, with what was entered.
	p := f.root.For(curation.Scope{Tenant: admin.TenantID, Project: "fresh"})
	before, _ := p.Jobs(t.Context(), 100)
	v := url.Values{"brief": {"An order-tracking assistant"}, "topics": {"late delivery\n\nwrong address"}, "examples": {"Assistant: hello"}, "n": {"10"}, "fake": {"on"}}
	code, to, body := postForm(t, f.handler(), at+"/start/source.generate.brief", asOperator, v)
	body = html.UnescapeString(body)
	if code != 422 || to != "" || !strings.Contains(body, "line 1: an Assistant: turn needs a User: turn before it") {
		t.Fatalf("%d %s", code, to)
	}
	i := strings.Index(body, `name="examples"`)
	if j := strings.Index(body, "line 1: an Assistant"); i < 0 || j < i || strings.Contains(body[i:j], `name="n"`) {
		t.Fatal("the problem isn't beside the examples")
	}
	if !strings.Contains(body, ">late delivery\n\nwrong address</textarea>") || !strings.Contains(body, ">Assistant: hello</textarea>") {
		t.Fatal("what was entered is lost")
	}
	if after, _ := p.Jobs(t.Context(), 100); len(after) != len(before) {
		t.Fatal("a job was made")
	}
	// An empty description is a problem beside it.
	v.Set("examples", "")
	v.Set("brief", " ")
	if code, _, body := postForm(t, f.handler(), at+"/start/source.generate.brief", asOperator, v); code != 422 || !strings.Contains(html.UnescapeString(body), "describe the assistant") {
		t.Fatalf("empty brief: %d", code)
	}
	// Fixed, it starts with the topics as a list.
	v.Set("brief", "An order-tracking assistant")
	if _, to, _ := postForm(t, f.handler(), at+"/start/source.generate.brief", asOperator, v); !strings.Contains(to, "/jobs/") {
		t.Fatalf("not started: %s", to)
	}
	js, _ := p.Jobs(t.Context(), 1)
	var in struct {
		Topics []string `json:"topics"`
		N      int      `json:"n"`
	}
	json.Unmarshal(js[0].Inputs, &in)
	if js[0].Kind != "source.generate.brief" || len(in.Topics) != 2 || in.Topics[1] != "wrong address" || in.N != 10 {
		t.Fatalf("%s %s", js[0].Kind, js[0].Inputs)
	}
}

// postForm posts a page's form at a full path and returns the status, where it led and the page.
func postForm(t *testing.T, h http.Handler, path, token string, v url.Values) (int, string, string) {
	t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Header().Get("Location"), rec.Body.String()
}

func TestBriefJobFillsAnEmptyProject(t *testing.T) {
	var calls atomic.Int32
	f := newWorkerFixture(t, func(_ projectcfg.Settings, _ string, fake bool, limit float64) (*llm.Client, error) {
		return &llm.Client{Model: &llm.Fake{ModelName: map[bool]string{true: "dry-run", false: "real"}[fake], Respond: func(r llm.Request) (string, error) {
			calls.Add(1)
			return llm.DryRunResponder(r)
		}}, Pricing: llm.Pricing{InputPerM: 1, OutputPerM: 2}, Budget: &llm.Budget{LimitUSD: limit}}, nil
	})
	f.emptyProject("fresh", "blank")
	at := "/t/ten_acme/p/fresh"
	p := f.root.For(curation.Scope{Tenant: admin.TenantID, Project: "fresh"})
	start := func(v url.Values) *curation.Job {
		t.Helper()
		if _, to, body := postForm(t, f.handler(), at+"/start/source.generate.brief", asOperator, v); !strings.Contains(to, "/jobs/") {
			t.Fatalf("not started: %s", body)
		}
		f.runOne() // the estimate pass
		js, _ := p.Jobs(t.Context(), 1)
		if js[0].State != curation.JobAwaiting {
			t.Fatalf("%s: %s %s", js[0].ID, js[0].State, js[0].Error)
		}
		return js[0]
	}
	confirm := func(j *curation.Job) {
		t.Helper()
		var est curation.JobEstimate
		json.Unmarshal(j.Estimate, &est)
		if err := p.ConfirmJob(t.Context(), j.ID, est); err != nil {
			t.Fatal(err)
		}
		f.runOne()
	}
	// Without the dry run, it waits for its estimate and calls no model.
	j := start(url.Values{"brief": {"An order-tracking assistant"}, "n": {"50"}})
	if calls.Load() != 0 || !strings.Contains(string(j.Estimate), "generate 50 drafts from a brief") {
		t.Fatalf("%d calls before confirming; estimate %s", calls.Load(), j.Estimate)
	}
	p.CancelJob(t.Context(), j.ID)
	// A dry run for 10 drafts over 2 topics.
	j = start(url.Values{"brief": {"An order-tracking assistant"}, "topics": {"late delivery\nwrong address"}, "n": {"10"}, "fake": {"on"}})
	confirm(j)
	if done, _ := p.Job(t.Context(), j.ID); done.State != curation.JobSucceeded {
		t.Fatalf("%s %s", done.State, done.Error)
	}
	recs, _ := p.List(t.Context(), curation.Filter{})
	per := map[string]int{}
	for _, r := range recs {
		if r.State != curation.StateDraft || r.Provenance.Model != "dry-run" {
			t.Fatalf("record %s %s %s", r.ID, r.State, r.Provenance.Model)
		}
		per[r.Provenance.SourceRef]++
	}
	if len(recs) != 10 || per["brief: late delivery"] != 5 || per["brief: wrong address"] != 5 {
		t.Fatalf("%d records: %v", len(recs), per)
	}
}
