package tunemodule

import (
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/curation"
)

// e2e drives a new project through HTTP only, as the t10 app's people would: an administrator,
// a reviewer and an operator. The worker runs each job as it would beside the service; nothing
// else touches the store or the volume.
type e2e struct {
	t        *testing.T
	f        *workerFixture
	h        http.Handler
	at       string
	operator string
	reviewer string
}

var (
	jobID      = regexp.MustCompile(`/jobs/(job_[A-Za-z0-9]+)`)
	tokenField = regexp.MustCompile(`name="token" value="([0-9a-f]+)"`)
)

// newE2E has an administrator make the project and name its reviewer and operator.
func newE2E(t *testing.T, project, template string) *e2e {
	f := newWorkerFixture(t, nil)
	e := &e2e{t: t, f: f, h: New(f.root, f.w.Files, people{Fake: module.Fake{Caller: admin}, members: tenantPeople}, "").Handler(),
		at: "/t/ten_acme/p/" + project, operator: asOperator, reviewer: asReviewer}
	if code, body := call(t, e.h, "POST", "/v1/projects", "person", `{"name":"`+project+`","template":"`+template+`"}`); code/100 != 2 {
		t.Fatalf("create: %d %s", code, body)
	}
	if code, body := call(t, e.h, "PUT", "/v1/projects/"+project+"/members", "person", `{"reviewers":["usr_r"],"operators":["usr_o"]}`); code/100 != 2 {
		t.Fatalf("members: %d %s", code, body)
	}
	return e
}

func (e *e2e) do(method, path, token string, form url.Values) (code int, to, body string) {
	e.t.Helper()
	var req *http.Request
	if form != nil {
		req = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	to, _ = url.QueryUnescape(rec.Header().Get("Location"))
	return rec.Code, to, html.UnescapeString(rec.Body.String())
}

// started is the job a form led to, after the worker has taken it once.
func (e *e2e) started(to, body string) string {
	e.t.Helper()
	m := jobID.FindStringSubmatch(to)
	if m == nil {
		e.t.Fatalf("no job started: %q\n%s", to, body)
	}
	e.f.runOne()
	return m[1]
}

// finish confirms a job's estimate on its page, if it shows one, and checks it succeeded.
func (e *e2e) finish(id string) string {
	e.t.Helper()
	_, _, page := e.do("GET", e.at+"/jobs/"+id, e.operator, nil)
	if m := tokenField.FindStringSubmatch(page); m != nil {
		if code, to, _ := e.do("POST", e.at+"/jobs/"+id+"/confirm", e.operator, url.Values{"token": {m[1]}}); code != 303 || strings.Contains(to, "error=") {
			e.t.Fatalf("confirm %s: %d %s", id, code, to)
		}
		e.f.runOne()
		_, _, page = e.do("GET", e.at+"/jobs/"+id, e.operator, nil)
	}
	if !regexp.MustCompile(`· succeeded <span class="mut">\([a-z.]+\)</span></h2>`).MatchString(page) {
		main := regexp.MustCompile(`(?s)<div class="card">\s*<h2>.*`).FindString(page)
		e.t.Fatalf("job %s didn't succeed:\n%s", id, main)
	}
	return page
}

// form posts a form and finishes the job it starts.
func (e *e2e) form(path string, v url.Values) string {
	e.t.Helper()
	_, to, body := e.do("POST", e.at+path, e.operator, v)
	return e.finish(e.started(to, body))
}

// TestFromUploadToJudgedModel goes from a CSV to a judged model in a new project.
func TestFromUploadToJudgedModel(t *testing.T) {
	e := newE2E(t, "intake", "order-management")
	at, operator := e.at, e.operator

	// The operator uploads a CSV and checks how it reads.
	var csv strings.Builder
	csv.WriteString("question,answer\n")
	for i := range 14 {
		fmt.Fprintf(&csv, "How long does a refund take for order %d?,Refunds for order %d reach your card within 14 days of the return arriving at our warehouse.\n", 1000+i, 1000+i)
	}
	rec := e.f.send(at+"/uploads", operator, "refunds.csv", strings.NewReader(csv.String())) // through the same routes
	loc, _ := url.QueryUnescape(rec.Header().Get("Location"))
	upload := strings.TrimPrefix(strings.Split(loc, "?")[0], at+"/uploads/")
	if rec.Code != 303 || upload == "" || strings.Contains(upload, "/") {
		t.Fatalf("upload: %d %s", rec.Code, loc)
	}
	columns := url.Values{"format": {"csv"}, "user_field": {"question"}, "assistant_field": {"answer"}, "category": {"returns"}}
	if _, _, page := e.do("GET", at+"/uploads/"+upload+"?"+columns.Encode(), operator, nil); !strings.Contains(page, "order 1013") {
		t.Fatal("the preview doesn't show the rows")
	}
	e.form("/uploads/"+upload+"/import", columns)
	e.toJudgedModel()
}

// TestFromBriefToJudgedModel starts a new project with no file at all: drafts from a brief, as a
// dry run, and conversations pasted into the Uploads page.
func TestFromBriefToJudgedModel(t *testing.T) {
	e := newE2E(t, "intake", "order-management")
	e.form("/start/source.generate.brief", url.Values{
		"brief":  {"Answers customers of an online shop about returns and refunds. Short, friendly replies."},
		"topics": {"refund timing\nreturn windows\ndamaged items"}, "n": {"9"}, "category": {"returns"}, "fake": {"on"}})
	var chats strings.Builder
	for i := range 8 {
		fmt.Fprintf(&chats, "User: Can I return the lamp from order %d?\nAssistant: Yes: order %d is inside the 30-day window, so start the return from Orders > Return item.\n---\n", 2000+i, 2000+i)
	}
	_, to, _ := e.do("POST", e.at+"/uploads/paste", e.operator, url.Values{"kind": {"conversations"}, "name": {"returns-chat"}, "text": {chats.String()}})
	upload := strings.TrimPrefix(strings.Split(to, "?")[0], e.at+"/uploads/")
	if len(upload) != 64 {
		t.Fatalf("paste went to %s", to)
	}
	if _, _, page := e.do("GET", e.at+"/uploads/"+upload, e.operator, nil); !strings.Contains(page, "order 2007") {
		t.Fatal("the preview doesn't show the pasted conversations")
	}
	e.form("/uploads/"+upload+"/import", url.Values{"format": {"transcript"}, "category": {"returns"}})
	e.toJudgedModel()
}

// toJudgedModel checks quality, has the reviewer approve what waits, builds a dataset, trains a
// run on the fake provider and evaluates it, then checks the result pages.
func (e *e2e) toJudgedModel() {
	t, f, at, operator, reviewTok := e.t, e.f, e.at, e.operator, e.reviewer
	do := e.do
	// Quality without the paid judge.
	e.form("/start/quality.run", url.Values{"no_judge": {"on"}})
	// The reviewer approves what is waiting.
	_, _, queue := do("GET", at+"/review/queue", reviewTok, nil)
	var ids []string
	for _, m := range regexp.MustCompile(`/review/records/(r_[A-Za-z0-9_-]+)`).FindAllStringSubmatch(queue, -1) {
		if !slices.Contains(ids, m[1]) {
			ids = append(ids, m[1])
		}
	}
	if len(ids) < 10 {
		t.Fatalf("%d records wait for review:\n%s", len(ids), queue)
	}
	for _, id := range ids {
		if code, _, _ := do("POST", at+"/review/records/"+id+"/approve", reviewTok, url.Values{"reason": {""}}); code != 303 && code != 302 {
			t.Fatalf("approve %s: %d", id, code)
		}
	}

	// The operator builds a dataset version from the build form.
	build := url.Values{"train": {"0.5"}, "val": {"0.1"}, "test": {"0.4"}, "seed": {"3"}}
	e.form("/start/dataset.build", build)

	// It copies the fake run settings and edits them.
	form := url.Values{}
	{
		_, _, page := do("GET", at+"/run-settings/new?from=example-fake", operator, nil)
		for _, m := range inputTag.FindAllStringSubmatch(page, -1) {
			a := map[string]string{}
			for _, x := range attr.FindAllStringSubmatch(m[1], -1) {
				a[x[1]] = x[2]
			}
			if a["name"] != "" && a["type"] != "checkbox" {
				form.Add(a["name"], a["value"])
			}
		}
		for _, m := range selectTag.FindAllStringSubmatch(page, -1) {
			for _, c := range chosen.FindAllStringSubmatch(m[2], -1) {
				form.Add(m[1], c[1])
			}
		}
	}
	form.Set("settings_name", "refunds-v1")
	form.Set("hyperparameters.epochs", "2")
	if _, to, body := do("POST", at+"/run-settings/new", operator, form); !strings.Contains(to, "/run-settings/refunds-v1?notice") {
		t.Fatalf("settings not saved: %q\n%s", to, body)
	}

	// It starts a run with them and confirms the estimate; the worker follows the provider.
	submitted := e.form("/start/run.submit", url.Values{"settings": {"refunds-v1"}})
	run := regexp.MustCompile(`run-[0-9a-f]{12}`).FindString(submitted)
	if run == "" {
		t.Fatalf("no run in:\n%s", submitted)
	}
	for range 6 {
		f.w.RefreshRuns(t.Context())
	}
	_, _, runPage := do("GET", at+"/runs/"+run, operator, nil)
	if !strings.Contains(runPage, run+" · succeeded") || !strings.Contains(runPage, "epochs: 2") || !strings.Contains(runPage, ">Evaluate<") {
		t.Fatalf("the run page:\n%s", runPage)
	}

	// It evaluates the run from the evaluation form, as a dry run: the test has no model gateway
	// for the judge.
	e.form("/start/evaluation.run", url.Values{"run_id": {run}, "fake": {"on"}})

	// The evaluation, model and run pages show the result, to the reviewer too.
	_, _, evalPage := do("GET", at+"/evaluations/"+run, reviewTok, nil)
	if !regexp.MustCompile(`>(Rejected|Promoted)</h2>`).MatchString(evalPage) || !strings.Contains(evalPage, "Test set") || !strings.Contains(evalPage, "Sanity set") {
		t.Fatalf("the evaluation page:\n%s", evalPage)
	}
	_, _, modelPage := do("GET", at+"/models/"+run, reviewTok, nil)
	if !strings.Contains(modelPage, "Who approved its training records") || !strings.Contains(modelPage, "<td>usr_r</td>") {
		t.Fatalf("the model page:\n%s", modelPage)
	}
	if code, _, _ := do("GET", at+"/runs/"+run, reviewTok, nil); code != 200 {
		t.Fatalf("the reviewer's run page: %d", code)
	}
	for _, list := range []string{"/t/ten_acme/evaluations", "/t/ten_acme/models"} {
		if _, _, page := do("GET", list, reviewTok, nil); !strings.Contains(page, at+"/") || !strings.Contains(page, run) {
			t.Errorf("%s doesn't list the run", list)
		}
	}
}

// TestGuidedFromABlankProject follows the overview's next step from a blank project to a
// judged model, with the module queueing the checks and the evaluation by itself. The
// administrator who makes the project works in it alone.
func TestGuidedFromABlankProject(t *testing.T) {
	f := newWorkerFixture(t, nil)
	f.w.NoFollowUps = false
	e := &e2e{t: t, f: f, h: New(f.root, f.w.Files, people{Fake: module.Fake{Caller: admin}, members: tenantPeople}, "").Handler(),
		at: "/t/ten_acme/p/guided", operator: "person", reviewer: "person"}
	if code, body := call(t, e.h, "POST", "/v1/projects", "person", `{"name":"guided","template":"blank"}`); code/100 != 2 {
		t.Fatalf("create: %d %s", code, body)
	}
	nextStep := regexp.MustCompile(`(?s)<h2>Next step</h2>\s*<p>(.*?)</p>\s*(?:<p><a class="button primary" href="([^"]*)">)?`)
	// next checks the overview's next step and answers where its button leads.
	next := func(text, href string) string {
		t.Helper()
		_, _, page := e.do("GET", e.at, "person", nil)
		m := nextStep.FindStringSubmatch(page)
		if m == nil || !strings.Contains(m[1], text) || !strings.HasPrefix(m[2], e.at+href) {
			t.Fatalf("the next step isn't %q → %s:\n%v", text, href, m)
		}
		return m[2]
	}

	next("No data yet", "/uploads")
	var chats strings.Builder
	for i := range 20 {
		fmt.Fprintf(&chats, "User: Where is my parcel for order %d?\nAssistant: Order %d left our warehouse this morning and should reach you within three working days.\n---\n", 3000+i, 3000+i)
	}
	_, to, _ := e.do("POST", e.at+"/uploads/paste", "person", url.Values{"kind": {"conversations"}, "name": {"parcels"}, "text": {chats.String()}})
	upload := strings.TrimPrefix(strings.Split(to, "?")[0], e.at+"/uploads/")
	next("A file is uploaded and not imported yet.", "/uploads/"+upload)
	e.form("/uploads/"+upload+"/import", url.Values{"format": {"transcript"}})

	// The checks were queued by themselves, after the import.
	checks := next("Check quality is queued.", "/jobs/")
	if _, _, page := e.do("GET", e.at, "person", nil); !strings.Contains(page, "Happening now") || !strings.Contains(page, checks) {
		t.Fatal("Happening now doesn't list the checks")
	}
	f.runOne()

	review := next("20 records wait for review.", "/review/queue")
	_, _, queue := e.do("GET", review, "person", nil)
	var ids []string
	for _, m := range regexp.MustCompile(`/review/records/(r_[A-Za-z0-9_-]+)`).FindAllStringSubmatch(queue, -1) {
		if !slices.Contains(ids, m[1]) {
			ids = append(ids, m[1])
		}
	}
	for _, id := range ids {
		if code, to, _ := e.do("POST", e.at+"/review/records/"+id+"/approve", "person", url.Values{"reason": {""}}); code/100 != 3 || strings.Contains(to, "error=") {
			t.Fatalf("approve %s: %d %s", id, code, to)
		}
	}

	// 20 records give about 2 test examples: the overview suggests adding data, and the test
	// builds anyway, with a larger test share.
	next("20 approved records would give about 2 test examples", "/uploads")
	if _, _, page := e.do("GET", e.at, "person", nil); !strings.Contains(page, `href="`+e.at+`/start/dataset.build">Build anyway`) {
		t.Fatal("building anyway isn't offered")
	}
	e.form("/start/dataset.build", url.Values{"train": {"0.5"}, "val": {"0.1"}, "test": {"0.4"}, "seed": {"3"}})

	// The blank template's starter settings are there to fine-tune with.
	fineTune := next("is ready to fine-tune on.", "/start/run.submit?dataset=")
	if _, _, form := e.do("GET", fineTune, "person", nil); !strings.Contains(form, `<option value="example-fake" selected>`) {
		t.Fatal("the fine-tune form doesn't offer the starter settings")
	}
	e.form("/start/run.submit", url.Values{"settings": {"example-fake"}, "fake": {"on"}})
	next("A run is training", "/runs/run-")

	// The worker follows the run; when it succeeds, its evaluation is queued, and then waits.
	for range 6 {
		f.w.RefreshRuns(t.Context())
	}
	next("Evaluate a run is queued.", "/jobs/")
	f.runOne()
	confirm := next("Evaluate a run waits for you to confirm its estimate.", "/jobs/")
	e.finish(strings.TrimPrefix(confirm, e.at+"/jobs/"))

	// The verdict's step: where it did worst when rejected, or that it passed.
	_, _, page := e.do("GET", e.at, "person", nil)
	m := nextStep.FindStringSubmatch(page)
	switch {
	case m != nil && strings.Contains(m[1], "was rejected. Against the base model, the tuned model did worst on:"):
		if !strings.HasPrefix(m[2], e.at+"/start/source.generate.brief") {
			t.Fatalf("the rejected step leads to %s", m[2])
		}
	case m != nil && strings.Contains(m[1], "passed the gate"):
		if !strings.HasPrefix(m[2], e.at+"/evaluations/run-") {
			t.Fatalf("the passed step leads to %s", m[2])
		}
	default:
		t.Fatalf("the verdict's step: %v", m)
	}
	run := regexp.MustCompile(`run-[0-9a-f]{12}`).FindString(m[1])
	if _, _, page := e.do("GET", e.at+"/evaluations/"+run, "person", nil); !regexp.MustCompile(`>(Rejected|Promoted)</h2>`).MatchString(page) {
		t.Fatalf("the evaluation page:\n%s", page)
	}

	// The second loop: more data from a brief, checked by itself, approved, a new version,
	// and training again on it from the overview's step.
	e.form("/start/source.generate.brief", url.Values{"brief": {"Answers customers asking where their parcel is. Short, friendly replies."},
		"topics": {"late parcels\nwrong address\nmissing items"}, "n": {"12"}, "fake": {"on"}})
	next("Check quality is queued.", "/jobs/")
	f.runOne()
	_, _, queue = e.do("GET", e.at+"/review/queue", "person", nil)
	added := 0
	for _, m := range regexp.MustCompile(`/review/records/(r_[A-Za-z0-9_-]+)`).FindAllStringSubmatch(queue, -1) {
		if code, _, _ := e.do("POST", e.at+"/review/records/"+m[1]+"/approve", "person", url.Values{"reason": {""}}); code/100 == 3 {
			added++
		}
	}
	if added == 0 {
		t.Fatal("no generated records reached review")
	}
	next(fmt.Sprintf(": %d newly approved. Build a new version", added), "/start/dataset.build")
	e.form("/start/dataset.build", url.Values{"train": {"0.5"}, "val": {"0.1"}, "test": {"0.4"}, "seed": {"3"}})
	again := next("is newer than", "/start/run.submit?dataset=")
	if !strings.Contains(again, "settings=example-fake") {
		t.Fatalf("training again doesn't keep the settings: %s", again)
	}
	e.form("/start/run.submit", url.Values{"settings": {"example-fake"}, "fake": {"on"}})
	next("A run is training", "/runs/run-")
	for range 6 {
		f.w.RefreshRuns(t.Context())
	}
	f.runOne() // the second evaluation's estimate
	confirm = next("Evaluate a run waits for you to confirm its estimate.", "/jobs/")
	e.finish(strings.TrimPrefix(confirm, e.at+"/jobs/"))

	// Both runs side by side, with their verdicts.
	_, _, compared := e.do("GET", e.at+"/compare", "person", nil)
	if n := len(regexp.MustCompile(`href="`+e.at+`/evaluations/run-[0-9a-f]{12}">(Rejected|Promoted)</a>`).FindAllString(compared, -1)); n != 2 {
		t.Fatalf("%d evaluated runs compared:\n%s", n, compared)
	}
	// Every follow-up was queued after the job that led to it, for the person who started that.
	js, _ := f.root.For(curation.Scope{Tenant: admin.TenantID, Project: "guided"}).Jobs(t.Context(), 100)
	follow := map[string]int{}
	for _, j := range js {
		if j.Kind == "quality.run" || j.Kind == "evaluation.run" {
			follow[j.Kind]++
			if j.After == "" || j.StartedBy != "usr_admin" {
				t.Errorf("%s %s: after %q, by %q", j.Kind, j.ID, j.After, j.StartedBy)
			}
		}
	}
	if follow["quality.run"] != 2 || follow["evaluation.run"] != 2 { // one of each per loop
		t.Errorf("follow-ups: %v", follow)
	}
}
