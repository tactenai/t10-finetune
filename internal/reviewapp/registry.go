package reviewapp

import (
	"net/http"
	"path/filepath"
	"sort"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/eval"
	"t10-finetune/internal/registry"
)

type registryList struct {
	Title, Intro string
	Records      []*registry.Record
	Empty        string
}

func (s *Server) registryDir() string { return s.in(artifacts.Registry.Rel()) }

// registryRecords are the project's registry records, filtered by keep.
func (s *Server) registryRecords(all []*registry.Record, err error) ([]*registry.Record, error) {
	if err != nil {
		return nil, err
	}
	var out []*registry.Record
	for _, r := range all {
		if s.ours(r.Project) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (s *Server) registryPage(w http.ResponseWriter, r *http.Request) {
	recs, err := s.registryRecords(registry.All(s.registryDir()))
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, r, "registry.html", page{Title: "Registry", Data: registryList{Title: "Registry", Records: recs,
		Intro: "Every registered run, newest first, with its gate decision. Same list as the files in registry/.",
		Empty: "No registered runs yet: ft eval run registers a run when it evaluates it."}})
}

func (s *Server) promotedPage(w http.ResponseWriter, r *http.Request) {
	recs, err := s.registryRecords(registry.Promoted(s.registryDir()))
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, r, "registry.html", page{Title: "Promoted models", Data: registryList{Title: "Promoted models", Records: recs,
		Intro: "Runs the gate promoted, newest first. Same list as ft registry promoted.",
		Empty: "No run has been promoted yet."}})
}

func (s *Server) datasetRunsPage(w http.ResponseWriter, r *http.Request) {
	v := r.PathValue("version")
	if !validName(v) {
		http.NotFound(w, r)
		return
	}
	recs, err := s.registryRecords(registry.ForDataset(s.registryDir(), v))
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, r, "registry.html", page{Title: "Runs on " + v, Data: registryList{Title: "Runs trained on " + v, Records: recs,
		Intro: "Registered runs that trained on this dataset version. Same list as ft registry for-dataset.",
		Empty: "No registered run trained on this dataset version."}})
}

type lineageView struct {
	R          *registry.Record
	Lineage    *registry.Lineage
	Problem    string // why the lineage couldn't be traced
	Approvers  []countRow
	Splits     []countRow
	Shown      []registry.TrainingRecord // the first records, linked
	More       int
	Extraction *registry.ExtractionSummary
	Checks     []gateCheck
}

func (s *Server) registryRecordPage(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("run")
	if !validName(ref) {
		http.NotFound(w, r)
		return
	}
	rec, err := registry.Find(s.registryDir(), ref)
	if err != nil || !s.ours(rec.Project) {
		http.NotFound(w, r)
		return
	}
	v := lineageView{R: rec, Extraction: rec.Extraction}
	// The run's own results say which rules passed; the record keeps only the reasons.
	if res, err := eval.LoadResults(s.in(filepath.Join(artifacts.Runs.Rel(), rec.RunID, "eval"))); err == nil && res.Decision != nil && res.Decision.Verdict == rec.Decision {
		v.Checks = checksOf(res.Decision)
	} else {
		for _, reason := range rec.Reasons {
			v.Checks = append(v.Checks, gateCheck{Text: reason})
		}
	}
	l, err := registry.TraceLineage(r.Context(), s.registryDir(), s.datasetsDir(), s.Store, rec.RunID)
	if err != nil {
		v.Problem = err.Error()
	} else {
		v.Lineage = l
		approvers, splits := map[string]int{}, map[string]int{}
		for _, tr := range l.Records {
			if tr.ApprovedBy != "" {
				approvers[tr.ApprovedBy]++
			}
			splits[tr.Split]++
		}
		v.Approvers, v.Splits = sortedCounts(approvers), sortedCounts(splits)
		sort.SliceStable(v.Splits, func(i, j int) bool { return v.Splits[i].Name > v.Splits[j].Name }) // train, then val
		v.Shown = l.Records
		if len(v.Shown) > 200 {
			v.Shown, v.More = v.Shown[:200], len(l.Records)-200
		}
	}
	s.render(w, r, "registryrec.html", page{Title: "Model " + rec.RunID, Data: v})
}
