package tunemodule

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/projectcfg"
)

// A project's model settings: which model writes drafts, which judges, and which proposes
// edits, with their prices and limits. Administrators set them, since they bound what
// operators may spend. Where a model is served and its key are the deployment's, so the page
// neither shows nor takes those.

type modelRole struct{ Key, En, Zh string }

var modelRoles = []modelRole{
	{"llm", "Writing drafts", "撰写草稿"},
	{"judge", "Judging records and answers", "评审记录与回答"},
	{"agent", "Proposing edits", "提出修改建议"},
}

var modelForm = template.Must(template.New("models").Parse(`{{.Style}}{{.Links}}
{{if not .Admin}}<p class="mut">{{.V.T "Only a tenant administrator can change these." "只有租户管理员可以修改这些设置。"}}</p>{{end}}
{{if .Failed}}<div class="error">{{.V.T "Not saved. Fix these and save again." "未保存。请修正以下问题后重新保存。"}}</div>{{end}}
<form method="post" action="{{.Base}}/model-settings"><input type="hidden" name="hash" value="{{.Hash}}">
<fieldset{{if not .Admin}} disabled{{end}} style="border:0;padding:0;margin:0;display:flex;flex-direction:column;gap:.85rem;min-width:0">
{{range .Roles}}<div class="card"><h2>{{.Title}}</h2>
{{if .Shares}}<label><input type="checkbox" class="same" name="{{.Key}}.same" value="true" style="width:auto"{{if .Same}} checked{{end}}> {{$.V.T "Same as for writing drafts" "与撰写草稿相同"}}</label>{{end}}
<div class="fields">{{range .Fields}}<div><label>{{.Label}} <input name="{{.Key}}" value="{{.Value}}"{{if ne .Kind "text"}} inputmode="decimal"{{end}}></label>{{range .Problems}}<div class="error">{{.}}</div>{{end}}{{if .Hint}}<p class="mut">{{.Hint}}</p>{{end}}</div>{{end}}</div></div>{{end}}
{{if .Admin}}<div class="row"><button class="btn primary">{{.V.T "Save" "保存"}}</button></div>{{end}}</fieldset></form>`))

type roleView struct {
	Key, Title   string
	Shares, Same bool
	Fields       []fieldView
}

// modelFields are a role's settings as form fields, reading and setting c.
func modelFields(v module.View, role string, c *projectcfg.LLMConfig) []struct {
	fieldView
	set func(string) (problem string)
} {
	type field = struct {
		fieldView
		set func(string) string
	}
	num := func(dst *float64, most float64, why string) func(string) string {
		return func(t string) string {
			if t == "" {
				*dst = 0
				return ""
			}
			f, err := strconv.ParseFloat(t, 64)
			if err != nil || math.IsNaN(f) || f < 0 || f > most {
				return why
			}
			*dst = f
			return ""
		}
	}
	text := func(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }
	money := v.T("must be a number, 0 or more", "必须是大于或等于 0 的数字")
	fv := func(name, label, hint, value string, kind settingKind) fieldView {
		return fieldView{Key: role + "." + name, Label: label, Hint: hint, Value: value, Kind: kind}
	}
	return []field{
		{fv("model", v.T("Model", "模型"), v.T("A model or alias the deployment serves, such as smart or fast. Empty for fast.", "部署提供的模型或别名，例如 smart 或 fast。留空则为 fast。"), c.Model, textSetting),
			func(t string) string { c.Model = t; return "" }},
		{fv("input_per_m", v.T("Price per million input tokens (USD)", "每百万输入 token 价格（美元）"), "", text(c.Pricing.InputPerM), numberSetting), num(&c.Pricing.InputPerM, 1e6, money)},
		{fv("output_per_m", v.T("Price per million output tokens (USD)", "每百万输出 token 价格（美元）"), v.T("Estimates and spend limits are worked out from these prices. At 0, nothing counts towards the limit.", "费用估算和上限按这些价格计算。价格为 0 时不计入上限。"), text(c.Pricing.OutputPerM), numberSetting), num(&c.Pricing.OutputPerM, 1e6, money)},
		{fv("max_tokens", v.T("Tokens per answer at most", "每个回答最多 token 数"), "", strconv.Itoa(c.MaxTokens), intSetting),
			func(t string) string {
				n := 0
				if t != "" {
					var err error
					if n, err = strconv.Atoi(t); err != nil || n < 0 || n > 1e7 {
						return v.T("must be a whole number, 0 or more", "必须是大于或等于 0 的整数")
					}
				}
				c.MaxTokens = n
				return ""
			}},
		{fv("temperature", v.T("Temperature", "温度"), "", text(c.Temperature), numberSetting), num(&c.Temperature, 2, v.T("must be between 0 and 2", "必须在 0 到 2 之间"))},
		{fv("spend_limit", v.T("Most a job may spend (USD)", "单个作业花费上限（美元）"), v.T("0 means no limit.", "0 表示不限制。"), text(c.SpendLimit), numberSetting), num(&c.SpendLimit, 1e6, money)},
	}
}

func roleConfig(s *projectcfg.Settings, key string) **projectcfg.LLMConfig {
	if key == "judge" {
		return &s.Judge
	}
	return &s.Agent
}

func settingsHash(s projectcfg.Settings) string {
	b, _ := projectcfg.Marshal(&s)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (s *Server) drawModelSettings(w http.ResponseWriter, r *http.Request, q *Req, v module.View, form url.Values, problems map[string]string, errText string) {
	base := jobsBase(q.Caller.TenantID, q.Project.Name)
	set := q.Project.Settings
	var roles []roleView
	for _, m := range modelRoles {
		rv := roleView{Key: m.Key, Title: v.T(m.En, m.Zh), Shares: m.Key != "llm"}
		c := set.Role(m.Key)
		rv.Same = rv.Shares && *roleConfig(&set, m.Key) == nil
		if form != nil {
			rv.Same = rv.Shares && form.Get(m.Key+".same") == "true"
		}
		for _, f := range modelFields(v, m.Key, &c) {
			if form != nil && form.Has(f.Key) {
				f.Value = form.Get(f.Key)
			}
			if p := problems[f.Key]; p != "" {
				f.Problems = []string{p}
			}
			rv.Fields = append(rv.Fields, f.fieldView)
		}
		roles = append(roles, rv)
	}
	hash := settingsHash(set)
	if form != nil {
		hash = form.Get("hash")
	}
	page := module.Page{Title: v.T("Model settings", "模型设置") + " · " + q.Project.Name, Section: "jobs", Notice: r.URL.Query().Get("notice"), Error: errText}
	var b bytes.Buffer
	if err := modelForm.Execute(&b, map[string]any{"V": v, "Base": base, "Links": links(v, base), "Style": formStyle, "Roles": roles, "Admin": q.Roles.Admin, "Hash": hash, "Failed": len(problems) > 0}); err != nil {
		page.Error = err.Error()
	}
	page.Body = template.HTML(b.String())
	s.Page(w, r, v, page)
}

func (s *Server) modelSettingsPage(w http.ResponseWriter, r *http.Request) {
	q, v, ok := s.pageProject(w, r, NeedSee)
	if !ok {
		return
	}
	s.drawModelSettings(w, r, q, v, nil, nil, r.URL.Query().Get("error"))
}

func (s *Server) modelSettingsSave(w http.ResponseWriter, r *http.Request) {
	q, v, ok := s.pageProject(w, r, NeedSee)
	if !ok {
		return
	}
	if !q.Roles.Admin {
		s.Page(w, r, v, module.Page{Title: v.T("Model settings", "模型设置"), Section: "jobs", Error: needMessage(NeedAdmin, q.Project)})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxForm)
	back := jobsBase(q.Caller.TenantID, q.Project.Name) + "/model-settings"
	if err := r.ParseForm(); err != nil {
		redirect(w, r, back, "error", err.Error())
		return
	}
	f := r.PostForm
	settingsMu.Lock()
	defer settingsMu.Unlock()
	tenant := s.Root.For(curation.Scope{Tenant: q.Caller.TenantID})
	row, err := tenant.ProjectRow(r.Context(), q.Project.Name) // as it is now, under the lock
	if err != nil {
		redirect(w, r, back, "error", err.Error())
		return
	}
	set := row.Settings
	if settingsHash(set) != f.Get("hash") {
		redirect(w, r, back, "error", v.T("Someone else changed these settings since you opened them; here is how they are now.", "打开页面后其他人修改了这些设置；以下为当前设置。"))
		return
	}
	problems := map[string]string{}
	for _, m := range modelRoles {
		c := set.Role(m.Key) // where it is served stays as it is
		if m.Key != "llm" && f.Get(m.Key+".same") == "true" {
			*roleConfig(&set, m.Key) = nil
			continue
		}
		for _, x := range modelFields(v, m.Key, &c) {
			if f.Has(x.Key) {
				if p := x.set(strings.TrimSpace(f.Get(x.Key))); p != "" {
					problems[x.Key] = p
				}
			}
		}
		if m.Key == "llm" {
			set.LLM = c
		} else {
			*roleConfig(&set, m.Key) = &c
		}
	}
	if len(problems) > 0 {
		s.drawModelSettings(w, r, q, v, f, problems, "")
		return
	}
	if err := tenant.SetProjectSettings(r.Context(), q.Project.Name, set); err != nil {
		redirect(w, r, back, "error", err.Error())
		return
	}
	redirect(w, r, back, "notice", v.T("Saved.", "已保存。"))
}
