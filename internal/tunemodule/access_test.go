package tunemodule

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/projectcfg"
)

// fixture is the module over a fresh Postgres schema with project sales in tenant ten_acme:
// usr_r reviews it, usr_o operates it, and one record waits for review.
type fixture struct {
	t    *testing.T
	root *curation.Store
	h    http.Handler
	rec  string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := openDB(t)
	ctx := t.Context()
	tenant := root.For(curation.Scope{Tenant: admin.TenantID})
	if _, err := tenant.CreateProject(ctx, curation.Author{Name: "usr_admin", Kind: curation.Human}, curation.ProjectRow{Name: "sales",
		Settings: projectcfg.Settings{Reviewers: []string{"usr_r"}, Operators: []string{"usr_o"}}}); err != nil {
		t.Fatal(err)
	}
	p := root.For(curation.Scope{Tenant: admin.TenantID, Project: "sales"})
	sys := curation.Author{Name: "importer", Kind: curation.System}
	r, err := p.CreateRecord(ctx, sys, curation.NewRecord{Messages: []curation.Message{{Role: "user", Content: "q"}, {Role: "assistant", Content: "a"}},
		Provenance: curation.Provenance{Origin: curation.OriginImport}})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.SetState(ctx, sys, r.ID, curation.StateNeedsReview, "checked"); err != nil {
		t.Fatal(err)
	}
	s := New(root, nil, module.Fake{Caller: admin}, "")
	return &fixture{t: t, root: root, h: s.Handler(), rec: r.ID}
}

func (f *fixture) state() curation.State {
	r, err := f.root.For(curation.Scope{Tenant: admin.TenantID, Project: "sales"}).Get(f.t.Context(), f.rec)
	if err != nil {
		f.t.Fatal(err)
	}
	return r.State
}

func TestRolesPerPerson(t *testing.T) {
	f := newFixture(t)
	approve := `{"to":"approved"}`
	path := "/v1/projects/sales/records/" + f.rec + "/state"
	for _, c := range []struct {
		name, token string
		info, act   int
	}{
		{"viewer", "person@usr_v:tune:read", 200, 403},
		{"reviewer of another project", "person@usr_x:tune:read,tune:review", 200, 403},
		{"listed reviewer without tune:review", "person@usr_r:tune:read", 200, 403},
		{"operator", "person@usr_o:tune:operate", 200, 403},
		{"no permission, not listed", "person@usr_z:", 404, 404},
		{"tenant admin, not listed", "person", 200, 403},
		{"no token", "", 401, 401},
	} {
		if code, body := call(t, f.h, "GET", "/v1/projects/sales", c.token, ""); code != c.info {
			t.Errorf("%s: info %d %s", c.name, code, body)
		}
		if code, body := call(t, f.h, "POST", path, c.token, approve); code != c.act {
			t.Errorf("%s: approve %d %s", c.name, code, body)
		}
		if f.state() != curation.StateNeedsReview {
			t.Fatalf("%s changed the record", c.name)
		}
	}
	// The listed reviewer holding tune:review approves; the state change is theirs.
	code, body := call(t, f.h, "POST", path, "person@usr_r:tune:read,tune:review", approve)
	if code != 200 || f.state() != curation.StateApproved {
		t.Fatalf("reviewer approve %d %s", code, body)
	}
	chs, _ := f.root.For(curation.Scope{Tenant: admin.TenantID, Project: "sales"}).StateChanges(t.Context(), f.rec)
	if last := chs[len(chs)-1]; last.Author.Name != "usr_r" || last.Author.Kind != curation.Human {
		t.Fatalf("author %+v", last.Author)
	}
	// Approving again is the wrong state.
	if code, _ := call(t, f.h, "POST", path, "person@usr_r:tune:read,tune:review", approve); code != 409 {
		t.Fatalf("approve twice %d", code)
	}
}

func TestAccessListsProjectsAndRoles(t *testing.T) {
	f := newFixture(t)
	code, body := call(t, f.h, "GET", "/v1/access", "person@usr_r:tune:read,tune:review", "")
	var a struct {
		TenantAdmin bool `json:"tenant_admin"`
		Projects    []struct {
			Name string `json:"name"`
			Roles
		} `json:"projects"`
	}
	json.Unmarshal([]byte(body), &a)
	if code != 200 || len(a.Projects) != 1 || !a.Projects[0].Review || a.Projects[0].Operate || a.TenantAdmin {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := call(t, f.h, "GET", "/v1/access", "person@usr_z:", ""); code != 200 || !json.Valid([]byte(body)) || contains(body, `"sales"`) {
		t.Fatalf("stranger sees: %d %s", code, body)
	}
	code, body = call(t, f.h, "GET", "/v1/access", "person", "")
	if code != 200 || !contains(body, `"tenant_admin":true`) {
		t.Fatalf("admin %d %s", code, body)
	}
}

func TestOtherTenantSeesNothing(t *testing.T) {
	f := newFixture(t)
	other := New(f.root, nil, module.Fake{Caller: module.Caller{TenantID: "ten_other", UserID: "usr_r", TenantAdmin: true, Permissions: []string{}}}, "").Handler()
	if code, _ := call(t, other, "GET", "/v1/projects/sales", "person", ""); code != 404 {
		t.Fatalf("other tenant: %d", code)
	}
	if code, _ := call(t, other, "POST", "/v1/projects/sales/records/"+f.rec+"/state", "person", `{"to":"approved"}`); code != 404 {
		t.Fatalf("other tenant approve: %d", code)
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

// Every person-only route refuses an agent, whatever its grant holds: people decide, agents
// work through the tools.
func TestAgentsRefusedOnPersonRoutes(t *testing.T) {
	f := newFixture(t)
	s := New(f.root, nil, module.Fake{Caller: admin}, "")
	h := s.Handler()
	if len(s.personRoutes) == 0 {
		t.Fatal("no person routes registered")
	}
	fill := strings.NewReplacer("{tenant}", admin.TenantID, "{project}", "sales", "{id}", f.rec, "{pid}", "1", "{version}", "v1", "{run}", "run_1", "{job}", "job_1", "{batch}", "b_1", "{upload}", "u1", "{name}", "x", "{kind}", "review", "{$}", "")
	for _, pattern := range s.personRoutes {
		method, path, _ := strings.Cut(pattern, " ")
		for _, tok := range []string{"agent:tune:read,tune:review,tune:operate,tune:admin", "agent-apply"} {
			code, body := call(t, h, method, fill.Replace(path), tok, `{"to":"approved","reason":"x"}`)
			if code != 401 || !strings.Contains(body, "person_token_required") {
				t.Errorf("%s with %s: %d %s", pattern, tok, code, body)
			}
		}
	}
	if f.state() != curation.StateNeedsReview {
		t.Fatal("an agent changed the record")
	}
}
