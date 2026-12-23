package reviewapp

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"t10-finetune/internal/ops"
	"t10-finetune/internal/quality"
	"t10-finetune/internal/sales"
)

// The checks pages run the CLI's checks (ft data validate, ft data gold check) and show what they
// found and what the command would print.

type validateView struct {
	Version string
	Result  *ops.ValidateResult
	Output  string
	Err     string
}

func (s *Server) validatePage(w http.ResponseWriter, r *http.Request) {
	v := r.PathValue("version")
	if !validName(v) {
		http.NotFound(w, r)
		return
	}
	var out bytes.Buffer
	res, err := ops.ValidateDataset(&ops.Env{Project: s.Project, Out: &out}, ops.ValidateInput{Root: s.datasetsDir(), Version: v})
	if res == nil && err != nil {
		http.NotFound(w, r)
		return
	}
	d := validateView{Version: res.Version, Result: res, Output: out.String()}
	if err != nil {
		d.Err = err.Error()
	}
	s.render(w, r, "validate.html", page{Title: "Validate " + res.Version, Data: d})
}

type goldFileRow struct {
	Name  string
	Items int
	Err   string
}

type goldView struct {
	Files  []goldFileRow
	File   string // the file checked, if any
	Result *ops.GoldCheckResult
	Output string
	Err    string
}

// goldDir is the project's gold files (extraction.gold in its quality settings).
func (s *Server) goldDir() string { return s.Quality.Extraction.Gold }

func (s *Server) goldPage(w http.ResponseWriter, r *http.Request) {
	if !s.hasSales() || s.goldDir() == "" {
		http.NotFound(w, r)
		return
	}
	paths, _ := filepath.Glob(filepath.Join(s.goldDir(), "*.jsonl"))
	sort.Strings(paths)
	var d goldView
	for _, p := range paths {
		row := goldFileRow{Name: filepath.Base(p)}
		if items, err := sales.LoadGold(p); err != nil {
			row.Err = err.Error()
		} else {
			row.Items = len(items)
		}
		d.Files = append(d.Files, row)
	}
	s.render(w, r, "gold.html", page{Title: "Gold files", Data: d})
}

func (s *Server) goldCheckPage(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	if !s.hasSales() || s.goldDir() == "" || !validName(name) || !strings.HasSuffix(name, ".jsonl") {
		http.NotFound(w, r)
		return
	}
	path := filepath.Join(s.goldDir(), name)
	if _, err := os.Stat(path); err != nil {
		http.NotFound(w, r)
		return
	}
	var out bytes.Buffer
	qc := s.Quality
	res, err := ops.GoldCheck(&ops.Env{Out: &out, Quality: func(string) (quality.Config, error) { return qc, nil }}, []string{path})
	d := goldView{File: name, Result: res, Output: out.String()}
	if err != nil {
		d.Err = err.Error()
		if res == nil {
			d.Output = err.Error()
		}
	}
	if res != nil {
		for i := range res.Problems {
			res.Problems[i].File = name
		}
	}
	s.render(w, r, "goldcheck.html", page{Title: "Check " + name, Data: d})
}
