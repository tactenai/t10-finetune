package reviewapp

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/quality"
	"t10-finetune/internal/textdiff"
	"t10-finetune/internal/toolschema"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// Agent is the editing agent as the app sees it. Nil hides the agent panel.
type Agent interface {
	// Propose asks for an edit to one record and stores it as a proposal.
	Propose(ctx context.Context, recordID, instruction string) (*curation.Proposal, error)
	// Variants asks for n new drafts derived from an approved record.
	Variants(ctx context.Context, recordID string, n int) ([]string, error)
}

// Server is the local review app.
type Server struct {
	Store    *curation.Store
	Reviewer curation.Author
	Quality  quality.Config
	// Regen continues sessions from a step ("regenerate from step"); nil hides the action.
	Regen Regenerator
	Agent Agent
	// Project names the project this app serves; Projects lists all served projects, for
	// the sidebar switcher. Both are set by NewHub.
	Project  string
	Projects []string
	// Extraction shows sales extraction records and re-checks label edits (nil: off).
	Extraction Extraction
	// DatasetsDir is the project's dataset versions (default data/canonical).
	DatasetsDir string
	// Base is the path prefix the app is mounted under (for example /p/sales); every link,
	// form and redirect it writes starts with it. Set it with SetBase.
	Base string
	// Jobs, when set, lets operators start jobs that `ft review serve` runs.
	Jobs *LocalJobs
	// Dir is the project's folder, for the runs, registry, sales and checks pages; empty (the
	// module, which has its own) leaves them out.
	Dir string
	// ReadOnlyHint is where a project's reviewers are set, for the read-only notice.
	ReadOnlyHint string
	tmpl         *template.Template
	mux          *http.ServeMux
	// embed, when set, draws pages in a host's frame (NewEmbedded).
	embed EmbedPage
}

// SetBase mounts the app's links, forms and redirects under prefix (no trailing slash).
// The caller strips the prefix from requests (http.StripPrefix).
func (s *Server) SetBase(prefix string) {
	prefix = strings.TrimSuffix(prefix, "/")
	s.Base = prefix
	s.tmpl.Funcs(template.FuncMap{"base": func() string { return prefix }})
}

// New builds the app. reviewer must be a human author.
func New(s *curation.Store, reviewer curation.Author, qc quality.Config, agent Agent) (*Server, error) {
	if reviewer.Kind != curation.Human || strings.TrimSpace(reviewer.Name) == "" {
		return nil, errors.New("the review app needs a human reviewer name")
	}
	t, err := template.New("").Funcs(funcs).ParseFS(templateFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	srv := &Server{Store: s, Reviewer: reviewer, Quality: qc, Agent: agent, tmpl: t, ReadOnlyHint: "ft.yaml"}
	srv.mux = srv.routes()
	return srv, nil
}

// routes are the app's pages and actions.
func (srv *Server) routes() *http.ServeMux {
	static, _ := fs.Sub(staticFS, "static")
	m := http.NewServeMux()
	m.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.FS(static))))
	m.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/queue", http.StatusFound) })
	m.HandleFunc("GET /queue", srv.queue)
	m.HandleFunc("GET /next", srv.next)
	m.HandleFunc("GET /records/{id}", srv.record)
	m.HandleFunc("POST /records/{id}/approve", srv.decide(curation.StateApproved))
	m.HandleFunc("POST /records/{id}/reject", srv.decide(curation.StateRejected))
	m.HandleFunc("POST /records/{id}/needs-changes", srv.decide(curation.StateNeedsChanges))
	m.HandleFunc("POST /records/{id}/edit", srv.edit)
	m.HandleFunc("POST /records/{id}/steps/{n}/train", srv.stepTrain)
	m.HandleFunc("POST /records/{id}/steps/{n}/calls/{j}", srv.stepArgs)
	m.HandleFunc("POST /records/{id}/steps/{n}/regenerate", srv.stepRegenerate)
	m.HandleFunc("POST /records/{id}/restore", srv.restore)
	m.HandleFunc("POST /records/{id}/agent", srv.agentPropose)
	m.HandleFunc("POST /records/{id}/variants", srv.agentVariants)
	m.HandleFunc("POST /proposals/{pid}/accept", srv.proposalDecision(true))
	m.HandleFunc("POST /proposals/{pid}/reject", srv.proposalDecision(false))
	m.HandleFunc("GET /proposals", srv.proposals)
	m.HandleFunc("GET /rounds", srv.rounds)
	m.HandleFunc("GET /rounds/{id}", srv.round)
	m.HandleFunc("POST /rounds/{id}/approve-rest", srv.roundApprove)
	m.HandleFunc("GET /batches/{batch}", srv.batch)
	m.HandleFunc("POST /batches/{batch}/accept-all", srv.batchAll(true))
	m.HandleFunc("POST /batches/{batch}/reject-all", srv.batchAll(false))
	m.HandleFunc("GET /guidelines", srv.guidelines)
	m.HandleFunc("POST /guidelines", srv.publishGuideline)
	m.HandleFunc("POST /suggestions/{sid}/accept", srv.suggestionDecision(true))
	m.HandleFunc("POST /suggestions/{sid}/reject", srv.suggestionDecision(false))
	m.HandleFunc("GET /report", srv.report)
	m.HandleFunc("GET /datasets", srv.datasets)
	m.HandleFunc("GET /datasets/{version}", srv.dataset)
	m.HandleFunc("GET /runs", srv.localOnly(srv.runsPage))
	m.HandleFunc("GET /runs/{id}", srv.localOnly(srv.runPage))
	m.HandleFunc("GET /registry", srv.localOnly(srv.registryPage))
	m.HandleFunc("GET /registry/promoted", srv.localOnly(srv.promotedPage))
	m.HandleFunc("GET /registry/{run}", srv.localOnly(srv.registryRecordPage))
	m.HandleFunc("GET /datasets/{version}/runs", srv.localOnly(srv.datasetRunsPage))
	for _, p := range []string{"GET /sales", "GET /sales/intents", "GET /sales/packs", "GET /sales/worlds"} {
		m.HandleFunc(p, srv.localOnly(srv.salesPage))
	}
	m.HandleFunc("GET /sales/worlds/{id}", srv.localOnly(srv.worldPage))
	m.HandleFunc("GET /datasets/{version}/validate", srv.localOnly(srv.validatePage))
	m.HandleFunc("GET /gold", srv.localOnly(srv.goldPage))
	m.HandleFunc("GET /gold/{file}/check", srv.localOnly(srv.goldCheckPage))
	srv.registerOps(m)
	return m
}

// authorCtx is the context's author, or the server's reviewer.
func (s *Server) authorCtx(ctx context.Context) curation.Author {
	if a, ok := curation.AuthorFrom(ctx); ok {
		return a
	}
	return s.Reviewer
}

// author is who a request acts as: the author on its context, or the server's reviewer.
func (s *Server) author(r *http.Request) curation.Author {
	if a, ok := curation.AuthorFrom(r.Context()); ok {
		return a
	}
	return s.Reviewer
}

// ServeHTTP implements http.Handler. State-changing requests must come from this app's own
// pages: a cross-site form post from another tab is refused.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Embedded, the host checked the request and set who it acts as (its own same-origin
	// check knows its public address, which may not be this request's Host behind a proxy).
	if r.Method == http.MethodPost && s.embed == nil {
		if o := r.Header.Get("Origin"); o != "" {
			if u, err := url.Parse(o); err != nil || u.Host != r.Host {
				http.Error(w, "cross-origin request refused", http.StatusForbidden)
				return
			}
		}
	}
	w.Header().Set("X-Frame-Options", "DENY")
	// The local app acts as the reviewer it was started for; the module puts the signed-in
	// person on the request instead.
	if _, ok := curation.AuthorFrom(r.Context()); !ok {
		r = r.WithContext(curation.WithAuthor(r.Context(), s.Reviewer))
	}
	if s.Base != "" {
		w = &baseWriter{ResponseWriter: w, base: s.Base}
	}
	s.mux.ServeHTTP(w, r)
}

// baseWriter prefixes the app's own redirects (Location: /records/...) with the base path,
// so handlers keep writing paths relative to the app.
type baseWriter struct {
	http.ResponseWriter
	base string
}

func (b *baseWriter) WriteHeader(code int) {
	if loc := b.Header().Get("Location"); strings.HasPrefix(loc, "/") && !strings.HasPrefix(loc, "//") && !strings.HasPrefix(loc, b.base+"/") {
		b.Header().Set("Location", b.base+loc)
	}
	b.ResponseWriter.WriteHeader(code)
}

var funcs = template.FuncMap{
	"base":      func() string { return "" },
	"csrf":      csrfInput,
	"csrfToken": func() string { return csrfToken },
	"diff": func(segs []textdiff.Segment) template.HTML {
		var b strings.Builder
		for _, sg := range segs {
			t := template.HTMLEscapeString(sg.Text)
			switch sg.Op {
			case textdiff.Insert:
				b.WriteString("<ins>" + t + "</ins>")
			case textdiff.Delete:
				b.WriteString("<del>" + t + "</del>")
			default:
				b.WriteString(t)
			}
		}
		return template.HTML(b.String())
	},
	"pct":   func(f float64) string { return fmt.Sprintf("%.0f%%", 100*f) },
	"score": func(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) },
	"short": func(s string, n int) string {
		if r := []rune(s); len(r) > n {
			return string(r[:n]) + "…"
		}
		return s
	},
	"firstUser": func(msgs []curation.Message) string {
		for _, m := range msgs {
			if m.Role == "user" {
				// Extraction records start with a "[recorded_at …]" line; titles show the words.
				if strings.HasPrefix(m.Content, "[recorded_at ") {
					if _, rest, ok := strings.Cut(m.Content, "\n"); ok {
						return rest
					}
				}
				return m.Content
			}
		}
		return ""
	},
	"add": func(a, b int) int { return a + b },
	"pctOf": func(a, b int) int {
		if b == 0 {
			return 0
		}
		return 100 * a / b
	},
	"initial": func(s string) string {
		if r := []rune(strings.TrimSpace(s)); len(r) > 0 {
			return strings.ToUpper(string(r[0]))
		}
		return "?"
	},
	"roles":     func() []string { return []string{"system", "user", "assistant"} },
	"isSession": curation.IsSession,
	"callsText": callsText,
}

type page struct {
	Title    string
	Reviewer string
	Flash    string
	Error    string
	Query    string         // queue filter, carried through actions
	Nav      string         // active navigation item
	Counts   map[string]int // records per state, for the sidebar
	State    string         // queue state filter, for the sidebar
	// ReadOnly explains why the reviewer can look but not change anything here.
	ReadOnly string
	// Operator says the person may use the operator actions (build, export, start jobs);
	// templates show those buttons only when it is true.
	Operator bool
	// Project is the current project; Projects all served ones (switcher). Home marks the
	// projects home page.
	Project  string
	Projects []string
	Home     bool
	// Local says the app serves a project folder: the runs, registry, sales and checks pages.
	Local bool
	Sales bool // the project has sales packs
	Data  any
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, name string, p page) {
	p.Reviewer = s.author(r).Name
	p.Project, p.Projects = s.Project, s.Projects
	p.Operator = s.Store.CanOperate(s.author(r))
	if !s.Store.CanReview(s.author(r)) {
		p.ReadOnly = fmt.Sprintf("You can read this project but not review it: its reviewers are %s (%s).", strings.Join(s.Store.Reviewers(), ", "), s.ReadOnlyHint)
	}
	p.Counts = map[string]int{}
	if counts, err := s.Store.StateCounts(context.Background()); err == nil {
		for st, n := range counts {
			p.Counts[string(st)] = n
		}
	}
	if props, err := s.Store.Proposals(context.Background(), curation.ProposalFilter{Status: curation.ProposalPending}); err == nil {
		p.Counts["proposals"] = len(props)
	}
	if q, err := url.ParseQuery(p.Query); err == nil {
		p.State = q.Get("state")
	}
	switch name {
	case "queue.html", "batch.html":
		p.Nav = "queue"
	case "record.html":
		p.Nav = "record"
	case "proposals.html":
		p.Nav = "proposals"
	case "rounds.html":
		p.Nav = "rounds"
	case "guidelines.html":
		p.Nav = "guidelines"
	case "report.html":
		p.Nav = "report"
	case "datasets.html", "dataset.html", "validate.html":
		p.Nav = "datasets"
	case "runs.html", "run.html":
		p.Nav = "runs"
	case "registry.html", "registryrec.html":
		p.Nav = "registry"
	case "jobs.html", "job.html", "jobbody.html", "jobform.html":
		p.Nav = "jobs"
	case "ops.html", "opresult.html":
		p.Nav = "ops"
	case "sales.html", "world.html", "gold.html", "goldcheck.html":
		p.Nav = "sales"
	}
	p.Local, p.Sales = s.Dir != "", s.hasSales()
	if err := s.draw(w, r, name, p); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, curation.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, curation.ErrNotReviewer):
		status = http.StatusForbidden
	case errors.Is(err, curation.ErrReasonRequired), errors.Is(err, curation.ErrInvalidMessages),
		errors.Is(err, curation.ErrContaminated), errors.Is(err, curation.ErrStaleProposal),
		errors.Is(err, curation.ErrNotPending), errors.Is(err, curation.ErrHumanOnly),
		errors.Is(err, curation.ErrNotReviewable), errors.Is(err, curation.ErrFlagged):
		status = http.StatusUnprocessableEntity
	}
	http.Error(w, err.Error(), status)
}

func (s *Server) queueOptions(q url.Values) QueueOptions {
	return QueueOptions{
		State:     curation.State(q.Get("state")),
		Origin:    curation.Origin(q.Get("origin")),
		Category:  q.Get("category"),
		Flag:      q.Get("flag"),
		LowScore:  s.Quality.LowScore,
		AuditRate: s.Quality.AuditRate,
	}
}

type queueData struct {
	Items     []Item
	Filter    QueueOptions
	Low, High float64
	// Split is set when the waiting records are shared out among reviewers; Mine when only the
	// viewer's share is shown, of All waiting.
	Split, Mine bool
	All         int
}

// shared reports whether the queue for q is the viewer's share: records waiting for review in a
// project with more than one reviewer, the viewer among them, unless they asked for all.
func (s *Server) shared(r *http.Request, q url.Values, o QueueOptions) (split, mine bool) {
	rs := s.Store.Reviewers()
	if (o.State != "" && o.State != curation.StateNeedsReview) || len(rs) < 2 || !slices.Contains(rs, s.author(r).Name) {
		return false, false
	}
	return true, q.Get("all") == ""
}

func (s *Server) queue(w http.ResponseWriter, r *http.Request) {
	o := s.queueOptions(r.URL.Query())
	items, err := Queue(r.Context(), s.Store, o)
	if err != nil {
		s.fail(w, err)
		return
	}
	d := queueData{Filter: o, Low: s.Quality.LowScore, All: len(items)}
	if d.Split, d.Mine = s.shared(r, r.URL.Query(), o); d.Mine {
		items = ShareOf(items, s.author(r).Name, s.Store.Reviewers())
	}
	d.Items = items
	flash := ""
	if r.URL.Query().Get("done") != "" {
		flash = "Queue is empty for this filter. Nice work."
		if d.Mine && d.All > 0 {
			flash = fmt.Sprintf("Your share is done. %d more wait in other reviewers' shares: show everyone's to help.", d.All)
		}
	}
	s.render(w, r, "queue.html", page{Title: "Review queue", Flash: flash, Query: r.URL.RawQuery,
		Data: d})
}

// next redirects to the first record in the (filtered) queue.
func (s *Server) next(w http.ResponseWriter, r *http.Request) {
	s.redirectNext(w, r, r.URL.Query(), "")
}

func (s *Server) redirectNext(w http.ResponseWriter, r *http.Request, q url.Values, skip string) {
	q.Del("done")
	o := s.queueOptions(q)
	items, err := Queue(r.Context(), s.Store, o)
	if err != nil {
		s.fail(w, err)
		return
	}
	if _, mine := s.shared(r, q, o); mine {
		// Only the viewer's share: once it's done the queue says what waits in others'.
		items = ShareOf(items, s.author(r).Name, s.Store.Reviewers())
	}
	for _, it := range items {
		if it.Record.ID != skip {
			target := "/records/" + it.Record.ID
			if enc := q.Encode(); enc != "" {
				target += "?" + enc
			}
			http.Redirect(w, r, target, http.StatusSeeOther)
			return
		}
	}
	q.Set("done", "1")
	http.Redirect(w, r, "/queue?"+q.Encode(), http.StatusSeeOther)
}

// MessageDiff is one message's change between two revisions.
type MessageDiff struct {
	Role       string
	Segs       []textdiff.Segment
	CallSegs   []textdiff.Segment // tool calls, one per line as name(arguments)
	ToolCallID string             // for tool results: the call answered
	Added      bool
	Removed    bool
}

// callsText renders tool calls one per line for display and diffing.
func callsText(calls []curation.ToolCall) string {
	var b strings.Builder
	for i, c := range calls {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(c.Name + "(" + string(c.Arguments) + ")")
	}
	return b.String()
}

func whole(op textdiff.Op, text string) []textdiff.Segment {
	if text == "" {
		return nil
	}
	return []textdiff.Segment{{Op: op, Text: text}}
}

// DiffMessages compares message lists position by position.
func DiffMessages(old, new []curation.Message) []MessageDiff {
	var out []MessageDiff
	for i := 0; i < max(len(old), len(new)); i++ {
		switch {
		case i >= len(old):
			out = append(out, MessageDiff{Role: new[i].Role, Segs: whole(textdiff.Insert, new[i].Content),
				CallSegs: whole(textdiff.Insert, callsText(new[i].ToolCalls)), ToolCallID: new[i].ToolCallID, Added: true})
		case i >= len(new):
			out = append(out, MessageDiff{Role: old[i].Role, Segs: whole(textdiff.Delete, old[i].Content),
				CallSegs: whole(textdiff.Delete, callsText(old[i].ToolCalls)), ToolCallID: old[i].ToolCallID, Removed: true})
		default:
			role := new[i].Role
			if old[i].Role != new[i].Role {
				role = old[i].Role + " → " + new[i].Role
			}
			d := MessageDiff{Role: role, Segs: textdiff.Words(old[i].Content, new[i].Content), ToolCallID: new[i].ToolCallID}
			if oc, nc := callsText(old[i].ToolCalls), callsText(new[i].ToolCalls); oc != "" || nc != "" {
				d.CallSegs = textdiff.Words(oc, nc)
			}
			out = append(out, d)
		}
	}
	return out
}

type revisionView struct {
	curation.Revision
	Diff []MessageDiff
}

type proposalView struct {
	*curation.Proposal
	Diff    []MessageDiff
	Session *SessionView // the proposed session, for session records
	// For sessions: the first step that differs, with the current and proposed steps from
	// there on, side by side.
	FromStep int
	Before   *SessionView
	After    *SessionView
}

type recordData struct {
	Record      *curation.Record
	Session     *SessionView // set for agent sessions
	Status      quality.RecordStatus
	Signals     []curation.Signal
	Revisions   []revisionView
	Changes     []curation.StateChange
	Proposals   []proposalView
	Guideline   *curation.Guideline
	Low         float64
	AgentOn     bool
	EditSlots   []curation.Message
	RejectWhy   []string
	Position    int
	QueueLength int
	Extraction  *ExtractionView
}

var rejectReasons = []string{"Wrong or unsupported answer", "Off-topic or not useful", "Unsafe or inappropriate", "Duplicate of a better record", "Contains personal data", "Does not follow guidelines"}

func (s *Server) record(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	rec, err := s.Store.Get(ctx, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	d := recordData{Record: rec, Low: s.Quality.LowScore, AgentOn: s.Agent != nil, RejectWhy: rejectReasons}
	if d.Signals, err = s.Store.Signals(ctx, id); err != nil {
		s.fail(w, err)
		return
	}
	d.Status = quality.StatusFrom(d.Signals)
	if s.Extraction != nil {
		if d.Extraction, err = s.Extraction.View(ctx, rec); err != nil {
			s.fail(w, err)
			return
		}
	}
	d.Session = s.sessionView(ctx, rec, rec.Messages, d.Signals, true)
	if d.Session != nil {
		d.Session.RecordID, d.Session.Query, d.Session.Editable = rec.ID, r.URL.RawQuery, true
		d.Session.CanRegenerate = s.Regen != nil
	}
	revs, err := s.Store.Revisions(ctx, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	var prev []curation.Message
	for _, rv := range revs {
		d.Revisions = append(d.Revisions, revisionView{Revision: rv, Diff: DiffMessages(prev, rv.Messages)})
		prev = rv.Messages
	}
	// Newest first reads better in the history panel.
	for i, j := 0, len(d.Revisions)-1; i < j; i, j = i+1, j-1 {
		d.Revisions[i], d.Revisions[j] = d.Revisions[j], d.Revisions[i]
	}
	if d.Changes, err = s.Store.StateChanges(ctx, id); err != nil {
		s.fail(w, err)
		return
	}
	props, err := s.Store.Proposals(ctx, curation.ProposalFilter{RecordID: id})
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, p := range props {
		if p.Status == curation.ProposalPending || p.Status == curation.ProposalStale {
			pv := proposalView{Proposal: p, Diff: DiffMessages(rec.Messages, p.Messages), Session: s.sessionView(ctx, rec, p.Messages, nil, false)}
			if pv.Session != nil {
				if n := FirstDifferentStep(rec.Messages, p.Messages); n > 0 {
					cur := s.sessionView(ctx, rec, rec.Messages, nil, false)
					pv.FromStep, pv.Before, pv.After = n, cur.fromStep(n), pv.Session.fromStep(n)
				}
			}
			d.Proposals = append(d.Proposals, pv)
		}
	}
	if g, err := s.Store.CurrentGuideline(ctx, curation.GuidelineReview); err == nil {
		d.Guideline = g
	}
	d.EditSlots = append(append([]curation.Message{}, rec.Messages...), curation.Message{Role: "assistant"})
	if items, err := Queue(ctx, s.Store, s.queueOptions(r.URL.Query())); err == nil {
		d.QueueLength = len(items)
		for i, it := range items {
			if it.Record.ID == id {
				d.Position = i + 1
			}
		}
	}
	p := page{Title: "Record " + id, Query: r.URL.RawQuery, Data: d, Flash: r.URL.Query().Get("flash"), Error: r.URL.Query().Get("error")}
	s.render(w, r, "record.html", p)
}

// backToRecord redirects to the record page with a message, keeping the queue filter.
func backToRecord(w http.ResponseWriter, r *http.Request, id, key, msg string) {
	q, _ := url.ParseQuery(r.FormValue("q"))
	q.Set(key, msg)
	http.Redirect(w, r, "/records/"+id+"?"+q.Encode(), http.StatusSeeOther)
}

func (s *Server) decide(to curation.State) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		reason := strings.TrimSpace(r.FormValue("reason"))
		if pre := r.FormValue("preset"); pre != "" {
			reason = strings.TrimSpace(pre + ". " + reason)
			reason = strings.TrimSuffix(reason, ".")
		}
		err := s.Store.SetState(r.Context(), s.author(r), id, to, reason)
		if errors.Is(err, curation.ErrReasonRequired) || errors.Is(err, curation.ErrContaminated) ||
			errors.Is(err, curation.ErrNotReviewable) || errors.Is(err, curation.ErrFlagged) || errors.Is(err, curation.ErrNotReviewer) {
			backToRecord(w, r, id, "error", err.Error())
			return
		}
		if err != nil {
			s.fail(w, err)
			return
		}
		q, _ := url.ParseQuery(r.FormValue("q"))
		s.redirectNext(w, r, q, id)
	}
}

func (s *Server) edit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	if err := r.ParseForm(); err != nil {
		s.fail(w, err)
		return
	}
	roles, contents := r.PostForm["role"], r.PostForm["content"]
	var msgs []curation.Message
	for i := range contents {
		c := strings.ReplaceAll(contents[i], "\r\n", "\n")
		if strings.TrimSpace(c) == "" {
			continue // an empty slot means "no message here"
		}
		role := "user"
		if i < len(roles) {
			role = roles[i]
		}
		msgs = append(msgs, curation.Message{Role: role, Content: c})
	}
	rec, err := s.Store.Get(ctx, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if curation.IsSession(rec.Messages) {
		backToRecord(w, r, id, "error", "Agent sessions can't be edited with this form (it would drop tool calls).")
		return
	}
	if !textdiff.Changed(flatten(DiffMessages(rec.Messages, msgs))) {
		backToRecord(w, r, id, "flash", "No changes to save.")
		return
	}
	if _, err := s.Store.AddRevision(ctx, s.author(r), id, msgs, strings.TrimSpace(r.FormValue("reason"))); err != nil {
		if errors.Is(err, curation.ErrInvalidMessages) {
			backToRecord(w, r, id, "error", err.Error())
			return
		}
		s.fail(w, err)
		return
	}
	msg, err := s.recheck(ctx, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	backToRecord(w, r, id, "flash", "Saved a new revision. "+msg)
}

func flatten(ds []MessageDiff) []textdiff.Segment {
	var out []textdiff.Segment
	for _, d := range ds {
		if d.Added || d.Removed {
			out = append(out, textdiff.Segment{Op: textdiff.Insert, Text: "x"})
		}
		if strings.Contains(d.Role, "→") {
			out = append(out, textdiff.Segment{Op: textdiff.Insert, Text: "role"})
		}
		out = append(out, d.Segs...)
		out = append(out, d.CallSegs...)
	}
	return out
}

func (s *Server) restore(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := quality.Restore(r.Context(), s.Store, s.author(r), id, r.FormValue("kind"), r.FormValue("name"))
	if errors.Is(err, curation.ErrContaminated) {
		backToRecord(w, r, id, "error", "Contamination cannot be overridden.")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	backToRecord(w, r, id, "flash", "Flag overridden; the record is back in review.")
}

func (s *Server) agentPropose(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.Agent == nil {
		http.Error(w, "agent is not configured", http.StatusNotFound)
		return
	}
	instr := strings.TrimSpace(r.FormValue("instruction"))
	if instr == "" {
		backToRecord(w, r, id, "error", "Tell the agent what to change.")
		return
	}
	if rec, err := s.Store.Get(r.Context(), id); err == nil && curation.IsSession(rec.Messages) {
		backToRecord(w, r, id, "error", "The edit agent rewrites chat records only; use regenerate-from-step for sessions.")
		return
	}
	if _, err := s.Agent.Propose(r.Context(), id, instr); err != nil {
		backToRecord(w, r, id, "error", "Agent: "+err.Error())
		return
	}
	backToRecord(w, r, id, "flash", "The agent proposed a change. Review the diff below.")
}

func (s *Server) agentVariants(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.Agent == nil {
		http.Error(w, "agent is not configured", http.StatusNotFound)
		return
	}
	n, _ := strconv.Atoi(r.FormValue("n"))
	if n <= 0 || n > 20 {
		n = 3
	}
	ids, err := s.Agent.Variants(r.Context(), id, n)
	if err != nil {
		backToRecord(w, r, id, "error", "Agent: "+err.Error())
		return
	}
	backToRecord(w, r, id, "flash", fmt.Sprintf("Added %d draft variants; they go through quality checks and review like any draft.", len(ids)))
}

func (s *Server) proposalDecision(accept bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		pid, err := strconv.ParseInt(r.PathValue("pid"), 10, 64)
		if err != nil {
			http.Error(w, "bad proposal id", http.StatusBadRequest)
			return
		}
		p, err := s.Store.GetProposal(r.Context(), pid)
		if err != nil {
			s.fail(w, err)
			return
		}
		msg := "Proposal rejected."
		if accept {
			if _, err = s.Store.AcceptProposal(r.Context(), s.author(r), pid); err == nil {
				var checked string
				checked, err = s.recheck(r.Context(), p.RecordID)
				msg = "Proposal accepted as a new revision. " + checked
			}
		} else {
			err = s.Store.RejectProposal(r.Context(), s.author(r), pid)
		}
		back := localPath(r.FormValue("back"))
		if err != nil {
			if back != "" {
				http.Redirect(w, r, withParam(back, "error", err.Error()), http.StatusSeeOther)
				return
			}
			backToRecord(w, r, p.RecordID, "error", err.Error())
			return
		}
		if back != "" {
			http.Redirect(w, r, withParam(back, "flash", msg), http.StatusSeeOther)
			return
		}
		backToRecord(w, r, p.RecordID, "flash", msg)
	}
}

type batchData struct {
	ID        string
	Items     []batchItem
	Pending   int
	Accepted  int
	Rejected  int
	Stale     int
	CostUSD   float64
	Model     string
	Instructn string
}

type batchItem struct {
	proposalView
	Record *curation.Record
}

func (s *Server) batch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("batch")
	props, err := s.Store.Proposals(ctx, curation.ProposalFilter{BatchID: id})
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(props) == 0 {
		s.fail(w, fmt.Errorf("batch %s: %w", id, curation.ErrNotFound))
		return
	}
	d := batchData{ID: id, Model: props[0].Model}
	for _, p := range props {
		d.CostUSD += p.CostUSD
		switch p.Status {
		case curation.ProposalPending:
			d.Pending++
		case curation.ProposalAccepted:
			d.Accepted++
		case curation.ProposalRejected:
			d.Rejected++
		case curation.ProposalStale:
			d.Stale++
		}
		rec, err := s.Store.Get(ctx, p.RecordID)
		if err != nil {
			s.fail(w, err)
			return
		}
		base := rec.Messages
		if revs, err := s.Store.Revisions(ctx, p.RecordID); err == nil {
			for _, rv := range revs {
				if rv.ID == p.BaseRev {
					base = rv.Messages
				}
			}
		}
		d.Items = append(d.Items, batchItem{proposalView: proposalView{Proposal: p, Diff: DiffMessages(base, p.Messages), Session: s.sessionView(ctx, rec, p.Messages, nil, false)}, Record: rec})
	}
	s.render(w, r, "batch.html", page{Title: "Batch " + id, Data: d, Flash: r.URL.Query().Get("flash"), Error: r.URL.Query().Get("error")})
}

func (s *Server) batchAll(accept bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		id := r.PathValue("batch")
		props, err := s.Store.Proposals(ctx, curation.ProposalFilter{BatchID: id, Status: curation.ProposalPending})
		if err != nil {
			s.fail(w, err)
			return
		}
		var failed []string
		for _, p := range props {
			if accept {
				_, err = s.Store.AcceptProposal(ctx, s.author(r), p.ID)
			} else {
				err = s.Store.RejectProposal(ctx, s.author(r), p.ID)
			}
			if err != nil {
				failed = append(failed, fmt.Sprintf("#%d: %v", p.ID, err))
			}
		}
		target := "/batches/" + id
		if len(failed) > 0 {
			target += "?error=" + url.QueryEscape(strings.Join(failed, "; "))
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
	}
}

type guidelinesData struct {
	Review, Rubric *curation.Guideline
	ReReview       []string
	OutdatedTools  []curation.OutdatedSession
	DefaultRubric  string
	Suggestions    []curation.GuidelineSuggestion
}

func (s *Server) guidelines(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	d := guidelinesData{DefaultRubric: quality.DefaultRubric}
	d.Review, _ = s.Store.CurrentGuideline(ctx, curation.GuidelineReview)
	d.Rubric, _ = s.Store.CurrentGuideline(ctx, curation.GuidelineRubric)
	var err error
	if d.OutdatedTools, err = s.Store.ApprovedWithOlderToolSets(ctx); err != nil {
		s.fail(w, err)
		return
	}
	if d.ReReview, err = s.Store.ApprovedUnderOlderGuidelines(ctx); err != nil {
		s.fail(w, err)
		return
	}
	if d.Suggestions, err = s.Store.GuidelineSuggestions(ctx, curation.SuggestionPending); err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, r, "guidelines.html", page{Title: "Guidelines", Data: d, Flash: r.URL.Query().Get("flash")})
}

func (s *Server) publishGuideline(w http.ResponseWriter, r *http.Request) {
	kind, body := r.FormValue("kind"), strings.TrimSpace(strings.ReplaceAll(r.FormValue("body"), "\r\n", "\n"))
	if body == "" {
		http.Error(w, "guideline text is empty", http.StatusUnprocessableEntity)
		return
	}
	g, err := s.Store.AddGuideline(r.Context(), s.author(r), kind, body)
	if err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, "/guidelines?flash="+url.QueryEscape(fmt.Sprintf("Published %s guidelines v%d.", g.Kind, g.Version)), http.StatusSeeOther)
}

func (s *Server) suggestionDecision(accept bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("sid"), 10, 64)
		if err != nil {
			http.Error(w, "bad suggestion id", http.StatusBadRequest)
			return
		}
		g, err := s.Store.DecideGuidelineSuggestion(r.Context(), s.author(r), id, accept)
		if err != nil {
			s.fail(w, err)
			return
		}
		msg := "Suggestion rejected."
		if g != nil {
			msg = fmt.Sprintf("Suggestion added: published guidelines v%d.", g.Version)
		}
		http.Redirect(w, r, "/guidelines?flash="+url.QueryEscape(msg), http.StatusSeeOther)
	}
}

func (s *Server) report(w http.ResponseWriter, r *http.Request) {
	rep, err := quality.BuildReport(r.Context(), s.Store, s.Quality)
	if err != nil {
		s.fail(w, err)
		return
	}
	var b strings.Builder
	rep.Print(&b)
	s.render(w, r, "report.html", page{Title: "Quality report", Data: struct {
		Report *quality.Report
		Text   string
	}{rep, b.String()}})
}

// localPath returns p if it is a path on this server, otherwise "" (no open redirects).
func localPath(p string) string {
	if strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//") && !strings.HasPrefix(p, "/\\") {
		return p
	}
	return ""
}

type agentCount struct {
	Name string
	N    int
}

type proposalsData struct {
	Items   []batchItem
	Agents  []agentCount
	Agent   string // filter
	Total   int
	Batches int
}

// proposals lists every pending agent proposal, newest first, so reviewers see what
// agents (CLI, review app or MCP clients) have been doing without opening each record.
func (s *Server) proposals(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	props, err := s.Store.Proposals(ctx, curation.ProposalFilter{Status: curation.ProposalPending})
	if err != nil {
		s.fail(w, err)
		return
	}
	d := proposalsData{Agent: r.URL.Query().Get("agent"), Total: len(props)}
	seen := map[string]int{}
	batches := map[string]bool{}
	for i := len(props) - 1; i >= 0; i-- {
		p := props[i]
		if _, ok := seen[p.Author.Name]; !ok {
			d.Agents = append(d.Agents, agentCount{Name: p.Author.Name})
		}
		seen[p.Author.Name]++
		if p.BatchID != "" {
			batches[p.BatchID] = true
		}
		if d.Agent != "" && p.Author.Name != d.Agent {
			continue
		}
		rec, err := s.Store.Get(ctx, p.RecordID)
		if err != nil {
			s.fail(w, err)
			return
		}
		d.Items = append(d.Items, batchItem{proposalView: proposalView{Proposal: p, Diff: DiffMessages(rec.Messages, p.Messages), Session: s.sessionView(ctx, rec, p.Messages, nil, false)}, Record: rec})
	}
	for i := range d.Agents {
		d.Agents[i].N = seen[d.Agents[i].Name]
	}
	d.Batches = len(batches)
	back := "/proposals"
	if d.Agent != "" {
		back += "?agent=" + url.QueryEscape(d.Agent)
	}
	s.render(w, r, "proposals.html", page{Title: "Agent proposals", Query: back, Data: d,
		Flash: r.URL.Query().Get("flash"), Error: r.URL.Query().Get("error")})
}

// withParam adds key=value to a local URL's query string.
func withParam(u, key, value string) string {
	sep := "?"
	if strings.Contains(u, "?") {
		sep = "&"
	}
	return u + sep + key + "=" + url.QueryEscape(value)
}

// recheck runs the single-record checks after a new revision and says where the record went.
func (s *Server) recheck(ctx context.Context, id string) (string, error) {
	st, err := quality.Recheck(ctx, s.Store, s.Quality, id)
	if err != nil {
		return "", err
	}
	if st.Excluded {
		return "It is back in Drafts, flagged: " + strings.Join(st.Flags, ", ") + ".", nil
	}
	return "It passed the rule and evaluation-overlap checks and is back in the review queue; approve it once you've read it.", nil
}

// stepTrain turns training on or off for one assistant turn of a session, as a new revision.
func (s *Server) stepTrain(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil {
		http.Error(w, "bad step", http.StatusBadRequest)
		return
	}
	rec, err := s.Store.Get(ctx, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	i := stepIndex(rec.Messages, n)
	if i < 0 {
		backToRecord(w, r, id, "error", fmt.Sprintf("There is no step %d.", n))
		return
	}
	train := r.FormValue("train") == "on"
	reason := strings.TrimSpace(r.FormValue("reason"))
	if !train && reason == "" {
		backToRecord(w, r, id, "error", "Say why this step shouldn't be trained on.")
		return
	}
	msgs := copyMessages(rec.Messages)
	if train {
		msgs[i].Train = nil
	} else {
		off := false
		msgs[i].Train = &off
	}
	why := fmt.Sprintf("step %d: training turned %s", n, map[bool]string{true: "on", false: "off"}[train])
	if reason != "" {
		why += ": " + reason
	}
	if _, err := s.Store.AddRevision(ctx, s.author(r), id, msgs, why); err != nil {
		s.fail(w, err)
		return
	}
	msg, err := s.recheck(ctx, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	backToRecord(w, r, id, "flash", fmt.Sprintf("Step %d is %s. %s", n, map[bool]string{true: "trained on again", false: "no longer trained on"}[train], msg))
}

// stepArgs replaces one tool call's arguments, after checking them against the tool's schema.
func (s *Server) stepArgs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	n, err1 := strconv.Atoi(r.PathValue("n"))
	j, err2 := strconv.Atoi(r.PathValue("j"))
	if err1 != nil || err2 != nil {
		http.Error(w, "bad step or call", http.StatusBadRequest)
		return
	}
	rec, err := s.Store.Get(ctx, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	i := stepIndex(rec.Messages, n)
	if i < 0 || j < 0 || j >= len(rec.Messages[i].ToolCalls) {
		backToRecord(w, r, id, "error", fmt.Sprintf("Step %d has no call %d.", n, j+1))
		return
	}
	call := rec.Messages[i].ToolCalls[j]
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(strings.TrimSpace(r.FormValue("args")))); err != nil {
		backToRecord(w, r, id, "error", fmt.Sprintf("Step %d, %s: the arguments are not valid JSON (%v). Nothing was saved.", n, call.Name, err))
		return
	}
	def := curation.ToolDef{Name: call.Name}
	if rec.ToolSet != "" {
		if ts, err := s.Store.ToolSet(ctx, rec.ToolSet); err == nil {
			if d, ok := ts.Tool(call.Name); ok {
				def = d
			}
		}
	}
	if err := toolschema.Validate(def, compact.Bytes()); err != nil {
		backToRecord(w, r, id, "error", fmt.Sprintf("Step %d, %s: the arguments don't match the tool's schema: %v. Nothing was saved.", n, call.Name, err))
		return
	}
	if s.Extraction != nil {
		edited := copyMessages(rec.Messages)
		edited[i].ToolCalls[j].Arguments = append(json.RawMessage(nil), compact.Bytes()...)
		if err := s.Extraction.CheckEdit(ctx, rec, edited); err != nil {
			backToRecord(w, r, id, "error", fmt.Sprintf("Step %d, %s: %v. Nothing was saved.", n, call.Name, err))
			return
		}
	}
	if bytes.Equal(compact.Bytes(), call.Arguments) {
		backToRecord(w, r, id, "flash", "The arguments are unchanged.")
		return
	}
	msgs := copyMessages(rec.Messages)
	msgs[i].ToolCalls[j].Arguments = append(json.RawMessage(nil), compact.Bytes()...)
	why := fmt.Sprintf("step %d: edited the arguments of %s", n, call.Name)
	if reason := strings.TrimSpace(r.FormValue("reason")); reason != "" {
		why += ": " + reason
	}
	why += " " + fmt.Sprintf(staleMarker, n)
	if _, err := s.Store.AddRevision(ctx, s.author(r), id, msgs, why); err != nil {
		s.fail(w, err)
		return
	}
	msg, err := s.recheck(ctx, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	backToRecord(w, r, id, "flash", fmt.Sprintf("Saved the new arguments. The result of step %d and everything after it may no longer match what the tools would return: check them or regenerate from step %d. %s", n, n, msg))
}

// Regenerator continues a session from a step in a sandbox.
type Regenerator interface {
	Regenerate(ctx context.Context, rec *curation.Record, step int) (msgs []curation.Message, model string, costUSD float64, err error)
}

// stepRegenerate asks the model to redo a session from a step; the result is a proposal.
func (s *Server) stepRegenerate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil {
		http.Error(w, "bad step", http.StatusBadRequest)
		return
	}
	if s.Regen == nil {
		http.Error(w, "regeneration is not configured", http.StatusNotFound)
		return
	}
	rec, err := s.Store.Get(ctx, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	msgs, model, cost, err := s.Regen.Regenerate(ctx, rec, n)
	if err != nil {
		backToRecord(w, r, id, "error", "Regenerate: "+err.Error())
		return
	}
	p, err := s.Store.CreateProposal(ctx, curation.Author{Name: "agent:regenerate:" + model, Kind: curation.Agent}, curation.ProposalInput{
		RecordID: id, BaseRev: rec.RevisionID, Messages: msgs, Model: model, CostUSD: cost,
		Explanation: fmt.Sprintf("Regenerated from step %d in the sandbox.", n)})
	if err != nil {
		backToRecord(w, r, id, "error", "Regenerate: "+err.Error())
		return
	}
	backToRecord(w, r, id, "flash", fmt.Sprintf("Proposal #%d redoes the session from step %d. Compare the steps below; nothing changes until you accept it.", p.ID, n))
}

type roundRow struct {
	*curation.Round
	Audit   curation.AuditStatus
	Blocked string
	Records []*curation.Record
	States  map[string]int // by state name, for templates
	Status  map[string]quality.RecordStatus
}

func (s *Server) roundRow(ctx context.Context, id string, withRecords bool) (*roundRow, error) {
	r, audit, err := s.Store.RoundAudit(ctx, id)
	if err != nil {
		return nil, err
	}
	row := &roundRow{Round: r, Audit: audit, States: map[string]int{}, Status: map[string]quality.RecordStatus{}}
	if b := audit.Blocked(); b != nil {
		row.Blocked = b.Error()
	}
	recs, err := s.Store.RoundRecords(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, rec := range recs {
		row.States[string(rec.State)]++
		if withRecords {
			st, _ := quality.Status(ctx, s.Store, rec)
			row.Status[rec.ID] = st
		}
	}
	if withRecords {
		row.Records = recs
	}
	return row, nil
}

func (s *Server) rounds(w http.ResponseWriter, r *http.Request) {
	rs, err := s.Store.Rounds(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	var rows []*roundRow
	for _, rd := range rs {
		row, err := s.roundRow(r.Context(), rd.ID, false)
		if err != nil {
			s.fail(w, err)
			return
		}
		rows = append(rows, row)
	}
	s.render(w, r, "rounds.html", page{Title: "Rounds", Data: struct {
		Rounds []*roundRow
		One    *roundRow
	}{rows, nil},
		Flash: r.URL.Query().Get("flash"), Error: r.URL.Query().Get("error")})
}

func (s *Server) round(w http.ResponseWriter, r *http.Request) {
	row, err := s.roundRow(r.Context(), r.PathValue("id"), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, r, "rounds.html", page{Title: "Round " + row.ID, Data: struct {
		Rounds []*roundRow
		One    *roundRow
	}{nil, row},
		Flash: r.URL.Query().Get("flash"), Error: r.URL.Query().Get("error")})
}

func (s *Server) roundApprove(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	res, err := s.Store.ApproveRoundRest(r.Context(), s.author(r), id)
	if err != nil {
		http.Redirect(w, r, withParam("/rounds/"+id, "error", err.Error()), http.StatusSeeOther)
		return
	}
	msg := fmt.Sprintf("Approved %d sessions.", res.Approved)
	for reason, n := range res.Skipped {
		msg += fmt.Sprintf(" Skipped %d: %s.", n, reason)
	}
	http.Redirect(w, r, withParam("/rounds/"+id, "flash", msg), http.StatusSeeOther)
}
