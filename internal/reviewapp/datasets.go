package reviewapp

import (
	"net/http"
	"sort"
	"strconv"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
)

// datasetRow is one version on the Datasets page.
type datasetRow struct {
	Version  string
	Created  string
	Train    int
	Val      int
	Test     int
	Excluded int
}

// datasetRecord is one record in a dataset version, with who approved it under which
// guidelines.
type datasetRecord struct {
	ID         string
	Split      string
	Category   string
	Origin     curation.Origin
	ApprovedBy string
	Guideline  int
}

type coverageRow struct {
	Category string
	Count    int
	Target   int
}

type datasetDetail struct {
	Manifest   datasets.Manifest
	Records    []datasetRecord
	Coverage   []coverageRow
	Reviewers  []countRow
	Guidelines []countRow
}

type countRow struct {
	Name string
	N    int
}

func (s *Server) datasetsDir() string {
	if s.DatasetsDir != "" {
		return s.DatasetsDir
	}
	if s.Dir != "" {
		return s.in(artifacts.Datasets.Rel())
	}
	return artifacts.Datasets.Rel()
}

func (s *Server) datasets(w http.ResponseWriter, r *http.Request) {
	vs, err := datasets.List(s.datasetsDir())
	if err != nil {
		s.fail(w, err)
		return
	}
	var rows []datasetRow
	for i := len(vs) - 1; i >= 0; i-- {
		m := vs[i].Manifest
		if m.Project != "" && s.Project != "" && m.Project != s.Project {
			continue // copied from another project: never shown here
		}
		ex := 0
		for _, n := range m.Excluded {
			ex += n
		}
		rows = append(rows, datasetRow{Version: m.Version, Created: m.CreatedAt.Local().Format("Jan 2, 2006 15:04"),
			Train: m.Counts[datasets.Train], Val: m.Counts[datasets.Val], Test: m.Counts[datasets.Test], Excluded: ex})
	}
	s.render(w, r, "datasets.html", page{Title: "Datasets", Data: struct{ Versions []datasetRow }{rows}})
}

func (s *Server) dataset(w http.ResponseWriter, r *http.Request) {
	v, err := datasets.Resolve(s.datasetsDir(), r.PathValue("version"))
	if err != nil || (v.Manifest.Project != "" && s.Project != "" && v.Manifest.Project != s.Project) {
		http.NotFound(w, r)
		return
	}
	d := datasetDetail{Manifest: v.Manifest}
	cats := map[string]int{}
	reviewers, guidelines := map[string]int{}, map[string]int{}
	for _, sp := range datasets.Splits {
		recs, err := v.Records(sp)
		if err != nil {
			s.fail(w, err)
			return
		}
		for _, rec := range recs {
			dr := datasetRecord{ID: rec.ID, Split: sp, Category: rec.Metadata.Category, Origin: rec.Metadata.Provenance.Origin}
			changes, err := s.Store.StateChanges(r.Context(), rec.ID)
			if err != nil {
				s.fail(w, err)
				return
			}
			for _, c := range changes {
				if c.To == curation.StateApproved {
					dr.ApprovedBy, dr.Guideline = c.Author.Name, c.GuidelineVersion
				}
			}
			if dr.ApprovedBy != "" {
				reviewers[dr.ApprovedBy]++
				guidelines["v"+strconv.Itoa(dr.Guideline)]++
			}
			cats[dr.Category]++
			d.Records = append(d.Records, dr)
		}
	}
	for c := range s.Quality.Coverage {
		if _, ok := cats[c]; !ok {
			cats[c] = 0
		}
	}
	for c, n := range cats {
		d.Coverage = append(d.Coverage, coverageRow{Category: c, Count: n, Target: s.Quality.Coverage[c]})
	}
	sort.Slice(d.Coverage, func(i, j int) bool { return d.Coverage[i].Category < d.Coverage[j].Category })
	d.Reviewers, d.Guidelines = sortedCounts(reviewers), sortedCounts(guidelines)
	s.render(w, r, "dataset.html", page{Title: "Dataset " + v.Manifest.Version, Data: d})
}

func sortedCounts(m map[string]int) []countRow {
	var out []countRow
	for k, n := range m {
		out = append(out, countRow{k, n})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].N > out[j].N || (out[i].N == out[j].N && out[i].Name < out[j].Name) })
	return out
}
