package tunemodule

import (
	"bytes"
	"encoding/json"
	"html/template"
	"net/http"
	"sort"

	"github.com/xiant10/t10-modkit/module"
)

var projectsBody = template.Must(template.New("projects").Parse(`<div class="card">
{{if .Rows}}<table class="rows"><tr><th>{{.V.T "Project" "项目"}}</th><th>{{.V.T "Template" "模板"}}</th><th>{{.V.T "Reviewers" "审核人"}}</th><th>{{.V.T "Operators" "操作员"}}</th><th></th></tr>
{{range .Rows}}<tr><td><a href="{{.Link}}/queue">{{.Name}}</a></td><td>{{.Template}}</td><td>{{.Reviewers}}</td><td>{{.Operators}}</td>
<td>{{if .Operate}}<a href="{{.Uploads}}">{{$.V.T "Import data" "导入数据"}}</a> {{end}}{{if $.Admin}}<a href="{{$.Base}}p/{{.Name}}/settings">{{$.V.T "Members" "成员"}}</a>{{end}}</td></tr>{{end}}</table>
{{else if .Admin}}<p class="mut">{{.V.T "No projects yet. Make the first one with New project." "还没有项目。点击“新建项目”创建第一个。"}}</p>
{{else}}<p class="mut">{{.V.T "No projects you can open yet. An administrator makes projects and chooses their reviewers and operators." "还没有你可以打开的项目。管理员负责创建项目并选择审核人和操作员。"}}</p>{{end}}
{{if .Admin}}<p><a class="button primary" href="{{.Base}}admin#new-project">{{.V.T "New project" "新建项目"}}</a></p>{{end}}</div>`))

var artifactsBody = template.Must(template.New("artifacts").Parse(`<div class="card">
{{if .Rows}}<table class="rows"><tr><th>{{.V.T "Project" "项目"}}</th>{{range .Cols}}<th>{{index . 1}}</th>{{end}}<th>{{.V.T "Created" "创建时间"}}</th><th></th></tr>
{{range .Rows}}<tr><td>{{.Project}}</td>{{range .Values}}<td>{{.}}</td>{{end}}<td class="mut">{{.Created}}</td><td>{{if .Action}}<a href="{{.Action}}">{{.ActionLabel}}</a>{{end}}</td></tr>{{end}}</table>
{{else}}<p class="mut">{{.Empty}}</p>{{end}}</div>`))

type artifactLine struct {
	Project, Created    string
	Values              []string
	Action, ActionLabel string // what an operator can do with it next
}

// rowAction is a row's link for what can be done with it next, or "" when this person can't.
type rowAction func(v module.View, q *Req, key string) (href, label string)

// fineTuneAction is a dataset version's "Fine-tune on it", for the project's operators.
func fineTuneAction(v module.View, q *Req, version string) (string, string) {
	if !q.Roles.Operate {
		return "", ""
	}
	return fineTuneLink(q.Caller.TenantID, q.Project.Name, version), v.T("Fine-tune on it", "用它微调")
}

// projectsPage lists the projects this person can open.
func (s *Server) projectsPage(w http.ResponseWriter, r *http.Request) {
	c, ok := s.personPage(w, r)
	if !ok {
		return
	}
	v := s.View(r, c)
	ps, err := s.visibleProjects(r.Context(), c)
	type row struct {
		Name, Template, Link string
		Reviewers, Operators int
		Uploads              string
		Operate              bool
	}
	var rows []row
	for _, p := range ps {
		rows = append(rows, row{p.Name, p.Template, reviewBase(c.TenantID, p.Name), len(p.Settings.Reviewers), len(p.Settings.Operators),
			jobsBase(c.TenantID, p.Name) + "/uploads", RolesIn(c, p).Operate})
	}
	s.drawList(w, r, v, "projects", v.T("Projects", "项目"), projectsBody, map[string]any{"V": v, "Rows": rows, "Admin": has(c, PermAdmin), "Base": base(c)}, err)
}

// column is one column of an artifact list: the fact it shows and its heading.
type column struct{ Key, En, Zh string }

// artifactPage lists one kind of artifact (dataset versions or runs) across the person's
// projects, newest first.
func (s *Server) artifactPage(kind, section, titleEn, titleZh string, cols []column, emptyEn, emptyZh string, action rowAction) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, ok := s.personPage(w, r)
		if !ok {
			return
		}
		v := s.View(r, c)
		type line struct {
			artifactLine
			at string
		}
		var lines []line
		err := s.eachProject(r.Context(), c, func(q *Req) error {
			es, err := q.Store.Artifacts(r.Context(), kind)
			for _, e := range es {
				var sm map[string]any
				json.Unmarshal(e.Summary, &sm)
				f := artifactFacts(artifactRow{q.Project.Name, e, sm})
				l := line{artifactLine{Project: q.Project.Name, Created: e.CreatedAt.Format("2006-01-02 15:04")}, ts(e.CreatedAt)}
				for _, col := range cols {
					l.Values = append(l.Values, strOf(f[col.Key]))
				}
				if action != nil {
					l.Action, l.ActionLabel = action(v, q, e.Key)
				}
				lines = append(lines, l)
			}
			return err
		})
		sort.SliceStable(lines, func(a, b int) bool { return lines[a].at > lines[b].at })
		rows := make([]artifactLine, len(lines))
		for i, l := range lines {
			rows[i] = l.artifactLine
		}
		heads := make([][2]string, len(cols))
		for i, col := range cols {
			heads[i] = [2]string{col.Key, v.T(col.En, col.Zh)}
		}
		s.drawList(w, r, v, section, v.T(titleEn, titleZh), artifactsBody, map[string]any{"V": v, "Cols": heads, "Rows": rows, "Empty": v.T(emptyEn, emptyZh)}, err)
	}
}

func (s *Server) drawList(w http.ResponseWriter, r *http.Request, v module.View, section, title string, t *template.Template, data any, err error) {
	page := module.Page{Title: title, Section: section}
	var b bytes.Buffer
	if err == nil {
		err = t.Execute(&b, data)
	}
	if err != nil {
		page.Error = err.Error()
	}
	page.Body = template.HTML(b.String())
	s.Page(w, r, v, page)
}
