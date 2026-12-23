package reviewapp

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/ops"
	"t10-finetune/internal/quality"
	"t10-finetune/internal/runs"
)

// Operator actions: POSTs under /ops/…, each through the same operation as its CLI command
// (internal/ops), so it applies the same checks and writes the same files. Every one is for
// operators only; those that can spend money also need the browser to say the request came
// from this app's own page (Sec-Fetch-Site: same-origin). Forms never take a file-system path:
// what an action writes goes where the CLI puts it by default, in the project's folder.

// opRoute is one operator action.
type opRoute struct {
	Pattern string // method and path, e.g. "POST /ops/build"
	Paid    bool   // it can spend money
	Handler http.HandlerFunc
}

func (s *Server) opRoutes() []opRoute {
	return []opRoute{
		{"POST /ops/build", false, s.opBuild},
		{"POST /ops/export", false, s.opExport},
		{"POST /ops/backup", false, s.opBackup},
		{"POST /ops/gold-export", false, s.opGoldExport},
		{"POST /ops/world", false, s.opWorld},
		{"POST /ops/recompute", false, s.opRecompute},
		{"POST /ops/register", false, s.opRegister},
		{"POST /ops/records-export", false, s.opRecordsExport},
		{"POST /ops/import", false, s.opImport},
		{"POST /start/{kind}", true, s.jobStart},
		{"POST /jobs/{id}/confirm", true, s.jobConfirm},
		{"POST /jobs/{id}/cancel", false, s.jobCancel},
	}
}

// paidOnly refuses a paid action unless the browser says the request came from this app's own
// page: a form another site posts can't spend money.
func paidOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Sec-Fetch-Site") != "same-origin" {
			refuse(w, http.StatusForbidden, "Refused: not from this app's page",
				"Actions that can spend money must be started from this app's own pages, in a browser that says so (Sec-Fetch-Site: same-origin). Nothing was started.")
			return
		}
		h(w, r)
	}
}

// registerOps adds the operator actions and their page to m.
func (s *Server) registerOps(m *http.ServeMux) {
	m.HandleFunc("GET /ops", s.localOnly(s.opsPage))
	s.registerJobs(m)
	for _, rt := range s.opRoutes() {
		h := rt.Handler
		if rt.Paid {
			h = paidOnly(h)
		}
		m.HandleFunc(rt.Pattern, s.localOnly(s.opsOnly(h)))
	}
}

// actionEnv is the environment for an operator's action: the project's store and settings,
// with every path in the project's folder, the output collected for the result page.
func (s *Server) actionEnv(r *http.Request, out *bytes.Buffer) *ops.Env {
	qc := s.Quality
	who := s.author(r)
	return &ops.Env{
		Store: s.Store, Project: s.Project, Out: out,
		RegistryDir: s.in(artifacts.Registry.Rel()),
		RunOptions:  runs.Options{RunsDir: s.in(artifacts.Runs.Rel()), DatasetRoot: s.datasetsDir(), Project: s.Project},
		Quality:     func(string) (quality.Config, error) { return qc, nil },
		Reviewer:    func() (curation.Author, error) { return who, nil },
		Client: func(role string) (*llm.Client, error) {
			return nil, errors.New("this needs the " + role + " model, which costs money: run the CLI command for it, or start it as a job")
		},
		Confirm: func(what string, _, _ float64) error {
			return errors.New(what + " costs money: run the CLI command for it, or start it as a job")
		},
	}
}

// rel shows a path in the project's folder as the project knows it.
func (s *Server) rel(p string) string {
	if r, err := filepath.Rel(s.Dir, p); err == nil && !strings.HasPrefix(r, "..") {
		return filepath.ToSlash(r)
	}
	return p
}

// link is a link on a result page.
type link struct{ Text, Href string }

type opResult struct {
	Title, Command string
	Output         string
	Err            string
	Links          []link
}

func (s *Server) result(w http.ResponseWriter, r *http.Request, res opResult, out *bytes.Buffer, err error) {
	res.Output = strings.ReplaceAll(out.String(), s.Dir+string(filepath.Separator), "")
	if err != nil {
		res.Err = strings.ReplaceAll(err.Error(), s.Dir+string(filepath.Separator), "")
	}
	s.render(w, r, "opresult.html", page{Title: res.Title, Data: res})
}

func formFloat(r *http.Request, name string, def float64) (float64, error) {
	v := strings.TrimSpace(r.FormValue(name))
	if v == "" {
		return def, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %q isn't a number", name, v)
	}
	return f, nil
}

func formInt(r *http.Request, name string, def int64) (int64, error) {
	v := strings.TrimSpace(r.FormValue(name))
	if v == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %q isn't a whole number", name, v)
	}
	return n, nil
}

func (s *Server) opBuild(w http.ResponseWriter, r *http.Request) {
	var out bytes.Buffer
	res := opResult{Title: "Build a dataset", Command: "ft data build"}
	seed, err := formInt(r, "seed", 0)
	var train, val, test float64
	if err == nil {
		train, err = formFloat(r, "train", 0.8)
	}
	if err == nil {
		val, err = formFloat(r, "val", 0.1)
	}
	if err == nil {
		test, err = formFloat(r, "test", 0.1)
	}
	if err == nil {
		var v *datasets.Version
		v, err = ops.BuildDataset(r.Context(), s.actionEnv(r, &out), ops.BuildInput{Root: s.datasetsDir(), Seed: seed, Train: train, Val: val, Test: test}, s.rel)
		if v != nil {
			res.Links = append(res.Links, link{"Dataset " + v.Manifest.Version, s.Base + "/datasets/" + v.Manifest.Version})
		}
	}
	s.result(w, r, res, &out, err)
}

func (s *Server) opExport(w http.ResponseWriter, r *http.Request) {
	var out bytes.Buffer
	version, format := r.FormValue("version"), r.FormValue("format")
	res := opResult{Title: "Export a dataset", Command: "ft data export " + version + " --format " + format}
	var err error
	if !validName(version) {
		err = errors.New("choose a dataset version")
	} else {
		var v *datasets.Version
		if v, err = datasets.Resolve(s.datasetsDir(), version); err == nil {
			// Where the CLI writes it by default, in the project's folder.
			_, err = ops.ExportDataset(s.actionEnv(r, &out), ops.ExportInput{Root: s.datasetsDir(), Version: v.Manifest.Version, Format: format,
				OutDir: s.in(filepath.Join(artifacts.Exports.Rel(), v.Manifest.Version))})
		}
	}
	s.result(w, r, res, &out, err)
}

func (s *Server) opBackup(w http.ResponseWriter, r *http.Request) {
	var out bytes.Buffer
	_, err := ops.Backup(r.Context(), s.actionEnv(r, &out), s.in(artifacts.Backups.Rel()))
	s.result(w, r, opResult{Title: "Back up the store", Command: "ft data backup"}, &out, err)
}

func (s *Server) opGoldExport(w http.ResponseWriter, r *http.Request) {
	var out bytes.Buffer
	pack := r.FormValue("pack")
	res := opResult{Title: "Export gold files", Command: "ft data gold export"}
	files, err := ops.GoldExport(r.Context(), s.actionEnv(r, &out), ops.GoldExportInput{Pack: pack}, s.rel)
	for _, f := range files {
		res.Links = append(res.Links, link{"Check " + filepath.Base(f.Path), s.Base + "/gold/" + filepath.Base(f.Path) + "/check"})
	}
	s.result(w, r, res, &out, err)
}

func (s *Server) opWorld(w http.ResponseWriter, r *http.Request) {
	var out bytes.Buffer
	in := ops.WorldInput{Pack: r.FormValue("pack"), Split: r.FormValue("split")}
	res := opResult{Title: "Generate a world", Command: "ft sales world"}
	var err error
	if in.Seed, err = formInt(r, "seed", 1); err == nil {
		res.Command = fmt.Sprintf("ft sales world --pack %s --seed %d --split %s", in.Pack, in.Seed, in.Split)
		var wr *ops.WorldResult
		if wr, err = ops.GenerateWorld(s.actionEnv(r, &out), in, s.rel); wr != nil && wr.World != nil {
			res.Links = append(res.Links, link{"World " + wr.World.ID, s.Base + "/sales/worlds/" + wr.World.ID})
		}
	}
	s.result(w, r, res, &out, err)
}

func (s *Server) opRecompute(w http.ResponseWriter, r *http.Request) {
	var out bytes.Buffer
	id := r.FormValue("run_id")
	res := opResult{Title: "Recompute an evaluation", Command: "ft eval recompute " + id}
	var err error
	if !validName(id) {
		err = errors.New("choose a run")
	} else {
		_, err = ops.Recompute(r.Context(), s.actionEnv(r, &out), ops.RecomputeInput{RunID: id})
		res.Links = append(res.Links, link{"Run " + id, s.Base + "/runs/" + id})
	}
	s.result(w, r, res, &out, err)
}

func (s *Server) opRegister(w http.ResponseWriter, r *http.Request) {
	var out bytes.Buffer
	id := r.FormValue("run_id")
	res := opResult{Title: "Add or refresh a registry record", Command: "ft registry add " + id}
	var err error
	if !validName(id) {
		err = errors.New("choose a run")
	} else if err = ops.Register(s.actionEnv(r, &out), id); err == nil {
		res.Links = append(res.Links, link{"Registry record " + id, s.Base + "/registry/" + id})
	}
	s.result(w, r, res, &out, err)
}

// opRecordsExport downloads the project's records as ft-records JSONL, for another project's
// import (its import page takes the file).
func (s *Server) opRecordsExport(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	var states []string
	for _, st := range r.Form["state"] {
		if st != "" {
			states = append(states, st)
		}
	}
	var body, out bytes.Buffer
	n, err := ops.ExportRecords(r.Context(), s.actionEnv(r, &out), states, &body)
	if err != nil {
		s.result(w, r, opResult{Title: "Export records", Command: "ft data records export"}, &out, err)
		return
	}
	name := fmt.Sprintf("%s-records-%s.jsonl", cmpOr(s.Project, "project"), time.Now().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	w.Header().Set("X-Records", strconv.Itoa(n))
	w.Write(body.Bytes())
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// opsView is what the operator page offers.
type opsView struct {
	Versions  []string
	Formats   []string
	Runs      []string
	Evaluated []string
	Packs     []string
	States    []curation.State
}

func (s *Server) opsPage(w http.ResponseWriter, r *http.Request) {
	var v opsView
	if vs, err := datasets.List(s.datasetsDir()); err == nil {
		for i := len(vs) - 1; i >= 0; i-- {
			if s.ours(vs[i].Manifest.Project) {
				v.Versions = append(v.Versions, vs[i].Manifest.Version)
			}
		}
	}
	v.Formats = datasets.Exporters()
	if ms, err := runs.List(s.in(artifacts.Runs.Rel())); err == nil {
		for _, m := range ms {
			if !s.ours(m.Project) {
				continue
			}
			v.Runs = append(v.Runs, m.RunID)
			if _, err := s.statEval(m.RunID); err == nil {
				v.Evaluated = append(v.Evaluated, m.RunID)
			}
		}
	}
	if s.hasSales() {
		if ps, err := harness.NewSalesEnv(s.Quality).Packs(); err == nil {
			for id := range ps {
				v.Packs = append(v.Packs, id)
			}
			sort.Strings(v.Packs)
		}
	}
	v.States = []curation.State{curation.StateApproved, curation.StateNeedsReview, curation.StateDraft, curation.StateNeedsChanges, curation.StateRejected}
	s.render(w, r, "ops.html", page{Title: "Operate", Data: v})
}

// statEval reports whether a run has saved evaluation outputs to recompute.
func (s *Server) statEval(runID string) (string, error) {
	p := s.in(filepath.Join(artifacts.Runs.Rel(), runID, "eval", "results.json"))
	_, err := os.Stat(p)
	return p, err
}
