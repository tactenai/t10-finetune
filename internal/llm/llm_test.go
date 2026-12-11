package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var genPrompt = &Prompt{ID: "seed-expand", Version: 2, System: "You write training data.", User: "Write a variant of: {{.Seed}}"}

func TestRenderAndProvenance(t *testing.T) {
	f := &Fake{ModelName: "teacher-1"}
	c := &Client{Model: f, Pricing: Pricing{InputPerM: 1, OutputPerM: 2}}
	r, err := c.Run(context.Background(), "test", genPrompt, map[string]string{"Seed": "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Model != "teacher-1" || r.PromptVersion != "seed-expand@v2" {
		t.Fatalf("provenance missing: %+v", r)
	}
	if r.Text != "echo: Write a variant of: hello" || r.CostUSD <= 0 {
		t.Fatalf("unexpected result %+v", r)
	}
	if got := f.Calls[0].Messages[0]; got.Role != "system" || got.Content != "You write training data." {
		t.Fatalf("system message %+v", got)
	}
	if _, err := c.Run(context.Background(), "test", genPrompt, map[string]string{}); err == nil {
		t.Fatal("missing template key should fail")
	}
}

func TestBudgetStopsJobAndKeepsPartialResults(t *testing.T) {
	f := &Fake{}
	// Each call costs at most (prompt tokens + 100 output tokens) at $10/M => ~$0.0011.
	c := &Client{Model: f, Pricing: Pricing{InputPerM: 10, OutputPerM: 10}, MaxTokens: 100, Budget: &Budget{LimitUSD: 0.005}}
	var produced []Result
	var stopErr error
	for i := 0; i < 100; i++ {
		r, err := c.Run(context.Background(), "gen", genPrompt, map[string]string{"Seed": "x"})
		if err != nil {
			stopErr = err
			break
		}
		produced = append(produced, r)
	}
	if !errors.Is(stopErr, ErrBudgetExhausted) {
		t.Fatalf("job did not stop at limit: %v", stopErr)
	}
	if len(produced) == 0 || len(produced) >= 100 {
		t.Fatalf("produced %d results", len(produced))
	}
	if f.CallCount() != len(produced) {
		t.Fatalf("made %d calls for %d results: a call was made over budget", f.CallCount(), len(produced))
	}
	if c.Budget.Spent() > 0.005 {
		t.Fatalf("spent %.5f over limit", c.Budget.Spent())
	}
}

func TestRecorderSeesEveryCall(t *testing.T) {
	var seen []Result
	c := &Client{Model: &Fake{}, Record: func(_ string, r Result) { seen = append(seen, r) }}
	c.Run(context.Background(), "a", genPrompt, map[string]string{"Seed": "1"})
	c.Run(context.Background(), "b", genPrompt, map[string]string{"Seed": "2"})
	if len(seen) != 2 || seen[1].PromptVersion != "seed-expand@v2" {
		t.Fatalf("recorded %+v", seen)
	}
}

func TestMissingEnvFailsBeforeNetwork(t *testing.T) {
	t.Setenv("FT_LLM_BASE_URL", "")
	t.Setenv("FT_LLM_API_KEY", "")
	_, err := FromEnv("m")
	if err == nil || !strings.Contains(err.Error(), "FT_LLM_API_KEY") || !strings.Contains(err.Error(), "FT_LLM_BASE_URL") {
		t.Fatalf("got %v", err)
	}
}

func TestOpenAICompatible(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("path %s", r.URL.Path)
		}
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`)
	}))
	defer srv.Close()
	t.Setenv("FT_LLM_BASE_URL", srv.URL)
	t.Setenv("FT_LLM_API_KEY", "k-123456")
	m, err := FromEnv("m1")
	if err != nil {
		t.Fatal(err)
	}
	resp, err := m.Complete(context.Background(), Request{Messages: []Message{{Role: "user", Content: "hey"}}})
	if err != nil || resp.Text != "hi" || resp.InputTokens != 10 || resp.OutputTokens != 2 {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
}

func TestGatewaySendsServiceTokenAndUsage(t *testing.T) {
	var auth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = append(auth, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1000,"completion_tokens":500}}`))
	}))
	defer srv.Close()
	t.Setenv("FT_LLM_BASE_URL", "")
	t.Setenv("FT_LLM_API_KEY", "")
	t.Setenv("TUNE_LLM_URL", srv.URL)
	n := 0
	m, err := ForModule("fast", func(context.Context) (string, error) { n++; return fmt.Sprintf("svc-%d", n), nil })
	if err != nil {
		t.Fatal(err)
	}
	var recorded []Result
	c := &Client{Model: m, Pricing: Pricing{InputPerM: 1, OutputPerM: 2}, Record: func(_ string, r Result) { recorded = append(recorded, r) }}
	for range 2 {
		if _, err := c.RunMessages(context.Background(), "judge", "judge@v1", []Message{{Role: "user", Content: "hi"}}); err != nil {
			t.Fatal(err)
		}
	}
	if len(auth) != 2 || auth[0] != "Bearer svc-1" || auth[1] != "Bearer svc-2" {
		t.Fatalf("tokens sent: %v", auth)
	}
	if len(recorded) != 2 || recorded[0].CostUSD <= 0 || recorded[0].Model != "fast" {
		t.Fatalf("recorded %+v", recorded)
	}
	// Direct mode when the module has its own endpoint and key.
	t.Setenv("FT_LLM_BASE_URL", srv.URL)
	t.Setenv("FT_LLM_API_KEY", "k-direct")
	d, err := ForModule("teacher", nil)
	if err != nil || d.HTTP.Token != "k-direct" {
		t.Fatalf("direct: %+v %v", d, err)
	}
	t.Setenv("FT_LLM_BASE_URL", "")
	t.Setenv("FT_LLM_API_KEY", "")
	t.Setenv("TUNE_LLM_URL", "")
	if _, err := ForModule("fast", nil); err == nil || !strings.Contains(err.Error(), "TUNE_LLM_URL") {
		t.Fatalf("no gateway: %v", err)
	}
}
