package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/harness/parse"
	"t10-finetune/internal/httpx"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/providers/river"
)

// StepRequest is the session so far and the tools on offer.
type StepRequest struct {
	Messages    []curation.Message
	Tools       []curation.ToolDef
	Temperature float64
	MaxTokens   int
}

// StepResult is one assistant turn.
type StepResult struct {
	// Message is the assistant turn: text and/or tool calls.
	Message curation.Message
	// Raw is the model's text as written, when the model returns text (River).
	Raw string
	// ParseError is set when the model wrote a tool call that could not be read. Message
	// then holds the raw text and no calls; the runner records an invalid call.
	ParseError   string
	InputTokens  int
	OutputTokens int
	CostUSD      float64
	// CostKnown is false when the model has no price (River sampling).
	CostKnown bool
}

// Model takes agent steps.
type Model interface {
	Name() string
	Step(ctx context.Context, req StepRequest) (StepResult, error)
}

// OpenAIModel calls an OpenAI-compatible chat endpoint with native tool calling.
type OpenAIModel struct {
	ModelName string
	HTTP      *httpx.Client
	Pricing   llm.Pricing
	Budget    *llm.Budget
}

// Name implements Model.
func (m *OpenAIModel) Name() string { return m.ModelName }

// Step implements Model.
func (m *OpenAIModel) Step(ctx context.Context, req StepRequest) (StepResult, error) {
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 1024
	}
	body := map[string]any{"model": m.ModelName, "messages": curation.OpenAIMessages(req.Messages), "temperature": req.Temperature, "max_tokens": maxTokens}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, len(req.Tools))
		for i, t := range req.Tools {
			tools[i] = t.OpenAI()
		}
		body["tools"] = tools
	}
	prompt, _ := json.Marshal(body)
	est := m.Pricing.Cost(llm.EstimateTokens(string(prompt)), maxTokens)
	if m.Budget != nil {
		if err := m.Budget.Reserve(est); err != nil {
			return StepResult{}, err
		}
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content   *string `json:"content"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := m.HTTP.Do(ctx, "POST", "/chat/completions", body, &out, httpx.Opts{}); err != nil {
		if m.Budget != nil {
			m.Budget.Settle(est, 0)
		}
		return StepResult{}, err
	}
	cost := m.Pricing.Cost(out.Usage.PromptTokens, out.Usage.CompletionTokens)
	if m.Budget != nil {
		m.Budget.Settle(est, cost)
	}
	if len(out.Choices) == 0 {
		return StepResult{}, errors.New("model returned no choices")
	}
	msg := out.Choices[0].Message
	res := StepResult{InputTokens: out.Usage.PromptTokens, OutputTokens: out.Usage.CompletionTokens, CostUSD: cost, CostKnown: true}
	res.Message = curation.Message{Role: "assistant"}
	if msg.Content != nil {
		res.Message.Content = *msg.Content
	}
	for _, c := range msg.ToolCalls {
		args := json.RawMessage(strings.TrimSpace(c.Function.Arguments))
		var obj map[string]any
		if json.Unmarshal(args, &obj) != nil || obj == nil {
			// Keep what the model wrote; the runner records it as an invalid call.
			res.ParseError = fmt.Sprintf("tool call %s: arguments are not a JSON object: %s", c.Function.Name, truncate(c.Function.Arguments, 120))
			raw, _ := json.Marshal(c.Function.Arguments)
			args = json.RawMessage(`{"_unparsed":` + string(raw) + `}`)
		} else {
			var b bytes.Buffer
			json.Compact(&b, args)
			args = b.Bytes()
		}
		res.Message.ToolCalls = append(res.Message.ToolCalls, curation.ToolCall{ID: c.ID, Name: c.Function.Name, Arguments: args})
	}
	return res, nil
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// ChatSampler samples raw completions for agent-step prompts (River's Sampler).
type ChatSampler interface {
	ChatTexts(ctx context.Context, reqs []river.ChatRequest, temperature float64, maxTokens int) ([]string, error)
}

// RiverModel samples a River base model or checkpoint and parses tool calls from its text
// with the base model's tool-call parser.
type RiverModel struct {
	Label     string
	BaseModel string
	Sampler   ChatSampler
	// Pricing is optional: River publishes no sampling price, so cost is unknown without it.
	Pricing llm.Pricing
	Budget  *llm.Budget
	parser  parse.Parser
}

// NewRiverModel checks that the base model has a tool-call parser.
func NewRiverModel(label, baseModel string, s ChatSampler) (*RiverModel, error) {
	p, err := parse.For(baseModel)
	if err != nil {
		return nil, fmt.Errorf("%w; rollouts need one (see internal/harness/parse)", err)
	}
	return &RiverModel{Label: label, BaseModel: baseModel, Sampler: s, parser: p}, nil
}

// Name implements Model.
func (m *RiverModel) Name() string { return m.Label }

// Step implements Model.
func (m *RiverModel) Step(ctx context.Context, req StepRequest) (StepResult, error) {
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 1024
	}
	tools := make([]map[string]any, len(req.Tools))
	for i, t := range req.Tools {
		tools[i] = t.OpenAI()
	}
	prompt, _ := json.Marshal(req.Messages)
	in := llm.EstimateTokens(string(prompt))
	priced := m.Pricing.InputPerM > 0 || m.Pricing.OutputPerM > 0
	est := m.Pricing.Cost(in, maxTokens)
	if m.Budget != nil && priced {
		if err := m.Budget.Reserve(est); err != nil {
			return StepResult{}, err
		}
	}
	texts, err := m.Sampler.ChatTexts(ctx, []river.ChatRequest{{Messages: req.Messages, Tools: tools}}, req.Temperature, maxTokens)
	if err != nil {
		if m.Budget != nil && priced {
			m.Budget.Settle(est, 0)
		}
		return StepResult{}, err
	}
	raw := texts[0]
	out := llm.EstimateTokens(raw)
	res := StepResult{Raw: raw, InputTokens: in, OutputTokens: out, CostKnown: priced, CostUSD: m.Pricing.Cost(in, out)}
	if m.Budget != nil && priced {
		m.Budget.Settle(est, res.CostUSD)
	}
	content, calls, err := m.parser.Parse(raw)
	if err != nil {
		res.ParseError = err.Error()
		res.Message = curation.Message{Role: "assistant", Content: raw}
		return res, nil
	}
	res.Message = curation.Message{Role: "assistant", Content: content, ToolCalls: calls}
	return res, nil
}

// Scripted is a fake model that replays assistant turns in order, for tests and dry runs.
// With Loop set, it repeats the last turn forever.
type Scripted struct {
	Label string
	Turns []curation.Message
	Loop  bool
	Calls int
}

// Name implements Model.
func (m *Scripted) Name() string {
	if m.Label == "" {
		return "scripted"
	}
	return m.Label
}

// Step implements Model.
func (m *Scripted) Step(_ context.Context, req StepRequest) (StepResult, error) {
	i := m.Calls
	m.Calls++
	if i >= len(m.Turns) {
		if !m.Loop || len(m.Turns) == 0 {
			return StepResult{Message: curation.Message{Role: "assistant", Content: "Done."}, CostKnown: true}, nil
		}
		i = len(m.Turns) - 1
	}
	t := m.Turns[i]
	t.Role = "assistant"
	// Give each call a fresh id so repeated turns stay valid sessions.
	calls := make([]curation.ToolCall, len(t.ToolCalls))
	for j, c := range t.ToolCalls {
		c.ID = fmt.Sprintf("call_%d_%d", m.Calls, j+1)
		calls[j] = c
	}
	t.ToolCalls = calls
	return StepResult{Message: t, CostKnown: true}, nil
}

// DryRun is an offline agent model: it lists what it can see with the first tool that needs
// no arguments, then answers. It exists so `--fake` exercises the whole loop at no cost.
type DryRun struct{}

// Name implements Model.
func (DryRun) Name() string { return "dry-run" }

// Step implements Model.
func (DryRun) Step(_ context.Context, req StepRequest) (StepResult, error) {
	called := false
	for _, m := range req.Messages {
		called = called || len(m.ToolCalls) > 0
	}
	if !called {
		for _, t := range req.Tools {
			var schema struct {
				Required []string `json:"required"`
			}
			json.Unmarshal(t.InputSchema, &schema)
			if len(schema.Required) == 0 {
				return StepResult{CostKnown: true, Message: curation.Message{Role: "assistant", Content: "(dry-run) Looking around first.",
					ToolCalls: []curation.ToolCall{{ID: fmt.Sprintf("dry_%d", len(req.Messages)), Name: t.Name, Arguments: json.RawMessage(`{}`)}}}}, nil
			}
		}
	}
	return StepResult{CostKnown: true, Message: curation.Message{Role: "assistant", Content: "(dry-run) This is where a real model would finish the task."}}, nil
}
