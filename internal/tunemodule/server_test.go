package tunemodule

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/curation"
)

// What every module answers is tested in t10-modkit; these test what this module adds.

var admin = module.Caller{TenantID: "ten_acme", UserID: "usr_admin", TenantAdmin: true, Permissions: []string{}}

func call(t *testing.T, h http.Handler, method, path, token, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if strings.HasPrefix(body, "{") {
		req.Header.Set("Content-Type", "application/json")
	} else if body != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	b, _ := io.ReadAll(rec.Result().Body)
	return rec.Code, string(b)
}

func TestReadyAndManifest(t *testing.T) {
	s := New(nil, nil, module.Fake{Caller: admin}, "http://127.0.0.1:38120")
	h := s.Handler()
	if code, _ := call(t, h, "GET", "/readyz", "", ""); code != 200 {
		t.Fatalf("readyz %d", code)
	}
	code, body := call(t, h, "GET", "/v1/module", "person", "")
	if code != 200 {
		t.Fatalf("module %d %s", code, body)
	}
	var m map[string]any
	json.Unmarshal([]byte(body), &m)
	if m["action_prefix"] != "tune" {
		t.Fatalf("manifest %s", body)
	}
	if code, _ := call(t, h, "GET", "/v1/module", "", ""); code != 401 {
		t.Fatalf("module without a token: %d", code)
	}
}

func TestStandaloneSeedOnce(t *testing.T) {
	root := openDB(t)
	for range 2 {
		if err := SeedStandalone(t.Context(), root); err != nil {
			t.Fatal(err)
		}
	}
	p := root.For(curation.Scope{Tenant: StandaloneTenant, Project: "sales"})
	recs, _ := p.List(t.Context(), curation.Filter{})
	queued, _ := p.List(t.Context(), curation.Filter{States: []curation.State{curation.StateNeedsReview}})
	if len(recs) != 3 || len(queued) != 1 {
		t.Fatalf("%d records, %d waiting", len(recs), len(queued))
	}
	row, _ := root.For(curation.Scope{Tenant: StandaloneTenant}).ProjectRow(t.Context(), "sales")
	if row.Settings.Reviewers[0] != StandaloneUser || row.Settings.Operators[0] != StandaloneUser {
		t.Fatalf("members %+v", row.Settings)
	}
}

// openDB is a fresh Postgres schema with the store's and the ontology's tables; the test skips
// without TEST_DATABASE_URL.
func openDB(t *testing.T) *curation.Store {
	t.Helper()
	root, _ := curation.OpenTestPostgres(t)
	if err := Migrate(t.Context(), root); err != nil {
		t.Fatal(err)
	}
	return root
}
