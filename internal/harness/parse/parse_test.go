package parse

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"t10-finetune/internal/curation"
)

func call(name, args string) curation.ToolCall {
	return curation.ToolCall{Name: name, Arguments: json.RawMessage(args)}
}

func withIDs(cs []curation.ToolCall) []curation.ToolCall {
	out := append([]curation.ToolCall{}, cs...)
	for i := range out {
		out[i].ID = callID(i)
	}
	return out
}

func TestRoundTrip(t *testing.T) {
	cases := []struct {
		content string
		calls   []curation.ToolCall
	}{
		{"", []curation.ToolCall{call("get_record", `{"id":"r_1"}`)}},
		{"Let me look that up.", []curation.ToolCall{call("list_records", `{"state":"draft","limit":5}`)}},
		{"", []curation.ToolCall{call("get_record", `{"id":"r_1"}`), call("get_record", `{"id":"r_2"}`)}},
		{"", []curation.ToolCall{call("list_proposals", `{}`)}},
		{"", []curation.ToolCall{call("propose_edit", `{"messages":[{"role":"user","content":"a; b {c}"}],"note":"say \"hi\""}`)}},
		{"The draft is fixed.", nil},
	}
	for _, fam := range []Parser{Hermes{}, Llama3{}} {
		for i, c := range cases {
			if fam.Name() == "llama3" && c.content != "" && len(c.calls) > 0 {
				continue // Llama 3.1 emits either a call or text, not both
			}
			text := fam.Format(c.content, c.calls)
			content, calls, err := fam.Parse(text)
			if err != nil {
				t.Fatalf("%s case %d: %v\n%s", fam.Name(), i, err, text)
			}
			if content != c.content {
				t.Errorf("%s case %d: content %q, want %q", fam.Name(), i, content, c.content)
			}
			want := withIDs(c.calls)
			if len(want) == 0 {
				want = nil
			}
			if !reflect.DeepEqual(calls, want) {
				t.Errorf("%s case %d: calls %s, want %s", fam.Name(), i, show(calls), show(want))
			}
		}
	}
}

func show(cs []curation.ToolCall) string { b, _ := json.Marshal(cs); return string(b) }

func TestHermesTextAroundCalls(t *testing.T) {
	text := "I'll check the drafts first.\n<tool_call>\n{\"name\": \"list_records\", \"arguments\": {\"state\": \"draft\"}}\n</tool_call>\nThen decide."
	content, calls, err := Hermes{}.Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	if content != "I'll check the drafts first.\n\nThen decide." || len(calls) != 1 || string(calls[0].Arguments) != `{"state":"draft"}` {
		t.Fatalf("content %q calls %s", content, show(calls))
	}
}

func TestMalformedCallsRejected(t *testing.T) {
	bad := map[string]struct {
		p    Parser
		text string
	}{
		"hermes bad json":       {Hermes{}, "<tool_call>{\"name\": \"get_record\", \"arguments\": {\"id\": }</tool_call>"},
		"hermes unclosed":       {Hermes{}, "<tool_call>{\"name\": \"get_record\", \"arguments\": {}}"},
		"hermes stray close":    {Hermes{}, "done</tool_call>"},
		"hermes no name":        {Hermes{}, "<tool_call>{\"arguments\": {}}</tool_call>"},
		"hermes args not obj":   {Hermes{}, "<tool_call>{\"name\": \"x\", \"arguments\": [1,2]}</tool_call>"},
		"llama tagged bad json": {Llama3{}, "<|python_tag|>{\"name\": \"x\", \"parameters\": {"},
		"llama second bad":      {Llama3{}, "{\"name\": \"a\", \"parameters\": {}}; {\"name\": "},
	}
	for name, c := range bad {
		_, _, err := c.p.Parse(c.text)
		var me *MalformedError
		if !errors.As(err, &me) {
			t.Errorf("%s: got %v, want MalformedError", name, err)
		}
	}
}

func TestLlamaPlainAnswerIsNotACall(t *testing.T) {
	for _, text := range []string{"Refunds take 14 days.", "{not json at all} is how braces look"} {
		content, calls, err := Llama3{}.Parse(text)
		if err != nil || len(calls) != 0 || content != text {
			t.Errorf("%q: content %q calls %d err %v", text, content, len(calls), err)
		}
	}
}

func TestForModel(t *testing.T) {
	if p, err := For("Qwen/Qwen3.5-9B"); err != nil || p.Name() != "hermes" {
		t.Fatalf("qwen: %v %v", p, err)
	}
	if p, err := For("meta-llama/Llama-3.1-8B-Instruct"); err != nil || p.Name() != "llama3" {
		t.Fatalf("llama: %v %v", p, err)
	}
	if _, err := For("deepseek-ai/DeepSeek-V4-Flash-0731"); !errors.Is(err, ErrNoParser) {
		t.Fatalf("deepseek: %v", err)
	}
}
