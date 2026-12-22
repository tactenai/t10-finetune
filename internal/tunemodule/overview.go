package tunemodule

import (
	"bytes"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/curation"
)

// A project's home: its stages from data to a judged model, the next step, and what is
// already happening.

type stageCard struct {
	Title string
	Lines []string
	Href  string
	Now   bool // the next step is here
	Off   bool // not available yet
}

var overviewBody = template.Must(template.New("overview").Parse(`{{.Links}}
<div class="card"><h2>{{.V.T "Next step" "下一步"}}</h2>
<p>{{.Next.Text}}</p>
{{if .Next.Href}}<p><a class="button primary" href="{{.Next.Href}}">{{.Next.Label}}</a></p>{{end}}{{with .Next.Who}}<p class="mut">{{.}}</p>{{end}}
{{if .Next.Also}}<p class="row">{{range .Next.Also}}<a href="{{.Href}}">{{.Label}}</a> {{end}}</p>{{end}}</div>
<div class="card"><h2>{{.V.T "Stages" "阶段"}}</h2>
<div style="display:grid;grid-template-columns:repeat(auto-fit,minmax(11rem,1fr));gap:.75rem">
{{range .Stages}}<div class="card" style="margin:0{{if .Now}};border-color:var(--accent);box-shadow:0 0 0 1px var(--accent){{end}}{{if .Off}};opacity:.55{{end}}">
<h3 style="margin:0 0 .4rem">{{if .Href}}<a href="{{.Href}}">{{.Title}}</a>{{else}}{{.Title}}{{end}}</h3>
{{range .Lines}}<div class="mut">{{.}}</div>{{end}}</div>
{{end}}</div></div>
<div class="card"><h2>{{.V.T "What this deployment can do" "当前部署的能力"}}</h2>
<table class="rows">{{range .Caps}}<tr><td>{{.Name}}</td><td>{{if not .Known}}<span class="mut">{{$.V.T "not checked yet" "尚未检查"}}</span>{{else if .Ready}}{{$.V.T "available" "可用"}}{{else}}<b>{{$.V.T "not available" "不可用"}}</b>{{end}}</td>
<td class="mut">{{with .Why}}{{.}}. {{end}}{{if .Missing}}{{$.V.T "Missing:" "缺少："}} {{range .Missing}}<code>{{.}}</code> {{end}}{{end}}{{if or .Why .Missing}}{{$.V.T "Whoever runs this deployment sets it." "请由部署管理员设置。"}}{{end}}</td></tr>{{end}}</table>
<p class="mut">{{with .Checked}}{{$.V.T "Model access checked" "模型访问检查于"}} {{.}}. {{end}}{{$.V.T "The worker checks without spending money." "工作进程的检查不会产生费用。"}}</p></div>
<div class="card"><h2>{{.V.T "Happening now" "进行中"}}</h2>
{{if .Unfinished}}<table class="rows"><tr><th>{{.V.T "Job" "作业"}}</th><th>{{.V.T "State" "状态"}}</th><th>{{.V.T "Started by" "启动人"}}</th></tr>
{{range .Unfinished}}<tr><td><a href="{{$.Base}}/jobs/{{.ID}}">{{.Title}}</a></td><td>{{.State}}</td><td>{{.By}}</td></tr>{{end}}</table>
{{else}}<p class="mut">{{.V.T "No job is queued or running." "没有排队或运行中的作业。"}}</p>{{end}}</div>`))

func (s *Server) overviewPage(w http.ResponseWriter, r *http.Request) {
	q, v, sc, ok := s.scopedPage(w, r, NeedSee)
	if !ok {
		return
	}
	st := s.readProjectState(r.Context(), q, sc)
	next := st.next(v, q)
	base := jobsBase(q.Caller.TenantID, q.Project.Name)
	type jobRow struct{ ID, Title, State, By string }
	var unfinished []jobRow
	for _, j := range st.unfinished() {
		unfinished = append(unfinished, jobRow{j.ID, jobTitle(v, j.Kind), jobStateLabel(v, j.State), j.StartedBy})
	}
	stages := st.cards(v, q.Caller.TenantID, base)
	caps, checked := sc.capabilities(v)
	// The Train stage names providers of the project's run settings that can't be used.
	if all, err := sc.allRunSettings(); err == nil {
		seen := map[string]bool{}
		for _, rs := range all {
			_, top, err := parseYAML(rs.YAML)
			if err != nil {
				continue
			}
			p := scalar(child(top, "provider"))
			if missing, _ := sc.providerMissing(p); len(missing) > 0 && !seen[p] {
				seen[p] = true
				stages[4].Lines = append(stages[4].Lines, fmt.Sprintf(v.T("%s not ready: missing %s", "%s 未就绪：缺少 %s"), p, strings.Join(missing, ", ")))
			}
		}
	}
	for i := range stages {
		stages[i].Now = stageOrder[i] == next.Stage
	}
	page := module.Page{Title: q.Project.Name, Section: "projects", Notice: r.URL.Query().Get("notice"), Error: r.URL.Query().Get("error")}
	var b bytes.Buffer
	err := overviewBody.Execute(&b, map[string]any{"V": v, "Base": base, "Links": links(v, base), "Next": next, "Stages": stages, "Unfinished": unfinished, "Caps": caps, "Checked": checked})
	if err != nil {
		page.Error = err.Error()
	}
	page.Body = template.HTML(b.String())
	s.Page(w, r, v, page)
}

// cards are the stages in stageOrder, with what each holds.
func (st projectState) cards(v module.View, tenant, base string) []stageCard {
	n := func(en, zh string, k int) string { return fmt.Sprintf(v.T(en, zh), k) }
	none := v.T("Nothing yet", "暂无")
	data := stageCard{Title: v.T("Data", "数据"), Href: base + "/uploads",
		Lines: []string{n("%d records", "%d 条记录", st.Records)}}
	if len(st.Unimported) > 0 {
		data.Lines = append(data.Lines, n("%d uploads not imported", "%d 个上传未导入", len(st.Unimported)))
	}
	check := stageCard{Title: v.T("Check", "检查"), Href: base + "/review/queue?state=draft",
		Lines: []string{n("%d drafts", "%d 条草稿", st.Counts[curation.StateDraft])}}
	if j := st.pending("quality.run", ""); j != nil {
		check.Lines = append(check.Lines, v.T("Checks ", "检查")+jobStateLabel(v, j.State))
	} else if st.LastCheck != nil {
		check.Lines = append(check.Lines, v.T("Last checked ", "上次检查 ")+st.LastCheck.FinishedAt.Format("2006-01-02 15:04"))
	} else {
		check.Lines = append(check.Lines, v.T("Not checked yet", "尚未检查"))
	}
	review := stageCard{Title: v.T("Review", "审核"), Href: base + "/review/queue", Lines: []string{
		n("%d waiting", "%d 条待审核", st.Counts[curation.StateNeedsReview]),
		n("%d approved", "%d 条已通过", st.Counts[curation.StateApproved]),
	}}
	dataset := stageCard{Title: v.T("Dataset", "数据集"), Href: "/t/" + url.PathEscape(tenant) + "/datasets", Lines: []string{none}}
	if len(st.Datasets) > 0 {
		m := st.Datasets[0].Manifest
		dataset.Lines = []string{shortVersion(m.Version), fmt.Sprintf(v.T("train %d · val %d · test %d", "训练 %d · 验证 %d · 测试 %d"), m.Counts["train"], m.Counts["val"], m.Counts["test"])}
	}
	train := stageCard{Title: v.T("Train", "训练"), Href: base + "/run-settings", Lines: []string{none}}
	if len(st.Runs) > 0 {
		r := st.Runs[0]
		train.Href = base + "/runs/" + url.PathEscape(r.ID)
		train.Lines = []string{r.ID, r.Status}
	}
	evaluate := stageCard{Title: v.T("Evaluate", "评估"), Href: base + "/compare", Lines: []string{none}}
	for _, r := range st.Runs {
		if verdict, ok := st.Verdicts[r.ID]; ok {
			evaluate.Lines = []string{r.ID, verdictLabel(v, verdict)}
			break
		}
	}
	deploy := stageCard{Title: v.T("Deploy", "部署"), Off: true, Lines: []string{v.T("Not available yet", "暂不可用")}}
	return []stageCard{data, check, review, dataset, train, evaluate, deploy}
}
