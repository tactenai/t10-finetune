package tunemodule

import (
	"strings"
	"testing"

	"t10-finetune/internal/curation"
)

func TestDemoDataLoadsOnce(t *testing.T) {
	f := newWorkerFixture(t, nil)
	for _, page := range []string{"/uploads", "/jobs"} {
		p := f.page(page, asOperator)
		if !strings.Contains(p, `action="`+salesPages+`/uploads/demo"`) || !strings.Contains(p, "<b>30</b>") {
			t.Fatalf("%s doesn't offer the demo data", page)
		}
		if strings.Contains(f.page(page, asReviewer), "/uploads/demo") {
			t.Fatalf("a reviewer is offered the demo data on %s", page)
		}
	}
	before := f.records()
	to, _ := f.submit("/uploads/demo", asOperator, nil)
	if !strings.Contains(to, "/jobs/") {
		t.Fatalf("went to %s", to)
	}
	f.runOne()
	if f.records() != before+30 {
		t.Fatalf("%d records added", f.records()-before)
	}
	rs, _ := f.p.List(t.Context(), curation.Filter{Origin: curation.OriginImport})
	cats := map[string]bool{}
	demo := 0
	for _, r := range rs {
		if !strings.HasPrefix(r.Provenance.SourceRef, "demo-support.jsonl:") {
			continue
		}
		demo++
		cats[r.Category] = true
		if r.State != curation.StateDraft {
			t.Fatalf("demo record %s is %s", r.ID, r.State)
		}
	}
	if demo != 30 || !cats["returns"] || len(cats) < 2 {
		t.Fatalf("%d demo records, categories %v", demo, cats)
	}
	// It says it was loaded; a second press needs the tick.
	if p := f.page("/uploads", asOperator); !strings.Contains(p, "Already loaded on") || !strings.Contains(p, "30 records added.") || !strings.Contains(p, `name="again"`) {
		t.Fatal("the offer doesn't say it was loaded")
	}
	to, _ = f.submit("/uploads/demo", asOperator, nil)
	if !strings.Contains(to, "error=") || !strings.Contains(to, "already loaded") || f.count() != 1 || f.records() != before+30 {
		t.Fatalf("second press: %s, %d jobs", to, f.count())
	}
	if to, _ := f.submit("/uploads/demo", asOperator, map[string][]string{"again": {"true"}}); !strings.Contains(to, "/jobs/") {
		t.Fatalf("with the tick: %s", to)
	}
	f.runOne()
	if f.records() != before+60 {
		t.Fatalf("%d records after loading again", f.records()-before)
	}
}

func TestBlankProjectHasNoDemoData(t *testing.T) {
	f := newWorkerFixture(t, nil)
	f.emptyProject("fresh", "blank")
	for _, page := range []string{"/uploads", "/jobs"} {
		if _, body := call(t, f.handler(), "GET", "/t/ten_acme/p/fresh"+page, asOperator, ""); strings.Contains(body, "/uploads/demo") || strings.Contains(body, "Demo data") {
			t.Fatalf("%s offers demo data", page)
		}
	}
	code, to, _ := postForm(t, f.handler(), "/t/ten_acme/p/fresh/uploads/demo", asOperator, nil)
	if code != 303 || !strings.Contains(to, "error=") {
		t.Fatalf("%d %s", code, to)
	}
}
