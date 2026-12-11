package llm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"t10-finetune/internal/httpx"
)

// OpenAICompatible calls any /chat/completions endpoint (OpenAI, Together, Fireworks,
// vLLM, a provider's hosted fine-tune...).
type OpenAICompatible struct {
	ModelName string
	HTTP      *httpx.Client
}

// FromEnv builds an OpenAI-compatible model from FT_LLM_BASE_URL and FT_LLM_API_KEY.
// It fails before any network call when either is missing.
func FromEnv(model string) (*OpenAICompatible, error) {
	return NewOpenAICompatible(model, "FT_LLM_BASE_URL", "FT_LLM_API_KEY")
}

// NewOpenAICompatible builds a model reading its endpoint and key from the named variables.
func NewOpenAICompatible(model, urlVar, keyVar string) (*OpenAICompatible, error) {
	base, key := os.Getenv(urlVar), os.Getenv(keyVar)
	var missing []string
	if base == "" {
		missing = append(missing, urlVar)
	}
	if key == "" {
		missing = append(missing, keyVar)
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing environment variable(s): %s", strings.Join(missing, ", "))
	}
	return &OpenAICompatible{ModelName: model, HTTP: httpx.New(base, key)}, nil
}

// Name returns the model id.
func (m *OpenAICompatible) Name() string { return m.ModelName }

// Complete sends one chat completion request.
func (m *OpenAICompatible) Complete(ctx context.Context, req Request) (Response, error) {
	body := map[string]any{
		"model":       m.ModelName,
		"messages":    req.Messages,
		"temperature": req.Temperature,
	}
	if req.MaxTokens > 0 {
		body["max_tokens"] = req.MaxTokens
	}
	var out struct {
		Choices []struct {
			Message Message `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := m.HTTP.Do(ctx, "POST", "/chat/completions", body, &out, httpx.Opts{}); err != nil {
		return Response{}, err
	}
	if len(out.Choices) == 0 {
		return Response{}, errors.New("model returned no choices")
	}
	return Response{Text: out.Choices[0].Message.Content, InputTokens: out.Usage.PromptTokens, OutputTokens: out.Usage.CompletionTokens}, nil
}

// Fake is a deterministic offline model for tests and dry runs. Respond decides the reply;
// by default it echoes the last user message. Token counts are estimated from text length.
type Fake struct {
	ModelName string
	Respond   func(req Request) (string, error)
	mu        sync.Mutex
	Calls     []Request
}

// Name returns the fake's model id.
func (f *Fake) Name() string {
	if f.ModelName == "" {
		return "fake-model"
	}
	return f.ModelName
}

// Complete records the request and returns Respond's reply.
func (f *Fake) Complete(_ context.Context, req Request) (Response, error) {
	f.mu.Lock()
	f.Calls = append(f.Calls, req)
	f.mu.Unlock()
	var text string
	var err error
	if f.Respond != nil {
		text, err = f.Respond(req)
	} else {
		text = "echo: " + LastUser(req.Messages)
	}
	if err != nil {
		return Response{}, err
	}
	in := 0
	for _, m := range req.Messages {
		in += EstimateTokens(m.Content)
	}
	return Response{Text: text, InputTokens: in, OutputTokens: EstimateTokens(text)}, nil
}

// CallCount returns how many requests the fake has received.
func (f *Fake) CallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.Calls)
}

// LastUser returns the content of the last user message.
func LastUser(msgs []Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			return msgs[i].Content
		}
	}
	return ""
}

// TokenFunc gives a bearer token for each call, renewed as needed.
type TokenFunc func(context.Context) (string, error)

// NewGateway builds a model that calls the t10 foundation's model gateway (ai-gateway-llm,
// OpenAI-compatible) at url with a token from tokens, such as the module's service token, so
// every call is logged and governed there. model may be one of the gateway's aliases (smart,
// fast) or a provider model.
func NewGateway(model, url string, tokens TokenFunc) (*OpenAICompatible, error) {
	if url == "" {
		return nil, errors.New("no model gateway address (TUNE_LLM_URL)")
	}
	c := httpx.New(url, "")
	c.TokenSource = tokens
	return &OpenAICompatible{ModelName: model, HTTP: c}, nil
}

// ForModule is the model the t10 module calls for a project: a direct OpenAI-compatible
// endpoint when FT_LLM_BASE_URL and FT_LLM_API_KEY are set (module secrets, for a teacher model
// the gateway doesn't serve), and the foundation's gateway at TUNE_LLM_URL otherwise.
func ForModule(model string, tokens TokenFunc) (*OpenAICompatible, error) {
	if os.Getenv("FT_LLM_BASE_URL") != "" || os.Getenv("FT_LLM_API_KEY") != "" {
		return FromEnv(model)
	}
	return NewGateway(model, os.Getenv("TUNE_LLM_URL"), tokens)
}
