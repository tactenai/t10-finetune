package sales

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// The sandbox tool contract. The built-in `sales` sandbox serves these over MCP from a
// snapshot; the real application's MCP server can replace it if it serves the same tools.
var (
	ReadTools    = []string{"get_today", "get_deal", "get_person", "search_roster", "search_ledger"}
	InspectTools = []string{"dump_snapshot"}
)

// SandboxToolDefs are the read tools, propose_mutations (dry run) and the inspect tool.
func SandboxToolDefs(p *Pack) []ToolDefinition {
	obj := func(props map[string]any, req ...string) json.RawMessage {
		m := map[string]any{"type": "object", "properties": props}
		if len(req) > 0 {
			m["required"] = req
		}
		b, _ := json.Marshal(m)
		return b
	}
	str := map[string]any{"type": "string"}
	return []ToolDefinition{
		{Name: "get_today", Description: "Today's date, the current time (recorded_at) and today's plan (next steps due today).", InputSchema: obj(map[string]any{})},
		{Name: "get_deal", Description: "A deal: account, stage, roles of known people, dimension states, open next steps and its summary.", InputSchema: obj(map[string]any{"deal_id": str}, "deal_id")},
		{Name: "get_person", Description: "A stakeholder: name, title, account, aliases, profile fields and roles per deal.", InputSchema: obj(map[string]any{"stakeholder_id": str}, "stakeholder_id")},
		{Name: "search_roster", Description: "Find people and deals by name, call name (张主任), alias, title, department or account. An empty query lists everyone known.", InputSchema: obj(map[string]any{"query": str})},
		{Name: "search_ledger", Description: "Recent ledger records, newest first, optionally for one deal or person.", InputSchema: obj(map[string]any{"deal_id": str, "stakeholder_id": str, "limit": map[string]any{"type": "integer"}})},
		ToolDef(p),
		{Name: "dump_snapshot", Description: "Inspect: the whole snapshot (for verifiers, not models).", InputSchema: obj(map[string]any{})},
	}
}

// DryRunResult is propose_mutations' answer: what code would do with each mutation.
type DryRunResult struct {
	Mutations []DryRunMutation `json:"mutations"`
	Question  *Question        `json:"question,omitempty"`
	Written   bool             `json:"written"` // always false: the sandbox never writes
}

// DryRunMutation is one mutation's outcome.
type DryRunMutation struct {
	Index  int    `json:"index"`
	Intent string `json:"intent"`
	Tier   Tier   `json:"tier,omitempty"`
	Error  string `json:"error,omitempty"` // unknown_entity, unknown_intent, invalid_pack_id
	Detail string `json:"detail,omitempty"`
}

// DryRun tiers each mutation without writing anything. Each mutation is judged on its own,
// so one bad mutation doesn't affect the others.
func DryRun(p *Pack, s *Snapshot, args json.RawMessage) (*DryRunResult, error) {
	var l Label
	if err := json.Unmarshal(args, &l); err != nil {
		return nil, fmt.Errorf("arguments: %w", err)
	}
	res := &DryRunResult{Question: l.Question, Mutations: []DryRunMutation{}}
	for i, m := range l.Mutations {
		out := DryRunMutation{Index: i, Intent: m.Intent}
		intent, ok := IntentByName(m.Intent)
		switch {
		case !ok:
			out.Error, out.Detail = FlagUnknownIntent, m.Intent
		default:
			out.Tier = intent.Tier
			var missing []string
			if m.DealID != "" {
				if _, ok := s.Deal(m.DealID); !ok {
					missing = append(missing, m.DealID)
				}
			}
			for _, id := range []string{m.StakeholderID, m.Fields["corrects_stakeholder_id"]} {
				if id != "" {
					if _, ok := s.Person(id); !ok {
						missing = append(missing, id)
					}
				}
			}
			if len(missing) > 0 {
				out.Tier, out.Error, out.Detail = "", FlagUnknownEntity, strings.Join(missing, ", ")+" not in the roster"
			} else if probs := packIDProblems(p, m); len(probs) > 0 {
				out.Tier, out.Error, out.Detail = "", FlagPackID, strings.Join(probs, "; ")
			}
		}
		res.Mutations = append(res.Mutations, out)
	}
	return res, nil
}

// HandleTool answers one sandbox tool call from a snapshot. It never changes the snapshot.
func HandleTool(p *Pack, s *Snapshot, name string, args json.RawMessage) (any, error) {
	var a struct {
		DealID        string `json:"deal_id"`
		StakeholderID string `json:"stakeholder_id"`
		Query         string `json:"query"`
		Limit         int    `json:"limit"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, fmt.Errorf("arguments: %w", err)
		}
	}
	switch name {
	case "get_today":
		return map[string]any{"today": s.Today, "weekday": s.Weekday, "recorded_at": s.AsOf.Format(time.RFC3339), "plan": orEmpty(s.Plan)}, nil
	case "get_deal":
		d, ok := s.Deal(a.DealID)
		if !ok {
			return nil, fmt.Errorf("no deal %q", a.DealID)
		}
		return d, nil
	case "get_person":
		pv, ok := s.Person(a.StakeholderID)
		if !ok {
			return nil, fmt.Errorf("no stakeholder %q", a.StakeholderID)
		}
		return pv, nil
	case "search_roster":
		ps, ds := s.Search(a.Query)
		var rows []map[string]any
		for _, d := range ds {
			rows = append(rows, map[string]any{"id": d.ID, "name": d.Name, "account": d.Account, "stage": d.Stage, "roles": d.Roles})
		}
		return map[string]any{"people": orEmpty(ps), "deals": orEmpty(rows)}, nil
	case "search_ledger":
		if a.Limit <= 0 {
			a.Limit = 10
		}
		var out []RecordView
		for _, r := range s.Records {
			if a.DealID != "" && r.DealID != a.DealID || a.StakeholderID != "" && r.StakeholderID != a.StakeholderID {
				continue
			}
			out = append(out, r)
			if len(out) >= a.Limit {
				break
			}
		}
		return map[string]any{"records": orEmpty(out)}, nil
	case ToolName:
		return DryRun(p, s, args)
	case "dump_snapshot":
		return s, nil
	}
	return nil, fmt.Errorf("unknown tool %q", name)
}

func orEmpty[T any](xs []T) []T {
	if xs == nil {
		return []T{}
	}
	return xs
}

// ToolCaller calls a sandbox tool and returns its text result.
type ToolCaller interface {
	CallTool(ctx context.Context, name string, args json.RawMessage) (string, error)
}

// Context is the assembled extractor context.
type Context struct {
	System     string
	RecordedAt time.Time
	Today      string
}

// BuildContext assembles the extractor's system prompt by calling the sandbox's read tools
// only, so it works the same against the real application's MCP server (PRD §6.5).
func BuildContext(ctx context.Context, c ToolCaller, p *Pack, scope Scope) (*Context, error) {
	call := func(name string, args any, out any) error {
		b, _ := json.Marshal(args)
		text, err := c.CallTool(ctx, name, b)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if err := json.Unmarshal([]byte(text), out); err != nil {
			return fmt.Errorf("%s returned %q: %w", name, clipText(text), err)
		}
		return nil
	}
	var today struct {
		Today      string `json:"today"`
		Weekday    string `json:"weekday"`
		RecordedAt string `json:"recorded_at"`
		Plan       []Task `json:"plan"`
	}
	if err := call("get_today", map[string]any{}, &today); err != nil {
		return nil, err
	}
	var roster struct {
		People []PersonView `json:"people"`
		Deals  []struct {
			ID string `json:"id"`
		} `json:"deals"`
	}
	if err := call("search_roster", map[string]any{"query": ""}, &roster); err != nil {
		return nil, err
	}
	var deals []DealView
	for _, d := range roster.Deals {
		var dv DealView
		if err := call("get_deal", map[string]any{"deal_id": d.ID}, &dv); err != nil {
			return nil, err
		}
		deals = append(deals, dv)
	}
	ledgerArgs := map[string]any{"limit": 6}
	if scope.DealID != "" {
		ledgerArgs["deal_id"] = scope.DealID
	}
	var recent struct {
		Records []RecordView `json:"records"`
	}
	if err := call("search_ledger", ledgerArgs, &recent); err != nil {
		return nil, err
	}
	at, _ := time.Parse(time.RFC3339, today.RecordedAt)
	return &Context{System: renderSystem(p, scope, today.Today, today.Weekday, today.RecordedAt, today.Plan, roster.People, deals, recent.Records), RecordedAt: at, Today: today.Today}, nil
}

func clipText(s string) string {
	if r := []rune(s); len(r) > 80 {
		return string(r[:80]) + "…"
	}
	return s
}

// renderSystem is the extractor's system prompt: instructions, the pack slice, scope,
// roster, deals, recent records and today's plan.
func renderSystem(p *Pack, scope Scope, today, weekday, recordedAt string, plan []Task, people []PersonView, deals []DealView, recent []RecordView) string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format, a...) }
	w("你是快单火箭的记录助手。把销售说的话整理成台账变更，调用 %s。\n", ToolName)
	w("规则：每条变更写明意图、对象的 id、字段，并从原话里逐字摘出依据（evidence）。人或单子说不清时只问一个问题，不要猜。相对日期按记录时间换算。风险等级由系统判定，不要填写。\n\n")
	w("## 方法包 %s（%s）\n", p.Ref(), p.Name)
	w("意图：")
	for i, in := range Intents {
		if i > 0 {
			w("；")
		}
		w("%s=%s", in.Name, in.Means)
	}
	w("\n阶段：")
	for i, s := range p.Stages {
		if i > 0 {
			w("，")
		}
		w("%s %s", s.ID, s.Label)
	}
	w("\n角色：")
	for i, r := range p.Roles {
		if i > 0 {
			w("，")
		}
		w("%s %s", r.ID, r.Label)
	}
	w("\n个人档案字段：")
	first := true
	for _, f := range p.PersonFields {
		if f.ExcludeFromTraining {
			continue
		}
		if !first {
			w("，")
		}
		first = false
		w("%s %s", f.ID, f.Label)
	}
	w("\n维度（half/full 的判断标准）：\n")
	for _, d := range p.Dimensions {
		w("- %s %s：half=%s；full=%s\n", d.ID, d.Label, d.Rubric.Half, d.Rubric.Full)
	}
	for _, m := range p.Markers {
		w("标记 %s %s（满足%d条）：", m.ID, m.Label, m.Needs)
		first := true
		for _, c := range m.Criteria {
			if c.ExcludeFromTraining {
				continue
			}
			if !first {
				w("，")
			}
			first = false
			w("%s %s", c.ID, c.Label)
		}
		w("\n")
	}
	w("销售动作：%s\n\n", strings.Join(p.ActionTypes, "、"))
	w("## 现在\n记录时间 %s（%s %s）\n", recordedAt, today, weekday)
	switch scope.Kind {
	case "deal":
		w("说话位置：打开的商机 %s\n", scope.DealID)
	case "meeting":
		w("说话位置：会议卡片，商机 %s，对象 %s\n", scope.DealID, scope.StakeholderID)
	default:
		w("说话位置：首页对话（没有指定对象）\n")
	}
	if len(plan) > 0 {
		w("今日计划：\n")
		for _, t := range plan {
			w("- %s %s %s\n", t.ID, t.DealID, t.What)
		}
	}
	w("\n## 关键人\n")
	ps := append([]PersonView{}, people...)
	sort.Slice(ps, func(i, j int) bool { return ps[i].ID < ps[j].ID })
	for _, pv := range ps {
		var roles []string
		for _, d := range sortedKeys(pv.Deals) {
			roles = append(roles, d+":"+pv.Deals[d])
		}
		w("- %s %s（%s，%s%s）", pv.ID, pv.Name, pv.CallName, pv.Account, pv.Dept)
		if len(pv.Aliases) > 0 {
			w(" 别名 %s", strings.Join(pv.Aliases, "、"))
		}
		if len(roles) > 0 {
			w(" 角色 %s", strings.Join(roles, " "))
		}
		w("\n")
	}
	w("\n## 商机\n")
	for _, d := range deals {
		w("- %s %s：%s\n", d.ID, d.Name, d.Summary)
		for _, t := range d.NextSteps {
			w("  待办 %s %s 到期 %s\n", t.ID, t.What, t.Due)
		}
	}
	if len(recent) > 0 {
		w("\n## 最近记录\n")
		for _, r := range recent {
			w("- %s %s %s\n", r.RecordedAt, r.ID, r.Note)
		}
	}
	return b.String()
}

// UserMessage is the user turn of an extraction record: recorded_at, then the utterance.
func UserMessage(recordedAt time.Time, utterance string) string {
	return fmt.Sprintf("[recorded_at %s %s]\n%s", recordedAt.In(CST).Format(time.RFC3339), WeekdayName(recordedAt), utterance)
}

// ParseUserMessage splits a user turn into recorded_at and the utterance.
func ParseUserMessage(s string) (time.Time, string, error) {
	head, rest, ok := strings.Cut(s, "\n")
	if !ok || !strings.HasPrefix(head, "[recorded_at ") {
		return time.Time{}, "", fmt.Errorf("user message does not start with [recorded_at …]")
	}
	f := strings.Fields(strings.Trim(head, "[]"))
	if len(f) < 2 {
		return time.Time{}, "", fmt.Errorf("bad recorded_at line %q", head)
	}
	t, err := time.Parse(time.RFC3339, f[1])
	if err != nil {
		return time.Time{}, "", err
	}
	return t, rest, nil
}

// SnapshotCaller serves tool calls straight from a snapshot (tests, and the CLI when no
// sandbox process is needed). The built-in sandbox answers identically over MCP.
type SnapshotCaller struct {
	Pack     *Pack
	Snapshot *Snapshot
}

// CallTool implements ToolCaller.
func (c SnapshotCaller) CallTool(_ context.Context, name string, args json.RawMessage) (string, error) {
	v, err := HandleTool(c.Pack, c.Snapshot, name, args)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(v)
	return string(b), err
}
