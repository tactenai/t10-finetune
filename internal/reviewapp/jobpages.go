package reviewapp

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/jobs"
	"t10-finetune/internal/runs"
)

// LocalJobs is what the local app needs to start jobs: `ft review serve` runs them in the
// background (internal/jobs.LocalRunner). Nil when nothing runs them: the jobs pages then only
// list what the CLI recorded.
type LocalJobs struct {
	// Fake is serve --fake: every job runs on the offline dry-run model, so nothing costs money.
	Fake bool
	// Needs are the settings a kind's job lacks to run for real, by name (an environment
	// variable or an ft.yaml key), never a value; none when it can run. Nil: nothing missing.
	Needs func(kind string, inputs json.RawMessage) []string
}

// jobKindInfo says what a kind does, for its form and the jobs page.
type jobKindInfo struct {
	Kind, Title, Command, About string
}

var localKindInfo = []jobKindInfo{
	{"source.generate.extraction", "Generate extraction records", "ft source generate extraction", "Draft labelled utterances from a synthetic world."},
	{"source.generate.seeds", "Generate from seed records", "ft source generate seeds", "Draft variants of approved seed records."},
	{"source.generate.brief", "Generate from a brief", "ft source generate brief", "Draft records from a written brief and its topics."},
	{"source.distill", "Distill answers", "ft source distill", "Have the teacher answer imported questions that have none."},
	{"quality.run", "Score records", "ft quality run", "Run the quality checks and the judge over records waiting for review."},
	{"quality.cross-check", "Cross-check scores", "ft quality cross-check", "Score a sample with a second judge to see how far the two agree."},
	{"agent.bulk", "Agent bulk edit", "ft agent bulk start", "Have the agent propose the same kind of change across records, for review."},
	{"round.start", "Self-training round", "ft round start", "Run the agent on a task set, verify the sessions and keep the good ones as drafts."},
	{"run.submit", "Fine-tune", "ft run submit", "Export a dataset version and start a fine-tuning run with a run config."},
	{"run.resubmit", "Resubmit a run", "ft run resubmit", "Start a run again with the same config and dataset."},
	{"run.refresh", "Refresh a run", "ft run status", "Ask the provider how a run is doing."},
	{"run.cancel", "Stop a run", "ft run cancel", "Ask the provider to stop an unfinished run."},
	{"evaluation.run", "Evaluate a run", "ft eval run", "Evaluate a finished run against its base model and apply the gate."},
}

func kindInfo(kind string) (jobKindInfo, bool) {
	for _, k := range localKindInfo {
		if k.Kind == kind {
			return k, true
		}
	}
	return jobKindInfo{Kind: kind, Title: kind}, false
}

func (s *Server) jobScope() jobs.Local { return jobs.Local{Store: s.Store, Dir: s.Dir} }

// needs are what kind lacks to run as inputs say; none for a dry run, except a fine-tuning
// run's provider, which is the provider's own.
func (s *Server) needs(kind string, inputs json.RawMessage) []string {
	if s.Jobs == nil || s.Jobs.Needs == nil {
		return nil
	}
	if (s.Jobs.Fake || jobs.CommonOf(inputs).Fake) && !strings.HasPrefix(kind, "run.") {
		return nil
	}
	return s.Jobs.Needs(kind, inputs)
}

// ---- Forms ----

type formFieldView struct {
	Key, Type, Value, Default, Problem string
	Checked, Disabled                  bool
	Suggest                            []string
}

type jobFormView struct {
	Info     jobKindInfo
	Fields   []formFieldView
	Problem  string
	Needs    []string
	Fake     bool // the server forces dry runs
	Runner   bool
	Action   string // where the form posts
	Token    string // on a confirmation
	Estimate *curation.JobEstimate
	Expires  time.Time
	Job      *curation.Job
}

// formValue shows a JSON value in a form field.
func formValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return ""
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case []any:
		parts := make([]string, len(x))
		for i, p := range x {
			parts[i] = formValue(p)
		}
		return strings.Join(parts, ", ")
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// suggestions are names in the project a field may take.
func (s *Server) suggestions(key string) []string {
	var out []string
	switch key {
	case "world":
		if d := s.Quality.Extraction.Worlds; d != "" {
			ps, _ := filepath.Glob(filepath.Join(d, "*.json"))
			for _, p := range ps {
				out = append(out, strings.TrimSuffix(filepath.Base(p), ".json"))
			}
		}
	case "run_id", "from":
		if ms, err := runs.List(s.in(artifacts.Runs.Rel())); err == nil {
			for _, m := range ms {
				if s.ours(m.Project) {
					out = append(out, m.RunID)
				}
			}
		}
	case "dataset":
		if vs, err := datasets.List(s.datasetsDir()); err == nil {
			for i := len(vs) - 1; i >= 0; i-- {
				out = append(out, vs[i].Manifest.Version)
			}
		}
	case "config", "tasks":
		ps, _ := filepath.Glob(s.in("configs/*.yaml"))
		for _, p := range ps {
			out = append(out, s.rel(p))
		}
	}
	return out
}

// formView lays out kind's form with vals (a job's inputs, or what was posted).
func (s *Server) formView(kind string, k jobs.Kind[jobs.Local], vals map[string]any, problems map[string]string) jobFormView {
	info, _ := kindInfo(kind)
	v := jobFormView{Info: info, Fake: s.Jobs != nil && s.Jobs.Fake, Runner: s.Jobs != nil, Action: s.Base + "/start/" + kind}
	keys := slices.Clone(k.Fields)
	// The run's own settings first, the common ones (fake, spend limit) last.
	slices.SortStableFunc(keys, func(a, b string) int {
		ca, cb := a == "fake" || a == "spend_limit", b == "fake" || b == "spend_limit"
		switch {
		case ca == cb:
			return 0
		case ca:
			return 1
		}
		return -1
	})
	for _, key := range keys {
		f := formFieldView{Key: key, Type: k.Types[key], Value: formValue(vals[key]), Default: formValue(k.Defaults[key]), Problem: problems[key], Suggest: s.suggestions(key)}
		if f.Type == "bool" {
			f.Checked = vals[key] == true
			if key == "fake" && v.Fake {
				f.Checked, f.Disabled = true, true
			}
		}
		v.Fields = append(v.Fields, f)
	}
	raw, _ := json.Marshal(vals)
	v.Needs = s.needs(kind, raw)
	return v
}

// formInputs reads a posted form as a kind's inputs: an empty field is left out, so it takes
// its default.
func formInputs(k jobs.Kind[jobs.Local], form url.Values) (json.RawMessage, map[string]any, map[string]string) {
	vals, problems := map[string]any{}, map[string]string{}
	for _, key := range k.Fields {
		raw := strings.TrimSpace(form.Get(key))
		switch k.Types[key] {
		case "bool":
			if raw != "" && raw != "false" {
				vals[key] = true
			}
			continue
		}
		if raw == "" {
			continue
		}
		switch k.Types[key] {
		case "int":
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				problems[key] = fmt.Sprintf("%q isn't a whole number", raw)
				continue
			}
			vals[key] = float64(n)
		case "number":
			f, err := strconv.ParseFloat(raw, 64)
			if err != nil {
				problems[key] = fmt.Sprintf("%q isn't a number", raw)
				continue
			}
			vals[key] = f
		case "list":
			var items []any
			for _, p := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' }) {
				if p = strings.TrimSpace(p); p != "" {
					items = append(items, p)
				}
			}
			vals[key] = items
		default:
			vals[key] = raw
		}
	}
	b, _ := json.Marshal(vals)
	return b, vals, problems
}

// inputsOf are a job's inputs as a form shows them, without what the host fixed.
func inputsOf(j *curation.Job) map[string]any {
	m := map[string]any{}
	json.Unmarshal(j.Inputs, &m)
	delete(m, "fixed")
	return m
}

// problemOf says which field an error is about, if any.
func problemOf(err error) (field, text string) {
	var fe *jobs.FieldError
	if errors.As(err, &fe) {
		return fe.Field, fe.Err.Error()
	}
	return "", strings.TrimPrefix(err.Error(), jobs.ErrInvalidInputs.Error()+": ")
}

func (s *Server) jobFormPage(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	k, ok := jobs.LocalKinds[kind]
	if !ok {
		http.NotFound(w, r)
		return
	}
	vals := map[string]any{}
	// A link may fill fields in: /start/evaluation.run?run_id=…
	for _, key := range k.Fields {
		if v := r.URL.Query().Get(key); v != "" && k.Types[key] == "string" {
			vals[key] = v
		}
	}
	v := s.formView(kind, k, vals, nil)
	s.render(w, r, "jobform.html", page{Title: v.Info.Title, Data: v})
}

func (s *Server) jobStart(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	k, ok := jobs.LocalKinds[kind]
	if !ok {
		http.NotFound(w, r)
		return
	}
	r.ParseForm()
	in, vals, problems := formInputs(k, r.PostForm)
	again := func(code int, general string) {
		v := s.formView(kind, k, vals, problems)
		v.Problem = general
		w.WriteHeader(code)
		s.render(w, r, "jobform.html", page{Title: v.Info.Title, Data: v})
	}
	if len(problems) > 0 {
		again(http.StatusBadRequest, "")
		return
	}
	if s.Jobs == nil {
		again(http.StatusConflict, "Nothing runs jobs for this app: start it with `ft review serve` to run jobs, or run "+kindCommand(kind)+" in a terminal.")
		return
	}
	if needs := s.needs(kind, in); len(needs) > 0 {
		again(http.StatusConflict, "This can't run until these are set where the app runs: "+strings.Join(needs, ", ")+". Or tick fake for a dry run.")
		return
	}
	j, err := jobs.StartLocal(r.Context(), s.jobScope(), kind, in, s.author(r))
	if err != nil {
		if errors.Is(err, curation.ErrJobConflict) {
			again(http.StatusConflict, err.Error())
			return
		}
		if errors.Is(err, jobs.ErrInvalidInputs) {
			field, text := problemOf(err)
			if field != "" && slices.Contains(k.Fields, field) {
				problems[field] = text
				again(http.StatusBadRequest, "")
			} else {
				again(http.StatusBadRequest, text)
			}
			return
		}
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, "/jobs/"+j.ID, http.StatusSeeOther)
}

func kindCommand(kind string) string {
	info, _ := kindInfo(kind)
	if info.Command == "" {
		return "its CLI command"
	}
	return "`" + info.Command + "`"
}

// ---- The jobs list and a job's page ----

type jobsView struct {
	Jobs   []*curation.Job
	Kinds  []jobKindInfo
	Runner bool
	Fake   bool
}

func (s *Server) jobsPage(w http.ResponseWriter, r *http.Request) {
	js, err := s.Store.Jobs(r.Context(), 200)
	if err != nil {
		s.fail(w, err)
		return
	}
	v := jobsView{Jobs: js, Kinds: localKindInfo, Runner: s.Jobs != nil, Fake: s.Jobs != nil && s.Jobs.Fake}
	if !s.hasSales() {
		v.Kinds = slices.DeleteFunc(slices.Clone(v.Kinds), func(k jobKindInfo) bool { return k.Kind == "source.generate.extraction" })
	}
	s.render(w, r, "jobs.html", page{Title: "Jobs", Data: v})
}

type jobView struct {
	J        *curation.Job
	Info     jobKindInfo
	Done     bool
	Result   string
	Log      []string
	Links    []link
	Confirm  *jobFormView
	Changed  string // the job whose estimate was refused for this one's changed inputs
	Operator bool
}

func (s *Server) jobView(r *http.Request, j *curation.Job) jobView {
	info, _ := kindInfo(j.Kind)
	v := jobView{J: j, Info: info, Done: finished(j.State), Changed: r.URL.Query().Get("changed"), Operator: s.Store.CanOperate(s.author(r))}
	if !validName(v.Changed) {
		v.Changed = ""
	}
	if len(j.Result) > 0 && string(j.Result) != "null" {
		var x any
		json.Unmarshal(j.Result, &x)
		if b, _ := json.MarshalIndent(x, "", "  "); string(b) != "{}" {
			v.Result = string(b) // a job with no result yet has an empty object
		}
		if m, ok := x.(map[string]any); ok {
			if id, ok := m["run_id"].(string); ok && validName(id) {
				v.Links = append(v.Links, link{"Run " + id, s.Base + "/runs/" + id})
			}
		}
	}
	if j.State == curation.JobSucceeded && strings.HasPrefix(j.Kind, "source.") {
		v.Links = append(v.Links, link{"The new drafts", s.Base + "/records?state=draft"})
	}
	if j.Kind == "round.start" && j.State == curation.JobSucceeded {
		v.Links = append(v.Links, link{"Rounds", s.Base + "/rounds"})
	}
	if lines := strings.Split(strings.TrimRight(j.Log, "\n"), "\n"); j.Log != "" {
		if len(lines) > 60 {
			lines = lines[len(lines)-60:]
		}
		v.Log = lines
	}
	if j.State == curation.JobAwaiting {
		if k, ok := jobs.LocalKinds[j.Kind]; ok {
			var est curation.JobEstimate
			json.Unmarshal(j.Estimate, &est)
			f := s.formView(j.Kind, k, inputsOf(j), nil)
			f.Action, f.Token, f.Estimate, f.Expires, f.Job = s.Base+"/jobs/"+j.ID+"/confirm", jobs.Token(j, est), &est, est.At.Add(jobs.EstimateLife), j
			v.Confirm = &f
		}
	}
	return v
}

func finished(st curation.JobState) bool {
	switch st {
	case curation.JobQueued, curation.JobRunning, curation.JobAwaiting:
		return false
	}
	return true
}

func (s *Server) job(w http.ResponseWriter, r *http.Request) (*curation.Job, bool) {
	id := r.PathValue("id")
	if !validName(id) {
		http.NotFound(w, r)
		return nil, false
	}
	j, err := s.Store.Job(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return nil, false
	}
	return j, true
}

func (s *Server) jobPage(w http.ResponseWriter, r *http.Request) {
	j, ok := s.job(w, r)
	if !ok {
		return
	}
	v := s.jobView(r, j)
	name := "job.html"
	if r.Header.Get("HX-Request") == "true" {
		name = "jobbody.html"
	}
	s.render(w, r, name, page{Title: "Job " + j.ID, Data: v})
}

func (s *Server) jobCancel(w http.ResponseWriter, r *http.Request) {
	j, ok := s.job(w, r)
	if !ok {
		return
	}
	if err := s.Store.CancelJob(r.Context(), j.ID); err != nil && !errors.Is(err, curation.ErrNotPending) {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, "/jobs/"+j.ID, http.StatusSeeOther)
}

// jobConfirm confirms an awaiting job's estimate. Inputs changed since the estimate refuse the
// token: the old job is cancelled and a new one started with the new inputs, for a new estimate.
func (s *Server) jobConfirm(w http.ResponseWriter, r *http.Request) {
	j, ok := s.job(w, r)
	if !ok {
		return
	}
	k, ok := jobs.LocalKinds[j.Kind]
	if !ok {
		http.NotFound(w, r)
		return
	}
	r.ParseForm()
	in, _, problems := formInputs(k, r.PostForm)
	if len(problems) > 0 {
		for f, p := range problems {
			refuse(w, http.StatusBadRequest, "Not confirmed", f+": "+p+". Nothing was started.")
			return
		}
	}
	err := jobs.Confirm(r.Context(), s.Store, j.ID, r.PostForm.Get("token"), in)
	switch {
	case err == nil:
		http.Redirect(w, r, "/jobs/"+j.ID, http.StatusSeeOther)
	case errors.Is(err, jobs.ErrInputsDiffer):
		s.Store.CancelJob(r.Context(), j.ID)
		nj, err := jobs.StartLocal(r.Context(), s.jobScope(), j.Kind, in, s.author(r))
		if err != nil {
			refuse(w, http.StatusBadRequest, "The new inputs were refused", err.Error())
			return
		}
		http.Redirect(w, r, "/jobs/"+nj.ID+"?changed="+j.ID, http.StatusSeeOther)
	case errors.Is(err, jobs.ErrTokenExpired), errors.Is(err, jobs.ErrTokenWrong), errors.Is(err, curation.ErrNotPending):
		refuse(w, http.StatusConflict, "Not confirmed", err.Error()+". Nothing was started.")
	default:
		s.fail(w, err)
	}
}

// registerJobs adds the jobs pages to m; starting, confirming and cancelling are operator
// actions in the route table.
func (s *Server) registerJobs(m *http.ServeMux) {
	m.HandleFunc("GET /jobs", s.localOnly(s.jobsPage))
	m.HandleFunc("GET /start/{kind}", s.localOnly(s.jobFormPage))
	m.HandleFunc("GET /jobs/{id}", s.localOnly(s.jobPage))
}
