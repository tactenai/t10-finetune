package reviewapp

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"sort"
	"strings"
	"time"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/quality"
)

// Hub serves several projects' review apps from one address: each project's Server under
// /p/<name>/, and a home page at / listing the projects with their queues.
type Hub struct {
	Reviewer curation.Author
	servers  map[string]*Server
	names    []string
	tmpl     *template.Template
	mux      *http.ServeMux
	now      func() time.Time
}

// NewHub mounts each project's Server (keyed by project name) under /p/<name>.
func NewHub(reviewer curation.Author, servers map[string]*Server) (*Hub, error) {
	if len(servers) == 0 {
		return nil, errors.New("no projects to serve")
	}
	t, err := template.New("").Funcs(funcs).ParseFS(templateFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	h := &Hub{Reviewer: reviewer, servers: servers, tmpl: t, mux: http.NewServeMux(), now: time.Now}
	for n := range servers {
		h.names = append(h.names, n)
	}
	sort.Strings(h.names)
	for _, n := range h.names {
		s := servers[n]
		s.Project, s.Projects = n, h.names
		s.SetBase("/p/" + n)
		h.mux.Handle("/p/"+n+"/", http.StripPrefix("/p/"+n, s))
		h.mux.Handle("GET /p/"+n, http.RedirectHandler("/p/"+n+"/", http.StatusFound))
	}
	static, _ := fs.Sub(staticFS, "static")
	h.mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.FS(static))))
	h.mux.HandleFunc("GET /{$}", h.home)
	return h, nil
}

// ServeHTTP implements http.Handler.
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Frame-Options", "DENY")
	h.mux.ServeHTTP(w, r)
}

// HomeProject is one project on the home page.
type HomeProject struct {
	Name          string
	CanReview     bool
	Reviewers     []string
	Pending       int
	Flagged       int
	ApprovedWeek  int
	CoverageGaps  []string // "returns 12/50"
	CoverageTotal int      // categories with a target
}

func (h *Hub) home(w http.ResponseWriter, r *http.Request) {
	var mine, others []HomeProject
	for _, n := range h.names {
		hp, err := ProjectSummary(r.Context(), h.servers[n], h.now())
		if err != nil {
			http.Error(w, fmt.Sprintf("%s: %v", n, err), http.StatusInternalServerError)
			return
		}
		if hp.CanReview {
			mine = append(mine, hp)
		} else {
			others = append(others, hp)
		}
	}
	// A reviewer who reviews only one project goes straight to it.
	if len(mine) == 1 && r.URL.Query().Get("all") == "" {
		http.Redirect(w, r, "/p/"+mine[0].Name+"/queue", http.StatusFound)
		return
	}
	p := page{Title: "Projects", Reviewer: h.Reviewer.Name, Home: true, Projects: h.names, Counts: map[string]int{},
		Data: struct{ Mine, Others []HomeProject }{mine, others}}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := h.tmpl.ExecuteTemplate(w, "home.html", p); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// ProjectSummary is what the home page shows for one project.
func ProjectSummary(ctx context.Context, s *Server, now time.Time) (HomeProject, error) {
	hp := HomeProject{Name: s.Project, CanReview: s.Store.CanReview(s.authorCtx(ctx)), Reviewers: s.Store.Reviewers()}
	counts, err := s.Store.StateCounts(ctx)
	if err != nil {
		return hp, err
	}
	hp.Pending = counts[curation.StateNeedsReview]
	db := s.Store.DB()
	if err := db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT g.record_id) FROM signals g JOIN records r ON @scope(r) AND r.id = g.record_id
		WHERE @scope(g) AND r.state <> 'rejected' AND ((g.kind IN ('rule', 'duplicate') AND g.restored = 0) OR g.kind = 'contaminated')`).Scan(&hp.Flagged); err != nil {
		return hp, err
	}
	since := now.UTC().AddDate(0, 0, -7).Format(time.RFC3339Nano)
	if err := db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT record_id) FROM state_changes WHERE @scope AND to_state = 'approved' AND created_at >= ?`, since).Scan(&hp.ApprovedWeek); err != nil {
		return hp, err
	}
	rep, err := quality.BuildReport(ctx, s.Store, s.Quality)
	if err != nil {
		return hp, err
	}
	for _, c := range rep.Coverage {
		if c.Target > 0 {
			hp.CoverageTotal++
			if c.Approved < c.Target {
				hp.CoverageGaps = append(hp.CoverageGaps, fmt.Sprintf("%s %d/%d", c.Category, c.Approved, c.Target))
			}
		}
	}
	return hp, nil
}

func init() {
	funcs["join"] = strings.Join
}
