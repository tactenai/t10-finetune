package harness

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/httpx"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/providers/river"
)

func TestOpenAIModelNativeTools(t *testing.T) {
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &sent)
		io.WriteString(w, `{"choices":[{"message":{"content":null,"tool_calls":[{"id":"call_x","type":"function","function":{"name":"get_record","arguments":"{\"id\": \"r_1\"}"}}]}}],"usage":{"prompt_tokens":1000,"completion_tokens":20}}`)
	}))
	defer srv.Close()
	budget := &llm.Budget{LimitUSD: 1}
	m := &OpenAIModel{ModelName: "teacher", HTTP: httpx.New(srv.URL, "k"), Pricing: llm.Pricing{InputPerM: 3, OutputPerM: 15}, Budget: budget}
	res, err := m.Step(ctx, StepRequest{Tools: []curation.ToolDef{{Name: "get_record", InputSchema: json.RawMessage(`{"type":"object"}`)}},
		Messages: []curation.Message{{Role: "user", Content: "look up r_1"}}})
	if err != nil {
		t.Fatal(err)
	}
	if c := res.Message.ToolCalls; len(c) != 1 || c[0].ID != "call_x" || string(c[0].Arguments) != `{"id":"r_1"}` || res.ParseError != "" {
		t.Fatalf("%+v", res)
	}
	if tools, _ := sent["tools"].([]any); len(tools) != 1 {
		t.Fatalf("tools not sent: %v", sent["tools"])
	}
	if want := 1000*3/1e6 + 20*15/1e6; math.Abs(res.CostUSD-want) > 1e-12 || math.Abs(budget.Spent()-want) > 1e-12 || !res.CostKnown {
		t.Fatalf("cost %v spent %v", res.CostUSD, budget.Spent())
	}
}

func TestOpenAIModelBadArgumentsRecordedNotFatal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[{"message":{"content":"","tool_calls":[{"id":"c","function":{"name":"get_record","arguments":"{id: r_1"}}]}}]}`)
	}))
	defer srv.Close()
	res, err := (&OpenAIModel{ModelName: "m", HTTP: httpx.New(srv.URL, "k")}).Step(ctx, StepRequest{Messages: []curation.Message{{Role: "user", Content: "q"}}})
	if err != nil || res.ParseError == "" || !strings.Contains(string(res.Message.ToolCalls[0].Arguments), "_unparsed") {
		t.Fatalf("%+v %v", res, err)
	}
}

type fakeSampler struct {
	text string
	got  []river.ChatRequest
}

func (f *fakeSampler) ChatTexts(_ context.Context, reqs []river.ChatRequest, _ float64, _ int) ([]string, error) {
	f.got = append(f.got, reqs...)
	return []string{f.text}, nil
}

func TestRiverModelParsesAndRecordsMalformedCalls(t *testing.T) {
	s := &fakeSampler{text: "Let me check.\n<tool_call>\n{\"name\": \"get_record\", \"arguments\": {\"id\": \"r_1\"}}\n</tool_call>"}
	m, err := NewRiverModel("base", "Qwen/Qwen3.5-9B", s)
	if err != nil {
		t.Fatal(err)
	}
	req := StepRequest{Tools: []curation.ToolDef{{Name: "get_record"}}, Messages: []curation.Message{{Role: "user", Content: "q"}}}
	res, err := m.Step(ctx, req)
	if err != nil || res.Message.Content != "Let me check." || len(res.Message.ToolCalls) != 1 || res.CostKnown {
		t.Fatalf("%+v %v", res, err)
	}
	if tools := s.got[0].Tools; len(tools) != 1 {
		t.Fatalf("tools not passed to the sampler: %v", tools)
	}
	s.text = "<tool_call>{\"name\": \"get_record\", \"arguments\": {broken</tool_call>"
	res, err = m.Step(ctx, req)
	if err != nil || res.ParseError == "" || len(res.Message.ToolCalls) != 0 || res.Message.Content != s.text {
		t.Fatalf("malformed call: %+v %v", res, err)
	}
	if _, err := NewRiverModel("x", "deepseek-ai/DeepSeek-V4-Flash-0731", s); err == nil || !strings.Contains(err.Error(), "parser") {
		t.Fatalf("model without parser accepted: %v", err)
	}
}

func TestRiverModelAgainstMockedWorker(t *testing.T) {
	p := river.MockedForTest(t, "MOCK_RIVER_SAMPLE_TEXT=<tool_call>{\"name\": \"list_records\", \"arguments\": {}}</tool_call>")
	m, _ := NewRiverModel("base", "Qwen/Qwen3.5-9B", &river.Sampler{P: p, BaseModel: "Qwen/Qwen3.5-9B"})
	res, err := m.Step(ctx, StepRequest{Tools: []curation.ToolDef{{Name: "list_records"}}, Messages: []curation.Message{{Role: "user", Content: "q"}}})
	if err != nil || len(res.Message.ToolCalls) != 1 || res.Message.ToolCalls[0].Name != "list_records" {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestScriptedModel(t *testing.T) {
	call := curation.Message{ToolCalls: []curation.ToolCall{{Name: "get_record", Arguments: json.RawMessage(`{}`)}}}
	m := &Scripted{Turns: []curation.Message{call}, Loop: true}
	a, _ := m.Step(ctx, StepRequest{})
	b, _ := m.Step(ctx, StepRequest{})
	if a.Message.ToolCalls[0].ID == b.Message.ToolCalls[0].ID || b.Message.Role != "assistant" {
		t.Fatalf("%+v %+v", a, b)
	}
}
