package tunemodule

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"slices"
	"strings"
	"time"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/curation"
)

// What a project has spent, so a team sees its costs before they surprise it: model calls
// (generation, checks with the judge, evaluation), which jobs record as they make them, and
// training, which runs estimate when they are submitted.

// spendDays is the recent period the card shows beside the totals.
const spendDays = 30

type spendLine struct {
	Name          string
	Jobs          int
	Recent, Total float64
}

type spendView struct {
	Days                   int
	Recent, Total          float64
	ByKind, ByPerson       []spendLine
	Training               float64 // estimated, for runs on real providers
	TrainingRuns, DryRuns  int
	Limit                  float64 // per job; 0 is none
	LimitSet, AnyModelCost bool
}

// spending reads what the project of q has spent.
func (s *Server) spending(ctx context.Context, v module.View, q *Req, who func(string) string) (spendView, error) {
	sv := spendView{Days: spendDays, Limit: q.Project.Settings.LLM.SpendLimit, LimitSet: q.Project.Settings.LLM.SpendLimit > 0}
	rows, err := q.Store.JobSpend(ctx, time.Now().AddDate(0, 0, -spendDays))
	if err != nil {
		return sv, err
	}
	kinds, people := map[string]*spendLine{}, map[string]*spendLine{}
	add := func(m map[string]*spendLine, name string, r curation.Spend) {
		l := m[name]
		if l == nil {
			l = &spendLine{Name: name}
			m[name] = l
		}
		l.Jobs += r.Jobs
		l.Recent += r.RecentUSD
		l.Total += r.TotalUSD
	}
	for _, r := range rows {
		sv.Recent += r.RecentUSD
		sv.Total += r.TotalUSD
		add(kinds, jobTitle(v, r.Kind), r)
		add(people, who(r.StartedBy), r)
	}
	sv.AnyModelCost = sv.Total > 0
	sv.ByKind, sv.ByPerson = sorted(kinds), sorted(people)
	es, err := q.Store.Artifacts(ctx, curation.ArtifactRun)
	if err != nil {
		return sv, err
	}
	for _, e := range es {
		var sm struct {
			Provider string  `json:"provider"`
			USD      float64 `json:"estimate_usd"`
		}
		json.Unmarshal(e.Summary, &sm)
		if sm.Provider == "fake" {
			sv.DryRuns++
			continue
		}
		sv.TrainingRuns++
		sv.Training += sm.USD
	}
	return sv, nil
}

// sorted are the lines, the costliest first.
func sorted(m map[string]*spendLine) []spendLine {
	out := make([]spendLine, 0, len(m))
	for _, l := range m {
		out = append(out, *l)
	}
	slices.SortFunc(out, func(a, b spendLine) int {
		switch {
		case a.Total > b.Total:
			return -1
		case a.Total < b.Total:
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

var spendCard = template.Must(template.New("spend").Funcs(template.FuncMap{"usd": money}).Parse(`<div class="card"><h2>{{.V.T "Spending" "费用"}}</h2>
{{with .S}}<p><b>{{usd .Recent}}</b> {{printf ($.V.T "on model calls in the last %d days" "为最近 %d 天的模型调用") .Days}} · {{usd .Total}} {{$.V.T "in all" "累计"}}{{if .TrainingRuns}} · <b>{{usd .Training}}</b> {{printf ($.V.T "estimated for training %d runs" "为 %d 个训练任务的估算费用") .TrainingRuns}}{{end}}</p>
{{if .AnyModelCost}}<div class="row" style="align-items:flex-start;gap:1.5rem">
<table style="width:auto"><tr><th>{{$.V.T "Job" "作业"}}</th><th>{{printf ($.V.T "Last %d days" "最近 %d 天") .Days}}</th><th>{{$.V.T "In all" "累计"}}</th></tr>
{{range .ByKind}}<tr><td>{{.Name}}</td><td>{{usd .Recent}}</td><td>{{usd .Total}}</td></tr>{{end}}</table>
<table style="width:auto"><tr><th>{{$.V.T "Started by" "启动人"}}</th><th>{{printf ($.V.T "Last %d days" "最近 %d 天") .Days}}</th><th>{{$.V.T "In all" "累计"}}</th></tr>
{{range .ByPerson}}<tr><td>{{.Name}}</td><td>{{usd .Recent}}</td><td>{{usd .Total}}</td></tr>{{end}}</table></div>{{end}}
<p class="mut">{{if .LimitSet}}{{printf ($.V.T "Each job may spend at most $%.2f, the project's limit; a job asks to confirm its estimate before spending." "每个作业最多花费 $%.2f（项目上限）；作业在花费前会请你确认估算。") .Limit}}{{else}}{{$.V.T "The project sets no limit per job; each paid job still asks to confirm its estimate before spending." "项目没有设置单个作业的上限；每个付费作业在花费前仍会请你确认估算。"}}{{end}}
{{$.V.T "Dry runs cost nothing and aren't counted, though their pages show made-up costs." "试运行不产生费用，也不计入，尽管其页面会显示模拟费用。"}} {{$.V.T "Training is what runs estimated when they were submitted; the provider bills it." "训练费用是任务提交时的估算，由服务商计费。"}}</p>{{end}}</div>`))

// spendHTML draws the spending card.
func spendHTML(v module.View, sv spendView) template.HTML {
	var b bytes.Buffer
	if err := spendCard.Execute(&b, map[string]any{"V": v, "S": sv}); err != nil {
		return template.HTML(`<div class="error">` + template.HTMLEscapeString(err.Error()) + `</div>`)
	}
	return template.HTML(b.String())
}

// money is an amount as the card shows it: cents, or "under $0.01" for a little more than none.
func money(x float64) string {
	if x > 0 && x < 0.005 {
		return "<$0.01"
	}
	return fmt.Sprintf("$%.2f", x)
}
