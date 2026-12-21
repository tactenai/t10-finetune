package tunemodule

import (
	"net/http/httptest"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/quality"
	"t10-finetune/internal/salesreview"
)

const reviewer = "person@usr_r:tune:read,tune:review"

func TestReviewPagesInTheFrame(t *testing.T) {
	f := newFixture(t)
	base := "/t/ten_acme/p/sales/review"
	for _, page := range []string{"/queue", "/records/" + f.rec, "/proposals", "/guidelines", "/rounds", "/report", "/datasets"} {
		code, body := call(t, f.h, "GET", base+page, reviewer, "")
		if code != 200 || !strings.Contains(body, `class="ft-review"`) || !strings.Contains(body, "@scope (.ft-review)") {
			t.Errorf("%s: %d", page, code)
		}
		if strings.Contains(body, "Reviewing as") || strings.Contains(body, "<span>ft review") {
			t.Errorf("%s: the local app's own sidebar is drawn", page)
		}
	}
	// The app's links stay under the project's review path.
	if _, body := call(t, f.h, "GET", base+"/queue", reviewer, ""); !strings.Contains(body, base+"/records/"+f.rec) {
		t.Error("queue doesn't link to the record under the project's path")
	}
}

func TestReviewerApprovesFromThePage(t *testing.T) {
	f := newFixture(t)
	code, body := call(t, f.h, "POST", "/t/ten_acme/p/sales/review/records/"+f.rec+"/approve", reviewer, "reason=")
	if code != 303 && code != 302 {
		t.Fatalf("approve %d %s", code, body)
	}
	if f.state() != curation.StateApproved {
		t.Fatalf("state %s", f.state())
	}
	chs, _ := f.root.For(curation.Scope{Tenant: admin.TenantID, Project: "sales"}).StateChanges(t.Context(), f.rec)
	if a := chs[len(chs)-1].Author; a.Name != "usr_r" || a.Kind != curation.Human {
		t.Fatalf("author %+v", a)
	}
}

func TestReaderSeesButCannotChange(t *testing.T) {
	f := newFixture(t)
	viewer := "person@usr_v:tune:read"
	code, body := call(t, f.h, "GET", "/t/ten_acme/p/sales/review/queue", viewer, "")
	if code != 200 || !strings.Contains(body, "project settings") {
		t.Fatalf("viewer queue %d (no read-only notice)", code)
	}
	call(t, f.h, "POST", "/t/ten_acme/p/sales/review/records/"+f.rec+"/approve", viewer, "reason=")
	if f.state() != curation.StateNeedsReview {
		t.Fatal("a reader approved a record")
	}
	// Someone who can't see the project gets not found.
	if code, _ := call(t, f.h, "GET", "/t/ten_acme/p/sales/review/queue", "person@usr_z:", ""); code != 404 {
		t.Fatalf("stranger %d", code)
	}
}

func TestBatchAcceptedInBulk(t *testing.T) {
	f := newFixture(t)
	p := f.root.For(curation.Scope{Tenant: admin.TenantID, Project: "sales"})
	agent := curation.Author{Name: "usr_admin", Kind: curation.Agent, Via: "acc_bot"}
	b, err := p.CreateBatch(t.Context(), agent, "shorter", "m", []string{f.rec})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.CreateProposal(t.Context(), agent, curation.ProposalInput{RecordID: f.rec, BatchID: b.ID,
		Messages: []curation.Message{{Role: "user", Content: "q"}, {Role: "assistant", Content: "A."}}}); err != nil {
		t.Fatal(err)
	}
	if code, _ := call(t, f.h, "GET", "/t/ten_acme/p/sales/review/batches/"+b.ID, reviewer, ""); code != 200 {
		t.Fatalf("batch page %d", code)
	}
	if code, body := call(t, f.h, "POST", "/t/ten_acme/p/sales/review/batches/"+b.ID+"/accept-all", reviewer, ""); code >= 400 {
		t.Fatalf("accept all %d %s", code, body)
	}
	revs, _ := p.Revisions(t.Context(), f.rec)
	last := revs[len(revs)-1]
	if last.Author != agent || last.AcceptedBy != "usr_r" {
		t.Fatalf("revision %+v accepted by %q", last.Author, last.AcceptedBy)
	}
}

func TestExtractionReviewOnlyForSalesProjects(t *testing.T) {
	if salesreview.For(quality.Config{}) != nil {
		t.Fatal("extraction review without packs")
	}
	var qc quality.Config
	qc.Extraction.Packs = t.TempDir()
	if salesreview.For(qc) == nil {
		t.Fatal("no extraction review with packs")
	}
}

func TestNavigationPerRole(t *testing.T) {
	f := newFixture(t)
	keys := func(token string) string {
		_, body := call(t, f.h, "GET", "/v1/me/nav", token, "")
		var keys []string
		for _, k := range []string{"review", "projects", "datasets", "evaluations", "models", "runs", "jobs", "admin"} {
			if strings.Contains(body, `"key":"`+k+`"`) {
				keys = append(keys, k)
			}
		}
		return strings.Join(keys, ",")
	}
	if got := keys(reviewer); got != "review,projects,datasets,evaluations,models" {
		t.Errorf("reviewer: %s", got)
	}
	if got := keys("person@usr_o:tune:read,tune:operate"); got != "review,projects,datasets,evaluations,models,runs,jobs" {
		t.Errorf("operator: %s", got)
	}
	if got := keys("person"); got != "review,projects,datasets,evaluations,models,runs,jobs,admin" {
		t.Errorf("tenant admin: %s", got)
	}
	_, body := call(t, f.h, "GET", "/v1/me/nav", reviewer, "")
	if !strings.Contains(body, `"label_zh":"审核"`) || !strings.Contains(body, `"group":"daily"`) {
		t.Errorf("labels: %s", body)
	}
	_, manifest := call(t, f.h, "GET", "/v1/module", "person", "")
	for _, k := range []string{"runs", "jobs", "datasets"} {
		if !strings.Contains(manifest, `"key":"`+k+`"`) {
			t.Errorf("manifest lacks %s", k)
		}
	}
}

func TestDatasetAndRunLists(t *testing.T) {
	f := newFixture(t)
	p := f.root.For(curation.Scope{Tenant: admin.TenantID, Project: "sales"})
	p.PutArtifact(t.Context(), curation.ArtifactEntry{Kind: curation.ArtifactDataset, Key: "abc123", Summary: []byte(`{"counts":{"train":8,"val":1,"test":1}}`)})
	if code, body := call(t, f.h, "GET", "/t/ten_acme/datasets", reviewer, ""); code != 200 || !strings.Contains(body, "abc123") || !strings.Contains(body, ">8<") {
		t.Fatalf("datasets %d", code)
	}
	if code, body := call(t, f.h, "GET", "/t/ten_acme/projects", reviewer, ""); code != 200 || !strings.Contains(body, "/t/ten_acme/p/sales/review/queue") {
		t.Fatalf("projects %d", code)
	}
	if _, body := call(t, f.h, "GET", "/t/ten_acme/projects", reviewer, ""); strings.Contains(body, "admin#new-project") {
		t.Fatal("a reviewer is offered New project")
	}
	if _, body := call(t, f.h, "GET", "/t/ten_acme/projects", "person", ""); !strings.Contains(body, `href="/t/ten_acme/admin#new-project"`) {
		t.Fatal("the tenant admin isn't offered New project on Projects")
	}
}

// A page posted from another site carries the reviewer's session cookie but is refused, and
// changes nothing; the same post from the app's own page goes through.
func TestCrossSitePostRefused(t *testing.T) {
	t.Setenv("T10_STANDALONE", "1")
	t.Setenv("AUTH_ISSUER", "")
	t.Setenv("TUNE_SESSION_KEY", "YWxvbmUtYWxvbmUtYWxvbmUtYWxvbmUtYWxvbmUtYWw=")
	f := newFixture(t)
	// The standalone person is ten_acme's admin here; make them a reviewer of sales.
	f.root.For(curation.Scope{Tenant: admin.TenantID}).SetProjectMembers(t.Context(), "sales", []string{admin.UserID}, nil)
	login := httptest.NewRecorder()
	f.h.ServeHTTP(login, httptest.NewRequest("GET", "/auth/login?next=/", nil))
	cookies := login.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("no session cookie (%d)", login.Code)
	}
	post := func(origin string) int {
		req := httptest.NewRequest("POST", "/t/ten_acme/p/sales/review/records/"+f.rec+"/approve", strings.NewReader("reason="))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		f.h.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := post("https://evil.example"); code < 300 || f.state() != curation.StateNeedsReview {
		t.Fatalf("cross-site post: %d, state %s", code, f.state())
	}
	if code := post("http://example.com"); code >= 400 || f.state() != curation.StateApproved {
		t.Fatalf("same-site post: %d, state %s", code, f.state())
	}
}
