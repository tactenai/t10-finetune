package reviewapp

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"t10-finetune/internal/curation"
)

// CollapseLines is how long a tool result can be before the timeline folds it.
const CollapseLines = 20

// SessionView is a session laid out as steps for the review app.
type SessionView struct {
	// RecordID and Editable turn on per-step actions (record page only).
	RecordID      string
	Query         string
	Editable      bool
	CanRegenerate bool
	System        string
	Task          string
	Steps         []StepView
	ToolSet       *curation.ToolSet
	// Unplaced are flags that don't name a step (they show above the timeline).
	Unplaced []string
}

// StepView is one assistant turn with its calls and their results.
type StepView struct {
	N       int // 1-based assistant turn
	Message int // index into the record's messages
	Text    string
	Calls   []CallView
	Trained bool
	Flags   []string // "rule:name — detail"
	// After holds user messages that follow this step (follow-up requests).
	After []string
	// Stale marks steps after an edited call whose results may no longer match.
	Stale bool
}

// CallView is one tool call with its definition and result.
type CallView struct {
	ID       string
	Name     string
	Args     string // pretty JSON
	Def      *curation.ToolDef
	Schema   string // pretty JSON schema
	Result   *ResultView
	ArgIndex int // which call in the message (for editing)
}

// ResultView is a tool result, folded when long.
type ResultView struct {
	Content string
	Lines   int
	IsError bool
	Long    bool
}

var stepRef = regexp.MustCompile(`\bstep (\d+)\b`)

func pretty(raw []byte) string {
	var b bytes.Buffer
	if json.Indent(&b, raw, "", "  ") != nil {
		return string(raw)
	}
	return b.String()
}

// BuildSessionView lays out messages as steps, attaches tool definitions from the tool set
// and places step-level flags (rule, verifier) on the step their detail names.
func BuildSessionView(msgs []curation.Message, ts *curation.ToolSet, sigs []curation.Signal, staleFrom int) SessionView {
	v := SessionView{ToolSet: ts}
	results := map[string]curation.Message{}
	for _, m := range msgs {
		if m.Role == "tool" {
			results[m.ToolCallID] = m
		}
	}
	for i, m := range msgs {
		switch m.Role {
		case "system":
			v.System = m.Content
		case "user":
			if v.Task == "" && len(v.Steps) == 0 {
				v.Task = m.Content
			} else if len(v.Steps) > 0 {
				last := &v.Steps[len(v.Steps)-1]
				last.After = append(last.After, m.Content)
			}
		case "assistant":
			st := StepView{N: len(v.Steps) + 1, Message: i, Text: m.Content, Trained: m.Trained()}
			st.Stale = staleFrom > 0 && st.N >= staleFrom
			for j, c := range m.ToolCalls {
				cv := CallView{ID: c.ID, Name: c.Name, Args: pretty(c.Arguments), ArgIndex: j}
				if ts != nil {
					if d, ok := ts.Tool(c.Name); ok {
						cv.Def = &d
						cv.Schema = pretty(d.InputSchema)
					}
				}
				if r, ok := results[c.ID]; ok {
					lines := strings.Count(r.Content, "\n") + 1
					cv.Result = &ResultView{Content: r.Content, Lines: lines, IsError: r.IsError, Long: lines > CollapseLines}
				}
				st.Calls = append(st.Calls, cv)
			}
			v.Steps = append(v.Steps, st)
		}
	}
	for _, g := range sigs {
		if g.Restored || (g.Kind != curation.SignalRule && g.Kind != curation.SignalVerifier) {
			continue
		}
		if g.Kind == curation.SignalVerifier && g.Value != 0 {
			continue
		}
		label := g.Kind + ":" + g.Name + " — " + g.Detail
		if m := stepRef.FindStringSubmatch(g.Detail); m != nil {
			if n, _ := strconv.Atoi(m[1]); n >= 1 && n <= len(v.Steps) {
				v.Steps[n-1].Flags = append(v.Steps[n-1].Flags, label)
				continue
			}
		}
		v.Unplaced = append(v.Unplaced, label)
	}
	return v
}

// sessionView loads the tool set and builds the view; nil for chat records. current says
// msgs is the record's current revision (not a proposal), so stale marks apply.
func (s *Server) sessionView(ctx context.Context, rec *curation.Record, msgs []curation.Message, sigs []curation.Signal, current bool) *SessionView {
	if rec.ToolSet == "" && !curation.IsSession(msgs) {
		return nil
	}
	var ts *curation.ToolSet
	if rec.ToolSet != "" {
		ts, _ = s.Store.ToolSet(ctx, rec.ToolSet)
	}
	stale := 0
	if current {
		stale = s.staleStep(ctx, rec)
	}
	v := BuildSessionView(msgs, ts, sigs, stale)
	return &v
}

// staleMarker is written into the reason of an argument-edit revision; while that revision
// is current, the edited step's result and every later step may no longer match what the
// tools would return.
const staleMarker = "(results from step %d on may differ)"

var staleRef = regexp.MustCompile(`\(results from step (\d+) on may differ\)`)

// staleStep is the first step whose results may no longer match (0 when none).
func (s *Server) staleStep(ctx context.Context, rec *curation.Record) int {
	revs, err := s.Store.Revisions(ctx, rec.ID)
	if err != nil || len(revs) == 0 {
		return 0
	}
	if m := staleRef.FindStringSubmatch(revs[len(revs)-1].Reason); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}

// stepIndex returns the message index of assistant turn n (1-based), or -1.
func stepIndex(msgs []curation.Message, n int) int {
	step := 0
	for i, m := range msgs {
		if m.Role == "assistant" {
			step++
			if step == n {
				return i
			}
		}
	}
	return -1
}

func copyMessages(msgs []curation.Message) []curation.Message {
	out := make([]curation.Message, len(msgs))
	for i, m := range msgs {
		m.ToolCalls = append([]curation.ToolCall(nil), m.ToolCalls...)
		out[i] = m
	}
	return out
}

// FirstDifferentStep is the first assistant turn (1-based) where two sessions differ in the
// turn itself or its tool results, or 0 if they are the same.
func FirstDifferentStep(a, b []curation.Message) int {
	type turn struct{ msg, results string }
	turns := func(msgs []curation.Message) []turn {
		res := map[string]string{}
		for _, m := range msgs {
			if m.Role == "tool" {
				res[m.ToolCallID] = m.Content
			}
		}
		var out []turn
		for _, m := range msgs {
			if m.Role != "assistant" {
				continue
			}
			b, _ := json.Marshal(struct {
				C  string
				TC []curation.ToolCall
				T  bool
			}{m.Content, m.ToolCalls, m.Trained()})
			var r []string
			for _, c := range m.ToolCalls {
				r = append(r, res[c.ID])
			}
			out = append(out, turn{string(b), strings.Join(r, "\x00")})
		}
		return out
	}
	ta, tb := turns(a), turns(b)
	for i := 0; i < max(len(ta), len(tb)); i++ {
		if i >= len(ta) || i >= len(tb) || ta[i] != tb[i] {
			return i + 1
		}
	}
	return 0
}

// fromStep keeps steps n and later (the task stays for context).
func (v SessionView) fromStep(n int) *SessionView {
	out := v
	out.Steps = nil
	out.Editable, out.CanRegenerate = false, false
	for _, st := range v.Steps {
		if st.N >= n {
			out.Steps = append(out.Steps, st)
		}
	}
	return &out
}
