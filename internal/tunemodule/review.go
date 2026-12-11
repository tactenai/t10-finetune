package tunemodule

import (
	"context"
	"html/template"
	"net/http"
	"net/url"
	"path/filepath"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/quality"
	"t10-finetune/internal/salesreview"
)

type callerKey struct{}

// reviewBase is where a project's review pages are.
func reviewBase(tenant, project string) string {
	return "/t/" + url.PathEscape(tenant) + "/p/" + url.PathEscape(project) + "/review"
}

// projectQuality is a project's quality settings, from its configs/quality.yaml on the
// artifact volume (the defaults when it has none).
func (s *Server) projectQuality(tenant, project string) (quality.Config, string, error) {
	v, ok := s.Files.(artifacts.Volume)
	if !ok {
		qc, err := harness.LoadQualityConfig("", "")
		return qc, "", err
	}
	dir, err := v.ProjectDir(tenant, project)
	if err != nil {
		return quality.Config{}, "", err
	}
	qc, err := harness.LoadQualityConfig(dir, filepath.Join("configs", "quality.yaml"))
	return qc, filepath.Join(dir, artifacts.Datasets.Rel()), err
}

// reviewPages serves a project's review app (the queue, records, proposed edits, rounds,
// guidelines, the report and datasets) inside the t10 frame, as the person signed in. Someone
// who can see the project but doesn't review it reads it; the app says why they can't change it.
func (s *Server) reviewPages(w http.ResponseWriter, r *http.Request) {
	c, ok := s.personPage(w, r)
	if !ok {
		return
	}
	tenant, project := r.PathValue("tenant"), r.PathValue("project")
	if tenant != c.TenantID {
		http.NotFound(w, r)
		return
	}
	q, err := s.scoped(r.Context(), c, project)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	qc, datasets, err := s.projectQuality(tenant, project)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	base := reviewBase(tenant, project)
	h, err := s.review.For(q.Store, project, base, datasets, qc, salesreview.For(qc))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	ctx := curation.WithAuthor(r.Context(), author(c, ""))
	ctx = context.WithValue(ctx, callerKey{}, c)
	http.StripPrefix(base, h).ServeHTTP(w, r.WithContext(ctx))
}

// drawReview puts a review page in the frame.
func (s *Server) drawReview(w http.ResponseWriter, r *http.Request, title string, body template.HTML) {
	c, _ := r.Context().Value(callerKey{}).(module.Caller)
	v := s.View(r, c)
	s.Page(w, r, v, module.Page{Title: title, Section: "review", Body: body})
}
