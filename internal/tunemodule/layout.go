package tunemodule

import (
	"html/template"
	"net/http"
	"strings"

	"github.com/xiant10/t10-modkit/module"
)

// pageStyle is the module's own CSS, on top of the frame's:
//   - cards and tables use the whole width beside the menu (the frame would centre them in a
//     column of 1,180px), while form fields keep a width that reads well;
//   - a project's pages share tabs, the current one marked;
//   - long setting names and IDs wrap instead of running out of their box;
//   - badges say at a glance whether something is available.
const pageStyle = `<style>
main.page > * { max-width: none; }
main.page form :is(input:not([type=checkbox]):not([type=radio]), select, textarea) { display: block; max-width: 40rem; }
main.page form textarea { max-width: 60rem; }
main.page td :is(input, select) { max-width: none; }
main.page input[type=checkbox], main.page input[type=radio] { width: auto; margin: 0 .4rem 0 0; vertical-align: middle; }
nav.tabs { display: flex; flex-wrap: wrap; gap: .25rem; border-bottom: 1px solid var(--line); }
nav.tabs a { padding: .45rem .75rem; margin-bottom: -1px; border-bottom: 2px solid transparent; color: var(--muted); text-decoration: none; font-size: .9rem; font-weight: 550; white-space: nowrap; }
nav.tabs a:hover { color: var(--text); }
nav.tabs a[aria-current=page] { color: var(--accent); border-bottom-color: var(--accent); }
code, .wrap { overflow-wrap: anywhere; }
pre.log { white-space: pre-wrap; overflow-wrap: anywhere; font-size: .85rem; }
.scroll { overflow-x: auto; }
.nowrap { white-space: nowrap; }
.badge { display: inline-block; padding: .05rem .5rem; border-radius: 999px; font-size: .8rem; font-weight: 600; white-space: nowrap; }
.badge.ok { background: var(--ok-soft); color: var(--ok); }
.badge.bad { background: var(--danger-soft); color: var(--danger); }
.badge.unknown { background: var(--sunken); color: var(--muted); }
@media (max-width: 720px) {
  table.stack tr { display: block; padding: .5rem 0; border-bottom: 1px solid var(--line); }
  table.stack tr:last-child { border-bottom: 0; }
  table.stack td { display: block; border: 0; padding: .15rem 0; }
}
.stages { display: grid; grid-template-columns: repeat(auto-fit, minmax(8.5rem, 1fr)); gap: .75rem; }
.stages .card { margin: 0; min-width: 0; }
.stages .card.now { border-color: var(--accent); box-shadow: 0 0 0 1px var(--accent); }
.stages .card.off { opacity: .55; }
.stages h3 { margin: 0 0 .4rem; font-size: 1rem; }
</style>`

// Page draws a page in the frame. A page of a project marks Projects in the menu (unless it
// belongs to Review or to a list of results) and its tab among the project's tabs.
func (s *Server) Page(w http.ResponseWriter, r *http.Request, v module.View, p module.Page) {
	body := string(p.Body)
	if project := r.PathValue("project"); project != "" && r.PathValue("tenant") != "" {
		switch p.Section {
		case "review", "evaluations", "models":
		default:
			p.Section = "projects"
		}
		base := jobsBase(r.PathValue("tenant"), project)
		if tab := currentTab(base, r.URL.EscapedPath()); tab != "" {
			body = strings.Replace(body, `<a href="`+tab+`">`, `<a href="`+tab+`" aria-current="page">`, 1)
		}
	}
	p.Body = template.HTML(pageStyle + body)
	s.Module.Page(w, r, v, p)
}

// currentTab is the href of the project tab a path belongs to: job forms and jobs belong to
// Jobs, an upload to Uploads, one run settings to Run settings. Both are escaped paths.
func currentTab(base, path string) string {
	if path == base {
		return base
	}
	rest, ok := strings.CutPrefix(path, base+"/")
	if !ok {
		return ""
	}
	first, _, _ := strings.Cut(rest, "/")
	switch first {
	case "jobs", "start":
		return base + "/jobs"
	case "uploads", "run-settings", "compare", "model-settings":
		return base + "/" + first
	}
	return ""
}
