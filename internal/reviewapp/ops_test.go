package reviewapp

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestOpsOnly: felix reviews sales but isn't an operator, so an ops route answers 403 with
// the ft.yaml hint and the action doesn't run; listed in operators, he gets through. Page
// data says whether to show operator buttons.
func TestOpsOnly(t *testing.T) {
	f := newHubFixture(t, "felix", map[string][]string{"sales": {"felix"}})
	srv := f.srvs["sales"]
	ran := 0
	h := srv.opsOnly(func(w http.ResponseWriter, r *http.Request) { ran++; w.Write([]byte("built")) })
	if _, err := srv.tmpl.New("optest").Parse(`{{define "optest.html"}}{{if .Operator}}<button>Build dataset</button>{{end}}{{end}}`); err != nil {
		t.Fatal(err)
	}
	call := func() (*httptest.ResponseRecorder, string) {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest("POST", "/ops/build", nil))
		pg := httptest.NewRecorder()
		srv.render(pg, httptest.NewRequest("GET", "/datasets", nil), "optest.html", page{Title: "t"})
		return rec, pg.Body.String()
	}
	rec, page := call()
	if rec.Code != 403 || ran != 0 || !strings.Contains(rec.Body.String(), "ft.yaml") || !strings.Contains(rec.Body.String(), "operators: none yet") {
		t.Fatalf("%d %d %s", rec.Code, ran, rec.Body.String())
	}
	if strings.Contains(page, "Build dataset") {
		t.Fatalf("operator button shown to a reviewer: %s", page)
	}
	f.stores["sales"].SetOperators([]string{"ana"})
	if rec, _ := call(); rec.Code != 403 || !strings.Contains(rec.Body.String(), "operators: ana") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	f.stores["sales"].SetOperators([]string{"ana", "felix"})
	rec, page = call()
	if rec.Code != 200 || ran != 1 || rec.Body.String() != "built" {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(page, "Build dataset") {
		t.Fatalf("no operator button for an operator: %s", page)
	}
}
