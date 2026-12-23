package reviewapp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/jobs"
	"t10-finetune/internal/ops"
	"t10-finetune/internal/quality"
	"t10-finetune/internal/sourcing"
)

// postBody posts a form and returns the status and body.
func (f *fixture) postBody(t *testing.T, path string, form url.Values, h http.Header) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest("POST", f.ts.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range h {
		req.Header[k] = v
	}
	resp, err := f.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

// TestOpRoutesNeedOperator walks the route table: every action refuses someone who isn't an
// operator, and a paid one also refuses a request the browser doesn't mark same-origin.
func TestOpRoutesNeedOperator(t *testing.T) {
	f, _ := local(t)
	// paths are each route's concrete paths: a job start for every local kind.
	paths := func(rt opRoute) []string {
		p := strings.ReplaceAll(strings.TrimPrefix(rt.Pattern, "POST "), "{id}", "job_none")
		if !strings.Contains(p, "{kind}") {
			return []string{p}
		}
		var ps []string
		for kind := range jobs.LocalKinds {
			ps = append(ps, strings.ReplaceAll(p, "{kind}", kind))
		}
		return ps
	}
	kinds := 0
	for _, rt := range f.srv.opRoutes() {
		if !strings.HasPrefix(rt.Pattern, "POST /ops/") && !strings.HasPrefix(rt.Pattern, "POST /jobs/") && !strings.HasPrefix(rt.Pattern, "POST /start/") {
			t.Errorf("%s: actions are POSTs under /ops, /jobs or /start", rt.Pattern)
		}
		if strings.Contains(rt.Pattern, "{kind}") && !rt.Paid {
			t.Errorf("%s: starting a job can spend money", rt.Pattern)
		}
		for _, path := range paths(rt) {
			if code, body, _ := f.postBody(t, path, nil, http.Header{"Sec-Fetch-Site": {"same-origin"}}); code != 403 || !strings.Contains(body, "Only operators") {
				t.Errorf("%s as a reviewer: %d", path, code)
			}
		}
	}
	f.s.SetOperators([]string{alice.Name})
	for _, rt := range f.srv.opRoutes() {
		if !rt.Paid {
			continue
		}
		for _, path := range paths(rt) {
			if strings.HasPrefix(path, "/start/") {
				kinds++
			}
			if code, body, _ := f.postBody(t, path, nil, nil); code != 403 || !strings.Contains(body, "same-origin") {
				t.Errorf("%s without Sec-Fetch-Site: %d %s", path, code, body)
			}
			if code, _, _ := f.postBody(t, path, nil, http.Header{"Sec-Fetch-Site": {"cross-site"}}); code != 403 {
				t.Errorf("%s cross-site: %d", path, code)
			}
		}
	}
	if kinds != len(jobs.LocalKinds) {
		t.Errorf("walked %d job kinds of %d", kinds, len(jobs.LocalKinds))
	}
}

func TestOpActions(t *testing.T) {
	f, dir := local(t)
	f.s.SetOperators([]string{alice.Name})
	for _, q := range []string{"How do refunds work?", "Can I return a gift?", "Do you ship abroad?"} {
		r := f.queued(t, q, "Within 14 days.", 0)
		if err := f.s.SetState(ctx, alice, r.ID, curation.StateApproved, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, body := f.get(t, "/ops"); !strings.Contains(body, `action="/ops/build"`) || !strings.Contains(body, `enctype="multipart/form-data"`) {
		t.Fatalf("ops page:\n%s", body)
	}
	if _, body := f.get(t, "/queue"); !strings.Contains(body, `href="/ops"`) {
		t.Error("no Operate link for an operator")
	}

	// Build, then export what was built.
	code, body, _ := f.postBody(t, "/ops/build", url.Values{"seed": {"3"}, "train": {"1"}, "val": {"0"}, "test": {"0"}}, nil)
	if code != 200 || !strings.Contains(body, `tag good">done`) || !strings.Contains(body, "ft data build") {
		t.Fatalf("build %d:\n%s", code, body)
	}
	vs, _ := filepath.Glob(filepath.Join(dir, "data", "canonical", "*", "manifest.json"))
	if len(vs) != 1 {
		t.Fatalf("built %v", vs)
	}
	version := filepath.Base(filepath.Dir(vs[0]))
	if !strings.Contains(body, `href="/datasets/`+version+`"`) {
		t.Errorf("build result doesn't link the version:\n%s", body)
	}
	if code, body, _ = f.postBody(t, "/ops/build", url.Values{"seed": {"x"}}, nil); !strings.Contains(body, "isn&#39;t a whole number") {
		t.Errorf("a bad seed: %d\n%s", code, body)
	}
	code, body, _ = f.postBody(t, "/ops/export", url.Values{"version": {version}, "format": {"openai-chat"}}, nil)
	if code != 200 || !strings.Contains(body, "data/exports/"+version) || strings.Contains(body, dir) {
		t.Fatalf("export %d:\n%s", code, body)
	}
	if _, err := os.Stat(filepath.Join(dir, "data", "exports", version, "train.openai-chat.jsonl")); err != nil {
		t.Errorf("export wrote no train split: %v", err)
	}
	if _, body, _ = f.postBody(t, "/ops/export", url.Values{"version": {"../../etc"}, "format": {"openai-chat"}}, nil); !strings.Contains(body, "choose a dataset version") {
		t.Errorf("a path as a version:\n%s", body)
	}

	// Backup and records export.
	if _, body, _ = f.postBody(t, "/ops/backup", nil, nil); !strings.Contains(body, "backed up to data/backups/") {
		t.Errorf("backup:\n%s", body)
	}
	f.srv.Project = "support"
	code, body, h := f.postBody(t, "/ops/records-export", url.Values{"state": {"approved"}}, nil)
	if code != 200 || h.Get("X-Records") != "3" || !strings.Contains(h.Get("Content-Disposition"), "support-records-") || strings.Count(body, "\n") != 3 {
		t.Errorf("records export %d %v:\n%s", code, h, body)
	}

	// Recompute and register a run with saved results.
	m := rejectedExtractor(t, dir)
	m.Project = "support"
	writeJSON(t, filepath.Join(dir, "runs", m.RunID, "manifest.json"), m)
	if _, body, _ = f.postBody(t, "/ops/register", url.Values{"run_id": {m.RunID}}, nil); !strings.Contains(body, `href="/registry/`+m.RunID+`"`) {
		t.Errorf("register:\n%s", body)
	}
	if _, err := os.Stat(filepath.Join(dir, "registry", m.RunID+".json")); err != nil {
		t.Errorf("no registry record: %v", err)
	}
	if _, body, _ = f.postBody(t, "/ops/register", url.Values{"run_id": {"nope"}}, nil); !strings.Contains(body, `tag bad">refused`) {
		t.Errorf("register a missing run:\n%s", body)
	}

	// Worlds and gold export need sales packs.
	w := salesProject(t, f, dir)
	_ = w
	if _, body, _ = f.postBody(t, "/ops/world", url.Values{"pack": {"c74111"}, "seed": {"7"}, "split": {"eval"}}, nil); !strings.Contains(body, `href="/sales/worlds/eval-c74111-7"`) {
		t.Errorf("world:\n%s", body)
	}
	if _, err := os.Stat(filepath.Join(dir, "data", "worlds", "eval-c74111-7.json")); err != nil {
		t.Errorf("no world file: %v", err)
	}
	if _, body, _ = f.postBody(t, "/ops/gold-export", url.Values{"pack": {"c74111"}}, nil); !strings.Contains(body, "Export gold files") {
		t.Errorf("gold export:\n%s", body)
	}
}

// multipartBody builds an upload form.
func multipartBody(t *testing.T, fields map[string]string, file string, content []byte) (*bytes.Buffer, string) {
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	for k, v := range fields {
		mw.WriteField(k, v)
	}
	fw, _ := mw.CreateFormFile("file", file)
	fw.Write(content)
	mw.Close()
	return &b, mw.FormDataContentType()
}

// TestUploadImport: an uploaded JSONL gives the same drafts as `ft source import` of the same
// file, kept by its hash; an oversized upload is refused by the local guard.
func TestUploadImport(t *testing.T) {
	f, dir := local(t)
	f.s.SetOperators([]string{alice.Name})
	data := []byte(`{"messages":[{"role":"user","content":"Where is my order?"},{"role":"assistant","content":"Check the tracking link."}]}
{"messages":[{"role":"user","content":"Can I change my address?"},{"role":"assistant","content":"Yes, before it ships."}]}
not json
`)
	body, ct := multipartBody(t, map[string]string{"category": "orders"}, "chats.jsonl", data)
	resp, err := f.c.Post(f.ts.URL+"/ops/import", ct, body)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	page := string(b)
	ups, _ := filepath.Glob(filepath.Join(dir, "data", "uploads", "*.jsonl"))
	if resp.StatusCode != 200 || len(ups) != 1 || !strings.Contains(page, "2 records imported, 1 rows skipped") || !strings.Contains(page, "2 new drafts") {
		t.Fatalf("import %d %v:\n%s", resp.StatusCode, ups, page)
	}
	sum := strings.TrimSuffix(filepath.Base(ups[0]), ".jsonl")
	if !strings.Contains(page, "sha256 "+sum) || strings.Contains(page, dir) {
		t.Errorf("the result doesn't name the kept upload, or shows the folder:\n%s", page)
	}
	got, _ := f.s.List(ctx, curation.Filter{States: []curation.State{curation.StateDraft}})

	// The CLI's import of the same file into another store.
	cli, err := curation.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	src := filepath.Join(t.TempDir(), "chats.jsonl")
	os.WriteFile(src, data, 0o644)
	qc := quality.Config{}
	qc.Defaults()
	if _, err := ops.ImportFiles(context.Background(), &ops.Env{Store: cli, Out: io.Discard}, []string{src}, sourcing.Mapping{Category: "orders"}); err != nil {
		t.Fatal(err)
	}
	want, _ := cli.List(ctx, curation.Filter{States: []curation.State{curation.StateDraft}})
	if len(got) != 2 || len(want) != 2 {
		t.Fatalf("drafts: app %d, cli %d", len(got), len(want))
	}
	for i := range got {
		g, _ := json.Marshal([]any{got[i].Messages, got[i].Category, got[i].State, got[i].Provenance.Origin})
		w, _ := json.Marshal([]any{want[i].Messages, want[i].Category, want[i].State, want[i].Provenance.Origin})
		if string(g) != string(w) {
			t.Errorf("draft %d: app %s, cli %s", i, g, w)
		}
		if got[i].Provenance.SourceRef != sum+".jsonl:"+[]string{"1", "2"}[i] {
			t.Errorf("provenance %q doesn't name the upload", got[i].Provenance.SourceRef)
		}
	}

	// A refused extension and an oversized upload.
	body, ct = multipartBody(t, nil, "run.sh", []byte("echo hi"))
	resp, _ = f.c.Post(f.ts.URL+"/ops/import", ct, body)
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), "can&#39;t be imported") {
		t.Errorf("a .sh upload:\n%s", b)
	}

	g := httptest.NewUnstartedServer(nil)
	g.Config.Handler = Guard(f.srv, g.Listener.Addr())
	g.Start()
	defer g.Close()
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		mw.WriteField(csrfField, csrfToken)
		fw, _ := mw.CreateFormFile("file", "big.jsonl")
		chunk := bytes.Repeat([]byte("x"), 1<<20)
		for i := 0; i < MaxUpload>>20+2; i++ {
			if _, err := fw.Write(chunk); err != nil {
				pw.CloseWithError(err)
				return
			}
		}
		mw.Close()
		pw.Close()
	}()
	req, _ := http.NewRequest("POST", g.URL+"/ops/import", pr)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(string(b), "64 MB") {
		t.Errorf("oversized upload: %d\n%s", resp.StatusCode, b)
	}
	if ups, _ := filepath.Glob(filepath.Join(dir, "data", "uploads", "*")); len(ups) != 1 {
		t.Errorf("uploads kept: %v", ups)
	}
}
