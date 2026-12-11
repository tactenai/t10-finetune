package tunemodule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/xiant10/t10-modkit/module"
	o "github.com/xiant10/t10-modkit/ontology"
	"github.com/xiant10/t10-modkit/ontology/proposals"
	"github.com/xiant10/t10-modkit/ontology/search"
	"github.com/xiant10/t10-modkit/ontology/undo"
	"github.com/xiant10/t10-modkit/pgdb"

	"t10-finetune/internal/curation"
)

// ontologyVersion is the core's version: raise it when an object or action type is removed,
// retyped or loosened, and write module/ontology.json again (UPDATE_ONTOLOGY=1 go test).
const ontologyVersion = 1

// undoWindow is how long an agent's draft or suggestion can be undone.
const undoWindow = 24 * time.Hour

// migrationLock serializes the ontology stores' migrations with the store's own.
const migrationLock = 7410_0120

// Migrate makes the ontology's tables (agents' drafts, undo entries) in the store's schema,
// beside the curation tables. Run it once at start, after curation.OpenPostgres.
func Migrate(ctx context.Context, root *curation.Store) error {
	for _, m := range []pgdb.Migrations{
		proposals.Migrations(root.Schema(), migrationLock),
		undo.Migrations(root.Schema(), migrationLock),
	} {
		if err := pgdb.Migrate(ctx, root.Pool(), m); err != nil {
			return err
		}
	}
	return nil
}

// Object IDs name the project and the item in it: "<project>.<id>". Project names and the
// store's IDs never hold a dot.
func objectID(project, id string) string { return project + "." + id }

func splitID(id string) (project, item string, ok bool) { return strings.Cut(id, ".") }

// ---- Rows: what each object type reads ----

type recordRow struct {
	Project string
	R       *curation.Record
}

type proposalRow struct {
	Project string
	P       *curation.Proposal
}

type guidelineRow struct {
	Project string
	G       *curation.Guideline
}

type artifactRow struct {
	Project string
	E       curation.ArtifactEntry
	S       map[string]any
}

// scoped is a project the caller can see, with a store handle scoped to it and its member
// lists, or ontology.ErrNotFound.
func (s *Server) scoped(ctx context.Context, c module.Caller, project string) (*Req, error) {
	p, err := s.Root.For(curation.Scope{Tenant: c.TenantID}).ProjectRow(ctx, project)
	if err != nil || p.Archived {
		return nil, o.ErrNotFound
	}
	roles := RolesIn(c, p)
	if !roles.See && !roles.Admin {
		return nil, o.ErrNotFound
	}
	st := s.Root.For(curation.Scope{Tenant: c.TenantID, Project: p.Name})
	st.SetReviewers(p.Settings.Reviewers)
	st.SetOperators(p.Settings.Operators)
	return &Req{Caller: c, Project: p, Store: st, Roles: roles, Author: author(c, "")}, nil
}

// eachProject runs fn on every project the caller can see.
func (s *Server) eachProject(ctx context.Context, c module.Caller, fn func(q *Req) error) error {
	ps, err := s.visibleProjects(ctx, c)
	if err != nil {
		return err
	}
	for _, p := range ps {
		q, err := s.scoped(ctx, c, p.Name)
		if err != nil {
			continue
		}
		if err := fn(q); err != nil {
			return err
		}
	}
	return nil
}

func userText(msgs []curation.Message) string {
	var parts []string
	for _, m := range msgs {
		if m.Role == "user" {
			parts = append(parts, m.Content)
		}
	}
	return strings.Join(parts, "\n")
}

func lastAnswer(msgs []curation.Message) (int, string) {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" && len(msgs[i].ToolCalls) == 0 {
			return i, msgs[i].Content
		}
	}
	return -1, ""
}

func recordFacts(r recordRow) map[string]any {
	_, answer := lastAnswer(r.R.Messages)
	return map[string]any{"project": r.Project, "state": string(r.R.State), "category": r.R.Category,
		"origin": string(r.R.Provenance.Origin), "text": userText(r.R.Messages), "answer": answer,
		"updated_at": r.R.UpdatedAt.UTC().Format(time.RFC3339Nano)}
}

func ts(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func num(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	}
	return 0
}

func strOf(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func artifactFacts(r artifactRow) map[string]any {
	f := map[string]any{"project": r.Project, "created_at": ts(r.E.CreatedAt)}
	switch r.E.Kind {
	case curation.ArtifactDataset:
		f["version"] = r.E.Key
		counts, _ := r.S["counts"].(map[string]any)
		for _, sp := range []string{"train", "val", "test"} {
			f[sp] = num(counts[sp])
		}
	case curation.ArtifactRun:
		f["run_id"] = r.E.Key
		for _, k := range []string{"status", "provider", "base_model", "dataset_version"} {
			f[k] = strOf(r.S[k])
		}
	case curation.ArtifactEvaluation:
		f["run_id"] = r.E.Key
		f["verdict"] = strOf(r.S["verdict"])
		f["tuned_model"] = strOf(r.S["tuned_model"])
		reasons, _ := r.S["reasons"].([]any)
		var rs []string
		for _, x := range reasons {
			rs = append(rs, strOf(x))
		}
		f["reasons"] = strings.Join(rs, "\n")
	case curation.ArtifactModel:
		f["run_id"] = r.E.Key
		for _, k := range []string{"name", "model_id", "status", "base_model", "dataset_version"} {
			f[k] = strOf(r.S[k])
		}
	}
	return f
}

// ---- Errors ----

// ontologyError maps the store's errors to the contract's.
func ontologyError(err error) error {
	var e *o.Error
	switch {
	case errors.As(err, &e):
		return err
	case errors.Is(err, curation.ErrNotFound):
		return o.ErrNotFound
	case errors.Is(err, curation.ErrNotReviewer), errors.Is(err, curation.ErrHumanOnly):
		return o.Fail(403, "forbidden", err.Error())
	case errors.Is(err, curation.ErrDependedOn):
		return o.ErrUndoConflict
	case errors.Is(err, curation.ErrStaleProposal):
		return o.Fail(409, "stale_revision", err.Error())
	case errors.Is(err, curation.ErrNotReviewable), errors.Is(err, curation.ErrFlagged), errors.Is(err, curation.ErrContaminated), errors.Is(err, curation.ErrNotPending):
		return o.Fail(409, "wrong_state", err.Error())
	case errors.Is(err, curation.ErrReasonRequired), errors.Is(err, curation.ErrInvalidMessages):
		return o.Fail(400, "invalid_params", err.Error())
	}
	return err
}

// ---- The registry ----

// newOntology declares the module's object and action types over the store, on s.Module.
func (s *Server) newOntology(p o.ProposalStore, u o.UndoStore) *o.Registry[module.Caller] {
	reg := s.NewOntology(o.Options[module.Caller]{Version: ontologyVersion, Proposals: p, Undo: u, Errors: ontologyError,
		Restricted: []string{"dataset.build", "run.submit", "evaluation.run"}})
	s.addProject(reg)
	s.addRecord(reg)
	s.addProposal(reg)
	s.addGuideline(reg)
	s.addArtifacts(reg)
	s.addActions(reg)
	s.addJobActions(reg)
	return reg
}

func (s *Server) addProject(reg *o.Registry[module.Caller]) {
	o.AddObject(reg, o.ObjectType[module.Caller, *curation.ProjectRow]{
		Name: "project", Label: "Project", LabelZh: "项目", Description: "A fine-tune project: its own records, reviewers, datasets and runs.",
		Title: "name",
		Properties: map[string]o.Property{
			"name":      {Type: o.String, Name: "Name", NameZh: "名称"},
			"template":  {Type: o.String, Name: "Template", NameZh: "模板"},
			"reviewers": {Type: o.Integer, Name: "Reviewers", NameZh: "审核人数", Description: "How many people may review its records."},
			"operators": {Type: o.Integer, Name: "Operators", NameZh: "操作员数"},
		},
		DefaultSort: o.Sort{Property: "name"},
		TextSearch:  []string{"name"},
		Search: func(ctx context.Context, c module.Caller, q o.Query) ([]*curation.ProjectRow, error) {
			ps, err := s.visibleProjects(ctx, c)
			return search.Rows(ps, func(p *curation.ProjectRow) string { return p.Name }, projectFacts, q), err
		},
		Get: func(ctx context.Context, c module.Caller, id string) (*curation.ProjectRow, error) {
			q, err := s.scoped(ctx, c, id)
			if err != nil {
				return nil, err
			}
			return q.Project, nil
		},
		View: func(_ context.Context, _ module.Caller, p *curation.ProjectRow) o.Object {
			return o.Object{ID: p.Name, Title: p.Name, Revision: 1, Properties: projectFacts(p)}
		},
	})
}

func projectFacts(p *curation.ProjectRow) map[string]any {
	return map[string]any{"name": p.Name, "template": p.Template, "reviewers": int64(len(p.Settings.Reviewers)), "operators": int64(len(p.Settings.Operators))}
}

func (s *Server) getRecord(ctx context.Context, c module.Caller, id string) (recordRow, error) {
	project, rid, ok := splitID(id)
	if !ok {
		return recordRow{}, o.ErrNotFound
	}
	q, err := s.scoped(ctx, c, project)
	if err != nil {
		return recordRow{}, err
	}
	r, err := q.Store.Get(ctx, rid)
	if err != nil {
		return recordRow{}, ontologyError(err)
	}
	return recordRow{project, r}, nil
}

// recordRevision changes whenever what a record shows changes: a new revision of its messages,
// or a new proposal for it (its pending proposals are part of its view). Both only grow: a
// record's revision IDs increase, and proposals are never deleted.
func (s *Server) recordRevision(ctx context.Context, c module.Caller, r recordRow) int64 {
	n := 0
	if q, err := s.scoped(ctx, c, r.Project); err == nil {
		ps, _ := q.Store.Proposals(ctx, curation.ProposalFilter{RecordID: r.R.ID})
		n = len(ps)
	}
	return r.R.RevisionID<<20 + int64(n)
}

func reviewTransitions() []o.Transition {
	var out []o.Transition
	labels := map[string][2]string{"approve": {"Approve", "通过"}, "request_changes": {"Request changes", "要求修改"}, "reject": {"Reject", "拒绝"}}
	for _, st := range curation.ReviewSteps {
		var from []string
		for _, f := range st.From {
			from = append(from, string(f))
		}
		out = append(out, o.Transition{ID: st.ID, Label: labels[st.ID][0], LabelZh: labels[st.ID][1], From: from, To: string(st.To), Agent: o.Never})
	}
	return out
}

func (s *Server) addRecord(reg *o.Registry[module.Caller]) {
	states := []string{string(curation.StateDraft), string(curation.StateNeedsReview), string(curation.StateApproved), string(curation.StateRejected), string(curation.StateNeedsChanges)}
	o.AddObject(reg, o.ObjectType[module.Caller, recordRow]{
		Name: "record", Label: "Record", LabelZh: "训练记录", Description: "One training example (a conversation or session) with its review state; its edits are kept as revisions.",
		Title: "text",
		Properties: map[string]o.Property{
			"project":           {Type: o.String, Name: "Project", NameZh: "项目"},
			"state":             {Type: o.Enum, Name: "State", NameZh: "状态", Values: states},
			"category":          {Type: o.String, Name: "Category", NameZh: "类别"},
			"origin":            {Type: o.String, Name: "Origin", NameZh: "来源", Description: "How the record entered the project: import, synthetic, document, distilled, manual, variant, eval_failure or round."},
			"text":              {Type: o.Text, Name: "User turns", NameZh: "用户发言"},
			"answer":            {Type: o.Text, Name: "Answer", NameZh: "回答", Description: "The final assistant reply."},
			"updated_at":        {Type: o.Timestamp, Name: "Updated", NameZh: "更新时间"},
			"messages":          {Type: o.Text, Name: "Messages", NameZh: "完整对话", Description: "Every message as JSON, with tool calls and results."},
			"flags":             {Type: o.Text, Name: "Flags", NameZh: "质检标记", Description: "Automatic quality findings still open, one per line."},
			"judge_score":       {Type: o.Decimal, Name: "Judge score", NameZh: "评分"},
			"pending_proposals": {Type: o.Integer, Name: "Pending proposals", NameZh: "待处理建议"},
			"guidelines":        {Type: o.Text, Name: "Review guidelines", NameZh: "审核准则", Description: "The project's current review guidelines, which an edit must follow."},
		},
		Links:       map[string]o.Link{"project": {To: "tune:project", Name: "Project", NameZh: "项目"}},
		Transitions: map[string][]o.Transition{"state": reviewTransitions()},
		DefaultSort: o.Sort{Property: "updated_at", Desc: true},
		TextSearch:  []string{"text", "answer", "category"},
		Search: func(ctx context.Context, c module.Caller, q o.Query) ([]recordRow, error) {
			var rows []recordRow
			err := s.eachProject(ctx, c, func(p *Req) error {
				recs, err := p.Store.List(ctx, curation.Filter{})
				for _, r := range recs {
					rows = append(rows, recordRow{p.Project.Name, r})
				}
				return err
			})
			return search.Rows(rows, func(r recordRow) string { return objectID(r.Project, r.R.ID) }, recordFacts, q), err
		},
		Get: s.getRecord,
		View: func(ctx context.Context, c module.Caller, r recordRow) o.Object {
			f := recordFacts(r)
			msgs, _ := json.Marshal(r.R.Messages)
			f["messages"] = string(msgs)
			if q, err := s.scoped(ctx, c, r.Project); err == nil {
				sigs, _ := q.Store.Signals(ctx, r.R.ID)
				var flags []string
				for _, g := range sigs {
					switch {
					case g.Kind == curation.SignalScore:
						f["judge_score"] = fmt.Sprintf("%.2f", g.Value)
					case !g.Restored && (g.Kind == curation.SignalRule || g.Kind == curation.SignalDuplicate || g.Kind == curation.SignalContaminated ||
						(g.Kind == curation.SignalVerifier && g.Value == 0)):
						flags = append(flags, g.Kind+"/"+g.Name)
					}
				}
				f["flags"] = strings.Join(flags, "\n")
				ps, _ := q.Store.Proposals(ctx, curation.ProposalFilter{RecordID: r.R.ID})
				pending := 0
				for _, p := range ps {
					if p.Status == curation.ProposalPending {
						pending++
					}
				}
				f["pending_proposals"] = int64(pending)
				if g, err := q.Store.CurrentGuideline(ctx, curation.GuidelineReview); err == nil {
					f["guidelines"] = g.Body
				}
			}
			title := strings.TrimSpace(userText(r.R.Messages))
			if len([]rune(title)) > 80 {
				title = string([]rune(title)[:80]) + "…"
			}
			return o.Object{ID: objectID(r.Project, r.R.ID), Title: title, Revision: s.recordRevision(ctx, c, r), Properties: f}
		},
		Follow: func(_ context.Context, _ module.Caller, r recordRow, link string, p o.Page) ([]o.LinkRow, error) {
			return search.Links([]o.LinkRow{{ID: r.Project}}, p), nil
		},
	})
}

func (s *Server) addProposal(reg *o.Registry[module.Caller]) {
	facts := func(r proposalRow) map[string]any {
		_, answer := lastAnswer(r.P.Messages)
		return map[string]any{"project": r.Project, "record": objectID(r.Project, r.P.RecordID), "status": string(r.P.Status),
			"explanation": r.P.Explanation, "author": r.P.Author.Label(), "answer": answer, "created_at": ts(r.P.CreatedAt)}
	}
	get := func(ctx context.Context, c module.Caller, id string) (proposalRow, error) {
		project, pid, ok := splitID(id)
		var n int64
		if _, err := fmt.Sscan(pid, &n); !ok || err != nil {
			return proposalRow{}, o.ErrNotFound
		}
		q, err := s.scoped(ctx, c, project)
		if err != nil {
			return proposalRow{}, err
		}
		p, err := q.Store.GetProposal(ctx, n)
		if err != nil {
			return proposalRow{}, ontologyError(err)
		}
		return proposalRow{project, p}, nil
	}
	o.AddObject(reg, o.ObjectType[module.Caller, proposalRow]{
		Name: "edit", Label: "Proposed edit", LabelZh: "修改建议", Description: "An edit an agent or a person proposed to a record; it changes nothing until a reviewer accepts it. (An agent's own drafts, which the person confirms first, are proposals.)",
		Title: "explanation",
		Properties: map[string]o.Property{
			"project":     {Type: o.String, Name: "Project", NameZh: "项目"},
			"record":      {Type: o.String, Name: "Record", NameZh: "记录"},
			"status":      {Type: o.Enum, Name: "Status", NameZh: "状态", Values: []string{"pending", "accepted", "rejected", "stale"}},
			"explanation": {Type: o.Text, Name: "Why", NameZh: "理由"},
			"author":      {Type: o.String, Name: "Proposed by", NameZh: "提出人"},
			"answer":      {Type: o.Text, Name: "Proposed answer", NameZh: "建议的回答"},
			"created_at":  {Type: o.Timestamp, Name: "Proposed", NameZh: "提出时间"},
		},
		Links:       map[string]o.Link{"record": {To: "tune:record", Name: "Record", NameZh: "记录"}},
		DefaultSort: o.Sort{Property: "created_at", Desc: true},
		TextSearch:  []string{"explanation", "answer"},
		Search: func(ctx context.Context, c module.Caller, q o.Query) ([]proposalRow, error) {
			var rows []proposalRow
			err := s.eachProject(ctx, c, func(p *Req) error {
				ps, err := p.Store.Proposals(ctx, curation.ProposalFilter{})
				for _, x := range ps {
					rows = append(rows, proposalRow{p.Project.Name, x})
				}
				return err
			})
			return search.Rows(rows, func(r proposalRow) string { return objectID(r.Project, fmt.Sprint(r.P.ID)) }, facts, q), err
		},
		Get: get,
		View: func(_ context.Context, _ module.Caller, r proposalRow) o.Object {
			title := r.P.Explanation
			if title == "" {
				title = "Edit to " + r.P.RecordID
			}
			return o.Object{ID: objectID(r.Project, fmt.Sprint(r.P.ID)), Title: title, Revision: 1, Properties: facts(r)}
		},
		Follow: func(_ context.Context, _ module.Caller, r proposalRow, _ string, p o.Page) ([]o.LinkRow, error) {
			return search.Links([]o.LinkRow{{ID: objectID(r.Project, r.P.RecordID)}}, p), nil
		},
	})
}

func (s *Server) addGuideline(reg *o.Registry[module.Caller]) {
	facts := func(r guidelineRow) map[string]any {
		return map[string]any{"project": r.Project, "kind": r.G.Kind, "version": int64(r.G.Version), "body": r.G.Body, "updated_at": ts(r.G.CreatedAt)}
	}
	kinds := []string{curation.GuidelineReview, curation.GuidelineRubric}
	o.AddObject(reg, o.ObjectType[module.Caller, guidelineRow]{
		Name: "guideline", Label: "Guidelines", LabelZh: "准则", Description: "A project's current review guidelines or judge rubric.",
		Title: "kind",
		Properties: map[string]o.Property{
			"project":    {Type: o.String, Name: "Project", NameZh: "项目"},
			"kind":       {Type: o.Enum, Name: "Kind", NameZh: "类型", Values: kinds},
			"version":    {Type: o.Integer, Name: "Version", NameZh: "版本"},
			"body":       {Type: o.Text, Name: "Text", NameZh: "内容"},
			"updated_at": {Type: o.Timestamp, Name: "Published", NameZh: "发布时间"},
		},
		DefaultSort: o.Sort{Property: "updated_at", Desc: true},
		TextSearch:  []string{"body"},
		Search: func(ctx context.Context, c module.Caller, q o.Query) ([]guidelineRow, error) {
			var rows []guidelineRow
			err := s.eachProject(ctx, c, func(p *Req) error {
				for _, k := range kinds {
					if g, err := p.Store.CurrentGuideline(ctx, k); err == nil {
						rows = append(rows, guidelineRow{p.Project.Name, g})
					} else if !errors.Is(err, curation.ErrNotFound) {
						return err
					}
				}
				return nil
			})
			return search.Rows(rows, func(r guidelineRow) string { return objectID(r.Project, r.G.Kind) }, facts, q), err
		},
		Get: func(ctx context.Context, c module.Caller, id string) (guidelineRow, error) {
			project, kind, _ := splitID(id)
			q, err := s.scoped(ctx, c, project)
			if err != nil {
				return guidelineRow{}, err
			}
			g, err := q.Store.CurrentGuideline(ctx, kind)
			if err != nil {
				return guidelineRow{}, ontologyError(err)
			}
			return guidelineRow{project, g}, nil
		},
		View: func(_ context.Context, _ module.Caller, r guidelineRow) o.Object {
			return o.Object{ID: objectID(r.Project, r.G.Kind), Title: r.G.Kind + " v" + fmt.Sprint(r.G.Version), Revision: int64(r.G.Version), Properties: facts(r)}
		},
	})
}

// addArtifacts declares the dataset, run, evaluation and model types over the artifact index.
func (s *Server) addArtifacts(reg *o.Registry[module.Caller]) {
	type def struct {
		name, kind, label, labelZh, desc, title string
		props                                   map[string]o.Property
		link                                    string // the type it links to, by its key property
		linkBy                                  string
	}
	common := func(extra map[string]o.Property) map[string]o.Property {
		p := map[string]o.Property{"project": {Type: o.String, Name: "Project", NameZh: "项目"}, "created_at": {Type: o.Timestamp, Name: "Created", NameZh: "创建时间"}}
		for k, v := range extra {
			p[k] = v
		}
		return p
	}
	str := func(n, z string) o.Property { return o.Property{Type: o.String, Name: n, NameZh: z} }
	defs := []def{
		{"dataset", curation.ArtifactDataset, "Dataset version", "数据集版本", "A frozen dataset version: approved records split into train, val and test.", "version",
			common(map[string]o.Property{"version": str("Version", "版本"), "train": {Type: o.Integer, Name: "Train", NameZh: "训练集"}, "val": {Type: o.Integer, Name: "Validation", NameZh: "验证集"}, "test": {Type: o.Integer, Name: "Test", NameZh: "测试集"}}),
			"project", "project"},
		{"run", curation.ArtifactRun, "Fine-tuning run", "微调任务", "A fine-tuning job on a hosted provider, from one dataset version.", "run_id",
			common(map[string]o.Property{"run_id": str("Run", "任务"), "status": str("Status", "状态"), "provider": str("Provider", "服务商"), "base_model": str("Base model", "基座模型"), "dataset_version": str("Dataset version", "数据集版本")}),
			"dataset", "dataset_version"},
		{"evaluation", curation.ArtifactEvaluation, "Evaluation", "评估", "A tuned model compared with its base model, and the promotion gate's verdict.", "run_id",
			common(map[string]o.Property{"run_id": str("Run", "任务"), "verdict": str("Verdict", "结论"), "tuned_model": str("Tuned model", "微调模型"), "reasons": {Type: o.Text, Name: "Reasons", NameZh: "原因"}}),
			"run", "run_id"},
		{"model", curation.ArtifactModel, "Model", "模型", "A registered tuned model and where it came from.", "name",
			common(map[string]o.Property{"run_id": str("Run", "任务"), "name": str("Name", "名称"), "model_id": str("Model ID", "模型 ID"), "status": str("Status", "状态"), "base_model": str("Base model", "基座模型"), "dataset_version": str("Dataset version", "数据集版本")}),
			"run", "run_id"},
	}
	for _, d := range defs {
		d := d
		get := func(ctx context.Context, c module.Caller, id string) (artifactRow, error) {
			project, key, _ := splitID(id)
			q, err := s.scoped(ctx, c, project)
			if err != nil {
				return artifactRow{}, err
			}
			es, err := q.Store.Artifacts(ctx, d.kind)
			if err != nil {
				return artifactRow{}, err
			}
			for _, e := range es {
				if e.Key == key {
					var sm map[string]any
					json.Unmarshal(e.Summary, &sm)
					return artifactRow{project, e, sm}, nil
				}
			}
			return artifactRow{}, o.ErrNotFound
		}
		o.AddObject(reg, o.ObjectType[module.Caller, artifactRow]{
			Name: d.name, Label: d.label, LabelZh: d.labelZh, Description: d.desc, Title: d.title, Properties: d.props,
			Links:       map[string]o.Link{d.link: {To: "tune:" + d.link}},
			DefaultSort: o.Sort{Property: "created_at", Desc: true},
			Search: func(ctx context.Context, c module.Caller, q o.Query) ([]artifactRow, error) {
				var rows []artifactRow
				err := s.eachProject(ctx, c, func(p *Req) error {
					es, err := p.Store.Artifacts(ctx, d.kind)
					for _, e := range es {
						var sm map[string]any
						json.Unmarshal(e.Summary, &sm)
						rows = append(rows, artifactRow{p.Project.Name, e, sm})
					}
					return err
				})
				return search.Rows(rows, func(r artifactRow) string { return objectID(r.Project, r.E.Key) }, artifactFacts, q), err
			},
			Get: get,
			View: func(_ context.Context, _ module.Caller, r artifactRow) o.Object {
				f := artifactFacts(r)
				title := strOf(f[d.title])
				if title == "" {
					title = r.E.Key
				}
				return o.Object{ID: objectID(r.Project, r.E.Key), Title: title, Revision: 1, Properties: f}
			},
			Follow: func(_ context.Context, _ module.Caller, r artifactRow, _ string, p o.Page) ([]o.LinkRow, error) {
				target := r.Project
				if d.link != "project" {
					key := strOf(artifactFacts(r)[d.linkBy])
					if key == "" {
						return nil, nil
					}
					target = objectID(r.Project, key)
				}
				return search.Links([]o.LinkRow{{ID: target}}, p), nil
			},
		})
	}
}

// ---- Actions ----

func (s *Server) addActions(reg *o.Registry[module.Caller]) {
	text := func(n, z string, req bool) o.Param { return o.Param{Type: o.Text, Name: n, NameZh: z, Required: req} }

	// Safe for agents, and undoable: a new draft (it goes through checks and review like any
	// draft), and a guideline suggestion (it takes effect only when a reviewer accepts it).
	o.AddAction(reg, o.ActionType[module.Caller, *curation.ProjectRow]{
		Name: "record.create_draft", On: "project", Label: "New draft record", LabelZh: "新建草稿记录",
		Description: "Add a draft training example to a project, such as a variant of an approved one. It goes through the automatic checks and expert review.",
		Permission:  PermRead, Agent: o.Undoable, Undo: true, UndoWindow: undoWindow, Idempotent: true,
		Params: map[string]o.Param{
			"user": text("User turn", "用户发言", true), "assistant": text("Assistant reply", "助手回答", true),
			"category": {Type: o.String, Name: "Category", NameZh: "类别"},
		},
		Apply: func(ctx context.Context, c module.Caller, p *curation.ProjectRow, in o.Input) (o.Result, error) {
			q, err := s.scoped(ctx, c, p.Name)
			if err != nil {
				return o.Result{}, err
			}
			a, origin := actor(c, in), curation.OriginManual
			if a.Kind == curation.Agent {
				origin = curation.OriginVariant
			}
			r, err := q.Store.CreateRecord(ctx, a, curation.NewRecord{Category: strOf(in.Params["category"]),
				Messages:   []curation.Message{{Role: "user", Content: strOf(in.Params["user"])}, {Role: "assistant", Content: strOf(in.Params["assistant"])}},
				Provenance: curation.Provenance{Origin: origin, SourceRef: "tune_act"}})
			if err != nil {
				return o.Result{}, ontologyError(err)
			}
			return o.Result{Type: "record", ID: objectID(p.Name, r.ID), Undo: map[string]string{"project": p.Name, "id": r.ID}}, nil
		},
		Revert: func(ctx context.Context, c module.Caller, u o.Undoing) (o.Result, error) {
			var ref struct{ Project, ID string }
			json.Unmarshal(u.Payload, &ref)
			q, err := s.scoped(ctx, c, ref.Project)
			if err != nil {
				return o.Result{}, err
			}
			err = q.Store.DeleteUntouchedDraft(ctx, ref.ID)
			if errors.Is(err, curation.ErrNotFound) {
				return o.Result{}, o.ErrUndone
			}
			if err != nil {
				return o.Result{}, ontologyError(err)
			}
			return o.Result{Type: "project", ID: ref.Project}, nil
		},
	})
	o.AddAction(reg, o.ActionType[module.Caller, *curation.ProjectRow]{
		Name: "guideline.suggest", On: "project", Label: "Suggest a guideline", LabelZh: "建议准则",
		Description: "Suggest an addition to the project's review guidelines or judge rubric. It takes effect only if a reviewer accepts it.",
		Permission:  PermRead, Agent: o.Undoable, Undo: true, UndoWindow: undoWindow, Idempotent: true,
		Params: map[string]o.Param{
			"kind":     {Type: o.Enum, Name: "Which", NameZh: "类型", Values: []string{curation.GuidelineReview, curation.GuidelineRubric}, Required: true},
			"addition": text("Addition", "新增内容", true), "evidence": text("Evidence", "依据", false),
		},
		Apply: func(ctx context.Context, c module.Caller, p *curation.ProjectRow, in o.Input) (o.Result, error) {
			q, err := s.scoped(ctx, c, p.Name)
			if err != nil {
				return o.Result{}, err
			}
			g, err := q.Store.SuggestGuideline(ctx, actor(c, in), strOf(in.Params["kind"]), strOf(in.Params["addition"]), strOf(in.Params["evidence"]))
			if err != nil {
				return o.Result{}, ontologyError(err)
			}
			return o.Result{Type: "project", ID: p.Name, Undo: map[string]any{"project": p.Name, "id": g.ID}}, nil
		},
		Revert: func(ctx context.Context, c module.Caller, u o.Undoing) (o.Result, error) {
			var ref struct {
				Project string
				ID      int64
			}
			json.Unmarshal(u.Payload, &ref)
			q, err := s.scoped(ctx, c, ref.Project)
			if err != nil {
				return o.Result{}, err
			}
			if err := q.Store.WithdrawSuggestion(ctx, ref.ID); err != nil {
				return o.Result{}, ontologyError(err)
			}
			return o.Result{Type: "project", ID: ref.Project}, nil
		},
	})

	// An agent drafts an edit for the person to confirm; confirming adds it as a pending
	// proposal, which still waits for a reviewer, as an agent's edit always has.
	o.AddAction(reg, o.ActionType[module.Caller, recordRow]{
		Name: "record.propose_edit", On: "record", Label: "Propose an edit", LabelZh: "建议修改",
		Description: "Propose a new final answer for a record, with why. It becomes a proposal a reviewer accepts or rejects; the record doesn't change until then.",
		Permission:  PermRead, Agent: o.Propose,
		Params: map[string]o.Param{"answer": text("New answer", "新的回答", true), "explanation": text("Why", "理由", false)},
		Validate: func(_ context.Context, _ module.Caller, r recordRow, _ o.Input) []o.FieldError {
			if i, _ := lastAnswer(r.R.Messages); i < 0 {
				return []o.FieldError{{Param: "answer", Code: "not_allowed"}}
			}
			return nil
		},
		Apply: func(ctx context.Context, c module.Caller, r recordRow, in o.Input) (o.Result, error) {
			q, err := s.scoped(ctx, c, r.Project)
			if err != nil {
				return o.Result{}, err
			}
			if in.Revision != 0 && in.Revision != s.recordRevision(ctx, c, r) {
				return o.Result{}, o.ErrStaleRevision
			}
			msgs := slices.Clone(r.R.Messages)
			i, _ := lastAnswer(msgs)
			msgs[i].Content = strOf(in.Params["answer"])
			if _, err := q.Store.CreateProposal(ctx, actor(c, in), curation.ProposalInput{RecordID: r.R.ID, BaseRev: r.R.RevisionID,
				Messages: msgs, Explanation: strOf(in.Params["explanation"])}); err != nil {
				return o.Result{}, ontologyError(err)
			}
			return o.Result{}, nil
		},
	})

	// People only: review decisions, edits, and everything that builds, trains or spends.
	for _, st := range curation.ReviewSteps {
		st := st
		var from []string
		for _, f := range st.From {
			from = append(from, string(f))
		}
		params := map[string]o.Param{}
		if st.ID != "approve" {
			params["reason"] = text("Reason", "原因", st.To == curation.StateRejected)
		}
		labels := map[string][2]string{"approve": {"Approve", "通过"}, "request_changes": {"Request changes", "要求修改"}, "reject": {"Reject", "拒绝"}}
		o.AddAction(reg, o.ActionType[module.Caller, recordRow]{
			Name: "record." + st.ID, On: "record", Label: labels[st.ID][0], LabelZh: labels[st.ID][1],
			Description: "A reviewer's decision on a record.", Permission: PermReview, Agent: o.Never, Params: params,
			When:      &o.When{Property: "state", In: from},
			Available: s.reviewerOnly,
			Apply: func(ctx context.Context, c module.Caller, r recordRow, in o.Input) (o.Result, error) {
				q, err := s.scoped(ctx, c, r.Project)
				if err != nil {
					return o.Result{}, err
				}
				return o.Result{}, ontologyError(q.Store.SetState(ctx, author(c, ""), r.R.ID, st.To, strOf(in.Params["reason"])))
			},
		})
	}
	o.AddAction(reg, o.ActionType[module.Caller, recordRow]{
		Name: "record.edit", On: "record", Label: "Edit", LabelZh: "编辑",
		Description: "A reviewer's own edit of a record's final answer; it sends the record back through the checks.",
		Permission:  PermReview, Agent: o.Never, Available: s.reviewerOnly,
		Params: map[string]o.Param{"answer": text("New answer", "新的回答", true), "reason": text("Why", "理由", false)},
		Apply: func(ctx context.Context, c module.Caller, r recordRow, in o.Input) (o.Result, error) {
			q, err := s.scoped(ctx, c, r.Project)
			if err != nil {
				return o.Result{}, err
			}
			msgs := slices.Clone(r.R.Messages)
			i, _ := lastAnswer(msgs)
			if i < 0 {
				return o.Result{}, o.Fail(400, "invalid_params", "this record has no final answer to replace")
			}
			msgs[i].Content = strOf(in.Params["answer"])
			_, err = q.Store.AddRevision(ctx, author(c, ""), r.R.ID, msgs, strOf(in.Params["reason"]))
			return o.Result{}, ontologyError(err)
		},
	})
	for _, accept := range []bool{true, false} {
		accept := accept
		name, label, zh := "edit.reject", "Reject", "拒绝"
		if accept {
			name, label, zh = "edit.accept", "Accept", "采纳"
		}
		o.AddAction(reg, o.ActionType[module.Caller, proposalRow]{
			Name: name, On: "edit", Label: label, LabelZh: zh, Description: "A reviewer's decision on a proposed edit.",
			Permission: PermReview, Agent: o.Never, When: &o.When{Property: "status", In: []string{"pending"}},
			Available: func(ctx context.Context, c module.Caller, r proposalRow) string {
				return s.reviewerOnly(ctx, c, recordRow{Project: r.Project})
			},
			Apply: func(ctx context.Context, c module.Caller, r proposalRow, _ o.Input) (o.Result, error) {
				q, err := s.scoped(ctx, c, r.Project)
				if err != nil {
					return o.Result{}, err
				}
				if accept {
					_, err = q.Store.AcceptProposal(ctx, author(c, ""), r.P.ID)
				} else {
					err = q.Store.RejectProposal(ctx, author(c, ""), r.P.ID)
				}
				return o.Result{}, ontologyError(err)
			},
		})
	}
	o.AddAction(reg, o.ActionType[module.Caller, guidelineRow]{
		Name: "guideline.publish", On: "guideline", Label: "Publish a new version", LabelZh: "发布新版本",
		Description: "Publish a new version of the guidelines or rubric.", Permission: PermReview, Agent: o.Never,
		Params: map[string]o.Param{"body": text("Text", "内容", true)},
		Available: func(ctx context.Context, c module.Caller, r guidelineRow) string {
			return s.reviewerOnly(ctx, c, recordRow{Project: r.Project})
		},
		Apply: func(ctx context.Context, c module.Caller, r guidelineRow, in o.Input) (o.Result, error) {
			q, err := s.scoped(ctx, c, r.Project)
			if err != nil {
				return o.Result{}, err
			}
			_, err = q.Store.AddGuideline(ctx, author(c, ""), r.G.Kind, strOf(in.Params["body"]))
			return o.Result{}, ontologyError(err)
		},
	})
}

// addJobActions declares what builds, trains and evaluates: people only, and restricted (they
// spend money or provider time). They run as jobs (module-jobs).
func (s *Server) addJobActions(reg *o.Registry[module.Caller]) {
	o.AddAction(reg, o.ActionType[module.Caller, *curation.ProjectRow]{
		Name: "dataset.build", On: "project", Label: "Build a dataset version", LabelZh: "生成数据集版本",
		Description: "Freeze the project's approved records into a new dataset version.", Permission: PermOperate, Agent: o.Never,
		Available: func(ctx context.Context, c module.Caller, p *curation.ProjectRow) string {
			return s.operatorOnly(ctx, c, p.Name)
		},
		Apply: func(ctx context.Context, c module.Caller, p *curation.ProjectRow, in o.Input) (o.Result, error) {
			return o.Result{}, s.startJobAction(ctx, c, p.Name, "dataset.build", "", in)
		},
	})
	o.AddAction(reg, o.ActionType[module.Caller, artifactRow]{
		Name: "run.submit", On: "dataset", Label: "Fine-tune on it", LabelZh: "用它微调",
		Description: "Start a fine-tuning run on a hosted provider from this dataset version.", Permission: PermOperate, Agent: o.Never,
		Params: map[string]o.Param{"config": {Type: o.String, Name: "Run config", NameZh: "任务配置", Required: true, Description: "A run config file in the project's configs folder."}},
		Available: func(ctx context.Context, c module.Caller, r artifactRow) string {
			return s.operatorOnly(ctx, c, r.Project)
		},
		Apply: func(ctx context.Context, c module.Caller, r artifactRow, in o.Input) (o.Result, error) {
			return o.Result{}, s.startJobAction(ctx, c, r.Project, "run.submit", r.E.Key, in)
		},
	})
	o.AddAction(reg, o.ActionType[module.Caller, artifactRow]{
		Name: "run.cancel", On: "run", Label: "Cancel", LabelZh: "取消",
		Description: "Cancel a running fine-tuning run at its provider.", Permission: PermOperate, Agent: o.Never,
		Available: func(ctx context.Context, c module.Caller, r artifactRow) string {
			return s.operatorOnly(ctx, c, r.Project)
		},
		Apply: func(ctx context.Context, c module.Caller, r artifactRow, in o.Input) (o.Result, error) {
			return o.Result{}, s.startJobAction(ctx, c, r.Project, "run.cancel", r.E.Key, in)
		},
	})
	o.AddAction(reg, o.ActionType[module.Caller, artifactRow]{
		Name: "evaluation.run", On: "run", Label: "Evaluate", LabelZh: "评估",
		Description: "Compare the tuned model with its base model and apply the promotion gate.", Permission: PermOperate, Agent: o.Never,
		Available: func(ctx context.Context, c module.Caller, r artifactRow) string {
			return s.operatorOnly(ctx, c, r.Project)
		},
		Apply: func(ctx context.Context, c module.Caller, r artifactRow, in o.Input) (o.Result, error) {
			return o.Result{}, s.startJobAction(ctx, c, r.Project, "evaluation.run", r.E.Key, in)
		},
	})
}

// operatorOnly is "" when the person operates the project, else "forbidden".
func (s *Server) operatorOnly(ctx context.Context, c module.Caller, project string) string {
	q, err := s.scoped(ctx, c, project)
	if err != nil || !q.Roles.Operate {
		return "forbidden"
	}
	return ""
}

// reviewerOnly is "" when the person reviews the record's project, else "forbidden": a
// tenant administrator holds tune:review but reviews only where listed.
func (s *Server) reviewerOnly(ctx context.Context, c module.Caller, r recordRow) string {
	q, err := s.scoped(ctx, c, r.Project)
	if err != nil || !q.Roles.Review {
		return "forbidden"
	}
	return ""
}

// actor is who an action is recorded as: the person, or an agent for the person when an agent
// applied it or drafted what the person confirmed.
func actor(c module.Caller, in o.Input) curation.Author {
	a := author(c, "")
	if in.Agent != "" {
		a.Kind, a.Via = curation.Agent, in.Agent
	}
	return a
}
