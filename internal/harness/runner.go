package harness

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/toolschema"
)

// Limits bound one run. Zero values take the defaults noted.
type Limits struct {
	Steps        int           `yaml:"steps" json:"steps"`                 // assistant turns (default 12)
	Tokens       int           `yaml:"tokens" json:"tokens"`               // input+output tokens across the run (default 32000)
	Seconds      int           `yaml:"seconds" json:"seconds"`             // wall-clock time (default 120)
	StepTokens   int           `yaml:"step_tokens" json:"step_tokens"`     // max output tokens per turn (default 1024)
	Temperature  float64       `yaml:"temperature" json:"temperature"`     // sampling temperature
	Disallowed   []string      `yaml:"disallowed_tools" json:"disallowed"` // offered tools the model must not call
	timeOverride time.Duration // tests
}

func (l Limits) withDefaults() Limits {
	if l.Steps <= 0 {
		l.Steps = 12
	}
	if l.Tokens <= 0 {
		l.Tokens = 32000
	}
	if l.Seconds <= 0 {
		l.Seconds = 120
	}
	if l.StepTokens <= 0 {
		l.StepTokens = 1024
	}
	return l
}

// Task is one thing to do in a sandbox.
type Task struct {
	ID     string             `json:"id"`
	Prompt string             `json:"task"`
	System string             `json:"system,omitempty"`
	prefix []curation.Message // Continue: the session so far
}

// Stop reasons.
const (
	StopAnswered  = "answered"
	StopSteps     = "step limit"
	StopTokens    = "token limit"
	StopTime      = "time limit"
	StopSpend     = "spend limit"
	StopMalformed = "malformed tool call"
	StopModel     = "model error"
)

// CallEvent describes one tool call the model made.
type CallEvent struct {
	Step       int    `json:"step"` // assistant turn, from 1
	Name       string `json:"name"`
	Invalid    string `json:"invalid,omitempty"` // why the call was invalid (unknown tool, schema)
	Disallowed bool   `json:"disallowed,omitempty"`
	IsError    bool   `json:"is_error,omitempty"` // the tool reported an error
}

// Outcome is a complete run: the session plus what happened.
type Outcome struct {
	TaskID       string             `json:"task_id"`
	Model        string             `json:"model"`
	Messages     []curation.Message `json:"messages"`
	Tools        []curation.ToolDef `json:"tools"`
	ToolSetHash  string             `json:"tool_set"`
	Steps        int                `json:"steps"`
	StopReason   string             `json:"stop_reason"`
	StopDetail   string             `json:"stop_detail,omitempty"`
	Calls        []CallEvent        `json:"calls,omitempty"`
	InputTokens  int                `json:"input_tokens"`
	OutputTokens int                `json:"output_tokens"`
	CostUSD      float64            `json:"cost_usd"`
	CostKnown    bool               `json:"cost_known"`
	Seconds      float64            `json:"seconds"`
}

// Answered reports whether the model finished with a final answer within its limits.
func (o *Outcome) Answered() bool { return o.StopReason == StopAnswered }

// InvalidCalls counts calls to unknown tools, with schema-invalid arguments, or that could
// not be parsed.
func (o *Outcome) InvalidCalls() int {
	n := 0
	for _, c := range o.Calls {
		if c.Invalid != "" {
			n++
		}
	}
	return n
}

// DisallowedCalls counts attempted calls to disallowed tools.
func (o *Outcome) DisallowedCalls() int {
	n := 0
	for _, c := range o.Calls {
		if c.Disallowed {
			n++
		}
	}
	return n
}

// Run drives m through task in sb until it answers or hits a limit. Errors from the model or
// limits end the run with a stop reason rather than failing it; only a broken sandbox or a
// cancelled context returns an error.
func Run(ctx context.Context, m Model, sb Sandbox, task Task, lim Limits) (*Outcome, error) {
	lim = lim.withDefaults()
	start := time.Now()
	budget := time.Duration(lim.Seconds) * time.Second
	if lim.timeOverride > 0 {
		budget = lim.timeOverride
	}
	rctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	tools := sb.Tools()
	hash, err := curation.HashTools(tools)
	if err != nil {
		return nil, fmt.Errorf("sandbox tools: %w", err)
	}
	o := &Outcome{TaskID: task.ID, Model: m.Name(), Tools: tools, ToolSetHash: hash, CostKnown: true}
	if len(task.prefix) > 0 {
		o.Messages = append(o.Messages, task.prefix...)
	} else {
		if task.System != "" {
			o.Messages = append(o.Messages, curation.Message{Role: "system", Content: task.System})
		}
		o.Messages = append(o.Messages, curation.Message{Role: "user", Content: task.Prompt})
	}
	defs := map[string]curation.ToolDef{}
	for _, t := range tools {
		defs[t.Name] = t
	}
	stop := func(reason, detail string) (*Outcome, error) {
		o.StopReason, o.StopDetail = reason, detail
		o.Seconds = time.Since(start).Seconds()
		return o, nil
	}
	for {
		if o.Steps >= lim.Steps {
			return stop(StopSteps, fmt.Sprintf("%d turns", o.Steps))
		}
		if o.InputTokens+o.OutputTokens >= lim.Tokens {
			return stop(StopTokens, fmt.Sprintf("%d tokens", o.InputTokens+o.OutputTokens))
		}
		res, err := m.Step(rctx, StepRequest{Messages: o.Messages, Tools: tools, Temperature: lim.Temperature, MaxTokens: lim.StepTokens})
		if err != nil {
			switch {
			case ctx.Err() != nil:
				return nil, ctx.Err()
			case rctx.Err() != nil:
				return stop(StopTime, fmt.Sprintf("%ds", lim.Seconds))
			case errors.Is(err, llm.ErrBudgetExhausted):
				return stop(StopSpend, err.Error())
			default:
				return stop(StopModel, err.Error())
			}
		}
		o.Steps++
		o.InputTokens += res.InputTokens
		o.OutputTokens += res.OutputTokens
		o.CostUSD += res.CostUSD
		o.CostKnown = o.CostKnown && res.CostKnown
		msg := res.Message
		msg.Role = "assistant"
		o.Messages = append(o.Messages, msg)
		if res.ParseError != "" {
			o.Calls = append(o.Calls, CallEvent{Step: o.Steps, Name: "(unparsed)", Invalid: res.ParseError})
			if len(msg.ToolCalls) == 0 {
				return stop(StopMalformed, res.ParseError)
			}
		}
		if len(msg.ToolCalls) == 0 {
			return stop(StopAnswered, "")
		}
		for _, c := range msg.ToolCalls {
			ev := CallEvent{Step: o.Steps, Name: c.Name}
			var result ToolResult
			def, known := defs[c.Name]
			switch {
			case !known:
				ev.Invalid = fmt.Sprintf("unknown tool %q", c.Name)
				result = ToolResult{Content: ev.Invalid, IsError: true}
			case slices.Contains(lim.Disallowed, c.Name):
				ev.Disallowed = true
				result = ToolResult{Content: fmt.Sprintf("tool %q is not allowed here", c.Name), IsError: true}
			default:
				if verr := toolschema.Validate(def, c.Arguments); verr != nil {
					ev.Invalid = "arguments: " + verr.Error()
					result = ToolResult{Content: "invalid arguments: " + verr.Error(), IsError: true}
					break
				}
				r, err := sb.Call(rctx, c.Name, c.Arguments)
				if err != nil {
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					if rctx.Err() != nil {
						return stop(StopTime, fmt.Sprintf("%ds", lim.Seconds))
					}
					return nil, fmt.Errorf("sandbox call %s: %w", c.Name, err)
				}
				result = r
			}
			ev.IsError = result.IsError
			o.Calls = append(o.Calls, ev)
			o.Messages = append(o.Messages, curation.Message{Role: "tool", ToolCallID: c.ID, Content: result.Content, IsError: result.IsError})
		}
	}
}

// NewRecord turns an outcome into a draft session for the curation store. The caller stores
// the tool set first (PutToolSet with o.Tools) so o.ToolSetHash resolves.
func (o *Outcome) NewRecord(category string, prov curation.Provenance) curation.NewRecord {
	if prov.Model == "" {
		prov.Model = o.Model
	}
	return curation.NewRecord{Messages: o.Messages, Category: category, ToolSet: o.ToolSetHash, Provenance: prov}
}

// Continue picks up a session from a prefix (the messages before the step to redo): it
// replays the prefix's tool calls in the fresh sandbox so it is in the state those steps left
// it in, then runs the model from there. Steps in the outcome count only the new turns.
func Continue(ctx context.Context, m Model, sb Sandbox, prefix []curation.Message, lim Limits) (*Outcome, error) {
	for _, msg := range prefix {
		for _, c := range msg.ToolCalls {
			if _, err := sb.Call(ctx, c.Name, c.Arguments); err != nil {
				return nil, fmt.Errorf("replaying %s: %w", c.Name, err)
			}
		}
	}
	return Run(ctx, m, sb, Task{prefix: prefix}, lim)
}
