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
)

// TestFromUploadToJudgedModel goes from a CSV to a judged model in a new project, through HTTP
// only, as the t10 app's people would: an administrator, a reviewer and an operator. The worker
// runs each job as it would beside the service; nothing else touches the store or the volume.
func TestFromUploadToJudgedModel(t *testing.T) {
	f := newWorkerFixture(t, nil)
	h := New(f.root, f.w.Files, people{Fake: module.Fake{Caller: admin}, members: tenantPeople}, "").Handler()
	const (
		at        = "/t/ten_acme/p/intake"
		adminTok  = "person"
		operator  = asOperator
		reviewTok = asReviewer
	)
	do := func(method, path, token string, form url.Values) (code int, to, body string) {
		t.Helper()
		var req *http.Request
		if form != nil {
			req = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req = httptest.NewRequest(method, path, nil)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		to, _ = url.QueryUnescape(rec.Header().Get("Location"))
		return rec.Code, to, html.UnescapeString(rec.Body.String())
	}
	jobID := regexp.MustCompile(`/jobs/(job_[A-Za-z0-9]+)`)
	// started is the job a form led to, after the worker has taken it once.
	started := func(to, body string) string {
		t.Helper()
		m := jobID.FindStringSubmatch(to)
		if m == nil {
			t.Fatalf("no job started: %q\n%s", to, body)
		}
		f.runOne()
		return m[1]
	}
	// finish confirms a job's estimate on its page, if it shows one, and checks it succeeded.
	tokenField := regexp.MustCompile(`name="token" value="([0-9a-f]+)"`)
	finish := func(id string) string {
		t.Helper()
		_, _, page := do("GET", at+"/jobs/"+id, operator, nil)
		if m := tokenField.FindStringSubmatch(page); m != nil {
			if code, to, _ := do("POST", at+"/jobs/"+id+"/confirm", operator, url.Values{"token": {m[1]}}); code != 303 || strings.Contains(to, "error=") {
				t.Fatalf("confirm %s: %d %s", id, code, to)
			}
			f.runOne()
			_, _, page = do("GET", at+"/jobs/"+id, operator, nil)
		}
		if !strings.Contains(page, "· succeeded</h2>") {
			main := regexp.MustCompile(`(?s)<div class="card">\s*<h2>.*`).FindString(page)
			t.Fatalf("job %s didn't succeed:\n%s", id, main)
		}
		return page
	}

	// An administrator makes the project and names its reviewer and operator.
	if code, body := call(t, h, "POST", "/v1/projects", adminTok, `{"name":"intake","template":"order-management"}`); code/100 != 2 {
		t.Fatalf("create: %d %s", code, body)
	}
	if code, body := call(t, h, "PUT", "/v1/projects/intake/members", adminTok, `{"reviewers":["usr_r"],"operators":["usr_o"]}`); code/100 != 2 {
		t.Fatalf("members: %d %s", code, body)
	}

	// The operator uploads a CSV and checks how it reads.
	var csv strings.Builder
	csv.WriteString("question,answer\n")
	for i := range 14 {
		fmt.Fprintf(&csv, "How long does a refund take for order %d?,Refunds for order %d reach your card within 14 days of the return arriving at our warehouse.\n", 1000+i, 1000+i)
	}
	rec := f.send(at+"/uploads", operator, "refunds.csv", strings.NewReader(csv.String())) // through the same routes
	loc, _ := url.QueryUnescape(rec.Header().Get("Location"))
	upload := strings.TrimPrefix(strings.Split(loc, "?")[0], at+"/uploads/")
	if rec.Code != 303 || upload == "" || strings.Contains(upload, "/") {
		t.Fatalf("upload: %d %s", rec.Code, loc)
	}
	columns := url.Values{"format": {"csv"}, "user_field": {"question"}, "assistant_field": {"answer"}, "category": {"returns"}}
	if _, _, page := do("GET", at+"/uploads/"+upload+"?"+columns.Encode(), operator, nil); !strings.Contains(page, "order 1013") {
		t.Fatal("the preview doesn't show the rows")
	}
	// It imports, and checks quality without the paid judge.
	_, to, body := do("POST", at+"/uploads/"+upload+"/import", operator, columns)
	finish(started(to, body))
	_, to, body = do("POST", at+"/start/quality.run", operator, url.Values{"no_judge": {"on"}})
	finish(started(to, body))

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
	_, to, body = do("POST", at+"/start/dataset.build", operator, build)
	finish(started(to, body))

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
	_, to, body = do("POST", at+"/start/run.submit", operator, url.Values{"settings": {"refunds-v1"}})
	submitted := finish(started(to, body))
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
	_, to, body = do("POST", at+"/start/evaluation.run", operator, url.Values{"run_id": {run}, "fake": {"on"}})
	finish(started(to, body))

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
