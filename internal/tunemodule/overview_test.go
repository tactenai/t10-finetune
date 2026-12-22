package tunemodule

import (
	"html"
	"net/http/httptest"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
)

func TestOverviewShowsStagesAndNextStep(t *testing.T) {
	f := newWorkerFixture(t, nil)
	sys := curation.Author{Name: "importer", Kind: curation.System}
	for range 19 {
		r, err := f.p.CreateRecord(t.Context(), sys, curation.NewRecord{Provenance: curation.Provenance{Origin: curation.OriginImport},
			Messages: []curation.Message{{Role: "user", Content: "Is my parcel late?"}, {Role: "assistant", Content: "It's due Friday."}}})
		if err != nil {
			t.Fatal(err)
		}
		f.p.SetState(t.Context(), sys, r.ID, curation.StateNeedsReview, "checked")
	}
	page := html.UnescapeString(f.page("", asReviewer))
	for _, want := range []string{"19 waiting", "12 approved", "Nothing yet", "19 records wait for review.", `href="` + salesPages + `/review/queue"`, "Deploy", "Not available yet"} {
		if !strings.Contains(page, want) {
			t.Errorf("the overview lacks %q", want)
		}
	}
	// Projects links the name to the overview, and every project page links back.
	if _, p := call(t, f.handler(), "GET", "/t/ten_acme/projects", asReviewer, ""); !strings.Contains(p, `<a href="`+salesPages+`">sales</a>`) {
		t.Error("Projects doesn't link to the overview")
	}
	if !strings.Contains(f.page("/jobs", asOperator), `<a href="`+salesPages+`">Overview</a>`) {
		t.Error("the project pages don't link to the overview")
	}
}

func TestOverviewSaysWhoActs(t *testing.T) {
	f := newWorkerFixture(t, nil)
	// 12 approved, no dataset: too few to judge. An operator adds data, or builds anyway.
	if p := html.UnescapeString(f.page("", asReviewer)); !strings.Contains(p, "At the default shares, 50 approved records give 5. Add data first") ||
		!strings.Contains(p, "An operator of this project does this.") || strings.Contains(p, "/start/dataset.build") || strings.Contains(p, ">Add data</a>") {
		t.Fatal("the reviewer isn't told who adds data")
	}
	if p := f.page("", asOperator); !strings.Contains(p, `<a class="button primary" href="`+salesPages+`/uploads">Add data</a>`) || !strings.Contains(p, `href="`+salesPages+`/start/dataset.build">Build anyway`) {
		t.Fatal("the operator isn't offered adding data and building anyway")
	}
	// A queued build shows under Happening now, and isn't offered again.
	j := f.start("dataset.build", map[string]any{"seed": 1})
	p := html.UnescapeString(f.page("", asOperator))
	if !strings.Contains(p, `href="`+salesPages+`/jobs/`+j.ID+`"`) || !strings.Contains(p, "Build a dataset version is queued.") || strings.Contains(p, `href="`+salesPages+`/start/dataset.build"`) {
		t.Fatalf("the queued build:\n%s", p)
	}
	// In Chinese.
	req := httptest.NewRequest("GET", salesPages, nil)
	req.Header.Set("Authorization", "Bearer "+asOperator)
	req.Header.Set("Accept-Language", "zh-CN")
	rec := httptest.NewRecorder()
	f.handler().ServeHTTP(rec, req)
	for _, want := range []string{"下一步", "阶段", "进行中", "部署", "暂不可用"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("no %q in Chinese", want)
		}
	}
	// Someone who can't see the project can't open it.
	if code, _ := call(t, f.handler(), "GET", salesPages, "person@usr_z:", ""); code < 400 {
		t.Fatalf("an outsider got %d", code)
	}
}
