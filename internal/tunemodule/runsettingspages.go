package tunemodule

import (
	"bytes"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/xiant10/t10-modkit/module"
	"gopkg.in/yaml.v3"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/providers"
)

// projectLinks are the links between a project's operating pages.
var projectLinks = template.Must(template.New("links").Parse(`<p class="row"><a href="{{.Base}}/jobs">{{.V.T "Jobs" "作业"}}</a>
<a href="{{.Base}}/uploads">{{.V.T "Uploads and imports" "上传与导入"}}</a>
<a href="{{.Base}}/run-settings">{{.V.T "Run settings" "任务设置"}}</a>
<a href="{{.Base}}/model-settings">{{.V.T "Model settings" "模型设置"}}</a></p>`))

func links(v module.View, base string) template.HTML {
	var b bytes.Buffer
	projectLinks.Execute(&b, map[string]any{"V": v, "Base": base})
	return template.HTML(b.String())
}

var runSettingsList = template.Must(template.New("runSettingsList").Parse(`{{.Links}}
<div class="card"><h2>{{.V.T "Run settings" "任务设置"}}</h2>
<p class="mut">{{.V.T "What a fine-tuning run uses: the model, the training, its data, its cost limit, and what the tuned model must achieve." "微调任务使用的设置：模型、训练参数、数据、费用上限以及微调模型的晋级条件。"}}</p>
{{if .Rows}}<table class="rows"><tr><th>{{.V.T "Name" "名称"}}</th><th>{{.V.T "Provider" "服务商"}}</th><th>{{.V.T "Base model" "基座模型"}}</th><th>{{.V.T "Dataset" "数据集"}}</th><th>{{.V.T "Cost limit" "费用上限"}}</th><th></th></tr>
{{range .Rows}}<tr><td><a href="{{$.Base}}/run-settings/{{.Name}}">{{.Name}}</a></td><td>{{.Provider}}{{if .Missing}} <span class="mut">({{$.V.T "not ready" "未就绪"}})</span>{{end}}</td><td>{{.Model}}</td><td>{{.Dataset}}</td><td>{{with .Cap}}${{.}}{{end}}</td>
<td>{{if $.Operator}}<a href="{{$.Base}}/run-settings/new?from={{.Name}}">{{$.V.T "Copy" "复制"}}</a>{{end}}</td></tr>{{end}}</table>
{{else}}<p class="mut">{{.V.T "None yet." "还没有任务设置。"}}</p>{{end}}
{{if .Operator}}<p><a class="button primary" href="{{.Base}}/run-settings/new">{{.V.T "New run settings" "新建任务设置"}}</a></p>{{end}}</div>`))

var runSettingsForm = template.Must(template.New("runSettingsForm").Parse(`
{{define "field"}}<div{{with .Mode}} class="for-{{.}}"{{end}}><label>{{.Label}}
{{if eq .Kind "choice"}}<select name="{{.Key}}">{{range .Options}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}</select>
{{else if eq .Kind "files"}}<input type="hidden" name="{{.Key}}.sent" value="1"><select name="{{.Key}}" multiple size="4">{{range .Options}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}</select>
{{else}}<input name="{{.Key}}" value="{{.Value}}"{{if ne .Kind "text"}} inputmode="decimal"{{end}}>{{end}}</label>
{{range .Problems}}<div class="error">{{.}}</div>{{end}}{{if .Hint}}<p class="mut">{{.Hint}}</p>{{end}}</div>{{end}}
{{.Style}}{{.Links}}
{{if .Missing}}<div class="notice warn">{{.V.T "Runs with these settings can't start yet. The worker is missing:" "使用这些设置的任务暂时无法启动。工作进程缺少："}} {{range .Missing}}<code>{{.}}</code> {{end}}{{.V.T "Whoever runs this deployment sets it." "请由部署管理员设置。"}}</div>
{{else if .Unknown}}<div class="notice warn">{{.V.T "Whether this provider is ready isn't known: no worker has reported yet." "尚不清楚该服务商是否就绪：还没有工作进程上报。"}}</div>{{end}}
{{if .Problems}}<div class="error">{{.V.T "Not saved. Fix these and save again." "未保存。请修正以下问题后重新保存。"}}{{range .General}}
{{.}}{{end}}</div>{{end}}
<form method="post" action="{{.Base}}/run-settings/{{if .New}}new{{else}}{{.Name}}{{end}}"><input type="hidden" name="hash" value="{{.Hash}}"><input type="hidden" name="from" value="{{.From}}">
<fieldset{{if not .Operator}} disabled{{end}} style="border:0;padding:0;margin:0;display:flex;flex-direction:column;gap:.85rem;min-width:0">
{{if .New}}<div class="card"><label>{{.V.T "Name of these settings (lower-case, with hyphens)" "设置名称（小写字母和连字符）"}} <input name="settings_name" value="{{.Name}}" required pattern="[a-z0-9]+(-[a-z0-9]+)*"></label></div>{{end}}
{{range .Sections}}<div class="card"><h2>{{.Title}}</h2><div class="fields">{{range .Fields}}{{template "field" .}}{{end}}</div></div>{{end}}
<div class="card"><h2>{{.V.T "Measures" "指标"}}</h2><p class="mut">{{.V.T "Each scores an answer from 0 to 1. judge asks the project's judge model, which costs money. Clear a row to remove it." "每个指标为回答打 0 到 1 分。judge 会调用项目的评审模型，需要付费。清空一行即可删除。"}}</p>
<table class="rows"><tr><th>{{.V.T "Name" "名称"}}</th><th>{{.V.T "Type" "类型"}}</th><th>{{.V.T "Pattern (for regex)" "正则（仅 regex）"}}</th></tr>
{{range .Metrics}}<tr>{{range .}}<td>{{if eq .Kind "choice"}}<select name="{{.Key}}">{{range .Options}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}</select>{{else}}<input name="{{.Key}}" value="{{.Value}}">{{end}}{{range .Problems}}<div class="error">{{.}}</div>{{end}}</td>{{end}}</tr>{{end}}</table></div>
{{if .Operator}}<div class="row"><button class="btn primary">{{.V.T "Save" "保存"}}</button></div>{{end}}</fieldset></form>
{{if and .Operator (not .New)}}<div class="card"><div class="row"><a class="button" href="{{.Base}}/run-settings/new?from={{.Name}}">{{.V.T "Copy" "复制"}}</a>
<form method="post" action="{{.Base}}/run-settings/{{.Name}}/delete"><input type="hidden" name="hash" value="{{.Hash}}"><button class="btn">{{.V.T "Delete" "删除"}}</button></form></div>
<p class="mut">{{.V.T "Runs already started keep the settings they were started with." "已启动的任务保留启动时的设置。"}}</p></div>{{end}}`))

// formStyle lays settings out in columns and hides what doesn't apply: the fields of kinds of
// evaluation that aren't chosen, and a model's own settings while it shares another's. Hidden
// fields are still sent, so nothing is lost; a browser without :has shows them all.
const formStyle = template.HTML(`<style>
.fields { display: grid; grid-template-columns: repeat(auto-fill, minmax(16rem, 1fr)); gap: .8rem 1rem; align-items: start; }
form:has(select[name="eval.mode"] option[value=""]:checked) :is(.for-rollout, .for-extraction),
form:has(select[name="eval.mode"] option[value="rollout"]:checked) :is(.for-chat, .for-extraction),
form:has(select[name="eval.mode"] option[value="extraction"]:checked) :is(.for-chat, .for-rollout),
.card:has(.same:checked) .fields { display: none; }
</style>`)

type option struct {
	Value, Label string
	Selected     bool
}

type fieldView struct {
	Key, Label, Hint, Value string
	Kind                    settingKind
	Mode                    string // the kind of evaluation it is for, or "" for every one
	Options                 []option
	Problems                []string
}

type sectionView struct {
	Title  string
	Fields []fieldView
}

// choices are a choice field's options, always including what it is set to.
func choices(current string, opts ...option) []option {
	found := false
	for i := range opts {
		opts[i].Selected = opts[i].Value == current
		found = found || opts[i].Selected
	}
	if !found {
		opts = append([]option{{current, current, true}}, opts...)
	}
	return opts
}

func plain(values ...string) []option {
	out := make([]option, len(values))
	for i, v := range values {
		out[i] = option{Value: v, Label: v}
	}
	return out
}

func (sc jobScope) fieldOptions(v module.View, key, current string) []option {
	files := func(uploaded bool) []option {
		out := []option{{"", v.T("(none)", "（无）"), false}}
		for _, f := range sc.projectFiles(uploaded) {
			out = append(out, option{Value: f.Path, Label: f.Label})
		}
		return out
	}
	switch key {
	case "provider":
		return choices(current, plain(providers.Names()...)...)
	case "method":
		return choices(current, plain(providers.MethodLoRA, providers.MethodFull)...)
	case "eval.mode":
		return choices(current, option{"", v.T("Answers to the dataset's test examples", "数据集测试样本的回答"), false},
			option{"rollout", v.T("Agent tasks in a sandbox", "沙箱中的智能体任务"), false}, option{"extraction", v.T("Sales capture on gold sets", "黄金集上的销售信息提取"), false})
	case "dataset":
		opts := plain("latest")
		vs, _ := datasets.List(filepath.Join(sc.Dir, artifacts.Datasets.Rel()))
		slices.SortFunc(vs, func(a, b *datasets.Version) int { return b.Manifest.CreatedAt.Compare(a.Manifest.CreatedAt) })
		for _, x := range vs {
			opts = append(opts, option{x.Manifest.Version, x.Manifest.Version + " · " + x.Manifest.CreatedAt.Format("2006-01-02 15:04"), false})
		}
		return choices(current, opts...)
	case "eval.sanity_set":
		return choices(current, files(true)...)
	case "eval.rollout.tasks":
		return choices(current, files(false)...)
	}
	return nil
}

// runSettingsView is the form for run settings whose YAML is b.
func (s *Server) runSettingsView(sc jobScope, v module.View, b []byte, problems []string) (map[string]any, error) {
	_, top, err := parseYAML(b)
	if err != nil {
		return nil, err
	}
	var items []*yaml.Node
	if l := lookup(top, "eval.metrics"); l != nil && l.Kind == yaml.SequenceNode {
		items = l.Content
	}
	byField, general := problemsByField(problems, len(items)+1)
	var secs []sectionView
	for _, sec := range runSections {
		sv := sectionView{Title: v.T(sec.En, sec.Zh)}
		for _, f := range sec.Fields {
			fv := fieldView{Key: f.Key, Label: v.T(f.En, f.Zh), Hint: v.T(f.HintEn, f.HintZh), Kind: f.Kind, Problems: byField[f.Key], Value: scalar(lookup(top, f.Key))}
			fv.Mode = f.Mode
			if fv.Kind == "" {
				fv.Kind = textSetting
			}
			switch f.Kind {
			case choiceSetting:
				fv.Options = sc.fieldOptions(v, f.Key, fv.Value)
			case filesSetting:
				chosen := stringsOf(lookup(top, f.Key))
				for _, c := range chosen {
					fv.Options = append(fv.Options, option{c, c, true})
				}
				for _, c := range sc.projectFiles(false) {
					if !slices.Contains(chosen, c.Path) {
						fv.Options = append(fv.Options, option{c.Path, c.Label, false})
					}
				}
			}
			sv.Fields = append(sv.Fields, fv)
		}
		secs = append(secs, sv)
	}
	var metrics [][]fieldView
	for i := range len(items) + 1 { // one empty row to add a measure
		var item *yaml.Node
		if i < len(items) {
			item = items[i]
		}
		var row []fieldView
		for _, part := range metricParts {
			fv := fieldView{Key: metricKey(i, part), Value: scalar(child(item, part)), Kind: textSetting, Problems: byField[metricKey(i, part)]}
			if part == "type" {
				fv.Kind, fv.Options = choiceSetting, choices(fv.Value, plain("", "exact_match", "contains", "regex", "judge")...)
			}
			row = append(row, fv)
		}
		metrics = append(metrics, row)
	}
	missing, known := sc.providerMissing(scalar(lookup(top, "provider")))
	return map[string]any{"V": v, "Sections": secs, "Metrics": metrics, "Problems": problems, "General": general, "Missing": missing, "Unknown": !known}, nil
}

func (s *Server) drawRunSettings(w http.ResponseWriter, r *http.Request, q *Req, v module.View, data map[string]any, title, errText string) {
	base := jobsBase(q.Caller.TenantID, q.Project.Name)
	data["Base"], data["Operator"], data["Links"], data["Style"] = base, q.Roles.Operate, links(v, base), formStyle
	page := module.Page{Title: title, Section: "jobs", Notice: r.URL.Query().Get("notice"), Error: errText}
	var b bytes.Buffer
	if err := runSettingsForm.Execute(&b, data); err != nil {
		page.Error = err.Error()
	}
	page.Body = template.HTML(b.String())
	s.Page(w, r, v, page)
}

func (s *Server) runSettingsIndex(w http.ResponseWriter, r *http.Request) {
	q, v, sc, ok := s.scopedPage(w, r, NeedSee)
	if !ok {
		return
	}
	all, err := sc.allRunSettings()
	type row struct {
		Name, Provider, Model, Dataset, Cap string
		Missing                             bool
	}
	var rows []row
	for _, rs := range all {
		_, top, err := parseYAML(rs.YAML)
		if err != nil {
			continue
		}
		get := func(k string) string { return scalar(child(top, k)) }
		missing, _ := sc.providerMissing(get("provider"))
		rows = append(rows, row{rs.Name, get("provider"), get("base_model"), get("dataset"), get("spend_cap_usd"), len(missing) > 0})
	}
	base := jobsBase(q.Caller.TenantID, q.Project.Name)
	page := module.Page{Title: v.T("Run settings", "任务设置") + " · " + q.Project.Name, Section: "jobs", Notice: r.URL.Query().Get("notice"), Error: r.URL.Query().Get("error")}
	var b bytes.Buffer
	if err == nil {
		err = runSettingsList.Execute(&b, map[string]any{"V": v, "Base": base, "Links": links(v, base), "Rows": rows, "Operator": q.Roles.Operate})
	}
	if err != nil {
		page.Error = err.Error()
	}
	page.Body = template.HTML(b.String())
	s.Page(w, r, v, page)
}

func (s *Server) runSettingsPage(w http.ResponseWriter, r *http.Request) {
	q, v, sc, ok := s.scopedPage(w, r, NeedSee)
	if !ok {
		return
	}
	rs, err := sc.runSettings(r.PathValue("name"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	data, err := s.runSettingsView(sc, v, rs.YAML, nil)
	if err != nil {
		s.Page(w, r, v, module.Page{Title: rs.Name, Section: "jobs", Error: err.Error()})
		return
	}
	data["Name"], data["Hash"] = rs.Name, rs.hash()
	s.drawRunSettings(w, r, q, v, data, rs.Name, r.URL.Query().Get("error"))
}

// startingPoint is what new run settings begin as: a copy of others, or the offline provider's.
func (sc jobScope) startingPoint(from string) ([]byte, error) {
	if from == "" {
		return []byte(newRunSettings), nil
	}
	rs, err := sc.runSettings(from)
	if err != nil {
		return nil, err
	}
	return rs.YAML, nil
}

func (s *Server) runSettingsNew(w http.ResponseWriter, r *http.Request) {
	q, v, sc, ok := s.scopedPage(w, r, NeedOperate)
	if !ok {
		return
	}
	from := r.URL.Query().Get("from")
	b, err := sc.startingPoint(from)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	data, err := s.runSettingsView(sc, v, b, nil)
	if err != nil {
		s.Page(w, r, v, module.Page{Title: v.T("New run settings", "新建任务设置"), Section: "jobs", Error: err.Error()})
		return
	}
	data["New"], data["From"] = true, from
	s.drawRunSettings(w, r, q, v, data, v.T("New run settings", "新建任务设置"), "")
}

// maxForm bounds a settings form.
const maxForm = 1 << 20

// runSettingsSave saves the form: new settings at /new, or a change to those named. What was
// entered is shown again with its problems when it can't be saved.
func (s *Server) runSettingsSave(w http.ResponseWriter, r *http.Request) {
	q, v, sc, ok := s.scopedPage(w, r, NeedOperate)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxForm)
	base := jobsBase(q.Caller.TenantID, q.Project.Name) + "/run-settings"
	if err := r.ParseForm(); err != nil {
		redirect(w, r, base, "error", err.Error())
		return
	}
	f := r.PostForm
	name, hash, from := r.PathValue("name"), f.Get("hash"), f.Get("from")
	isNew := name == "" // the route for /new has no name
	title := name
	var src []byte
	var err error
	if isNew {
		name, hash, title = strings.TrimSpace(f.Get("settings_name")), "", v.T("New run settings", "新建任务设置")
		src, err = sc.startingPoint(from)
	} else {
		var rs *runSettings
		if rs, err = sc.runSettings(name); err == nil {
			src = rs.YAML
			if rs.hash() != hash {
				err = errSettingsChanged
			}
		}
	}
	if errors.Is(err, curation.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		redirect(w, r, base+"/"+url.PathEscape(name), "error", err.Error())
		return
	}
	out, problems, err := editRunSettings(src, f)
	if err == nil {
		for _, p := range sc.checkRunSettings(out, src) {
			field, _, _ := strings.Cut(p, ": ")
			// A value that isn't a number is missing from the result: say only the first thing.
			if !slices.ContainsFunc(problems, func(x string) bool { return strings.HasPrefix(x, field+": ") }) {
				problems = append(problems, p)
			}
		}
		if len(problems) == 0 {
			err = sc.saveRunSettings(name, hash, out)
		}
	}
	if err == nil && len(problems) == 0 {
		redirect(w, r, base+"/"+name, "notice", v.T("Saved.", "已保存。"))
		return
	}
	errText := ""
	if err != nil {
		errText = err.Error()
	}
	if out == nil {
		out = src
	}
	data, verr := s.runSettingsView(sc, v, out, problems)
	if verr != nil {
		redirect(w, r, base, "error", verr.Error())
		return
	}
	showEntered(data, f)
	data["Name"], data["Hash"], data["New"], data["From"] = name, hash, isNew, from
	s.drawRunSettings(w, r, q, v, data, title, errText)
}

// showEntered puts text that couldn't be saved, such as letters in a number, back in its field.
func showEntered(data map[string]any, f url.Values) {
	for _, sec := range data["Sections"].([]sectionView) {
		for i := range sec.Fields {
			if x := &sec.Fields[i]; (x.Kind == intSetting || x.Kind == numberSetting) && f.Has(x.Key) {
				x.Value = f.Get(x.Key)
			}
		}
	}
}

func (s *Server) runSettingsDelete(w http.ResponseWriter, r *http.Request) {
	q, v, sc, ok := s.scopedPage(w, r, NeedOperate)
	if !ok {
		return
	}
	base := jobsBase(q.Caller.TenantID, q.Project.Name) + "/run-settings"
	if err := sc.deleteRunSettings(r.PathValue("name"), r.FormValue("hash")); err != nil {
		redirect(w, r, base, "error", err.Error())
		return
	}
	redirect(w, r, base, "notice", v.T("Deleted.", "已删除。"))
}

// apiRunSettings is GET /v1/projects/{project}/run-settings: the names a run can be started
// with.
func (s *Server) apiRunSettings(w http.ResponseWriter, r *http.Request) {
	q, ok := s.project(w, r, NeedSee)
	if !ok {
		return
	}
	sc, err := s.jobScope(q)
	if err != nil {
		jobError(w, err)
		return
	}
	all, err := sc.allRunSettings()
	if err != nil {
		jobError(w, err)
		return
	}
	out := []map[string]any{}
	for _, rs := range all {
		out = append(out, map[string]any{"name": rs.Name, "config": string(rs.YAML)})
	}
	module.Reply(w, 200, map[string]any{"run_settings": out})
}
