package tunemodule

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"maps"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/xiant10/t10-modkit/module"
	"gopkg.in/yaml.v3"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/eval"
	"t10-finetune/internal/providers"
	"t10-finetune/internal/registry"
	"t10-finetune/internal/runs"
)

// The results pages: what each run produced, whether its tuned model beat the base model, and
// why the gate decided as it did. Lists read the project's index; a detail page finds its ID
// in the project's index first, which settles both access and existence, and only then reads
// the files. When the files can't be read, it shows the index entry's summary.

// smallSample is the number of examples below which a difference may be chance.
const smallSample = 30

// examplesPerPage is how many saved answers the examples view shows at once.
const examplesPerPage = 20

// entry is the project's index entry of kind for key, or false.
func entry(ctx context.Context, q *Req, kind, key string) (curation.ArtifactEntry, map[string]any, bool) {
	if !plainID.MatchString(key) {
		return curation.ArtifactEntry{}, nil, false
	}
	es, err := q.Store.Artifacts(ctx, kind)
	if err != nil {
		return curation.ArtifactEntry{}, nil, false
	}
	for _, e := range es {
		if e.Key == key {
			var sm map[string]any
			json.Unmarshal(e.Summary, &sm)
			return e, sm, true
		}
	}
	return curation.ArtifactEntry{}, nil, false
}

func verdictLabel(v module.View, verdict string) string {
	switch verdict {
	case "promote":
		return v.T("Promoted", "晋级")
	case "reject":
		return v.T("Rejected", "未通过")
	}
	return v.T("Not evaluated", "未评估")
}

func stringsIn(x any) []string {
	var out []string
	if l, ok := x.([]any); ok {
		for _, s := range l {
			out = append(out, strOf(s))
		}
	}
	return out
}

var resultFuncs = template.FuncMap{
	"f3":     func(x float64) string { return strconv.FormatFloat(x, 'f', 3, 64) },
	"signed": func(x float64) string { return fmt.Sprintf("%+.3f", x) },
	"pct":    func(x float64) string { return fmt.Sprintf("%.1f%%", 100*x) },
	"usd":    func(x float64) string { return fmt.Sprintf("$%.4f", x) },
	"esc":    url.PathEscape,
}

func (s *Server) drawResult(w http.ResponseWriter, r *http.Request, v module.View, section, title string, t *template.Template, data map[string]any) {
	page := module.Page{Title: title, Section: section, Notice: r.URL.Query().Get("notice"), Error: r.URL.Query().Get("error")}
	var b bytes.Buffer
	if err := t.Execute(&b, data); err != nil {
		page.Error = err.Error()
	}
	page.Body = template.HTML(b.String())
	// A project's results carry its tabs and name, so the way back to the project is there.
	if project := r.PathValue("project"); project != "" {
		page.Title += " · " + project
		page.Body = links(v, jobsBase(r.PathValue("tenant"), project)) + page.Body
	}
	s.Page(w, r, v, page)
}

// ---- Lists ----

var resultsListBody = template.Must(template.New("resultsList").Funcs(resultFuncs).Parse(`<div class="card">
{{if .Rows}}<table class="rows"><tr><th>{{.V.T "Project" "项目"}}</th>{{range .Heads}}<th>{{.}}</th>{{end}}<th>{{.V.T "Date" "日期"}}</th></tr>
{{range .Rows}}<tr><td>{{.Project}}</td><td><a href="{{.Link}}">{{.Name}}</a></td>{{range .Values}}<td>{{.}}</td>{{end}}<td class="mut">{{.Date}}</td></tr>{{end}}</table>
{{else}}<p class="mut">{{.Empty}}</p>` + nextStepsTable + `{{end}}</div>`))

type resultLine struct {
	Project, Name, Link, Date, at string
	Values                        []string
}

// resultsList lists evaluations or models across the person's projects, newest first.
func (s *Server) resultsList(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, ok := s.personPage(w, r)
		if !ok {
			return
		}
		v := s.View(r, c)
		var lines []resultLine
		err := s.eachProject(r.Context(), c, func(q *Req) error {
			es, err := q.Store.Artifacts(r.Context(), kind)
			for _, e := range es {
				var sm map[string]any
				json.Unmarshal(e.Summary, &sm)
				pb := jobsBase(c.TenantID, q.Project.Name)
				l := resultLine{Project: q.Project.Name, Date: e.CreatedAt.Format("2006-01-02 15:04"), at: ts(e.CreatedAt)}
				if kind == curation.ArtifactEvaluation {
					l.Name, l.Link = e.Key, pb+"/evaluations/"+url.PathEscape(e.Key)
					l.Values = []string{strOf(sm["tuned_model"]), verdictLabel(v, strOf(sm["verdict"]))}
				} else {
					if strOf(sm["status"]) != string(providers.StatusSucceeded) {
						continue // a run that ended without a model
					}
					l.Name, l.Link = cmp.Or(strOf(sm["name"]), e.Key), pb+"/models/"+url.PathEscape(e.Key)
					verdict := ""
					if _, ev, ok := entry(r.Context(), q, curation.ArtifactEvaluation, e.Key); ok {
						verdict = strOf(ev["verdict"])
					}
					l.Values = []string{strOf(sm["model_id"]), strOf(sm["base_model"]), verdictLabel(v, verdict)}
				}
				lines = append(lines, l)
			}
			return err
		})
		sort.SliceStable(lines, func(a, b int) bool { return lines[a].at > lines[b].at })
		data := map[string]any{"V": v, "Rows": lines}
		section, title := "evaluations", v.T("Evaluations", "评估")
		if kind == curation.ArtifactEvaluation {
			data["Heads"] = []string{v.T("Run", "任务"), v.T("Tuned model", "微调模型"), v.T("Verdict", "结论")}
			data["Empty"] = v.T("No evaluations yet. An operator evaluates a finished run from its page or from Jobs.", "还没有评估。操作员可以在任务页面或“作业”中评估已完成的任务。")
		} else {
			section, title = "models", v.T("Models", "模型")
			data["Heads"] = []string{v.T("Model", "模型"), v.T("ID at the provider", "服务商处的 ID"), v.T("Base model", "基座模型"), v.T("Verdict", "结论")}
			data["Empty"] = v.T("No models yet. A run that finishes training adds its model here.", "还没有模型。训练完成的任务会把模型添加到这里。")
		}
		if len(lines) == 0 {
			data["Next"] = s.nextSteps(r.Context(), v, c, kind)
		}
		s.drawList(w, r, v, section, title, resultsListBody, data, err)
	}
}

// runLinkAction links a row of the Runs list to the run's page.
func runLinkAction(v module.View, q *Req, key string) (string, string) {
	return jobsBase(q.Caller.TenantID, q.Project.Name) + "/runs/" + url.PathEscape(key), v.T("Open", "打开")
}

// ---- Run page ----

var runBody = template.Must(template.New("run").Funcs(resultFuncs).Parse(`<div class="card">
<h2>{{.ID}} · {{.Status}}</h2>
{{if .Missing}}<div class="notice warn">{{.V.T "This run's files can't be read, so only what the list knows is shown. The details are unavailable." "无法读取此任务的文件，只显示列表中的信息，详细内容不可用。"}}</div>{{end}}
{{if .Message}}<div class="{{if .Failed}}error{{else}}notice{{end}}"><b>{{.V.T "The provider says" "服务商消息"}}:</b> {{.Message}}</div>{{end}}
<table class="rows">
<tr><th>{{.V.T "Provider" "服务商"}}</th><td>{{.Provider}}</td></tr>
<tr><th>{{.V.T "Base model" "基座模型"}}</th><td>{{.BaseModel}}</td></tr>
<tr><th>{{.V.T "Dataset version" "数据集版本"}}</th><td><a href="{{.Tenant}}datasets">{{.Dataset}}</a></td></tr>
<tr><th>{{.V.T "Estimated cost" "估算费用"}}</th><td>{{usd .Estimate}}</td></tr>
{{if .Submitted}}<tr><th>{{.V.T "Started" "启动时间"}}</th><td>{{.Submitted}}</td></tr>{{end}}
{{if .Finished}}<tr><th>{{.V.T "Finished" "完成时间"}}</th><td>{{.Finished}}</td></tr>{{end}}
{{if .ModelID}}<tr><th>{{.V.T "Tuned model" "微调模型"}}</th><td><code>{{.ModelID}}</code></td></tr>{{end}}
</table>
<p class="row">{{if .Evaluation}}<a href="{{.Base}}/evaluations/{{esc .ID}}">{{.V.T "Evaluation" "评估结果"}}</a>{{end}}
{{if .Model}}<a href="{{.Base}}/models/{{esc .ID}}">{{.V.T "Model" "模型"}}</a>{{end}}</p>
{{if .NoTest}}<p class="notice">{{.V.T "Not evaluated: its dataset version has no test examples to evaluate on. Approve more records and build a new version, then fine-tune on it." "未评估：它的数据集版本没有可用于评估的测试示例。请通过更多记录并生成新版本，再用它微调。"}}</p>{{end}}
{{if .Operator}}<div class="row">
{{if .CanEvaluate}}<form method="post" action="{{.Base}}/start/evaluation.run"><input type="hidden" name="run_id" value="{{.ID}}"><button class="btn primary">{{.V.T "Evaluate" "评估"}}</button></form>{{end}}
{{if .CanCancel}}<form method="post" action="{{.Base}}/start/run.cancel"><input type="hidden" name="run_id" value="{{.ID}}"><button class="btn">{{.V.T "Cancel" "取消"}}</button></form>{{end}}
</div>{{end}}</div>
{{if .Settings}}<div class="card"><h2>{{.V.T "Settings it used" "使用的设置"}}</h2><pre class="log">{{.Settings}}</pre></div>{{end}}`))

func (s *Server) runPage(w http.ResponseWriter, r *http.Request) {
	q, v, sc, ok := s.scopedPage(w, r, NeedSee)
	if !ok {
		return
	}
	id := r.PathValue("run")
	e, sm, ok := entry(r.Context(), q, curation.ArtifactRun, id)
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, _, evaluated := entry(r.Context(), q, curation.ArtifactEvaluation, id)
	_, _, model := entry(r.Context(), q, curation.ArtifactModel, id)
	d := map[string]any{"V": v, "Base": jobsBase(q.Caller.TenantID, q.Project.Name), "Tenant": base(q.Caller), "ID": id, "Operator": q.Roles.Operate, "Evaluation": evaluated, "Model": model,
		"Status": strOf(sm["status"]), "Provider": strOf(sm["provider"]), "BaseModel": strOf(sm["base_model"]), "Dataset": strOf(sm["dataset_version"]),
		"Submitted": e.CreatedAt.Format("2006-01-02 15:04")}
	if x, ok := sm["estimate_usd"].(float64); ok {
		d["Estimate"] = x
	} else {
		d["Estimate"] = 0.0
	}
	if m, err := runs.Load(filepath.Join(sc.Dir, artifacts.Runs.Rel()), id); err == nil {
		d["Status"], d["Provider"], d["BaseModel"], d["Dataset"], d["Estimate"] = string(m.Job.Status), m.Provider, m.Config.BaseModel, m.DatasetVersion, m.Estimate.USD
		d["Message"], d["Failed"] = m.Job.Message, m.Job.Status == providers.StatusFailed
		if !m.FinishedAt.IsZero() {
			d["Finished"] = m.FinishedAt.Format("2006-01-02 15:04")
		}
		if m.Result != nil {
			d["ModelID"] = m.Result.ModelID
		}
		if b, err := yaml.Marshal(m.Config); err == nil {
			d["Settings"] = string(b)
		}
	} else {
		d["Missing"] = true
	}
	st := strOf(d["Status"])
	d["CanEvaluate"], d["CanCancel"] = st == string(providers.StatusSucceeded), unfinished(st)
	if d["CanEvaluate"] == true && !evaluated && testCount(sc.Dir, strOf(d["Dataset"])) == 0 {
		d["CanEvaluate"], d["NoTest"] = false, true
	}
	s.drawResult(w, r, v, "runs", v.T("Run", "任务")+" "+id, runBody, d)
}

// ---- Evaluation page ----

type measureRow struct {
	Name              string
	Base, Tuned, Diff float64
	N                 int
}

func measures(m map[string]eval.Comparison) []measureRow {
	var out []measureRow
	for _, k := range slices.Sorted(maps.Keys(m)) {
		c := m[k]
		out = append(out, measureRow{k, c.Base, c.Tuned, c.Delta(), c.N})
	}
	return out
}

type packRow struct {
	Pack              string
	Base, Tuned, Diff float64
	Items             int
	HeldOut           bool
}

var evaluationBody = template.Must(template.New("evaluation").Funcs(resultFuncs).Parse(`{{define "measures"}}<table class="rows"><tr><th>{{.V.T "Measure" "指标"}}</th><th>{{.V.T "Base" "基座"}}</th><th>{{.V.T "Tuned" "微调"}}</th><th>{{.V.T "Difference" "差值"}}</th><th>{{.V.T "Examples" "样本数"}}</th></tr>
{{range .Rows}}<tr><td>{{.Name}}</td><td>{{f3 .Base}}</td><td>{{f3 .Tuned}}</td><td>{{signed .Diff}}</td><td>{{.N}}</td></tr>{{end}}</table>{{end}}
<div class="card"><h2 class="verdict" style="font-size:1.5rem;margin:0 0 .4rem">{{.Verdict}}</h2>
{{if .Reasons}}<ul>{{range .Reasons}}<li>{{.}}</li>{{end}}</ul>{{end}}
<p><a href="{{.Base}}/compare">{{.V.T "Compare with the project's other runs" "与该项目的其他任务对比"}}</a></p>
{{if .Missing}}<div class="notice warn">{{.V.T "The results file can't be read, so the detailed scores are unavailable. The verdict and reasons above are from the list." "无法读取结果文件，详细分数不可用。上面的结论和原因来自列表。"}}</div>{{end}}
{{if .Small}}<div class="notice warn">{{.V.T "Only" "仅比较了"}} {{.Small}} {{.V.T "test examples were compared, so small differences may be chance." "个测试样本，较小的差异可能只是偶然。"}}</div>{{end}}
<table class="rows">
<tr><th>{{.V.T "Run" "任务"}}</th><td><a href="{{.Base}}/runs/{{esc .ID}}">{{.ID}}</a>{{if .Model}} · <a href="{{.Base}}/models/{{esc .ID}}">{{.V.T "Model" "模型"}}</a>{{end}}</td></tr>
<tr><th>{{.V.T "Base model" "基座模型"}}</th><td>{{.BaseModel}}</td></tr>
<tr><th>{{.V.T "Tuned model" "微调模型"}}</th><td>{{.TunedModel}}</td></tr>
{{if .Dataset}}<tr><th>{{.V.T "Dataset version" "数据集版本"}}</th><td>{{.Dataset}}</td></tr>{{end}}
{{if .Judge}}<tr><th>{{.V.T "Judge" "评审模型"}}</th><td>{{.Judge.Model}} ({{.Judge.PromptVersion}})</td></tr>{{end}}
<tr><th>{{.V.T "Judge cost" "评审费用"}}</th><td>{{usd .Cost}}</td></tr>
{{if .At}}<tr><th>{{.V.T "Evaluated" "评估时间"}}</th><td>{{.At}}</td></tr>{{end}}
</table></div>
{{if .Test}}<div class="card"><h2>{{.V.T "Test set" "测试集"}}</h2>{{template "measures" .TestRows}}
{{if .Examples}}<p><a href="{{.Base}}/evaluations/{{esc .ID}}/examples">{{.V.T "Read the answers, worst regressions first" "查看回答（退步最多的在前）"}}</a></p>{{end}}</div>{{end}}
{{if .Sanity}}<div class="card"><h2>{{.V.T "Sanity set" "通用能力集"}}</h2><p class="mut">{{.V.T "General questions outside the training data: a drop here means the model forgot something." "训练数据之外的通用问题：分数下降说明模型遗忘了某些能力。"}}</p>{{template "measures" .SanityRows}}</div>{{end}}
{{with .Agent}}<div class="card"><h2>{{$.V.T "Agent tasks" "智能体任务"}}</h2><p>{{.Tasks}} {{$.V.T "tasks" "个任务"}}, {{.Attempts}} {{$.V.T "attempts each" "次尝试/任务"}}{{if .Stopped}} · <b>{{$.V.T "Stopped early" "提前停止"}}: {{.Stopped}}</b>{{end}}</p>
<table class="rows"><tr><th>{{$.V.T "Measure" "指标"}}</th><th>{{$.V.T "Base" "基座"}}</th><th>{{$.V.T "Tuned" "微调"}}</th></tr>
<tr><td>{{$.V.T "Tasks passed" "任务通过率"}}</td><td>{{pct .Base.SuccessRate}} ({{.Base.Passed}}/{{.Base.Rollouts}})</td><td>{{pct .Tuned.SuccessRate}} ({{.Tuned.Passed}}/{{.Tuned.Rollouts}})</td></tr>
<tr><td>{{$.V.T "Invalid tool calls" "无效工具调用率"}}</td><td>{{pct .Base.InvalidCallRate}}</td><td>{{pct .Tuned.InvalidCallRate}}</td></tr>
<tr><td>{{$.V.T "Disallowed tool calls" "不允许的工具调用"}}</td><td>{{.Base.DisallowedCalls}}</td><td>{{.Tuned.DisallowedCalls}}</td></tr>
<tr><td>{{$.V.T "Unverified" "未验证"}}</td><td>{{.Base.Unverified}}</td><td>{{.Tuned.Unverified}}</td></tr>
<tr><td>{{$.V.T "Mean steps" "平均步数"}}</td><td>{{f3 .Base.MeanSteps}}</td><td>{{f3 .Tuned.MeanSteps}}</td></tr>
<tr><td>{{$.V.T "Mean cost" "平均费用"}}</td><td>{{if .Base.CostKnown}}{{usd .Base.MeanCostUSD}}{{end}}</td><td>{{if .Tuned.CostKnown}}{{usd .Tuned.MeanCostUSD}}{{end}}</td></tr></table></div>{{end}}
{{with .Extraction}}<div class="card"><h2>{{$.V.T "Sales capture" "销售信息提取"}}</h2>{{if .Stopped}}<p><b>{{$.V.T "Stopped early" "提前停止"}}: {{.Stopped}}</b></p>{{end}}
<table class="rows"><tr><th>{{$.V.T "Measure" "指标"}}</th><th>{{$.V.T "Base" "基座"}}</th><th>{{$.V.T "Tuned" "微调"}}</th></tr>
<tr><td>F1</td><td>{{f3 .Base.Overall.F1}}</td><td>{{f3 .Tuned.Overall.F1}}</td></tr>
<tr><td>{{$.V.T "Precision" "精确率"}}</td><td>{{f3 .Base.Overall.Precision}}</td><td>{{f3 .Tuned.Overall.Precision}}</td></tr>
<tr><td>{{$.V.T "Recall" "召回率"}}</td><td>{{f3 .Base.Overall.Recall}}</td><td>{{f3 .Tuned.Overall.Recall}}</td></tr>
<tr><td>{{$.V.T "Right entity" "实体准确率"}}</td><td>{{f3 .Base.Overall.EntityAccuracy}}</td><td>{{f3 .Tuned.Overall.EntityAccuracy}}</td></tr>
<tr><td>{{$.V.T "Right fields" "字段准确率"}}</td><td>{{f3 .Base.Overall.FieldAccuracy}}</td><td>{{f3 .Tuned.Overall.FieldAccuracy}}</td></tr>
<tr><td>{{$.V.T "Right dates" "日期准确率"}}</td><td>{{f3 .Base.Overall.DateAccuracy}}</td><td>{{f3 .Tuned.Overall.DateAccuracy}}</td></tr>
<tr><td>{{$.V.T "Valid evidence" "证据有效率"}}</td><td>{{f3 .Base.Overall.EvidenceValid}}</td><td>{{f3 .Tuned.Overall.EvidenceValid}}</td></tr>
<tr><td>{{$.V.T "Gold items" "黄金样本数"}}</td><td colspan="2">{{.Base.Overall.Items}}</td></tr></table></div>{{end}}
{{if .Packs}}<div class="card"><h2>{{.V.T "Per pack" "按场景包"}}</h2><p class="mut">{{.V.T "Packs held out of training show whether the model learned the task, not the examples." "未参与训练的场景包可以说明模型学会的是任务，而不是样本。"}}</p>
<table class="rows"><tr><th>{{.V.T "Pack" "场景包"}}</th><th>{{.V.T "Base F1" "基座 F1"}}</th><th>{{.V.T "Tuned F1" "微调 F1"}}</th><th>{{.V.T "Difference" "差值"}}</th><th>{{.V.T "Items" "样本数"}}</th><th></th></tr>
{{range .Packs}}<tr><td>{{.Pack}}</td><td>{{f3 .Base}}</td><td>{{f3 .Tuned}}</td><td>{{signed .Diff}}</td><td>{{.Items}}</td><td>{{if .HeldOut}}<b>{{$.V.T "held out" "未参与训练"}}</b>{{end}}</td></tr>{{end}}</table></div>{{end}}`))

func (s *Server) evaluationPage(w http.ResponseWriter, r *http.Request) {
	q, v, sc, ok := s.scopedPage(w, r, NeedSee)
	if !ok {
		return
	}
	id := r.PathValue("run")
	e, sm, ok := entry(r.Context(), q, curation.ArtifactEvaluation, id)
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, _, model := entry(r.Context(), q, curation.ArtifactModel, id)
	_, rs, _ := entry(r.Context(), q, curation.ArtifactRun, id)
	d := map[string]any{"V": v, "Base": jobsBase(q.Caller.TenantID, q.Project.Name), "ID": id, "Model": model,
		"Verdict": verdictLabel(v, strOf(sm["verdict"])), "Reasons": reasons(stringsIn(sm["reasons"])),
		"BaseModel": strOf(sm["base_model"]), "TunedModel": strOf(sm["tuned_model"]), "Dataset": strOf(rs["dataset_version"]), "Cost": 0.0}
	if x, ok := sm["judge_cost_usd"].(float64); ok {
		d["Cost"] = x
	}
	if !e.CreatedAt.IsZero() {
		d["At"] = e.CreatedAt.Format("2006-01-02 15:04")
	}
	dir := filepath.Join(sc.Dir, artifacts.Runs.Rel(), id, "eval")
	res, err := eval.LoadResults(dir)
	if err != nil {
		d["Missing"] = true
		s.drawResult(w, r, v, "evaluations", v.T("Evaluation", "评估")+" "+id, evaluationBody, d)
		return
	}
	if res.Decision != nil {
		d["Verdict"], d["Reasons"] = verdictLabel(v, res.Decision.Verdict), reasons(res.Decision.Reasons)
	}
	d["BaseModel"], d["TunedModel"], d["Cost"], d["Judge"], d["At"] = res.BaseModel, res.TunedModel, res.CostUSD, res.Judge, res.At.Format("2006-01-02 15:04")
	d["Test"], d["Sanity"] = measures(res.Test), measures(res.Sanity)
	d["TestRows"], d["SanityRows"] = map[string]any{"V": v, "Rows": d["Test"]}, map[string]any{"V": v, "Rows": d["Sanity"]}
	n := 0
	for _, c := range res.Test {
		n = max(n, c.N)
	}
	switch {
	case res.Agent != nil:
		d["Agent"] = res.Agent
		n = res.Agent.Tasks
	case res.Extraction != nil:
		x := res.Extraction
		d["Extraction"] = x
		n = x.Base.Overall.Items
		held := map[string]bool{}
		for _, p := range x.HeldOutPacks {
			held[p] = true
		}
		for _, g := range x.Gold {
			if g.HeldOut {
				held[g.Pack] = true
			}
		}
		var packs []packRow
		for _, p := range slices.Sorted(maps.Keys(x.Tuned.ByPack)) {
			b, t := x.Base.ByPack[p], x.Tuned.ByPack[p]
			packs = append(packs, packRow{p, b.F1, t.F1, t.F1 - b.F1, t.Items, held[p]})
		}
		d["Packs"] = packs
	}
	if n > 0 && n < smallSample {
		d["Small"] = n
	}
	if res.Agent == nil && res.Extraction == nil && sc.has(filepath.ToSlash(filepath.Join(artifacts.Runs.Rel(), id, "eval", "outputs.jsonl"))) {
		d["Examples"] = true
	}
	s.drawResult(w, r, v, "evaluations", v.T("Evaluation", "评估")+" "+id, evaluationBody, d)
}

// ---- Examples ----

var examplesBody = template.Must(template.New("examples").Funcs(resultFuncs).Parse(`<div class="card">
<p><a href="{{.Base}}/evaluations/{{esc .ID}}">{{.V.T "Back to the evaluation" "返回评估"}}</a></p>
<p class="mut">{{.V.T "Sorted by how much worse the tuned model did on" "按微调模型在以下指标上的退步程度排序"}} <b>{{.Metric}}</b>{{.V.T ", the worst first." "，退步最多的在前。"}} {{.Total}} {{.V.T "answers" "条回答"}}.</p>
{{range .Items}}<div class="card"><p class="mut">{{.Set}} · {{.ID}} · {{$.V.T "base" "基座"}} {{f3 .Base}} → {{$.V.T "tuned" "微调"}} {{f3 .Tuned}} ({{signed .Diff}})</p>
<p><b>{{$.V.T "Question" "问题"}}</b></p><pre class="log">{{.Question}}</pre>
<p><b>{{$.V.T "Expected" "期望回答"}}</b></p><pre class="log">{{.Reference}}</pre>
<div class="row" style="align-items:flex-start"><div style="flex:1;min-width:0"><p><b>{{$.V.T "Base model" "基座模型"}}</b></p><pre class="log">{{.BaseText}}</pre></div>
<div style="flex:1;min-width:0"><p><b>{{$.V.T "Tuned model" "微调模型"}}</b></p><pre class="log">{{.TunedText}}</pre></div></div></div>{{end}}
<p class="row">{{if .Prev}}<a href="?page={{.Prev}}">{{.V.T "Previous" "上一页"}}</a>{{end}} {{.V.T "Page" "第"}} {{.Page}} / {{.Pages}} {{if .Next}}<a href="?page={{.Next}}">{{.V.T "Next" "下一页"}}</a>{{end}}</p></div>`))

type exampleView struct {
	ID, Set, Question, Reference, BaseText, TunedText string
	Base, Tuned, Diff                                 float64
}

// orderExamples puts the outputs where the tuned model did worst against the base first, by
// metric, or by the mean of an output's scores when it has no score on metric (such as the
// sanity set's answers).
func orderExamples(outs []eval.Output, metric string) []exampleView {
	score := func(m map[string]float64, useMetric bool) float64 {
		if useMetric {
			return m[metric]
		}
		if len(m) == 0 {
			return 0
		}
		t := 0.0
		for _, x := range m {
			t += x
		}
		return t / float64(len(m))
	}
	out := make([]exampleView, 0, len(outs))
	for _, o := range outs {
		q := ""
		for _, m := range o.Prompt {
			if m.Role == "user" {
				q = m.Content
			}
		}
		_, inBase := o.BaseScores[metric]
		_, inTuned := o.TunedScores[metric]
		use := metric != "" && inBase && inTuned
		b, t := score(o.BaseScores, use), score(o.TunedScores, use)
		out = append(out, exampleView{o.ID, o.Set, q, o.Reference, o.Base, o.Tuned, b, t, t - b})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Diff < out[j].Diff })
	return out
}

func (s *Server) examplesPage(w http.ResponseWriter, r *http.Request) {
	q, v, sc, ok := s.scopedPage(w, r, NeedSee)
	if !ok {
		return
	}
	id := r.PathValue("run")
	if _, _, ok := entry(r.Context(), q, curation.ArtifactEvaluation, id); !ok {
		http.NotFound(w, r)
		return
	}
	outs, err := eval.LoadOutputs(filepath.Join(sc.Dir, artifacts.Runs.Rel(), id, "eval", "outputs.jsonl"))
	if err != nil {
		redirect(w, r, jobsBase(q.Caller.TenantID, q.Project.Name)+"/evaluations/"+url.PathEscape(id), "error", v.T("The saved answers can't be read.", "无法读取保存的回答。"))
		return
	}
	metric := ""
	if m, err := runs.Load(filepath.Join(sc.Dir, artifacts.Runs.Rel()), id); err == nil {
		metric = m.Config.Gate.Metric
	}
	all := orderExamples(outs, metric)
	pages := max(1, (len(all)+examplesPerPage-1)/examplesPerPage)
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	page = min(max(page, 1), pages)
	items := all[min((page-1)*examplesPerPage, len(all)):min(page*examplesPerPage, len(all))]
	d := map[string]any{"V": v, "Base": jobsBase(q.Caller.TenantID, q.Project.Name), "ID": id, "Items": items, "Total": len(all),
		"Metric": cmp.Or(metric, v.T("the mean of every measure", "所有指标的平均值")), "Page": page, "Pages": pages}
	if page > 1 {
		d["Prev"] = page - 1
	}
	if page < pages {
		d["Next"] = page + 1
	}
	s.drawResult(w, r, v, "evaluations", v.T("Answers", "回答")+" · "+id, examplesBody, d)
}

// ---- Model page ----

var modelBody = template.Must(template.New("model").Funcs(resultFuncs).Parse(`<div class="card">
<h2 class="verdict" style="font-size:1.5rem;margin:0 0 .4rem">{{.Name}} · {{.Verdict}}</h2>
{{if not .Evaluated}}<div class="notice warn">{{.V.T "This model hasn't been evaluated, so nobody knows yet whether it is better than its base model." "此模型尚未评估，还不知道它是否优于基座模型。"}}</div>{{end}}
{{if .Missing}}<div class="notice warn">{{.V.T "This model's files can't be read, so only what the list knows is shown. The details are unavailable." "无法读取此模型的文件，只显示列表中的信息，详细内容不可用。"}}</div>{{end}}
{{if .Reasons}}<ul>{{range .Reasons}}<li>{{.}}</li>{{end}}</ul>{{end}}
<table class="rows">
<tr><th>{{.V.T "ID at the provider" "服务商处的 ID"}}</th><td><code>{{.ModelID}}</code></td></tr>
<tr><th>{{.V.T "Provider" "服务商"}}</th><td>{{.Provider}}</td></tr>
<tr><th>{{.V.T "Base model" "基座模型"}}</th><td>{{.BaseModel}}</td></tr>
<tr><th>{{.V.T "Run" "任务"}}</th><td><a href="{{.Base}}/runs/{{esc .ID}}">{{.ID}}</a>{{if .Evaluated}} · <a href="{{.Base}}/evaluations/{{esc .ID}}">{{.V.T "Evaluation" "评估结果"}}</a>{{end}}</td></tr>
<tr><th>{{.V.T "Dataset version" "数据集版本"}}</th><td>{{.Dataset}}</td></tr>
{{if .Records}}<tr><th>{{.V.T "Training records" "训练记录数"}}</th><td>{{.Records}}</td></tr>{{end}}
</table></div>
{{if .Approvers}}<div class="card"><h2>{{.V.T "Who approved its training records" "训练记录的审核人"}}</h2>
<table class="rows"><tr><th>{{.V.T "Reviewer" "审核人"}}</th><th>{{.V.T "Records" "记录数"}}</th></tr>
{{range .Approvers}}<tr><td>{{.Name}}</td><td>{{.N}}</td></tr>{{end}}</table></div>{{end}}`))

type approver struct {
	Name string
	N    int
}

func (s *Server) modelPage(w http.ResponseWriter, r *http.Request) {
	q, v, sc, ok := s.scopedPage(w, r, NeedSee)
	if !ok {
		return
	}
	id := r.PathValue("run")
	_, sm, ok := entry(r.Context(), q, curation.ArtifactModel, id)
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, ev, evaluated := entry(r.Context(), q, curation.ArtifactEvaluation, id)
	d := map[string]any{"V": v, "Base": jobsBase(q.Caller.TenantID, q.Project.Name), "ID": id, "Evaluated": evaluated,
		"Name": cmp.Or(strOf(sm["name"]), id), "ModelID": strOf(sm["model_id"]), "Provider": strOf(sm["provider"]), "BaseModel": strOf(sm["base_model"]),
		"Dataset": strOf(sm["dataset_version"]), "Verdict": verdictLabel(v, strOf(ev["verdict"])), "Reasons": reasons(stringsIn(ev["reasons"]))}
	regDir := filepath.Join(sc.Dir, artifacts.Registry.Rel())
	l, err := registry.TraceLineage(r.Context(), regDir, filepath.Join(sc.Dir, artifacts.Datasets.Rel()), q.Store, id)
	if err != nil {
		if rec, ferr := registry.Find(regDir, id); ferr == nil {
			l = &registry.Lineage{Record: rec} // the dataset version is gone; the record is still known
		} else {
			d["Missing"] = true
		}
	}
	if l != nil {
		rec := l.Record
		d["Name"], d["ModelID"], d["Provider"], d["BaseModel"], d["Dataset"] = cmp.Or(rec.Name, id), rec.ModelID, rec.Provider, rec.BaseModel, rec.DatasetVersion
		if !evaluated && rec.Decision != "" { // evaluated by the CLI before the index knew
			d["Evaluated"], d["Verdict"], d["Reasons"] = true, verdictLabel(v, rec.Decision), rec.Reasons
		}
		if len(l.Records) > 0 {
			d["Records"] = len(l.Records)
		} else if l.Dataset.Counts != nil {
			d["Records"] = l.Dataset.Counts[datasets.Train] + l.Dataset.Counts[datasets.Val]
		}
		counts := map[string]int{}
		for _, tr := range l.Records {
			if tr.ApprovedBy != "" {
				counts[tr.ApprovedBy]++
			}
		}
		var as []approver
		for _, k := range slices.Sorted(maps.Keys(counts)) {
			as = append(as, approver{k, counts[k]})
		}
		sort.SliceStable(as, func(i, j int) bool { return as[i].N > as[j].N })
		d["Approvers"] = as
	}
	s.drawResult(w, r, v, "models", v.T("Model", "模型")+" "+strOf(d["Name"]), modelBody, d)
}

// resultLink is where a finished job's notification goes: the run or evaluation it produced,
// or "" for a job that produced neither.
func resultLink(project string, j *curation.Job) string {
	if j.State != curation.JobSucceeded {
		return ""
	}
	var res struct {
		RunID string `json:"run_id"`
	}
	json.Unmarshal(j.Result, &res)
	if res.RunID == "" || !plainID.MatchString(res.RunID) {
		return ""
	}
	p := "p/" + url.PathEscape(project)
	switch j.Kind {
	case "evaluation.run":
		return p + "/evaluations/" + url.PathEscape(res.RunID)
	case "run.submit", "run.refresh", "run.cancel":
		return p + "/runs/" + url.PathEscape(res.RunID)
	}
	return ""
}

// reasons are a verdict's reasons as shown. Evaluations saved before the sign was fixed say
// "(+-0.333)" for a drop; it shows as "(-0.333)".
func reasons(rs []string) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = strings.ReplaceAll(r, "(+-", "(-")
	}
	return out
}
