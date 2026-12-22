package tunemodule

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/xiant10/t10-modkit/httpjson"
	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/projectcfg"
	"t10-finetune/templates"
)

// ---- What the pages and the API share ----

// createProject makes a project in the person's tenant from a template: its settings from the
// template's ft.yaml (with its creator as reviewer and operator, since members are user IDs
// here), and its other files (quality
// and sandbox settings, examples) in the project's folder on the artifact volume.
func (s *Server) createProject(ctx context.Context, c module.Caller, name, tmpl string) (*curation.ProjectRow, error) {
	if tmpl == "" {
		tmpl = "blank"
	}
	src, err := templates.FS(tmpl)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errBadRequest, err)
	}
	raw, err := fs.ReadFile(src, "ft.yaml")
	if err != nil {
		return nil, err
	}
	var settings projectcfg.Settings
	if err := projectcfg.Decode(raw, &settings, nil); err != nil {
		return nil, fmt.Errorf("template %s: %w", tmpl, err)
	}
	// The person who makes it reviews and operates it, so they can start at once; they choose
	// others, or leave, on Members.
	settings.Reviewers, settings.Operators = nil, nil
	if c.UserID != "" {
		settings.Reviewers, settings.Operators = []string{c.UserID}, []string{c.UserID}
	}
	t := s.Root.For(curation.Scope{Tenant: c.TenantID})
	p, err := t.CreateProject(ctx, author(c, ""), curation.ProjectRow{Name: name, Template: tmpl, Settings: settings})
	if err != nil {
		return nil, err
	}
	if v, ok := s.Files.(artifacts.Volume); ok {
		dir, err := v.ProjectDir(c.TenantID, name)
		if err != nil {
			return nil, err
		}
		if err := copyTemplate(src, dir); err != nil {
			return nil, fmt.Errorf("project %s made, but its template files weren't copied: %w", name, err)
		}
	}
	return p, nil
}

// copyTemplate writes a template's files, except ft.yaml (the project row holds it), into dir.
func copyTemplate(src fs.FS, dir string) error {
	return fs.WalkDir(src, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == "ft.yaml" {
			return err
		}
		target := filepath.Join(dir, filepath.FromSlash(p))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := fs.ReadFile(src, p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
}

var errBadRequest = errors.New("bad request")

// people are the tenant's active members who are people (not agents' accounts), by name.
func (s *Server) people(ctx context.Context, tenant string) ([]module.Member, error) {
	svc, ok := s.Access.(module.Service)
	if !ok {
		return nil, errors.New("member list unavailable")
	}
	all, err := svc.Members(ctx, tenant)
	if err != nil {
		return nil, err
	}
	var out []module.Member
	for _, m := range all {
		if m.Kind != "agent" {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

// nameCache holds tenants' people's names, each read at most once a minute.
type nameCache struct {
	mu   sync.Mutex
	byID map[string]namesAt
}

type namesAt struct {
	names map[string]string
	at    time.Time
}

// NamesFor is how long a tenant's names are reused; NamesWait how long a page waits for them.
var (
	NamesFor  = time.Minute
	NamesWait = 1500 * time.Millisecond
)

// whoIs names a tenant's people: their display name, or their user ID when it isn't known or
// the member list can't be read in time.
func (s *Server) whoIs(ctx context.Context, tenant string) func(string) string {
	s.names.mu.Lock()
	cached, ok := s.names.byID[tenant]
	s.names.mu.Unlock()
	names := cached.names
	if !ok || time.Since(cached.at) > NamesFor {
		ctx, cancel := context.WithTimeout(ctx, NamesWait)
		defer cancel()
		if ms, err := s.people(ctx, tenant); err == nil {
			names = map[string]string{}
			for _, m := range ms {
				names[m.UserID] = m.Name
			}
			s.names.mu.Lock()
			if s.names.byID == nil {
				s.names.byID = map[string]namesAt{}
			}
			s.names.byID[tenant] = namesAt{names, time.Now()}
			s.names.mu.Unlock()
		}
	}
	return func(id string) string {
		if n := names[id]; n != "" {
			return n
		}
		return id
	}
}

// setMembers replaces a project's reviewer and operator lists. Each must be an active person in
// the tenant; anyone listed before who has left is dropped.
func (s *Server) setMembers(ctx context.Context, c module.Caller, project string, reviewers, operators []string) error {
	people, err := s.people(ctx, c.TenantID)
	if err != nil {
		return err
	}
	active := map[string]bool{}
	for _, m := range people {
		active[m.UserID] = true
	}
	var unknown []string
	for _, id := range slices.Concat(reviewers, operators) {
		if !active[id] {
			unknown = append(unknown, id)
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("%w: not active people in this tenant: %s", errBadRequest, strings.Join(unknown, ", "))
	}
	return s.Root.For(curation.Scope{Tenant: c.TenantID}).SetProjectMembers(ctx, project, dedupe(reviewers), dedupe(operators))
}

func dedupe(v []string) []string {
	out := []string{}
	for _, x := range v {
		if x != "" && !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

// tenantAdmin is the person, when they may administer projects (tune:admin).
func (s *Server) tenantAdmin(w http.ResponseWriter, r *http.Request) (module.Caller, bool) {
	c, ok := s.person(w, r)
	if !ok {
		return c, false
	}
	if t := r.PathValue("tenant"); t != "" && t != c.TenantID {
		httpjson.Error(w, http.StatusNotFound, "not_found", "")
		return c, false
	}
	if !has(c, PermAdmin) {
		httpjson.Error(w, http.StatusForbidden, "forbidden", needMessage(NeedAdmin, nil))
		return c, false
	}
	return c, true
}

func adminError(w http.ResponseWriter, err error) {
	if errors.Is(err, errBadRequest) {
		httpjson.Error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	storeError(w, err)
}

// ---- The API ----

// apiCreateProject is POST /v1/projects, {"name", "template"}.
func (s *Server) apiCreateProject(w http.ResponseWriter, r *http.Request) {
	c, ok := s.tenantAdmin(w, r)
	if !ok {
		return
	}
	var in struct{ Name, Template string }
	if !httpjson.Decode(w, r, &in) {
		return
	}
	p, err := s.createProject(r.Context(), c, in.Name, in.Template)
	if err != nil {
		adminError(w, err)
		return
	}
	module.Reply(w, http.StatusCreated, map[string]any{"name": p.Name, "template": p.Template})
}

// apiSetMembers is PUT /v1/projects/{project}/members, {"reviewers": [...], "operators": [...]}.
func (s *Server) apiSetMembers(w http.ResponseWriter, r *http.Request) {
	q, ok := s.project(w, r, NeedAdmin)
	if !ok {
		return
	}
	var in struct{ Reviewers, Operators []string }
	if !httpjson.Decode(w, r, &in) {
		return
	}
	if err := s.setMembers(r.Context(), q.Caller, q.Project.Name, in.Reviewers, in.Operators); err != nil {
		adminError(w, err)
		return
	}
	module.Reply(w, 200, map[string]any{"reviewers": dedupe(in.Reviewers), "operators": dedupe(in.Operators)})
}

// apiArchive is POST /v1/projects/{project}/archive.
func (s *Server) apiArchive(w http.ResponseWriter, r *http.Request) {
	q, ok := s.project(w, r, NeedAdmin)
	if !ok {
		return
	}
	if err := s.Root.For(curation.Scope{Tenant: q.Caller.TenantID}).ArchiveProject(r.Context(), q.Project.Name); err != nil {
		storeError(w, err)
		return
	}
	module.Reply(w, 200, map[string]any{"archived": q.Project.Name})
}

// ---- The pages ----

var adminBody = template.Must(template.New("admin").Parse(`
<div class="card">
<h2>{{.V.T "Projects" "项目"}}</h2>
{{if .Projects}}<table class="rows"><tr><th>{{.V.T "Name" "名称"}}</th><th>{{.V.T "Template" "模板"}}</th><th>{{.V.T "Reviewers" "审核人"}}</th><th>{{.V.T "Operators" "操作员"}}</th><th></th></tr>
{{range .Projects}}<tr><td>{{.Name}}</td><td>{{.Template}}</td><td>{{len .Settings.Reviewers}}</td><td>{{len .Settings.Operators}}</td>
<td><a href="{{$.Base}}p/{{.Name}}/settings">{{$.V.T "Members" "成员"}}</a></td></tr>{{end}}</table>
{{else}}<p class="mut">{{.V.T "No projects yet." "还没有项目。"}}</p>{{end}}
</div>
<div class="card" id="new-project">
<h2>{{.V.T "New project" "新建项目"}}</h2>
<form method="post" action="{{.Base}}admin/projects">
<label>{{.V.T "Name (lower-case, with hyphens)" "名称（小写字母和连字符）"}} <input name="name" required pattern="[a-z0-9]+(-[a-z0-9]+)*"></label>
<label>{{.V.T "Template" "模板"}} <select name="template">{{range .Templates}}<option>{{.}}</option>{{end}}</select></label>
<button class="btn primary">{{.V.T "Create" "创建"}}</button>
</form>
</div>`))

var membersBody = template.Must(template.New("members").Parse(`
<div class="card">
<h2>{{.Project.Name}}</h2>
<form method="post" action="{{.Base}}p/{{.Project.Name}}/settings/members">
<table class="rows"><tr><th>{{.V.T "Person" "成员"}}</th><th>{{.V.T "Unit" "部门"}}</th><th>{{.V.T "Reviewer" "审核人"}}</th><th>{{.V.T "Operator" "操作员"}}</th></tr>
{{range .People}}<tr><td>{{.Name}}</td><td>{{.Unit}}</td>
<td><input type="checkbox" name="reviewer" value="{{.UserID}}"{{if .Reviewer}} checked{{end}}></td>
<td><input type="checkbox" name="operator" value="{{.UserID}}"{{if .Operator}} checked{{end}}></td></tr>{{end}}
{{range .Departed}}<tr class="mut"><td>{{.}}</td><td colspan="3">{{$.V.T "left the tenant; dropped when you save" "已离开租户，保存时移除"}}</td></tr>{{end}}
</table>
<button class="btn primary">{{.V.T "Save" "保存"}}</button>
</form>
</div>
<div class="card">
<form method="post" action="{{.Base}}p/{{.Project.Name}}/settings/archive">
<p class="mut">{{.V.T "Archiving hides the project; its records and files stay." "归档后项目不再显示，数据和文件保留。"}}</p>
<button class="btn">{{.V.T "Archive project" "归档项目"}}</button>
</form>
</div>`))

type memberRow struct {
	module.Member
	Reviewer, Operator bool
}

func base(c module.Caller) string { return "/t/" + url.PathEscape(c.TenantID) + "/" }

// pageAdmin is the person on an admin page, or false after answering (sign-in, or a page saying
// they can't).
func (s *Server) pageAdmin(w http.ResponseWriter, r *http.Request) (module.Caller, module.View, bool) {
	c, ok := s.personPage(w, r)
	if !ok {
		return c, module.View{}, false
	}
	v := s.View(r, c)
	if !has(c, PermAdmin) {
		s.Page(w, r, v, module.Page{Title: v.T("Set up", "设置"), Section: "admin", Error: v.T("Setting up projects needs tune:admin.", "设置项目需要 tune:admin 权限。")})
		return c, v, false
	}
	return c, v, true
}

func (s *Server) adminPage(w http.ResponseWriter, r *http.Request) {
	c, v, ok := s.pageAdmin(w, r)
	if !ok {
		return
	}
	ps, err := s.Root.For(curation.Scope{Tenant: c.TenantID}).ProjectRows(r.Context(), false)
	var b bytes.Buffer
	if err == nil {
		err = adminBody.Execute(&b, map[string]any{"V": v, "Base": base(c), "Projects": ps, "Templates": templates.Names()})
	}
	p := module.Page{Title: v.T("Set up", "设置"), Section: "admin", Body: template.HTML(b.String()), Notice: r.URL.Query().Get("notice"), Error: r.URL.Query().Get("error")}
	if err != nil {
		p.Error = err.Error()
	}
	s.Page(w, r, v, p)
}

func (s *Server) adminCreate(w http.ResponseWriter, r *http.Request) {
	c, v, ok := s.pageAdmin(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if _, err := s.createProject(r.Context(), c, name, r.FormValue("template")); err != nil {
		redirect(w, r, base(c)+"admin", "error", err.Error())
		return
	}
	redirect(w, r, base(c)+"p/"+url.PathEscape(name)+"/settings", "notice", v.T("Project made. Choose its reviewers and operators.", "项目已创建，请选择审核人和操作员。"))
}

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request) {
	c, v, ok := s.pageAdmin(w, r)
	if !ok {
		return
	}
	p, err := s.Root.For(curation.Scope{Tenant: c.TenantID}).ProjectRow(r.Context(), r.PathValue("project"))
	if err != nil || p.Archived {
		http.NotFound(w, r)
		return
	}
	people, err := s.people(r.Context(), c.TenantID)
	page := module.Page{Title: p.Name, Section: "admin", Notice: r.URL.Query().Get("notice"), Error: r.URL.Query().Get("error")}
	if err != nil {
		page.Error = err.Error()
	}
	var rows []memberRow
	active := map[string]bool{}
	for _, m := range people {
		active[m.UserID] = true
		rows = append(rows, memberRow{m, slices.Contains(p.Settings.Reviewers, m.UserID), slices.Contains(p.Settings.Operators, m.UserID)})
	}
	var departed []string
	for _, id := range dedupe(slices.Concat(p.Settings.Reviewers, p.Settings.Operators)) {
		if !active[id] {
			departed = append(departed, id)
		}
	}
	var b bytes.Buffer
	if err := membersBody.Execute(&b, map[string]any{"V": v, "Base": base(c), "Project": p, "People": rows, "Departed": departed}); err != nil {
		page.Error = err.Error()
	}
	page.Body = template.HTML(b.String())
	s.Page(w, r, v, page)
}

func (s *Server) settingsMembers(w http.ResponseWriter, r *http.Request) {
	c, v, ok := s.pageAdmin(w, r)
	if !ok {
		return
	}
	project := r.PathValue("project")
	back := base(c) + "p/" + url.PathEscape(project) + "/settings"
	if err := r.ParseForm(); err != nil {
		redirect(w, r, back, "error", err.Error())
		return
	}
	if err := s.setMembers(r.Context(), c, project, r.Form["reviewer"], r.Form["operator"]); err != nil {
		redirect(w, r, back, "error", err.Error())
		return
	}
	redirect(w, r, back, "notice", v.T("Saved.", "已保存。"))
}

func (s *Server) settingsArchive(w http.ResponseWriter, r *http.Request) {
	c, v, ok := s.pageAdmin(w, r)
	if !ok {
		return
	}
	if err := s.Root.For(curation.Scope{Tenant: c.TenantID}).ArchiveProject(r.Context(), r.PathValue("project")); err != nil {
		redirect(w, r, base(c)+"admin", "error", err.Error())
		return
	}
	redirect(w, r, base(c)+"admin", "notice", v.T("Archived.", "已归档。"))
}

func redirect(w http.ResponseWriter, r *http.Request, to, kind, text string) {
	http.Redirect(w, r, to+"?"+kind+"="+url.QueryEscape(text), http.StatusSeeOther)
}
