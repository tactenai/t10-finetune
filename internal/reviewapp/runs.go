package reviewapp

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/eval"
	"t10-finetune/internal/registry"
	"t10-finetune/internal/runs"
)

// The read-only project pages beside review: runs, registry, sales and checks. They read the
// project's folder (Server.Dir), as the CLI does in it; without one (the module embeds the
// app with its own pages for these) they aren't offered.

var plainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// validName reports whether a name from a URL can only name a file in its folder.
func validName(name string) bool { return plainName.MatchString(name) && !strings.Contains(name, "..") }

// in is a path in the project's folder.
func (s *Server) in(rel string) string { return filepath.Join(s.Dir, rel) }

// localOnly answers 404 when the app serves no project folder.
func (s *Server) localOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.Dir == "" {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}
}

// ours reports whether an artifact recorded under project belongs here: one copied from another
// project is never shown.
func (s *Server) ours(project string) bool {
	return project == "" || s.Project == "" || project == s.Project
}

type runRow struct {
	M       *runs.Manifest
	Verdict string
}

func (s *Server) runsPage(w http.ResponseWriter, r *http.Request) {
	ms, err := runs.List(s.in(artifacts.Runs.Rel()))
	if err != nil {
		s.fail(w, err)
		return
	}
	var rows []runRow
	for _, m := range ms {
		if !s.ours(m.Project) {
			continue
		}
		row := runRow{M: m}
		if res, err := eval.LoadResults(s.in(filepath.Join(artifacts.Runs.Rel(), m.RunID, "eval"))); err == nil && res.Decision != nil {
			row.Verdict = res.Decision.Verdict
		}
		rows = append(rows, row)
	}
	s.render(w, r, "runs.html", page{Title: "Runs", Data: struct{ Runs []runRow }{rows}})
}

// gateCheck is one gate rule on a results page.
type gateCheck struct {
	Status string // passed, failed, unchecked, or "" for results saved before rules had outcomes
	Text   string
}

type runDetail struct {
	M          *runs.Manifest
	Manifest   string // the manifest as JSON
	Results    *eval.Results
	Metrics    []metricRow // chat mode: test and sanity metrics
	Extraction *registry.ExtractionSummary
	Checks     []gateCheck
	Registered bool
}

type metricRow struct {
	Set, Name   string
	Base, Tuned float64
	Delta       float64
	N           int
}

func (s *Server) runPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validName(id) {
		http.NotFound(w, r)
		return
	}
	dir := s.in(artifacts.Runs.Rel())
	m, err := runs.Load(dir, id)
	if err != nil || !s.ours(m.Project) {
		http.NotFound(w, r)
		return
	}
	d := runDetail{M: m}
	b, _ := json.MarshalIndent(m, "", "  ")
	d.Manifest = string(b)
	res, err := eval.LoadResults(filepath.Join(dir, m.RunID, "eval"))
	switch {
	case err == nil:
		d.Results = res
		d.Metrics = metricRows(res)
		if res.Extraction != nil {
			d.Extraction = registry.SummarizeExtraction(res.Extraction)
		}
		d.Checks = checksOf(res.Decision)
	case !errors.Is(err, os.ErrNotExist):
		s.fail(w, err)
		return
	}
	if _, err := os.Stat(s.in(filepath.Join(artifacts.Registry.Rel(), m.RunID+".json"))); err == nil {
		d.Registered = true
	}
	s.render(w, r, "run.html", page{Title: "Run " + m.RunID, Data: d})
}

func metricRows(res *eval.Results) []metricRow {
	var out []metricRow
	for _, set := range []struct {
		name string
		m    map[string]eval.Comparison
	}{{"test", res.Test}, {"sanity", res.Sanity}} {
		var names []string
		for k := range set.m {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			c := set.m[k]
			out = append(out, metricRow{Set: set.name, Name: k, Base: c.Base, Tuned: c.Tuned, Delta: c.Delta(), N: c.N})
		}
	}
	return out
}

// checksOf is every gate rule with its outcome; results saved before rules had outcomes give
// their reasons without one.
func checksOf(d *eval.Decision) []gateCheck {
	if d == nil {
		return nil
	}
	var out []gateCheck
	if len(d.Checks) > 0 {
		for _, c := range d.Checks {
			out = append(out, gateCheck{Status: c.Status, Text: c.Text})
		}
		return out
	}
	for _, r := range d.Reasons {
		out = append(out, gateCheck{Text: r})
	}
	return out
}
