package tunemodule

import (
	"encoding/json"
	"html"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/curation"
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
