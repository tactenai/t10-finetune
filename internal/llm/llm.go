package llm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"text/template"
)

// Message is one chat turn sent to a model.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Request is a single completion request.
type Request struct {
	Messages    []Message
	Temperature float64
	MaxTokens   int
}

// Response is a model's reply with its token usage.
type Response struct {
	Text         string
	InputTokens  int
	OutputTokens int
}

// Model is anything that completes chat requests: a real API or a fake.
type Model interface {
	Name() string
	Complete(ctx context.Context, req Request) (Response, error)
}

// Pricing is the cost of a model in USD per million tokens.
type Pricing struct {
	InputPerM  float64 `yaml:"input_per_m" json:"input_per_m"`
	OutputPerM float64 `yaml:"output_per_m" json:"output_per_m"`
}

// Cost returns the USD cost of the given token counts.
func (p Pricing) Cost(in, out int) float64 {
	return float64(in)/1e6*p.InputPerM + float64(out)/1e6*p.OutputPerM
}

// Prompt is a versioned prompt template. Its Ref ("id@version") is stored with every result
// so outputs can be traced to the exact prompt that produced them.
type Prompt struct {
	ID       string
	Version  int
	System   string // text/template
	User     string // text/template
	compiled struct {
		once      sync.Once
		sys, user *template.Template
		err       error
	}
}

// Ref returns "id@vN".
func (p *Prompt) Ref() string { return fmt.Sprintf("%s@v%d", p.ID, p.Version) }

// Render fills the templates with data.
func (p *Prompt) Render(data any) ([]Message, error) {
	p.compiled.once.Do(func() {
		p.compiled.sys, p.compiled.err = template.New("sys").Option("missingkey=error").Parse(p.System)
		if p.compiled.err == nil {
			p.compiled.user, p.compiled.err = template.New("user").Option("missingkey=error").Parse(p.User)
		}
	})
	if p.compiled.err != nil {
		return nil, fmt.Errorf("prompt %s: %w", p.Ref(), p.compiled.err)
	}
	var msgs []Message
	for _, part := range []struct {
		role string
		t    *template.Template
		src  string
	}{{"system", p.compiled.sys, p.System}, {"user", p.compiled.user, p.User}} {
		if strings.TrimSpace(part.src) == "" {
			continue
		}
		var b bytes.Buffer
		if err := part.t.Execute(&b, data); err != nil {
			return nil, fmt.Errorf("prompt %s: %w", p.Ref(), err)
		}
		msgs = append(msgs, Message{Role: part.role, Content: b.String()})
	}
	return msgs, nil
}

// ErrBudgetExhausted means a call would exceed the job's spend limit. Callers stop and
// keep what they produced so far.
var ErrBudgetExhausted = errors.New("spend limit reached")

// Budget is a spend limit shared by all calls in one job. A zero limit means unlimited.
type Budget struct {
	mu       sync.Mutex
	LimitUSD float64
	spent    float64
}

// Spent returns the USD spent so far.
func (b *Budget) Spent() float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.spent
}

func (b *Budget) reserve(est float64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.LimitUSD > 0 && b.spent+est > b.LimitUSD {
		return fmt.Errorf("%w: spent $%.4f of $%.2f", ErrBudgetExhausted, b.spent, b.LimitUSD)
	}
	b.spent += est
	return nil
}

func (b *Budget) settle(est, actual float64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.spent += actual - est
}

// Reserve sets aside a call's worst-case cost before it is made; it returns
// ErrBudgetExhausted (and reserves nothing) when that would pass the limit.
func (b *Budget) Reserve(est float64) error { return b.reserve(est) }

// Settle replaces a reservation with the call's actual cost (0 if it failed).
func (b *Budget) Settle(est, actual float64) { b.settle(est, actual) }

// Result is a completed call with everything provenance needs.
type Result struct {
	Text          string
	Model         string
	PromptVersion string
	CostUSD       float64
}

// CallRecorder receives every completed call (e.g. to log it in the curation store).
type CallRecorder func(purpose string, r Result)

// Client runs prompts against one model with cost tracking and a spend limit.
type Client struct {
	Model       Model
	Pricing     Pricing
	Budget      *Budget
	Temperature float64
	MaxTokens   int
	Record      CallRecorder
}

// EstimateTokens approximates the token count of text (about 4 characters per token).
func EstimateTokens(s string) int { return int(math.Ceil(float64(len(s)) / 4)) }

// EstimateCallCost is the worst-case cost of one call: the prompt plus MaxTokens of output.
func (c *Client) EstimateCallCost(msgs []Message) float64 {
	in := 0
	for _, m := range msgs {
		in += EstimateTokens(m.Content)
	}
	return c.Pricing.Cost(in, c.maxTokens())
}

// EstimateJob is the worst-case cost of n calls with prompts of about promptChars characters.
func (c *Client) EstimateJob(n, promptChars int) float64 {
	return float64(n) * c.Pricing.Cost(EstimateTokens(strings.Repeat("x", promptChars)), c.maxTokens())
}

func (c *Client) maxTokens() int {
	if c.MaxTokens > 0 {
		return c.MaxTokens
	}
	return 1024
}

// Run renders prompt with data and calls the model. It returns ErrBudgetExhausted (and
// makes no call) when the worst-case cost would exceed the budget.
func (c *Client) Run(ctx context.Context, purpose string, prompt *Prompt, data any) (Result, error) {
	msgs, err := prompt.Render(data)
	if err != nil {
		return Result{}, err
	}
	return c.RunMessages(ctx, purpose, prompt.Ref(), msgs)
}

// RunMessages calls the model with pre-built messages.
func (c *Client) RunMessages(ctx context.Context, purpose, promptRef string, msgs []Message) (Result, error) {
	est := c.EstimateCallCost(msgs)
	if c.Budget != nil {
		if err := c.Budget.reserve(est); err != nil {
			return Result{}, err
		}
	}
	resp, err := c.Model.Complete(ctx, Request{Messages: msgs, Temperature: c.Temperature, MaxTokens: c.maxTokens()})
	if err != nil {
		if c.Budget != nil {
			c.Budget.settle(est, 0)
		}
		return Result{}, err
	}
	cost := c.Pricing.Cost(resp.InputTokens, resp.OutputTokens)
	if c.Budget != nil {
		c.Budget.settle(est, cost)
	}
	r := Result{Text: resp.Text, Model: c.Model.Name(), PromptVersion: promptRef, CostUSD: cost}
	if c.Record != nil {
		c.Record(purpose, r)
	}
	return r, nil
}

// StripFence removes a surrounding ``` code fence (with optional language tag), which
// models often put around JSON replies.
func StripFence(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		s = strings.TrimPrefix(s, "```")
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			s = s[i+1:]
		}
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
	}
	return strings.TrimSpace(s)
}
