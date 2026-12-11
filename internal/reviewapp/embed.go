package reviewapp

import (
	"bytes"
	"errors"
	"html/template"
	"net/http"
	"regexp"
	"strings"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/quality"
)

// EmbedPage draws one of the app's pages inside a host's frame, such as the t10 module's.
type EmbedPage func(w http.ResponseWriter, r *http.Request, title string, body template.HTML)

// embedTemplates replace the local app's page shell (its own html, sidebar and main) with the
// app's styles scoped to its content and a row of links to its pages.
const embedTemplates = `{{define "head"}}<script src="{{base}}/static/htmx.min.js"></script><div class="ft-review">{{template "embedstyles" .}}
<nav class="ft-subnav">
<a href="{{base}}/queue"{{if eq .Nav "queue"}} class="on"{{end}}>Queue <span class="count">{{index .Counts "needs_review"}}</span></a>
<a href="{{base}}/next"{{if eq .Nav "record"}} class="on"{{end}}>Review next</a>
<a href="{{base}}/proposals"{{if eq .Nav "proposals"}} class="on"{{end}}>Proposed edits <span class="count">{{index .Counts "proposals"}}</span></a>
<a href="{{base}}/rounds"{{if eq .Nav "rounds"}} class="on"{{end}}>Rounds</a>
<a href="{{base}}/guidelines"{{if eq .Nav "guidelines"}} class="on"{{end}}>Guidelines</a>
<a href="{{base}}/report"{{if eq .Nav "report"}} class="on"{{end}}>Report</a>
<a href="{{base}}/datasets"{{if eq .Nav "datasets"}} class="on"{{end}}>Datasets</a>
</nav>
{{template "alerts" .}}{{end}}
{{define "foot"}}</div>{{end}}`

const subnavCSS = `.ft-subnav{display:flex;flex-wrap:wrap;gap:4px;margin:0 0 16px}
.ft-subnav a{padding:6px 10px;border-radius:8px;color:var(--fg-2);text-decoration:none}
.ft-subnav a.on{background:var(--accent-soft);color:var(--accent)}
.ft-subnav .count{color:var(--muted);font-size:12px}`

var (
	styleBlock = regexp.MustCompile(`(?s)\{\{define "styles"\}\}<style>(.*?)</style>\{\{end\}\}`)
	htmlRule   = regexp.MustCompile(`(?m)^html\{[^}]*\}\n?`)
)

// scopedCSS is the app's stylesheet limited to its own content (CSS @scope), so the host's
// frame keeps its own look: :root and body rules apply to the app's wrapper instead.
func scopedCSS(layout string) (string, error) {
	m := styleBlock.FindStringSubmatch(layout)
	if m == nil {
		return "", errors.New("layout has no styles block")
	}
	css := htmlRule.ReplaceAllString(m[1], "")
	css = strings.ReplaceAll(css, ":root{", ":scope{")
	css = strings.ReplaceAll(css, "\nbody{", "\n:scope{")
	return "<style>@scope (.ft-review) {\n" + css + "\n" + subnavCSS + "\n}</style>", nil
}

// NewEmbedded builds the app for a host that draws its pages (page) and decides who each
// request acts as (curation.WithAuthor). Serve each request with For, which gives the project.
func NewEmbedded(page EmbedPage) (*Server, error) {
	t, err := template.New("").Funcs(funcs).ParseFS(templateFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	layout, err := templateFS.ReadFile("templates/layout.html")
	if err != nil {
		return nil, err
	}
	css, err := scopedCSS(string(layout))
	if err != nil {
		return nil, err
	}
	if _, err := t.New("embed").Parse(embedTemplates + `{{define "embedstyles"}}` + css + `{{end}}`); err != nil {
		return nil, err
	}
	return &Server{tmpl: t, embed: page, ReadOnlyHint: "project settings"}, nil
}

// For is the app for one project in an embedded host: its store (scoped to the project, with
// its reviewer lists), its links under base, where its dataset versions are, its quality
// settings, and its extraction review (nil for none). It is cheap: the routes are made again,
// and the templates cloned, not parsed.
func (s *Server) For(st *curation.Store, project, base, datasetsDir string, qc quality.Config, ex Extraction) (http.Handler, error) {
	cp := *s
	cp.Store, cp.Project, cp.Projects, cp.DatasetsDir, cp.Quality, cp.Extraction = st, project, nil, datasetsDir, qc, ex
	t, err := s.tmpl.Clone()
	if err != nil {
		return nil, err
	}
	cp.tmpl = t
	cp.SetBase(base)
	cp.mux = cp.routes()
	return &cp, nil
}

// draw writes a rendered page: the whole page locally, or its body in the host's frame.
func (s *Server) draw(w http.ResponseWriter, r *http.Request, name string, p page) error {
	if s.embed == nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		return s.tmpl.ExecuteTemplate(w, name, p)
	}
	var b bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&b, name, p); err != nil {
		return err
	}
	s.embed(w, r, p.Title, template.HTML(b.String()))
	return nil
}
