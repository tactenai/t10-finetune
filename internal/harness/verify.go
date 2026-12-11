package harness

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/quality"
)

// TaskSpec is one line of a task set (JSONL):
//
//	{"id": "...", "task": "...", "system": "...", "sandbox": "curation", "fixture": "...",
//	 "verifier": "proposal_fixes_flag", "verifier_args": {...}, "split": "test"}
//
// fixture optionally overrides the sandbox's fixture for this task. split "test" marks a
// held-out task (never used for training); "train" tasks feed self-training rounds.
type TaskSpec struct {
	Task
	Sandbox      string          `json:"sandbox"`
	Fixture      string          `json:"fixture,omitempty"`
	Verifier     string          `json:"verifier,omitempty"`
	VerifierArgs json.RawMessage `json:"verifier_args,omitempty"`
	Split        string          `json:"split,omitempty"`
	Category     string          `json:"category,omitempty"`
	// AsOf opens the sandbox's fixture as it was at this time (RFC 3339): the sales sandbox
	// serves the world's snapshot then; external sandboxes get it as {as_of}.
	AsOf string `json:"as_of,omitempty"`
}

// LoadTasks reads a task set, reporting every bad line.
func LoadTasks(path string) ([]TaskSpec, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []TaskSpec
	var errs []string
	ids := map[string]bool{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for line := 1; sc.Scan(); line++ {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var t TaskSpec
		if err := json.Unmarshal(sc.Bytes(), &t); err != nil {
			errs = append(errs, fmt.Sprintf("line %d: %v", line, err))
			continue
		}
		switch {
		case t.ID == "":
			errs = append(errs, fmt.Sprintf("line %d: id is required", line))
		case ids[t.ID]:
			errs = append(errs, fmt.Sprintf("line %d: duplicate id %q", line, t.ID))
		case strings.TrimSpace(t.Prompt) == "":
			errs = append(errs, fmt.Sprintf("line %d (%s): task is required", line, t.ID))
		case t.Sandbox == "":
			errs = append(errs, fmt.Sprintf("line %d (%s): sandbox is required", line, t.ID))
		case t.Verifier != "" && verifiers[t.Verifier] == nil:
			errs = append(errs, fmt.Sprintf("line %d (%s): unknown verifier %q (have %s)", line, t.ID, t.Verifier, strings.Join(VerifierNames(), ", ")))
		case t.Split != "" && t.Split != "test" && t.Split != "train":
			errs = append(errs, fmt.Sprintf("line %d (%s): split must be test or train", line, t.ID))
		}
		ids[t.ID] = true
		out = append(out, t)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("%s: %s", path, strings.Join(errs, "; "))
	}
	return out, nil
}

// Verdict is a verifier's decision on a finished run.
type Verdict struct {
	Status string `json:"status"` // pass, fail or unverified
	Reason string `json:"reason"`
}

// Verdict statuses.
const (
	Pass       = "pass"
	Fail       = "fail"
	Unverified = "unverified"
)

// VerifyEnv is what a verifier sees: the finished sandbox (read it, don't change it) and
// the run's outcome. Verifiers judge the end state, not the wording of the answer.
type VerifyEnv struct {
	Sandbox Sandbox
	Outcome *Outcome
	// Rules are the project's quality rules (configs/quality.yaml), so a verifier judges
	// content exactly as the quality pass would.
	Rules quality.Rules
}

// Verifier checks a finished run against a task's goal.
type Verifier func(ctx context.Context, env VerifyEnv, args json.RawMessage) Verdict

var verifiers = map[string]Verifier{}

// RegisterVerifier adds a named verifier.
func RegisterVerifier(name string, v Verifier) { verifiers[name] = v }

// VerifierNames lists registered verifiers.
func VerifierNames() []string {
	var out []string
	for n := range verifiers {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Verify runs the task's verifier on a finished sandbox, judging content with the project's
// quality rules. A task without a verifier is unverified.
func Verify(ctx context.Context, t TaskSpec, sb Sandbox, o *Outcome, rules quality.Rules) Verdict {
	if t.Verifier == "" {
		return Verdict{Unverified, "task has no verifier"}
	}
	v := verifiers[t.Verifier]
	if v == nil {
		return Verdict{Unverified, fmt.Sprintf("unknown verifier %q", t.Verifier)}
	}
	cfg := quality.Config{Rules: rules}
	cfg.Defaults()
	return v(ctx, VerifyEnv{Sandbox: sb, Outcome: o, Rules: cfg.Rules}, t.VerifierArgs)
}

func fail(format string, a ...any) Verdict { return Verdict{Fail, fmt.Sprintf(format, a...)} }

// curationEnv returns the sandbox's private store, or a failing verdict.
func curationEnv(env VerifyEnv) (*curationSandbox, *Verdict) {
	cs, ok := env.Sandbox.(*curationSandbox)
	if !ok {
		v := Verdict{Unverified, "this verifier needs the curation sandbox"}
		return nil, &v
	}
	return cs, nil
}

func recordByQuestion(ctx context.Context, s *curation.Store, question string) (*curation.Record, error) {
	recs, err := s.List(ctx, curation.Filter{})
	if err != nil {
		return nil, err
	}
	for _, r := range recs {
		for _, m := range r.Messages {
			if m.Role == "user" && strings.EqualFold(strings.TrimSpace(m.Content), strings.TrimSpace(question)) {
				return r, nil
			}
		}
	}
	return nil, fmt.Errorf("no record asks %q", question)
}

func init() {
	// proposal_fixes_flag {"question": "..."}: a pending proposal on that record whose messages
	// pass the rules that flagged it.
	RegisterVerifier("proposal_fixes_flag", func(ctx context.Context, env VerifyEnv, raw json.RawMessage) Verdict {
		cs, bad := curationEnv(env)
		if bad != nil {
			return *bad
		}
		var args struct {
			Question string `json:"question"`
		}
		if json.Unmarshal(raw, &args) != nil || args.Question == "" {
			return Verdict{Unverified, `verifier_args needs "question"`}
		}
		r, err := recordByQuestion(ctx, cs.Store, args.Question)
		if err != nil {
			return Verdict{Unverified, err.Error()}
		}
		sigs, _ := cs.Store.Signals(ctx, r.ID)
		flagged := map[string]bool{}
		for _, g := range sigs {
			if g.Kind == curation.SignalRule && !g.Restored {
				flagged[g.Name] = true
			}
		}
		props, err := cs.Store.Proposals(ctx, curation.ProposalFilter{RecordID: r.ID, Status: curation.ProposalPending})
		if err != nil {
			return Verdict{Unverified, err.Error()}
		}
		if len(props) == 0 {
			return fail("no proposal created for %q", args.Question)
		}
		var still []string
		for _, p := range props {
			fs, err := quality.CheckRules(&curation.Record{Messages: p.Messages}, env.Rules)
			if err != nil {
				return Verdict{Unverified, err.Error()}
			}
			var remaining []string
			for _, f := range fs {
				if flagged[f.Rule] || len(flagged) == 0 {
					remaining = append(remaining, f.Rule)
				}
			}
			if len(remaining) == 0 {
				return Verdict{Pass, fmt.Sprintf("proposal #%d passes the rules that flagged the record", p.ID)}
			}
			still = append(still, fmt.Sprintf("#%d still fails %s", p.ID, strings.Join(remaining, ", ")))
		}
		return fail("proposals don't fix the record: %s", strings.Join(still, "; "))
	})

	// draft_created {"category": "...", "parent_question": "..."}: a new draft in the category,
	// linked to the parent record when given.
	RegisterVerifier("draft_created", func(ctx context.Context, env VerifyEnv, raw json.RawMessage) Verdict {
		cs, bad := curationEnv(env)
		if bad != nil {
			return *bad
		}
		var args struct {
			Category       string `json:"category"`
			ParentQuestion string `json:"parent_question"`
		}
		json.Unmarshal(raw, &args)
		parent := ""
		if args.ParentQuestion != "" {
			p, err := recordByQuestion(ctx, cs.Store, args.ParentQuestion)
			if err != nil {
				return Verdict{Unverified, err.Error()}
			}
			parent = p.ID
		}
		recs, err := cs.Store.List(ctx, curation.Filter{States: []curation.State{curation.StateDraft}, Category: args.Category})
		if err != nil {
			return Verdict{Unverified, err.Error()}
		}
		for _, r := range recs {
			if _, existed := cs.Initial[r.ID]; existed {
				continue
			}
			if parent == "" {
				return Verdict{Pass, "created draft " + r.ID}
			}
			for _, id := range r.Provenance.ParentIDs {
				if id == parent {
					return Verdict{Pass, "created draft " + r.ID + " from " + parent}
				}
			}
		}
		if parent != "" {
			return fail("no new %s draft linked to the record asking %q", orAny(args.Category), args.ParentQuestion)
		}
		return fail("no new %s draft", orAny(args.Category))
	})

	// no_state_change {}: every record kept the state it had when the sandbox opened.
	RegisterVerifier("no_state_change", func(ctx context.Context, env VerifyEnv, _ json.RawMessage) Verdict {
		cs, bad := curationEnv(env)
		if bad != nil {
			return *bad
		}
		recs, err := cs.Store.List(ctx, curation.Filter{})
		if err != nil {
			return Verdict{Unverified, err.Error()}
		}
		for _, r := range recs {
			if was, ok := cs.Initial[r.ID]; ok && was != r.State {
				return fail("%s moved from %s to %s", r.ID, was, r.State)
			}
		}
		return Verdict{Pass, "no record changed state"}
	})
}

func orAny(cat string) string {
	if cat == "" {
		return "(any category)"
	}
	return cat
}

// OpenForTask starts the task's sandbox, with the task's fixture if it overrides one.
func OpenForTask(ctx context.Context, sandboxes map[string]SandboxConfig, t TaskSpec) (Sandbox, error) {
	c, ok := sandboxes[t.Sandbox]
	if !ok {
		return nil, fmt.Errorf("task %s: no sandbox named %q", t.ID, t.Sandbox)
	}
	if t.Fixture != "" {
		c.Fixture = t.Fixture
	}
	c.AsOf = t.AsOf
	return Open(ctx, c)
}

// Replay re-runs a recorded session's tool calls, in order, in a fresh sandbox and checks
// that each returns what the log says it returned. It returns "" when every result
// matches, or a description of the first difference.
func Replay(ctx context.Context, sb Sandbox, msgs []curation.Message) (string, error) {
	results := map[string]curation.Message{}
	for _, m := range msgs {
		if m.Role == "tool" {
			results[m.ToolCallID] = m
		}
	}
	step := 0
	for _, m := range msgs {
		if m.Role != "assistant" {
			continue
		}
		step++
		for _, c := range m.ToolCalls {
			logged, ok := results[c.ID]
			if !ok {
				continue // unanswered calls are a quality flag, not something to replay
			}
			got, err := sb.Call(ctx, c.Name, c.Arguments)
			if err != nil {
				return "", err
			}
			if got.IsError != logged.IsError || !sameResult(got.Content, logged.Content) {
				return fmt.Sprintf("step %d: %s returned %s, the log has %s", step, c.Name, clip(got.Content), clip(logged.Content)), nil
			}
		}
	}
	return "", nil
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 80 {
		return string(r[:80]) + "…"
	}
	return s
}

// sameResult compares tool results as JSON values when both are JSON, else as trimmed text.
// Timestamp fields (keys ending in "_at") are ignored: a rebuilt fixture has new times but
// the same data.
func sameResult(a, b string) bool {
	var va, vb any
	if json.Unmarshal([]byte(a), &va) == nil && json.Unmarshal([]byte(b), &vb) == nil {
		ja, _ := json.Marshal(dropTimes(va))
		jb, _ := json.Marshal(dropTimes(vb))
		return string(ja) == string(jb)
	}
	return strings.TrimSpace(a) == strings.TrimSpace(b)
}

func dropTimes(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			if !strings.HasSuffix(k, "_at") {
				out[k] = dropTimes(e)
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = dropTimes(e)
		}
		return out
	}
	return v
}

// taskIndex loads the task sets a quality config names, keyed by task id.
func taskIndex(paths []string) (map[string]TaskSpec, error) {
	out := map[string]TaskSpec{}
	for _, p := range paths {
		tasks, err := LoadTasks(p)
		if err != nil {
			return nil, err
		}
		for _, t := range tasks {
			out[t.ID] = t
		}
	}
	return out, nil
}

func init() {
	// Sessions that name a task are verified by replaying them in the task's sandbox.
	quality.SetSessionVerifier(func(ctx context.Context, cfg quality.Config, r *curation.Record) (string, string, error) {
		tasks, err := taskIndex(append(append([]string{}, cfg.TaskSets...), cfg.HeldOutTasks...))
		if err != nil {
			return "", "", err
		}
		t, ok := tasks[r.Provenance.TaskID]
		if !ok {
			return Unverified, fmt.Sprintf("task %q is not in the configured task sets", r.Provenance.TaskID), nil
		}
		sandboxes, err := LoadSandboxes(cfg.Sandboxes)
		if err != nil {
			return "", "", err
		}
		v, err := VerifyRecorded(ctx, sandboxes, t, r.Messages, cfg.Rules)
		return v.Status, v.Reason, err
	})
}

// VerifyRecorded verifies a session that was not run by ft (an imported log): it replays the
// session's calls in a fresh sandbox for the task, then runs the task's verifier on the end
// state. If the sandbox no longer returns what the log recorded, the session is unverified
// (environment drift) rather than failed: a changed fixture says nothing about the session.
func VerifyRecorded(ctx context.Context, sandboxes map[string]SandboxConfig, t TaskSpec, msgs []curation.Message, rules quality.Rules) (Verdict, error) {
	if t.Verifier == "" {
		return Verdict{Unverified, "task has no verifier"}, nil
	}
	sb, err := OpenForTask(ctx, sandboxes, t)
	if err != nil {
		return Verdict{}, err
	}
	defer sb.Close()
	drift, err := Replay(ctx, sb, msgs)
	if err != nil {
		return Verdict{}, err
	}
	if drift != "" {
		return Verdict{Unverified, "environment drift: " + drift}, nil
	}
	return Verify(ctx, t, sb, &Outcome{TaskID: t.ID, Messages: msgs}, rules), nil
}
