package tunemodule

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/xiant10/t10-modkit/httpjson"
	"github.com/xiant10/t10-modkit/module"
	o "github.com/xiant10/t10-modkit/ontology"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
)

// EstimateLife is how long an estimate may be confirmed.
const EstimateLife = 15 * time.Minute

// jobLocks say what a kind may not run beside, in one project.
var jobLocks = map[string]string{
	"source.import": "import", "source.generate.seeds": "generate", "source.generate.docs": "generate", "source.generate.brief": "generate", "source.distill": "generate",
	"quality.run": "quality", "dataset.build": "dataset", "evaluation.run": "eval",
}

// tokenKey signs estimate tokens: the module's session key, or a key of this process.
var tokenKey = func() []byte {
	if k, err := base64.StdEncoding.DecodeString(os.Getenv("TUNE_SESSION_KEY")); err == nil && len(k) >= 16 {
		return k
	}
	k := make([]byte, 32)
	rand.Read(k)
	return k
}()

// estimateToken binds a confirmation to the job, its inputs and its estimate.
func estimateToken(j *curation.Job, est curation.JobEstimate) string {
	sum := sha256.Sum256(j.Inputs)
	m := hmac.New(sha256.New, tokenKey)
	fmt.Fprintf(m, "%s|%x|%.6f|%s", j.ID, sum, est.USD, est.At.UTC().Format(time.RFC3339Nano))
	return hex.EncodeToString(m.Sum(nil))
}

var (
	errTokenExpired = errors.New("the estimate expired; start the job again for a new one")
	errTokenWrong   = errors.New("this confirmation isn't for this job's current estimate")
	errInputsDiffer = errors.New("the inputs changed since the estimate; start the job again for a new estimate")
)

// startJob queues a job in a project for an operator.
func (s *Server) startJob(ctx context.Context, q *Req, kind string, inputs json.RawMessage) (*curation.Job, error) {
	k, ok := JobKinds[kind]
	if !ok {
		return nil, fmt.Errorf("%w: unknown job kind %q", errBadRequest, kind)
	}
	if len(inputs) == 0 {
		inputs = json.RawMessage(`{}`)
	}
	sc, err := s.jobScope(q)
	if err != nil {
		return nil, err
	}
	if err := k.check(ctx, sc, inputs); err != nil {
		return nil, err
	}
	if k.fix != nil {
		if inputs, err = k.fix(sc, inputs); err != nil {
			return nil, err
		}
	}
	return q.Store.CreateJob(ctx, kind, lockFor(kind, inputs), inputs, map[string]any{}, q.Author)
}

// jobScope is the request's project, to check a job's inputs against.
func (s *Server) jobScope(q *Req) (jobScope, error) {
	vol, ok := s.Files.(artifacts.Volume)
	if !ok {
		return jobScope{}, errors.New("this needs the artifact volume")
	}
	dir, err := vol.ProjectDir(q.Caller.TenantID, q.Project.Name)
	return jobScope{Store: q.Store, Settings: q.Project.Settings, Dir: dir}, err
}

// confirmJob queues an awaiting job again once its token and inputs match.
func confirmJob(ctx context.Context, st *curation.Store, id, token string, inputs json.RawMessage) error {
	j, err := st.Job(ctx, id)
	if err != nil {
		return err
	}
	if j.State != curation.JobAwaiting {
		return fmt.Errorf("job %s is %s: %w", id, j.State, curation.ErrNotPending)
	}
	var est curation.JobEstimate
	json.Unmarshal(j.Estimate, &est)
	if len(inputs) > 0 {
		// The person sends back what they gave, with or without what the job fixed.
		given, err := withKey(j.Inputs, "fixed", nil)
		if err != nil {
			return err
		}
		if !sameJSONObject(inputs, j.Inputs) && !sameJSONObject(inputs, given) {
			return errInputsDiffer
		}
	}
	if time.Since(est.At) > EstimateLife {
		return errTokenExpired
	}
	if !hmac.Equal([]byte(token), []byte(estimateToken(j, est))) {
		return errTokenWrong
	}
	return st.ConfirmJob(ctx, id, est) // single-use: the job leaves awaiting
}

func sameJSONObject(a, b json.RawMessage) bool {
	var x, y any
	json.Unmarshal(a, &x)
	json.Unmarshal(b, &y)
	xa, _ := json.Marshal(x)
	ya, _ := json.Marshal(y)
	return string(xa) == string(ya)
}

func jobError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, curation.ErrJobConflict):
		httpjson.Error(w, http.StatusConflict, "job_conflict", err.Error())
	case errors.Is(err, errTokenExpired), errors.Is(err, errTokenWrong), errors.Is(err, errInputsDiffer):
		httpjson.Error(w, http.StatusConflict, "estimate_changed", err.Error())
	case errors.Is(err, errInvalidInputs):
		body := map[string]string{"error": "invalid_params", "message": err.Error()}
		if fe := (*fieldError)(nil); errors.As(err, &fe) {
			body["field"] = fe.field // the input the problem is with
		}
		httpjson.Write(w, http.StatusBadRequest, body)
	default:
		adminError(w, err)
	}
}

// jobView is a job as the API shows it: the estimate's token only to operators, only while it
// waits.
func jobView(j *curation.Job, operator bool) map[string]any {
	var est curation.JobEstimate
	json.Unmarshal(j.Estimate, &est)
	v := map[string]any{"id": j.ID, "kind": j.Kind, "state": j.State, "started_by": j.StartedBy, "progress": j.Progress,
		"cost_usd": j.CostUSD, "error": j.Error, "inputs": j.Inputs, "result": j.Result, "created_at": j.CreatedAt,
		"finished_at": j.FinishedAt, "cancel_requested": j.CancelRequested, "after": j.After}
	if j.State == curation.JobAwaiting {
		v["estimate"] = est
		if operator {
			v["confirm_token"] = estimateToken(j, est)
			v["confirm_by"] = est.At.Add(EstimateLife)
		}
	}
	return v
}

// ---- API ----

func (s *Server) apiStartJob(w http.ResponseWriter, r *http.Request) {
	q, ok := s.project(w, r, NeedOperate)
	if !ok {
		return
	}
	var in struct {
		Kind   string          `json:"kind"`
		Inputs json.RawMessage `json:"inputs"`
	}
	if !httpjson.Decode(w, r, &in) {
		return
	}
	j, err := s.startJob(r.Context(), q, in.Kind, in.Inputs)
	if err != nil {
		jobError(w, err)
		return
	}
	module.Reply(w, http.StatusAccepted, jobView(j, true))
}

func (s *Server) apiJobs(w http.ResponseWriter, r *http.Request) {
	q, ok := s.project(w, r, NeedSee)
	if !ok {
		return
	}
	js, err := q.Store.Jobs(r.Context(), 100)
	if err != nil {
		storeError(w, err)
		return
	}
	out := []map[string]any{}
	for _, j := range js {
		v := jobView(j, q.Roles.Operate)
		delete(v, "inputs")
		out = append(out, v)
	}
	module.Reply(w, 200, map[string]any{"jobs": out})
}

func (s *Server) apiJob(w http.ResponseWriter, r *http.Request) {
	q, ok := s.project(w, r, NeedSee)
	if !ok {
		return
	}
	j, err := q.Store.Job(r.Context(), r.PathValue("job"))
	if err != nil {
		storeError(w, err)
		return
	}
	v := jobView(j, q.Roles.Operate)
	v["log"] = j.Log
	module.Reply(w, 200, v)
}

func (s *Server) apiConfirmJob(w http.ResponseWriter, r *http.Request) {
	q, ok := s.project(w, r, NeedOperate)
	if !ok {
		return
	}
	var in struct {
		Token  string          `json:"token"`
		Inputs json.RawMessage `json:"inputs"`
	}
	if !httpjson.Decode(w, r, &in) {
		return
	}
	if err := confirmJob(r.Context(), q.Store, r.PathValue("job"), in.Token, in.Inputs); err != nil {
		jobError(w, err)
		return
	}
	module.Reply(w, http.StatusAccepted, map[string]any{"queued": r.PathValue("job")})
}

func (s *Server) apiCancelJob(w http.ResponseWriter, r *http.Request) {
	q, ok := s.project(w, r, NeedOperate)
	if !ok {
		return
	}
	if err := q.Store.CancelJob(r.Context(), r.PathValue("job")); err != nil {
		storeError(w, err)
		return
	}
	module.Reply(w, http.StatusAccepted, map[string]any{"cancelling": r.PathValue("job")})
}

// ---- The ontology's job actions ----

// startJobAction queues the job behind a build, run or evaluation action, for an operator.
// key is the dataset version or run the person acted on ("" for a project's action).
func (s *Server) startJobAction(ctx context.Context, c module.Caller, project, action, key string, in o.Input) error {
	q, err := s.scoped(ctx, c, project)
	if err != nil {
		return err
	}
	inputs := map[string]any{}
	switch action {
	case "run.submit":
		inputs["settings"], inputs["dataset"] = settingsOf(strOf(in.Params["config"])), key
	case "run.cancel", "evaluation.run":
		inputs["run_id"] = key
	}
	b, _ := json.Marshal(inputs)
	_, err = s.startJob(ctx, q, action, b)
	if errors.Is(err, curation.ErrJobConflict) {
		return o.Fail(409, "job_conflict", err.Error())
	}
	if errors.Is(err, errInvalidInputs) {
		return o.Fail(400, "invalid_params", err.Error())
	}
	if errors.Is(err, curation.ErrNotFound) { // such as run settings the project doesn't have
		return o.Fail(404, "not_found", err.Error())
	}
	return err
}

// ---- Pages ----

var jobsBody = template.Must(template.New("jobs").Parse(`
{{.Links}}
{{if .Operator}}<div class="card"><h2>{{.V.T "Start a job" "启动作业"}}</h2>
<table class="rows">{{range .Start}}<tr><td>{{if .Unavailable}}{{.Title}}{{else}}<a href="{{$.Base}}/start/{{.Kind}}">{{.Title}}</a>{{end}}</td>
<td class="mut">{{if .Unavailable}}{{.Unavailable}}{{else}}{{.About}}{{end}}</td></tr>{{end}}</table>
<p class="mut">{{.V.T "Paid jobs first work out what they will cost; you confirm the estimate before anything is spent." "付费作业会先估算费用，你确认后才会开始花费。"}}</p></div>{{end}}
{{.Demo}}
<div class="card"><h2>{{.V.T "Jobs" "作业"}}</h2>
{{if .Jobs}}<table class="rows"><tr><th>{{.V.T "Job" "作业"}}</th><th>{{.V.T "Kind" "类型"}}</th><th>{{.V.T "State" "状态"}}</th><th>{{.V.T "Progress" "进度"}}</th><th>{{.V.T "Cost" "费用"}}</th><th></th></tr>
{{range .Jobs}}<tr><td class="nowrap"><a href="{{$.Base}}/jobs/{{.ID}}">{{.ID}}</a></td><td>{{.Title}}</td><td>{{.State}}</td><td class="mut">{{.Progress}}</td><td>${{printf "%.4f" .CostUSD}}</td><td class="mut">{{with .After}}{{$.V.T "queued after" "排在之后："}} <a href="{{$.Base}}/jobs/{{.}}">{{.}}</a>{{end}}</td></tr>{{end}}</table>
{{else}}<p class="mut">{{.V.T "No jobs yet." "还没有作业。"}}</p>{{end}}</div>`))

var jobBody = template.Must(template.New("job").Parse(`{{.Links}}
<div class="card">
<h2>{{.Title}} · {{.State}} <span class="mut">({{.J.Kind}})</span></h2>
<p>{{.V.T "Started by" "启动人"}} {{call .Who .J.StartedBy}} · ${{printf "%.4f" .J.CostUSD}}{{if .J.Error}} · <b>{{.J.Error}}</b>{{end}}</p>
{{with .Made}}<p><a class="button primary" href="{{.Href}}">{{.Label}}</a></p>{{end}}
{{range .Next}}<p>{{$.V.T "The module queued next:" "模块随后排队："}} <a href="{{$.Base}}/jobs/{{.ID}}">{{.Title}}</a> · {{.State}}</p>{{end}}
{{with .J.After}}<p class="mut">{{$.V.T "Queued by the module after job" "由模块在此作业之后排队："}} <a href="{{$.Base}}/jobs/{{.}}">{{.}}</a>{{$.V.T ", on behalf of whoever started that one." "，代表该作业的启动人。"}}</p>{{end}}
{{if .Estimate}}<div class="notice"><p>{{.V.T "Estimate" "估算"}}: <b>${{printf "%.4f" .Estimate.USD}}</b> — {{.Estimate.What}}{{if .Estimate.LimitUSD}} ({{.V.T "spend limit" "花费上限"}} ${{printf "%.2f" .Estimate.LimitUSD}}){{end}}</p>
{{if .Expired}}<p>{{.V.T "This estimate expired. Cancel this job and start it again for a new one." "估算已过期。请取消此作业并重新启动，以获得新的估算。"}}</p>{{end}}
{{if .Token}}<form method="post" action="{{.Base}}/jobs/{{.J.ID}}/confirm"><input type="hidden" name="token" value="{{.Token}}">
<button class="btn primary">{{.V.T "Confirm and run" "确认并运行"}}</button></form>{{end}}</div>{{end}}
{{if and .Operator (or (eq (print .J.State) "queued") (eq (print .J.State) "running") (eq (print .J.State) "awaiting_confirmation"))}}
<form method="post" action="{{.Base}}/jobs/{{.J.ID}}/cancel"><button class="btn">{{.V.T "Cancel" "取消"}}</button></form>{{end}}
<pre class="log">{{.J.Log}}</pre></div>`))

// jobLine is a job as the pages list it: its title and state in the viewer's language.
type jobLine struct {
	*curation.Job
	Title, State string
}

func lineOf(v module.View, j *curation.Job) jobLine {
	return jobLine{j, jobTitle(v, j.Kind), jobStateLabel(v, j.State)}
}

// made is the link to what a job that succeeded made: the records it added (to review), the
// dataset version it built, the run it submitted or checked, the evaluation it ran.
func made(v module.View, tenant, project string, j *curation.Job) *link {
	base := jobsBase(tenant, project)
	if j.State != curation.JobSucceeded {
		return nil
	}
	var res struct {
		RunID   string `json:"run_id"`
		Version string `json:"version"`
	}
	json.Unmarshal(j.Result, &res)
	switch {
	case addsDrafts(j.Kind) || j.Kind == "source.distill":
		// New records are drafts until the checks queue them for review.
		return &link{base + "/review/queue?state=draft", v.T("See the drafts", "查看草稿")}
	case j.Kind == "quality.run":
		return &link{base + "/review/queue", v.T("Open Review", "打开审核")}
	case j.Kind == "dataset.build" && res.Version != "":
		return &link{fineTuneLink(tenant, project, res.Version), fmt.Sprintf(v.T("Fine-tune on version %s", "用版本 %s 微调"), shortVersion(res.Version))}
	case (j.Kind == "run.submit" || j.Kind == "run.refresh" || j.Kind == "run.cancel") && res.RunID != "":
		return &link{base + "/runs/" + url.PathEscape(res.RunID), fmt.Sprintf(v.T("Open run %s", "打开任务 %s"), res.RunID)}
	case j.Kind == "evaluation.run" && res.RunID != "":
		return &link{base + "/evaluations/" + url.PathEscape(res.RunID), fmt.Sprintf(v.T("See the evaluation of %s", "查看 %s 的评估"), res.RunID)}
	}
	return nil
}

func jobsBase(tenant, project string) string {
	return "/t/" + url.PathEscape(tenant) + "/p/" + url.PathEscape(project)
}

// pageProject is the person and project on a project page.
func (s *Server) pageProject(w http.ResponseWriter, r *http.Request, need Need) (*Req, module.View, bool) {
	c, ok := s.personPage(w, r)
	if !ok {
		return nil, module.View{}, false
	}
	if r.PathValue("tenant") != c.TenantID {
		http.NotFound(w, r)
		return nil, module.View{}, false
	}
	q, err := s.scoped(r.Context(), c, r.PathValue("project"))
	if err != nil {
		http.NotFound(w, r)
		return nil, module.View{}, false
	}
	v := s.View(r, c)
	if need == NeedOperate && !q.Roles.Operate {
		s.Page(w, r, v, module.Page{Title: v.T("Jobs", "作业"), Section: "jobs", Error: needMessage(NeedOperate, q.Project)})
		return nil, v, false
	}
	return q, v, true
}

func (s *Server) jobsPage(w http.ResponseWriter, r *http.Request) {
	q, v, ok := s.pageProject(w, r, NeedSee)
	if !ok {
		return
	}
	js, err := q.Store.Jobs(r.Context(), 100)
	var start []map[string]string
	var demo template.HTML
	if q.Roles.Operate {
		sc, serr := s.jobScope(q)
		if serr != nil {
			err = serr
		} else {
			start = startLinks(v, s.formData(r.Context(), q, sc))
			demo = s.demoOffer(v, q, sc)
		}
	}
	var lines []jobLine
	for _, j := range js {
		lines = append(lines, lineOf(v, j))
	}
	base := jobsBase(q.Caller.TenantID, q.Project.Name)
	page := module.Page{Title: v.T("Jobs", "作业") + " · " + q.Project.Name, Section: "jobs", Notice: r.URL.Query().Get("notice"), Error: r.URL.Query().Get("error")}
	var b bytes.Buffer
	if err == nil {
		err = jobsBody.Execute(&b, map[string]any{"V": v, "Base": base, "Links": links(v, base), "Jobs": lines, "Start": start, "Demo": demo, "Operator": q.Roles.Operate})
	}
	if err != nil {
		page.Error = err.Error()
	}
	page.Body = template.HTML(b.String())
	s.Page(w, r, v, page)
}

func (s *Server) jobPage(w http.ResponseWriter, r *http.Request) {
	q, v, ok := s.pageProject(w, r, NeedSee)
	if !ok {
		return
	}
	j, err := q.Store.Job(r.Context(), r.PathValue("job"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	base := jobsBase(q.Caller.TenantID, q.Project.Name)
	data := map[string]any{"V": v, "Base": base, "Links": links(v, base), "J": j, "Who": s.whoIs(r.Context(), q.Caller.TenantID), "Operator": q.Roles.Operate,
		"Title": jobTitle(v, j.Kind), "State": jobStateLabel(v, j.State), "Made": made(v, q.Caller.TenantID, q.Project.Name, j)}
	var next []jobLine
	if js, err := q.Store.Jobs(r.Context(), 200); err == nil {
		for _, o := range js {
			if o.After == j.ID {
				next = append(next, lineOf(v, o))
			}
		}
	}
	data["Next"] = next
	// Only offer what the viewer may open: the fine-tune form is an operator's, Review a reviewer's.
	if m, _ := data["Made"].(*link); m != nil && ((j.Kind == "dataset.build" && !q.Roles.Operate) || (strings.Contains(m.Href, "/review/queue") && !q.Roles.Review)) {
		data["Made"] = nil
	}
	if j.State == curation.JobAwaiting {
		var est curation.JobEstimate
		json.Unmarshal(j.Estimate, &est)
		data["Estimate"] = est
		if time.Since(est.At) > EstimateLife {
			data["Expired"] = true
		} else if q.Roles.Operate {
			data["Token"] = estimateToken(j, est)
		}
	}
	page := module.Page{Title: jobTitle(v, j.Kind) + " · " + q.Project.Name, Section: "jobs", Notice: r.URL.Query().Get("notice"), Error: r.URL.Query().Get("error")}
	var b bytes.Buffer
	if err := jobBody.Execute(&b, data); err != nil {
		page.Error = err.Error()
	}
	page.Body = template.HTML(b.String())
	s.Page(w, r, v, page)
}

func (s *Server) jobConfirm(w http.ResponseWriter, r *http.Request) {
	q, v, ok := s.pageProject(w, r, NeedOperate)
	if !ok {
		return
	}
	back := jobsBase(q.Caller.TenantID, q.Project.Name) + "/jobs/" + url.PathEscape(r.PathValue("job"))
	if err := confirmJob(r.Context(), q.Store, r.PathValue("job"), r.FormValue("token"), nil); err != nil {
		redirect(w, r, back, "error", err.Error())
		return
	}
	redirect(w, r, back, "notice", v.T("Confirmed; it runs next.", "已确认，即将运行。"))
}

func (s *Server) jobCancel(w http.ResponseWriter, r *http.Request) {
	q, v, ok := s.pageProject(w, r, NeedOperate)
	if !ok {
		return
	}
	back := jobsBase(q.Caller.TenantID, q.Project.Name) + "/jobs/" + url.PathEscape(r.PathValue("job"))
	if err := q.Store.CancelJob(r.Context(), r.PathValue("job")); err != nil {
		redirect(w, r, back, "error", err.Error())
		return
	}
	redirect(w, r, back, "notice", v.T("Cancelling.", "正在取消。"))
}

var tenantJobsBody = template.Must(template.New("tenantJobs").Parse(`<div class="card"><h2>{{.V.T "Each project's jobs" "各项目的作业"}}</h2>
{{if .Rows}}<table class="rows"><tr><th>{{.V.T "Project" "项目"}}</th><th>{{.V.T "Queued or running" "排队或运行中"}}</th><th>{{.V.T "Waiting for you" "等待你确认"}}</th><th>{{.V.T "Latest job" "最近的作业"}}</th></tr>
{{range .Rows}}<tr><td><a href="{{.Href}}">{{.Name}}</a></td><td>{{.Going}}</td><td>{{if .Waiting}}<span class="badge bad">{{.Waiting}}</span>{{else}}0{{end}}</td><td class="mut">{{with .Latest}}{{.}}{{else}}{{$.V.T "No jobs yet" "还没有作业"}}{{end}}</td></tr>{{end}}</table>
{{else}}<p class="mut">{{.V.T "No projects you can see yet." "还没有你可以查看的项目。"}}</p>{{end}}</div>`))

// tenantJobs is the Jobs section: each project's jobs, what is going and what waits for the
// viewer, linking to its jobs page.
func (s *Server) tenantJobs(w http.ResponseWriter, r *http.Request) {
	c, ok := s.personPage(w, r)
	if !ok {
		return
	}
	v := s.View(r, c)
	ps, err := s.visibleProjects(r.Context(), c)
	type row struct {
		Name, Href, Latest string
		Going, Waiting     int
	}
	var rows []row
	for _, p := range ps {
		st := s.Root.For(curation.Scope{Tenant: c.TenantID, Project: p.Name})
		rw := row{Name: p.Name, Href: jobsBase(c.TenantID, p.Name) + "/jobs"}
		if js, err := st.Jobs(r.Context(), 100); err == nil {
			for _, j := range js {
				if !j.State.Done() {
					rw.Going++
				}
				if j.State == curation.JobAwaiting && j.StartedBy == c.UserID {
					rw.Waiting++
				}
			}
			if len(js) > 0 {
				rw.Latest = jobTitle(v, js[0].Kind) + " · " + jobStateLabel(v, js[0].State)
			}
		}
		rows = append(rows, rw)
	}
	var b bytes.Buffer
	if terr := tenantJobsBody.Execute(&b, map[string]any{"V": v, "Rows": rows}); terr != nil && err == nil {
		err = terr
	}
	page := module.Page{Title: v.T("Jobs", "作业"), Section: "jobs", Body: template.HTML(b.String())}
	if err != nil {
		page.Error = err.Error()
	}
	s.Page(w, r, v, page)
}
