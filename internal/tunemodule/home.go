package tunemodule

import (
	"bytes"
	"html/template"
	"net/http"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/curation"
)

var homeBody = template.Must(template.New("home").Parse(`<div class="card">
{{if .Projects}}<table class="rows"><tr><th>{{.V.T "Project" "项目"}}</th><th>{{.V.T "Waiting for review" "待审核"}}</th><th>{{.V.T "Approved" "已通过"}}</th><th>{{.V.T "You" "你的角色"}}</th></tr>
{{range .Projects}}<tr><td><a href="{{.Link}}/queue">{{.Name}}</a></td><td>{{.Waiting}}</td><td>{{.Approved}}</td>
<td>{{if .Roles.Review}}{{$.V.T "reviewer" "审核人"}}{{end}}{{if .Roles.Operate}} · {{$.V.T "operator" "操作员"}}{{end}}{{if not (or .Roles.Review .Roles.Operate)}}<span class="mut">{{$.V.T "reader" "只读"}}</span>{{end}}</td></tr>{{end}}
</table>{{else}}<p class="mut">{{.V.T "No projects you can open yet. An administrator makes projects and chooses their reviewers." "还没有你可以打开的项目。管理员可以创建项目并选择审核人。"}}</p>{{end}}
</div>`))

type homeProject struct {
	Name, Link        string
	Waiting, Approved int
	Roles             Roles
}

// home is the app's first page, at /t/<tenant>/: the projects this person can open, what waits
// for review in each, and their role there.
func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	c, ok := s.personPage(w, r)
	if !ok {
		return
	}
	v := s.View(r, c)
	var rows []homeProject
	ps, err := s.visibleProjects(r.Context(), c)
	for _, p := range ps {
		st := s.Root.For(curation.Scope{Tenant: c.TenantID, Project: p.Name})
		counts, _ := st.StateCounts(r.Context())
		rows = append(rows, homeProject{Name: p.Name, Link: reviewBase(c.TenantID, p.Name), Waiting: counts[curation.StateNeedsReview],
			Approved: counts[curation.StateApproved], Roles: RolesIn(c, p)})
	}
	page := module.Page{Title: v.T("Review", "审核"), Section: "review"}
	var b bytes.Buffer
	if err == nil {
		err = homeBody.Execute(&b, map[string]any{"V": v, "Projects": rows})
	}
	if err != nil {
		page.Error = err.Error()
	}
	page.Body = template.HTML(b.String())
	s.Page(w, r, v, page)
}
