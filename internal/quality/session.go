package quality

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/toolschema"
)

// Session rule defaults.
const (
	DefaultMaxSteps   = 20
	DefaultMaxRepeats = 3
)

// fabricatedMarkup is tool-result markup an assistant turn should never write itself: when it
// does, the model is inventing a tool's output instead of calling the tool. This is a
// heuristic; it catches the common template markers, not paraphrased results.
var fabricatedMarkup = regexp.MustCompile(`(?i)<tool_response>|</tool_response>|<\|tool\|>|<\|ipython\|>|"tool_call_id"\s*:|(?m)^\s*(?:observation|tool result|function result)\s*:`)

// CheckRecord runs the chat rules and, for sessions, the session rules against the
// record's pinned tool set.
func CheckRecord(ctx context.Context, s *curation.Store, r *curation.Record, rules Rules) ([]RuleFinding, error) {
	out, err := CheckRules(r, rules)
	if err != nil {
		return out, err
	}
	for _, check := range rules.Checks {
		fs, err := check(ctx, s, r)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", r.ID, err)
		}
		out = append(out, fs...)
	}
	if !curation.IsSession(r.Messages) && r.ToolSet == "" {
		return out, nil
	}
	var ts *curation.ToolSet
	if r.ToolSet != "" {
		if ts, err = s.ToolSet(ctx, r.ToolSet); err != nil && !errors.Is(err, curation.ErrNotFound) {
			return nil, err
		}
	}
	return append(out, CheckSession(r.Messages, ts, rules)...), nil
}

// CheckSession applies the session rules. A nil tool set means the session wasn't pinned to
// tool definitions, which is itself a finding.
func CheckSession(msgs []curation.Message, ts *curation.ToolSet, rules Rules) []RuleFinding {
	maxSteps, maxRepeats := rules.MaxSteps, rules.MaxRepeatedCalls
	if maxSteps <= 0 {
		maxSteps = DefaultMaxSteps
	}
	if maxRepeats <= 0 {
		maxRepeats = DefaultMaxRepeats
	}
	var out []RuleFinding
	add := func(rule, format string, a ...any) { out = append(out, RuleFinding{rule, fmt.Sprintf(format, a...)}) }
	if ts == nil {
		add("missing_tool_set", "session has tool calls but no pinned tool definitions")
	}
	answered := map[string]bool{}
	for _, m := range msgs {
		if m.Role == "tool" {
			answered[m.ToolCallID] = true
		}
	}
	// A final call to a terminal tool needs no result.
	if n := len(msgs); n > 0 && msgs[n-1].Role == "assistant" {
		for _, c := range msgs[n-1].ToolCalls {
			if slices.Contains(rules.TerminalTools, c.Name) {
				answered[c.ID] = true
			}
		}
	}
	step := 0
	answeredAt := 0 // step of a final answer (assistant text without calls) with no user turn since
	repeats := map[string]int{}
	reportedLoop := map[string]bool{}
	reportedUnknown := map[string]bool{}
	for _, m := range msgs {
		switch m.Role {
		case "user":
			answeredAt = 0
			continue
		case "assistant":
		default:
			continue
		}
		step++
		if fabricatedMarkup.MatchString(m.Content) {
			add("fabricated_result", "step %d writes tool-result markup itself instead of calling a tool", step)
		}
		if len(m.ToolCalls) == 0 {
			answeredAt = step
			continue
		}
		if answeredAt > 0 {
			add("call_after_answer", "step %d calls %s after the answer at step %d", step, m.ToolCalls[0].Name, answeredAt)
			answeredAt = 0
		}
		for _, c := range m.ToolCalls {
			if !answered[c.ID] {
				add("unanswered_call", "step %d: call %s (%s) has no result", step, c.ID, c.Name)
			}
			key := c.Name + " " + string(c.Arguments)
			repeats[key]++
			if repeats[key] > maxRepeats && !reportedLoop[key] {
				reportedLoop[key] = true
				add("loop", "step %d: %s called %d times with the same arguments %s (limit %d)", step, c.Name, repeats[key], truncateRule(string(c.Arguments)), maxRepeats)
			}
			if ts == nil {
				continue
			}
			def, ok := ts.Tool(c.Name)
			if !ok {
				if !reportedUnknown[c.Name] {
					reportedUnknown[c.Name] = true
					add("unknown_tool", "step %d calls %s, which is not in the session's tool set", step, c.Name)
				}
				continue
			}
			if err := toolschema.Validate(def, c.Arguments); err != nil {
				add("invalid_arguments", "step %d: %s: %v", step, c.Name, err)
			}
		}
	}
	if step > maxSteps {
		add("step_limit", "%d assistant turns, limit %d", step, maxSteps)
	}
	return out
}

func truncateRule(s string) string {
	if len(s) > 80 {
		return s[:80] + "…"
	}
	return strings.TrimSpace(s)
}
