package tunemodule

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/uploads"
)

const pastedChats = "User: Where is my order?\r\nAssistant: It left yesterday.\r\n---\r\nUser: Can I change the address?\r\nAssistant: Yes, until it ships.\r\n---\r\nUser: Is it late?\r\nAssistant: It is due Friday.\r\n"

func (f *workerFixture) kept() []*uploads.Upload {
	us, _ := uploads.Dir(filepath.Join(f.volume(), admin.TenantID, "sales", "data", "sources")).List()
	return us
}

func TestPastedConversationsImportLikeAFile(t *testing.T) {
	f := newWorkerFixture(t, nil)
	if !strings.Contains(f.page("/uploads", asOperator), `action="`+salesPages+`/uploads/paste"`) {
		t.Fatal("no paste box")
	}
	to, _ := f.submit("/uploads/paste", asOperator, url.Values{"kind": {"conversations"}, "text": {pastedChats}})
	id, _, _ := strings.Cut(strings.TrimPrefix(to, salesPages+"/uploads/"), "?")
	if len(id) != 64 {
		t.Fatalf("went to %s", to)
	}
	us := f.kept()
	if len(us) != 1 || !strings.HasPrefix(us[0].Name, "pasted-") || !strings.HasSuffix(us[0].Name, ".txt") || us[0].By != "usr_o" {
		t.Fatalf("kept %+v", us[0])
	}
	page := f.page("/uploads/"+id, asOperator)
	if !strings.Contains(page, `<option value="transcript" selected>`) || strings.Count(page, "<b>user</b>") != 3 || strings.Contains(page, "Skipped") {
		t.Fatalf("preview:\n%s", page)
	}
	before := f.records()
	if to, _ := f.submit("/uploads/"+id+"/import", asOperator, url.Values{"format": {"transcript"}}); !strings.Contains(to, "/jobs/") {
		t.Fatalf("import went to %s", to)
	}
	f.runOne()
	if f.records() != before+3 {
		t.Fatalf("%d records added", f.records()-before)
	}
	rs, _ := f.p.List(t.Context(), curation.Filter{States: []curation.State{curation.StateDraft}})
	if len(rs) != 3 || !strings.HasPrefix(rs[0].Provenance.SourceRef, us[0].Name+":") || strings.Contains(rs[0].Messages[1].Content, "\r") {
		t.Fatalf("records %+v", rs[0])
	}
	// The same text again goes to the upload the project has.
	to, _ = f.submit("/uploads/paste", asOperator, url.Values{"kind": {"conversations"}, "text": {pastedChats}})
	if !strings.HasPrefix(to, salesPages+"/uploads/"+id) || !strings.Contains(to, "already has this text") || len(f.kept()) != 1 {
		t.Fatalf("again: %s", to)
	}
}

func TestPastedDocumentOffersQuestions(t *testing.T) {
	f := newWorkerFixture(t, nil)
	to, _ := f.submit("/uploads/paste", asOperator, url.Values{"kind": {"document"}, "name": {"refund-policy"}, "text": {"# Refunds\n\nRefunds take fourteen days."}})
	us := f.kept()
	if len(us) != 1 || us[0].Name != "refund-policy.md" {
		t.Fatalf("kept %+v (went to %s)", us, to)
	}
	if !strings.Contains(f.page("/uploads/"+us[0].ID, asOperator), "/uploads/"+us[0].ID+"/generate") {
		t.Fatal("question generation isn't offered")
	}
}

func TestPasteIsCheckedAndBounded(t *testing.T) {
	f := newWorkerFixture(t, nil)
	to, _ := f.submit("/uploads/paste", asOperator, url.Values{"kind": {"conversations"}, "text": {strings.Repeat("User: hi\nAssistant: hello\n---\n", 80000)}})
	if !strings.Contains(to, "error=") || !strings.Contains(to, "at most 1 MiB") || !strings.Contains(to, "upload") || len(f.kept()) != 0 {
		t.Fatalf("2 MiB: %s", to)
	}
	if to, _ := f.submit("/uploads/paste", asOperator, url.Values{"kind": {"csv"}, "text": {" \n\t "}}); !strings.Contains(to, "paste some text") || len(f.kept()) != 0 {
		t.Fatalf("whitespace: %s", to)
	}
	f.submit("/uploads/paste", asOperator, url.Values{"kind": {"document"}, "name": {"../../other/notes"}, "text": {"Notes."}})
	if us := f.kept(); len(us) != 1 || us[0].Name != "other-notes.md" {
		t.Fatalf("hostile name: %+v", us)
	}
	// A reviewer has no box and can't paste.
	if strings.Contains(f.page("/uploads", asReviewer), "/uploads/paste") {
		t.Fatal("a reviewer sees the paste box")
	}
	f.submit("/uploads/paste", asReviewer, url.Values{"kind": {"csv"}, "text": {"q,a\nx,y\n"}})
	if len(f.kept()) != 1 {
		t.Fatal("a reviewer pasted")
	}
}

func TestPasteNames(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 30, 0, 0, time.UTC)
	doc, _ := pasteKindOf("document")
	csv, _ := pasteKindOf("csv")
	for in, want := range map[string]string{
		"":                      "pasted-20261221-0930.md",
		"../../other/notes":     "other-notes.md",
		"refund-policy.md":      "refund-policy.md",
		"退款 政策":                 "退款-政策.md",
		"  ..  ":                "pasted-20261221-0930.md",
		strings.Repeat("a", 90): strings.Repeat("a", 80) + ".md",
	} {
		if got := pasteName(in, doc, now); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if got := pasteName("faq.csv", csv, now); got != "faq.csv" {
		t.Errorf("faq.csv: %q", got)
	}
}

func TestPasteOverTheAPI(t *testing.T) {
	f := newWorkerFixture(t, nil)
	code, body := f.operator()("POST", "/v1/projects/sales/uploads", `{"name":"faq","kind":"csv","text":"question,answer\nHow?,So.\n"}`)
	var u uploads.Upload
	json.Unmarshal([]byte(body), &u)
	if code != 201 || u.Name != "faq.csv" || len(u.ID) != 64 {
		t.Fatalf("%d %s", code, body)
	}
	if code, _ := f.operator()("POST", "/v1/projects/sales/uploads", `{"name":"faq","kind":"csv","text":"question,answer\nHow?,So.\n"}`); code != 200 {
		t.Fatalf("again: %d", code)
	}
	if code, body := f.operator()("POST", "/v1/projects/sales/uploads", `{"kind":"pdf","text":"x"}`); code != 400 || !strings.Contains(body, `"field":"kind"`) {
		t.Fatalf("unknown kind: %d %s", code, body)
	}
	big, _ := json.Marshal(map[string]string{"kind": "document", "text": strings.Repeat("x", MaxPaste+1)})
	if code, body := f.operator()("POST", "/v1/projects/sales/uploads", string(big)); code != 413 {
		t.Fatalf("too large: %d %s", code, body)
	}
}

func TestCrossSitePasteIsRefused(t *testing.T) {
	t.Setenv("T10_STANDALONE", "1")
	t.Setenv("AUTH_ISSUER", "")
	t.Setenv("TUNE_SESSION_KEY", "YWxvbmUtYWxvbmUtYWxvbmUtYWxvbmUtYWxvbmUtYWw=")
	f := newWorkerFixture(t, nil)
	f.root.For(curation.Scope{Tenant: admin.TenantID}).SetProjectMembers(t.Context(), "sales", nil, []string{admin.UserID})
	h := f.handler()
	login := httptest.NewRecorder()
	h.ServeHTTP(login, httptest.NewRequest("GET", "/auth/login?next=/", nil))
	post := func(origin string) int {
		req := httptest.NewRequest("POST", "/t/ten_acme/p/sales/uploads/paste", strings.NewReader(url.Values{"kind": {"csv"}, "text": {"q,a\nx,y\n"}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
		for _, c := range login.Result().Cookies() {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := post("https://evil.example"); code < 300 || len(f.kept()) != 0 {
		t.Fatalf("cross-site paste: %d, %d kept", code, len(f.kept()))
	}
	if code := post("http://example.com"); code != 303 || len(f.kept()) != 1 {
		t.Fatalf("same-site paste: %d, %d kept", code, len(f.kept()))
	}
}
