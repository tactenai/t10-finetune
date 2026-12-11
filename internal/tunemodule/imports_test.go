package tunemodule

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/uploads"
)

const (
	asOperator = "person@usr_o:tune:read,tune:operate"
	asReviewer = "person@usr_r:tune:read,tune:review"
)

// send uploads a file as someone, to the API or the page, and returns the answer.
func (f *workerFixture) send(path, token, name string, content io.Reader) *httptest.ResponseRecorder {
	f.t.Helper()
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	p, err := m.CreateFormFile("file", name)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := io.Copy(p, content); err != nil {
		f.t.Fatal(err)
	}
	m.Close()
	req := httptest.NewRequest("POST", path, &b)
	req.Header.Set("Content-Type", m.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	f.handler().ServeHTTP(rec, req)
	return rec
}

func (f *workerFixture) handler() http.Handler {
	return New(f.root, f.w.Files, module.Fake{Caller: admin}, "").Handler()
}

// upload uploads a file as the operator and returns its ID.
func (f *workerFixture) upload(name, content string) string {
	f.t.Helper()
	rec := f.send("/v1/projects/sales/uploads", asOperator, name, strings.NewReader(content))
	var u struct{ ID string }
	json.Unmarshal(rec.Body.Bytes(), &u)
	if rec.Code/100 != 2 || u.ID == "" {
		f.t.Fatalf("upload %s: %d %s", name, rec.Code, rec.Body)
	}
	return u.ID
}

func (f *workerFixture) records() int {
	rs, err := f.p.List(f.t.Context(), curation.Filter{})
	if err != nil {
		f.t.Fatal(err)
	}
	return len(rs)
}

func (f *workerFixture) example(name string) string {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.volume(), admin.TenantID, "sales", "data", "examples", name))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(b)
}

func TestUploads(t *testing.T) {
	f := newWorkerFixture(t, nil)
	before := f.records()
	quality := filepath.Join(f.volume(), admin.TenantID, "sales", "configs", "quality.yaml")
	kept, _ := os.ReadFile(quality)
	rec := f.send("/t/ten_acme/p/sales/uploads", asOperator, "../../configs/quality.yaml", strings.NewReader("question,answer\nHow?,So.\n"))
	if rec.Code != 303 || !strings.Contains(rec.Header().Get("Location"), "/t/ten_acme/p/sales/uploads/") {
		t.Fatalf("upload: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if now, _ := os.ReadFile(quality); string(now) != string(kept) || f.records() != before {
		t.Fatal("an upload changed the project")
	}
	f.upload("faq.csv", "q,a\nx,y\n")
	_, page := call(t, f.handler(), "GET", "/t/ten_acme/p/sales/uploads", asOperator, "")
	if !strings.Contains(page, "faq.csv") || !strings.Contains(page, "usr_o") || !strings.Contains(page, `type="file"`) {
		t.Fatalf("uploads page: %s", page)
	}
	// A reviewer sees the list and no form, and can't upload.
	_, page = call(t, f.handler(), "GET", "/t/ten_acme/p/sales/uploads", asReviewer, "")
	if !strings.Contains(page, "faq.csv") || strings.Contains(page, `type="file"`) {
		t.Fatalf("reviewer's uploads page: %s", page)
	}
	if rec := f.send("/v1/projects/sales/uploads", asReviewer, "r.csv", strings.NewReader("q\nr\n")); rec.Code != 403 {
		t.Fatalf("reviewer's upload: %d", rec.Code)
	}
	f.send("/t/ten_acme/p/sales/uploads", asReviewer, "r.csv", strings.NewReader("q\nr\n"))
	// Too large is refused with the limit, from the API and the page.
	big := func() io.Reader { return strings.NewReader(strings.Repeat("a", uploads.MaxSize+1<<20)) }
	if rec := f.send("/v1/projects/sales/uploads", asOperator, "big.csv", big()); rec.Code != 413 || !strings.Contains(rec.Body.String(), "64 MB") {
		t.Fatalf("too large: %d %s", rec.Code, rec.Body)
	}
	if rec := f.send("/t/ten_acme/p/sales/uploads", asOperator, "big.csv", big()); !strings.Contains(rec.Header().Get("Location"), "64+MB") {
		t.Fatalf("too large on the page: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if rec := f.send("/v1/projects/sales/uploads", asOperator, "sheet.xlsx", strings.NewReader("PK\x03\x04\x00")); rec.Code != 400 || !strings.Contains(rec.Body.String(), "UTF-8") {
		t.Fatalf("a spreadsheet: %d %s", rec.Code, rec.Body)
	}
	_, body := call(t, f.handler(), "GET", "/v1/projects/sales/uploads", asOperator, "")
	var list struct{ Uploads []uploads.Upload }
	json.Unmarshal([]byte(body), &list)
	if len(list.Uploads) != 2 {
		t.Fatalf("kept %s", body)
	}
	if code, _ := call(t, f.handler(), "DELETE", "/v1/projects/sales/uploads/"+list.Uploads[0].ID, asReviewer, ""); code != 403 {
		t.Fatalf("reviewer's delete: %d", code)
	}
	if code, _ := call(t, f.handler(), "DELETE", "/v1/projects/sales/uploads/"+list.Uploads[0].ID, asOperator, ""); code != 200 {
		t.Fatalf("delete: %d", code)
	}
}

func TestCrossSiteUploadRefused(t *testing.T) {
	t.Setenv("T10_STANDALONE", "1")
	t.Setenv("AUTH_ISSUER", "")
	t.Setenv("TUNE_SESSION_KEY", "YWxvbmUtYWxvbmUtYWxvbmUtYWxvbmUtYWxvbmUtYWw=")
	f := newWorkerFixture(t, nil)
	f.root.For(curation.Scope{Tenant: admin.TenantID}).SetProjectMembers(t.Context(), "sales", nil, []string{admin.UserID})
	h := f.handler()
	login := httptest.NewRecorder()
	h.ServeHTTP(login, httptest.NewRequest("GET", "/auth/login?next=/", nil))
	post := func(origin string) int {
		body := "--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.csv\"\r\n\r\nq,a\r\n--b--\r\n"
		req := httptest.NewRequest("POST", "/t/ten_acme/p/sales/uploads", strings.NewReader(body))
		req.Header.Set("Content-Type", "multipart/form-data; boundary=b")
		req.Header.Set("Origin", origin)
		for _, c := range login.Result().Cookies() {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	kept := func() int {
		us, _ := uploads.Dir(filepath.Join(f.volume(), admin.TenantID, "sales", "data", "sources")).List()
		return len(us)
	}
	if code := post("https://evil.example"); code < 300 || kept() != 0 {
		t.Fatalf("cross-site upload: %d, %d kept", code, kept())
	}
	if code := post("http://example.com"); code != 303 || kept() != 1 {
		t.Fatalf("same-site upload: %d, %d kept", code, kept())
	}
}

func TestPreviewAndImport(t *testing.T) {
	f := newWorkerFixture(t, nil)
	before := f.records()
	var b strings.Builder
	b.WriteString("问题,答案,topic\n")
	for i := range 100 {
		answer := fmt.Sprintf("Answer %d.", i)
		if i == 1 || i == 50 || i == 99 {
			answer = ""
		}
		fmt.Fprintf(&b, "Question %d <b>?,%s,billing\n", i, answer)
	}
	id := f.upload("faq.csv", b.String())
	at := "/t/ten_acme/p/sales/uploads/" + id
	// A first look guesses the columns.
	_, page := call(t, f.handler(), "GET", at, asOperator, "")
	for _, want := range []string{"<option selected>问题</option>", "<option selected>答案</option>", "<option selected>topic</option>", "Question 0 &lt;b&gt;?", "Answer 19.", "Skipped: missing or empty", "billing"} {
		if !strings.Contains(page, want) {
			t.Errorf("preview lacks %q", want)
		}
	}
	if strings.Contains(page, "Answer 20.") || f.records() != before || f.count() != 0 {
		t.Fatalf("the preview shows more than 20 rows, or added something:\n%s", page)
	}
	if _, page := call(t, f.handler(), "GET", at+"?format=csv", asOperator, ""); !strings.Contains(page, "choose the column with the user&#39;s turn") {
		t.Fatal("no columns chosen isn't explained")
	}
	if code, _ := call(t, f.handler(), "GET", at+"x", asOperator, ""); code != 404 {
		t.Fatalf("unknown upload: %d", code)
	}

	form := url.Values{"format": {"csv"}, "user_field": {"问题"}, "assistant_field": {"答案"}, "category_field": {"topic"}}
	submit := func(v url.Values) string {
		req := httptest.NewRequest("POST", at+"/import", strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Authorization", "Bearer "+asOperator)
		rec := httptest.NewRecorder()
		f.handler().ServeHTTP(rec, req)
		loc, _ := url.QueryUnescape(rec.Header().Get("Location"))
		return loc
	}
	if loc := submit(form); !strings.Contains(loc, "/jobs/job_") {
		t.Fatalf("import: %s", loc)
	}
	j := f.newest("source.import")
	f.runOne()
	got := f.job(j.ID)
	var res struct {
		Added   int
		Skipped int
		Lines   []struct{ Line int } `json:"skipped_lines"`
	}
	json.Unmarshal(got.Result, &res)
	if got.State != curation.JobSucceeded || res.Added != 97 || res.Skipped != 3 || len(res.Lines) != 3 || res.Lines[0].Line != 3 || f.records() != before+97 {
		t.Fatalf("%s %s %s, %d records", got.State, got.Error, got.Result, f.records()-before)
	}
	for _, line := range []string{"line 3:", "line 52:", "line 101:"} {
		if !strings.Contains(got.Log, line) {
			t.Errorf("the log lacks %q: %s", line, got.Log)
		}
	}
	rs, _ := f.p.List(t.Context(), curation.Filter{Category: "billing"})
	if len(rs) != 97 || !regexp.MustCompile(`^faq\.csv:\d+$`).MatchString(rs[0].Provenance.SourceRef) || rs[0].State != curation.StateDraft {
		t.Fatalf("%d records; first %+v", len(rs), rs[0])
	}
	// Again needs the tick.
	if loc := submit(form); !strings.Contains(loc, "already imported") || !strings.Contains(loc, "97 records") || !strings.Contains(loc, "user_field=问题") {
		t.Fatalf("a second import: %s", loc)
	}
	if _, page := call(t, f.handler(), "GET", at, asOperator, ""); !strings.Contains(page, `name="again"`) || !strings.Contains(page, "97 records added") {
		t.Fatal("the page doesn't say it was imported")
	}
	form.Set("again", "true")
	if loc := submit(form); !strings.Contains(loc, "/jobs/job_") {
		t.Fatalf("again: %s", loc)
	}
	f.runOne()
	if f.records() != before+2*97 {
		t.Fatalf("%d records after importing again", f.records()-before)
	}
}

func TestImportOtherFormats(t *testing.T) {
	f := newWorkerFixture(t, nil)
	run := func(inputs string) *curation.Job {
		t.Helper()
		if code, body := f.post("source.import", inputs); code != 202 {
			t.Fatalf("%s: %d %s", inputs, code, body)
		}
		j := f.newest("source.import")
		f.runOne()
		return f.job(j.ID)
	}
	if j := run(`{"upload":"` + f.upload("t.txt", "User: Hi\nAssistant: Hello.\n") + `"}`); j.State != curation.JobSucceeded || !strings.Contains(string(j.Result), `"added":1`) {
		t.Fatalf("transcript: %s %s", j.Error, j.Result)
	}
	// Agent sessions need the tool definitions.
	tools := f.upload("tools.json", f.example("sessions/curation-tools.json"))
	for format, file := range map[string]string{"openai-tools": "sessions/openai-sessions.jsonl", "anthropic": "sessions/anthropic-sessions.jsonl"} {
		id := f.upload(file, f.example(file))
		if code, body := f.post("source.import", `{"upload":"`+id+`","format":"`+format+`"}`); code != 400 || !strings.Contains(body, "tool definitions") {
			t.Fatalf("%s without tools: %d %s", format, code, body)
		}
		if _, page := call(t, f.handler(), "GET", "/t/ten_acme/p/sales/uploads/"+id+"?format="+format, asOperator, ""); !strings.Contains(page, "tools.json") || !strings.Contains(page, "upload it and choose it") {
			t.Fatalf("%s: the form doesn't ask for the tool definitions", format)
		}
		if j := run(`{"upload":"` + id + `","format":"` + format + `","tools_upload":"` + tools + `","harness":"curation-mcp"}`); j.State != curation.JobSucceeded || strings.Contains(string(j.Result), `"added":0`) {
			t.Fatalf("%s: %s %s %s", format, j.State, j.Error, j.Result)
		}
	}
	if code, body := f.post("source.import", `{"upload":"`+f.upload("c.csv", "q,a\nx,y\n")+`","user_field":"nope"}`); code != 400 || !strings.Contains(body, "nope") {
		t.Fatalf("a column it doesn't have: %d %s", code, body)
	}
}

func TestGenerateFromAnUpload(t *testing.T) {
	f := newWorkerFixture(t, slowModels(0, llm.Pricing{InputPerM: 1, OutputPerM: 1}, 0))
	id := f.upload("refund-policy.md", f.example("refund-policy.md"))
	if _, page := call(t, f.handler(), "GET", "/t/ten_acme/p/sales/uploads/"+id, asOperator, ""); !strings.Contains(page, "/generate") {
		t.Fatal("no form to generate from a document")
	}
	if code, _ := call(t, f.handler(), "POST", "/t/ten_acme/p/sales/uploads/"+id+"/generate", asOperator, "per_passage=2&max_passages=1&category=returns"); code != 303 {
		t.Fatalf("generate: %d", code)
	}
	j := f.newest("source.generate.docs")
	before := f.records()
	f.runOne()
	if got := f.job(j.ID); got.State != curation.JobAwaiting || f.records() != before {
		t.Fatalf("no estimate first: %s %s", got.State, got.Error)
	}
	f.confirm(j.ID)
	ds, _ := f.p.List(t.Context(), curation.Filter{States: []curation.State{curation.StateDraft}})
	if got := f.job(j.ID); got.State != curation.JobSucceeded || len(ds) == 0 || ds[0].Provenance.SourceRef != "refund-policy.md#passage-1" {
		t.Fatalf("%s %s, %d drafts", got.State, got.Error, len(ds))
	}
	if code, body := f.post("source.generate.docs", `{"uploads":["`+f.upload("x.csv", "q,a\n")+`"]}`); code != 400 {
		t.Fatalf("a CSV as a document: %d %s", code, body)
	}
}
