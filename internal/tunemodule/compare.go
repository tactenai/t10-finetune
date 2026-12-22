package tunemodule

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"path/filepath"
	"slices"
	"sort"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/eval"
	"t10-finetune/internal/runs"
)

// A project's runs side by side, to tell whether adding data or changing settings helped.

// maxCompared is how many runs the page shows, newest first.
const maxCompared = 50

type compareRow struct {
	ID, Started, Dataset, DatasetShort, BaseModel, Settings, Status string
	Train, Val, Test                                                int
	HasCounts                                                       bool
	Evaluated                                                       bool
	Verdict                                                         string
	Changes                                                         []string // per test metric, in Metrics' order
	Sanity                                                          string
	Trend                                                           string // "better" or "worse" than the previous evaluated run
	gate                                                            string
	gateDelta                                                       float64
	hasGate                                                         bool
}

var compareBody = template.Must(template.New("compare").Parse(`{{.Links}}
<div class="card"><h2>{{.V.T "Runs compared" "任务对比"}}</h2>
{{if .Rows}}<p class="mut">{{.V.T "Each change is the tuned model's score minus its base model's. Each run is measured on its own dataset version's test split, so changes compare runs only roughly; the sanity set is the same for every run." "每个变化是微调模型得分减去基座模型得分。每个任务都在其数据集版本自己的测试集上评估，因此只能粗略比较；所有任务使用相同的健全性测试集。"}}</p>
<div class="scroll"><table class="rows"><tr><th>{{.V.T "Run" "任务"}}</th><th>{{.V.T "Started" "启动时间"}}</th><th>{{.V.T "Dataset version" "数据集版本"}}</th><th>{{.V.T "Base model" "基座模型"}}</th><th>{{.V.T "Settings" "设置"}}</th><th>{{.V.T "Status" "状态"}}</th><th>{{.V.T "Verdict" "结论"}}</th>
{{range .Metrics}}<th>{{.}}</th>{{end}}<th>{{.V.T "Sanity" "健全性"}}</th><th>{{.V.T "Trend" "趋势"}}</th></tr>
{{range .Rows}}<tr><td class="nowrap"><a href="{{$.Base}}/runs/{{.ID}}">{{.ID}}</a></td><td class="mut">{{.Started}}</td>
<td>{{if .Dataset}}<code title="{{.Dataset}}">{{.DatasetShort}}</code>{{if .HasCounts}} <span class="mut">{{.Train}}/{{.Val}}/{{.Test}}</span>{{end}}{{end}}</td>
<td>{{.BaseModel}}</td><td>{{.Settings}}</td><td>{{.Status}}</td>
<td>{{if .Evaluated}}<a href="{{$.Base}}/evaluations/{{.ID}}">{{.Verdict}}</a>{{else}}<span class="mut">{{$.V.T "not evaluated" "未评估"}}</span>{{end}}</td>
{{range .Changes}}<td class="nowrap">{{.}}</td>{{end}}<td class="nowrap">{{.Sanity}}</td>
<td>{{if eq .Trend "better"}}<span class="badge ok">{{$.V.T "better" "更好"}}</span>{{else if eq .Trend "worse"}}<span class="badge bad">{{$.V.T "worse" "更差"}}</span>{{end}}</td></tr>{{end}}</table></div>
<p class="mut">{{.V.T "Dataset counts are train/validation/test." "数据集数量依次为训练/验证/测试。"}}</p>
{{else}}<p class="mut">{{.V.T "No runs yet." "还没有任务。"}}</p>
<p>{{.Next.Text}} {{if .Next.Href}}<a class="button primary" href="{{.Next.Href}}">{{.Next.Label}}</a>{{else}}<span class="mut">{{.Next.Who}}</span>{{end}}</p>{{end}}</div>`))

func (s *Server) comparePage(w http.ResponseWriter, r *http.Request) {
	q, v, sc, ok := s.scopedPage(w, r, NeedSee)
	if !ok {
		return
	}
	base := jobsBase(q.Caller.TenantID, q.Project.Name)
	rows, metrics, err := compareRuns(r.Context(), v, q, sc)
	d := map[string]any{"V": v, "Base": base, "Links": links(v, base), "Rows": rows, "Metrics": metrics}
	if len(rows) == 0 {
		d["Next"] = s.readProjectState(r.Context(), q, sc).next(v, q)
	}
	page := module.Page{Title: v.T("Runs compared", "任务对比") + " · " + q.Project.Name, Section: "runs"}
	if err != nil {
		page.Error = err.Error()
	}
	var b bytes.Buffer
	if err := compareBody.Execute(&b, d); err != nil {
		page.Error = err.Error()
	}
	page.Body = template.HTML(b.String())
	s.Page(w, r, v, page)
}

// compareRuns are the project's newest runs, newest first, and the test metrics they were
// measured on.
func compareRuns(ctx context.Context, v module.View, q *Req, sc jobScope) ([]compareRow, []string, error) {
	es, err := q.Store.Artifacts(ctx, curation.ArtifactRun)
	if err != nil {
		return nil, nil, err
	}
	sort.SliceStable(es, func(a, b int) bool { return es[a].CreatedAt.After(es[b].CreatedAt) })
	es = es[:min(len(es), maxCompared)]
	// Settings names, from the jobs that submitted the runs.
	settings := map[string]string{}
	if js, err := q.Store.Jobs(ctx, 1000); err == nil {
		for _, j := range js {
			var res struct {
				RunID string `json:"run_id"`
			}
			var in submitInputs
			if j.Kind != "run.submit" || json.Unmarshal(j.Result, &res) != nil || res.RunID == "" {
				continue
			}
			json.Unmarshal(j.Inputs, &in)
			settings[res.RunID] = in.Settings
		}
	}
	runsDir, dsDir := filepath.Join(sc.Dir, artifacts.Runs.Rel()), filepath.Join(sc.Dir, artifacts.Datasets.Rel())
	metricSet := map[string]bool{}
	results := map[string]*eval.Results{}
	var rows []compareRow
	for _, e := range es {
		var sm map[string]any
		json.Unmarshal(e.Summary, &sm)
		row := compareRow{ID: e.Key, Started: stamp(e.CreatedAt), Dataset: strOf(sm["dataset_version"]),
			BaseModel: strOf(sm["base_model"]), Status: strOf(sm["status"]), Settings: settings[e.Key]}
		if m, err := runs.Load(runsDir, e.Key); err == nil {
			row.Status, row.Dataset, row.BaseModel = string(m.Job.Status), m.DatasetVersion, m.Config.BaseModel
			row.Settings = cmp.Or(row.Settings, m.Config.Name)
			row.gate = m.Config.Gate.Metric
		}
		row.DatasetShort = shortVersion(row.Dataset)
		if ver, err := datasets.Resolve(dsDir, row.Dataset); err == nil && row.Dataset != "" {
			c := ver.Manifest.Counts
			row.Train, row.Val, row.Test, row.HasCounts = c[datasets.Train], c[datasets.Val], c[datasets.Test], true
		}
		if res, err := eval.LoadResults(filepath.Join(runsDir, e.Key, "eval")); err == nil {
			row.Evaluated = true
			if res.Decision != nil {
				row.Verdict = verdictLabel(v, res.Decision.Verdict)
			} else {
				row.Verdict = v.T("Evaluated", "已评估")
			}
			for name := range res.Test {
				metricSet[name] = true
			}
			if c, ok := res.Test[row.gate]; ok && row.gate != "" {
				row.gateDelta, row.hasGate = c.Delta(), true
			}
			row.Sanity = sanityLine(v, res.Sanity)
			results[e.Key] = res
		}
		rows = append(rows, row)
	}
	metrics := make([]string, 0, len(metricSet))
	for m := range metricSet {
		metrics = append(metrics, m)
	}
	slices.Sort(metrics)
	// Each row's change on each metric; blank where it wasn't measured.
	for i := range rows {
		res := results[rows[i].ID]
		for _, m := range metrics {
			change := ""
			if res != nil {
				if c, ok := res.Test[m]; ok {
					change = fmt.Sprintf("%+.3f", c.Delta())
				}
			}
			rows[i].Changes = append(rows[i].Changes, change)
		}
	}
	// Better or worse than the previous evaluated run, on the gate's metric, in time order.
	var prev *compareRow
	for i := len(rows) - 1; i >= 0; i-- {
		row := &rows[i]
		if !row.Evaluated || !row.hasGate {
			continue
		}
		if prev != nil && prev.gate == row.gate {
			switch {
			case row.gateDelta > prev.gateDelta:
				row.Trend = "better"
			case row.gateDelta < prev.gateDelta:
				row.Trend = "worse"
			}
		}
		prev = row
	}
	return rows, metrics, nil
}

// sanityLine is the sanity set's changes, such as "exact −0.020".
func sanityLine(v module.View, sanity map[string]eval.Comparison) string {
	names := make([]string, 0, len(sanity))
	for n := range sanity {
		names = append(names, n)
	}
	slices.Sort(names)
	out := ""
	for i, n := range names {
		if i > 0 {
			out += v.T(", ", "，")
		}
		out += fmt.Sprintf("%s %+.3f", n, sanity[n].Delta())
	}
	return out
}
