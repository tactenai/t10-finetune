package tunemodule

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/reviewapp"
)

// The overview shows what model calls cost, by job and by person, and the per-job limit.
func TestSpendingIsShown(t *testing.T) {
	f := newWorkerFixture(t, nil)
	for _, c := range []struct {
		kind, by string
		usd      float64
		fake     bool
	}{{"source.generate.brief", "usr_o", 0.25, false}, {"evaluation.run", "usr_r", 0.5, false}, {"quality.run", "usr_o", 0, false},
		{"source.generate.seeds", "usr_o", 9, true}} { // a dry run's made-up cost isn't spend
		in := map[string]any{}
		if c.fake {
			in["fake"] = true
		}
		j, err := f.p.CreateJob(t.Context(), c.kind, c.kind+c.by, in, nil, curation.Author{Name: c.by, Kind: curation.Human})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.p.JobProgress(t.Context(), j.ID, "", c.usd, ""); err != nil {
			t.Fatal(err)
		}
	}
	p := f.page("", asReviewer)
	for _, want := range []string{"Spending", "<b>$0.75</b> on model calls in the last 30 days", "$0.75 in all",
		"<td>Evaluate a run</td><td>$0.50</td>", "<td>Generate drafts from a brief</td><td>$0.25</td>", "<td>usr_r</td><td>$0.50</td>"} {
		if !contains(p, want) {
			t.Errorf("the overview lacks %q", want)
		}
	}
	if contains(p, "<td>Check quality</td>") || contains(p, "<td>Generate drafts from seed records</td>") {
		t.Error("a job that cost nothing, or a dry run, is listed")
	}
}

// Wherever a category is typed, the project's own categories are offered.
func TestCategoriesAreSuggested(t *testing.T) {
	f := newWorkerFixture(t, nil)
	cats, err := f.p.Categories(t.Context())
	if err != nil || len(cats) == 0 {
		t.Fatalf("the fixture has no categories: %v %v", cats, err)
	}
	p := f.page("/start/source.generate.brief", asOperator)
	if !contains(p, `list="suggest-category"`) || !contains(p, `<datalist id="suggest-category"><option value="`+cats[0]+`">`) {
		t.Fatalf("the brief form doesn't suggest the project's categories %v", cats)
	}
}

// With two reviewers, each sees and steps through their own share of the waiting records, can
// show everyone's, and is told of their share on the overview and the bell.
func TestReviewIsSharedOut(t *testing.T) {
	f := newWorkerFixture(t, nil)
	tenant := f.root.For(curation.Scope{Tenant: admin.TenantID})
	row, err := tenant.ProjectRow(t.Context(), "sales")
	if err != nil {
		t.Fatal(err)
	}
	reviewers := []string{"usr_r", "usr_x"}
	if err := tenant.SetProjectMembers(t.Context(), "sales", reviewers, row.Settings.Operators); err != nil {
		t.Fatal(err)
	}
	sys := curation.Author{Name: "checks", Kind: curation.System}
	mine := 0
	for _, id := range f.ids {
		if err := f.p.SetState(t.Context(), sys, id, curation.StateNeedsReview, "checked"); err != nil {
			t.Fatal(err)
		}
		if reviewapp.Assignee(id, reviewers) == "usr_r" {
			mine++
		}
	}
	all := len(f.ids)
	if mine == 0 || mine == all {
		t.Fatalf("the fixture's %d records don't split: %d for usr_r", all, mine)
	}
	q := f.page("/review/queue", asReviewer)
	if !contains(q, fmt.Sprintf("%d records", mine)) || !contains(q, fmt.Sprintf("your share of %d waiting", all)) || !contains(q, "Show everyone") {
		t.Fatalf("the queue isn't usr_r's share (%d of %d)", mine, all)
	}
	if q := f.page("/review/queue?all=1", asReviewer); !contains(q, fmt.Sprintf("%d records", all)) || !contains(q, "Show only my share") {
		t.Fatal("everyone's queue")
	}
	req := httptest.NewRequest("GET", salesPages+"/review/next", nil)
	req.Header.Set("Authorization", "Bearer "+asReviewer)
	rec := httptest.NewRecorder()
	f.handler().ServeHTTP(rec, req)
	code, loc := rec.Code, rec.Header().Get("Location")
	id := loc[strings.LastIndex(loc, "/records/")+len("/records/"):]
	if i := strings.IndexByte(id, '?'); i >= 0 {
		id = id[:i]
	}
	if code != 303 || reviewapp.Assignee(id, reviewers) != "usr_r" {
		t.Fatalf("next: %d %s", code, loc)
	}
	if p := f.page("", asReviewer); !contains(p, fmt.Sprintf("%d are in your share", mine)) {
		t.Error("the overview doesn't give the share")
	}
	_, bell := call(t, f.handler(), "GET", "/v1/notifications", asReviewer, "")
	if !contains(bell, fmt.Sprintf("%d records wait for review in sales, %d in your share", all, mine)) {
		t.Errorf("bell: %s", bell)
	}
}
