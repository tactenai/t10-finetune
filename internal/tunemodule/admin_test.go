package tunemodule

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
)

// people is a stand-in for auth-server whose tenant has these members, some of whom may have
// left (their tokens are refused, as auth-server refuses a departed member's).
type people struct {
	module.Fake
	members  []module.Member
	departed []string
}

func (p people) Members(context.Context, string) ([]module.Member, error) {
	var out []module.Member
	for _, m := range p.members {
		if !slices.Contains(p.departed, m.UserID) {
			out = append(out, m)
		}
	}
	return out, nil
}

func (p people) Person(ctx context.Context, header string) (module.Caller, error) {
	for _, d := range p.departed {
		if strings.HasPrefix(header, "Bearer person@"+d+":") {
			return module.Caller{}, module.ErrForbidden
		}
	}
	return p.Fake.Person(ctx, header)
}

var tenantPeople = []module.Member{
	{UserID: "usr_admin", Name: "Admin"}, {UserID: "usr_r", Name: "Rui", Unit: "Sales"}, {UserID: "usr_o", Name: "Ola"},
	{UserID: "acc_bot", Name: "Some agent", Kind: "agent"},
}

func TestAdminCreatesProjectFromTemplate(t *testing.T) {
	root := openDB(t)
	vol := artifacts.Volume{Root: t.TempDir()}
	h := New(root, vol, people{Fake: module.Fake{Caller: admin}, members: tenantPeople}, "").Handler()

	if code, body := call(t, h, "POST", "/v1/projects", "person@usr_r:tune:read,tune:review", `{"name":"sales","template":"sales-extractor"}`); code != 403 {
		t.Fatalf("non-admin create %d %s", code, body)
	}
	if code, body := call(t, h, "POST", "/v1/projects", "person", `{"name":"sales","template":"sales-extractor"}`); code != 201 {
		t.Fatalf("create %d %s", code, body)
	}
	if code, _ := call(t, h, "POST", "/v1/projects", "person", `{"name":"sales"}`); code != 409 {
		t.Fatalf("duplicate %d", code)
	}
	if code, _ := call(t, h, "POST", "/v1/projects", "person", `{"name":"x","template":"nope"}`); code != 400 {
		t.Fatalf("unknown template %d", code)
	}
	row, err := root.For(curation.Scope{Tenant: admin.TenantID}).ProjectRow(t.Context(), "sales")
	if err != nil || row.Template != "sales-extractor" || row.Settings.LLM.SpendLimit != 5 ||
		!slices.Equal(row.Settings.Reviewers, []string{admin.UserID}) || !slices.Equal(row.Settings.Operators, []string{admin.UserID}) {
		t.Fatalf("%+v %v", row, err)
	}
	dir, _ := vol.ProjectDir(admin.TenantID, "sales")
	if _, err := os.Stat(filepath.Join(dir, "configs", "quality.yaml")); err != nil {
		t.Fatalf("template files: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ft.yaml")); err == nil {
		t.Fatal("ft.yaml copied; the row holds the settings")
	}
}

func TestAdminChoosesMembers(t *testing.T) {
	f := newFixture(t)
	acc := people{Fake: module.Fake{Caller: admin}, members: tenantPeople}
	h := New(f.root, nil, acc, "").Handler()
	if code, body := call(t, h, "PUT", "/v1/projects/sales/members", "person", `{"reviewers":["usr_r","usr_ghost"],"operators":[]}`); code != 400 || !strings.Contains(body, "usr_ghost") {
		t.Fatalf("unknown member %d %s", code, body)
	}
	if code, _ := call(t, h, "PUT", "/v1/projects/sales/members", "person", `{"reviewers":["acc_bot"]}`); code != 400 {
		t.Fatalf("an agent's account as reviewer: %d", code)
	}
	if code, body := call(t, h, "PUT", "/v1/projects/sales/members", "person", `{"reviewers":["usr_r","usr_o"],"operators":["usr_o"]}`); code != 200 {
		t.Fatalf("set %d %s", code, body)
	}
	_, body := call(t, h, "GET", "/v1/access", "person@usr_o:tune:review,tune:operate", "")
	var a struct {
		Projects []struct {
			Name string `json:"name"`
			Roles
		} `json:"projects"`
	}
	json.Unmarshal([]byte(body), &a)
	if len(a.Projects) != 1 || !a.Projects[0].Review || !a.Projects[0].Operate {
		t.Fatalf("roles after save: %s", body)
	}
	// The members page lists people, not agents' accounts, and marks who reviews.
	code, page := call(t, h, "GET", "/t/ten_acme/p/sales/settings", "person", "")
	if code != 200 || !strings.Contains(page, "Rui") || strings.Contains(page, "Some agent") || !strings.Contains(page, `value="usr_o" checked`) {
		t.Fatalf("members page %d", code)
	}
}

func TestDepartedReviewerKeepsAuthorshipButCannotReview(t *testing.T) {
	f := newFixture(t)
	// usr_r approves while a member.
	h := New(f.root, nil, people{Fake: module.Fake{Caller: admin}, members: tenantPeople}, "").Handler()
	if code, body := call(t, h, "POST", "/v1/projects/sales/records/"+f.rec+"/state", "person@usr_r:tune:read,tune:review", `{"to":"approved"}`); code != 200 {
		t.Fatalf("approve %d %s", code, body)
	}
	// usr_r leaves the tenant.
	acc := people{Fake: module.Fake{Caller: admin}, members: tenantPeople, departed: []string{"usr_r"}}
	h = New(f.root, nil, acc, "").Handler()
	if code, _ := call(t, h, "POST", "/v1/projects/sales/records/"+f.rec+"/state", "person@usr_r:tune:read,tune:review", `{"to":"needs_changes","reason":"x"}`); code != 403 {
		t.Fatalf("departed reviewer: %d", code)
	}
	chs, _ := f.root.For(curation.Scope{Tenant: admin.TenantID, Project: "sales"}).StateChanges(t.Context(), f.rec)
	if last := chs[len(chs)-1]; last.Author.Name != "usr_r" || last.To != curation.StateApproved {
		t.Fatalf("history %+v", last)
	}
	// The members page shows them as gone; saving drops them.
	if _, page := call(t, h, "GET", "/t/ten_acme/p/sales/settings", "person", ""); !strings.Contains(page, "usr_r") || !strings.Contains(page, "left the tenant") {
		t.Fatal("departed reviewer not shown")
	}
	if code, body := call(t, h, "PUT", "/v1/projects/sales/members", "person", `{"reviewers":[],"operators":["usr_o"]}`); code != 200 {
		t.Fatalf("save %d %s", code, body)
	}
}

func TestAdminPagesAndArchive(t *testing.T) {
	root := openDB(t)
	h := New(root, nil, people{Fake: module.Fake{Caller: admin}, members: tenantPeople}, "").Handler()
	code, body := call(t, h, "POST", "/t/ten_acme/admin/projects", "person", "name=support&template=order-management")
	if code != 303 {
		t.Fatalf("create form %d %s", code, body)
	}
	if code, page := call(t, h, "GET", "/t/ten_acme/admin", "person", ""); code != 200 || !strings.Contains(page, "support") {
		t.Fatalf("admin page %d", code)
	}
	if code, page := call(t, h, "GET", "/t/ten_acme/admin", "person@usr_r:tune:read", ""); code != 200 || !strings.Contains(page, "tune:admin") || strings.Contains(page, "New project") {
		t.Fatalf("non-admin admin page %d", code)
	}
	if code, _ := call(t, h, "POST", "/t/ten_acme/p/support/settings/archive", "person", ""); code != 303 {
		t.Fatalf("archive %d", code)
	}
	if _, body := call(t, h, "GET", "/v1/access", "person", ""); strings.Contains(body, "support") {
		t.Fatalf("archived project listed: %s", body)
	}
}

func TestCreatorCanWorkInTheirProject(t *testing.T) {
	f := newWorkerFixture(t, nil)
	h := New(f.root, f.w.Files, people{Fake: module.Fake{Caller: admin}, members: tenantPeople}, "").Handler()
	if code, to, _ := postForm(t, h, "/t/ten_acme/admin/projects", "person", map[string][]string{"name": {"support"}, "template": {"blank"}}); code != 303 || !strings.Contains(to, "/p/support/settings") {
		t.Fatalf("create: %d %s", code, to)
	}
	at := "/t/ten_acme/p/support"
	// Without visiting Members: upload, start a job, approve.
	if code, _ := call(t, h, "POST", "/v1/projects/support/uploads", "person", `{"kind":"conversations","text":"User: Hi\nAssistant: Hello!\n"}`); code != 201 {
		t.Fatalf("upload: %d", code)
	}
	if code, body := call(t, h, "POST", "/v1/projects/support/jobs", "person", `{"kind":"quality.run","inputs":{"no_judge":true}}`); code != 202 {
		t.Fatalf("job: %d %s", code, body)
	}
	p := f.root.For(curation.Scope{Tenant: admin.TenantID, Project: "support"})
	sys := curation.Author{Name: "importer", Kind: curation.System}
	r, err := p.CreateRecord(t.Context(), sys, curation.NewRecord{Provenance: curation.Provenance{Origin: curation.OriginImport},
		Messages: []curation.Message{{Role: "user", Content: "Where is my order?"}, {Role: "assistant", Content: "It ships Friday."}}})
	if err != nil {
		t.Fatal(err)
	}
	p.SetState(t.Context(), sys, r.ID, curation.StateNeedsReview, "checked")
	call(t, h, "POST", at+"/review/records/"+r.ID+"/approve", "person", "reason=")
	if got, _ := p.Get(t.Context(), r.ID); got.State != curation.StateApproved {
		t.Fatalf("approve: %s", got.State)
	}
	// Members lists them, and they can leave.
	if _, page := call(t, h, "GET", at+"/settings", "person", ""); !strings.Contains(page, `name="reviewer" value="usr_admin" checked`) || !strings.Contains(page, `name="operator" value="usr_admin" checked`) {
		t.Fatal("Members doesn't list the creator")
	}
	if code, body := call(t, h, "PUT", "/v1/projects/support/members", "person", `{"reviewers":["usr_r"],"operators":["usr_o"]}`); code != 200 {
		t.Fatalf("leave: %d %s", code, body)
	}
	if code, _ := call(t, h, "POST", "/v1/projects/support/uploads", "person", `{"kind":"csv","text":"q,a\nx,y\n"}`); code != 403 {
		t.Fatalf("after leaving, upload: %d", code)
	}
}

func TestBlankProjectTrainsAndEvaluates(t *testing.T) {
	f := newWorkerFixture(t, nil)
	f.emptyProject("fresh", "blank")
	p := f.root.For(curation.Scope{Tenant: admin.TenantID, Project: "fresh"})
	p.SetReviewers([]string{"usr_r"})
	sys, rev := curation.Author{Name: "importer", Kind: curation.System}, curation.Author{Name: "usr_r", Kind: curation.Human}
	for i := range 40 {
		r, err := p.CreateRecord(t.Context(), sys, curation.NewRecord{Provenance: curation.Provenance{Origin: curation.OriginImport},
			Messages: []curation.Message{{Role: "user", Content: fmt.Sprintf("Where is order %d?", 3000+i)}, {Role: "assistant", Content: fmt.Sprintf("Order %d ships on Friday.", 3000+i)}}})
		if err != nil {
			t.Fatal(err)
		}
		p.SetState(t.Context(), sys, r.ID, curation.StateNeedsReview, "checked")
		if err := p.SetState(t.Context(), rev, r.ID, curation.StateApproved, ""); err != nil {
			t.Fatal(err)
		}
	}
	start := func(kind string, in map[string]any) *curation.Job {
		t.Helper()
		j, err := p.CreateJob(t.Context(), kind, kind, in, nil, curation.Author{Name: "usr_o", Kind: curation.Human})
		if err != nil {
			t.Fatal(err)
		}
		f.runOne()
		if got, _ := p.Job(t.Context(), j.ID); got.State == curation.JobAwaiting {
			var est curation.JobEstimate
			json.Unmarshal(got.Estimate, &est)
			if err := p.ConfirmJob(t.Context(), j.ID, est); err != nil {
				t.Fatal(err)
			}
			f.runOne()
		}
		got, _ := p.Job(t.Context(), j.ID)
		return got
	}
	if j := start("dataset.build", map[string]any{"seed": 1, "train": 0.6, "val": 0.1, "test": 0.3}); j.State != curation.JobSucceeded {
		t.Fatalf("build: %s %s", j.State, j.Error)
	}
	_, page := call(t, f.handler(), "GET", "/t/ten_acme/p/fresh/start/run.submit", asOperator, "")
	if !strings.Contains(page, `value="example-fake"`) {
		t.Fatal("the fine-tuning form doesn't offer example-fake")
	}
	j := start("run.submit", map[string]any{"settings": "example-fake"})
	for range 6 {
		f.w.RefreshRuns(t.Context())
	}
	var res struct {
		RunID string `json:"run_id"`
	}
	json.Unmarshal(j.Result, &res)
	if res.RunID == "" {
		t.Fatalf("run: %s %s", j.State, j.Error)
	}
	if e := start("evaluation.run", map[string]any{"run_id": res.RunID, "fake": true}); e.State != curation.JobSucceeded {
		t.Fatalf("evaluation: %s %s", e.State, e.Error)
	}
}

// Pages name people; someone the member list doesn't know, or every one when the list can't be
// read, shows as their user ID.
func TestWhoIs(t *testing.T) {
	s := New(openDB(t), artifacts.Volume{Root: t.TempDir()}, people{Fake: module.Fake{Caller: admin}, members: tenantPeople}, "")
	who := s.whoIs(t.Context(), admin.TenantID)
	if who("usr_o") != "Ola" || who("usr_gone") != "usr_gone" {
		t.Fatalf("%q %q", who("usr_o"), who("usr_gone"))
	}
	s = New(openDB(t), artifacts.Volume{Root: t.TempDir()}, module.Fake{Caller: admin}, "")
	if got := s.whoIs(t.Context(), admin.TenantID)("usr_o"); got != "usr_o" {
		t.Fatal(got)
	}
}
