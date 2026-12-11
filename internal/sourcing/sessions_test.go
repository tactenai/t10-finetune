package sourcing

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
)

const examples = "../../templates/order-management/data/examples/sessions/"

func importSessionsFile(t *testing.T, s *curation.Store, file, format string) *ImportReport {
	t.Helper()
	rep, err := ImportFile(ctx, s, examples+file, Mapping{Format: format, ToolsFile: examples + "curation-tools.json", Harness: "curation-mcp", HarnessVersion: "0.1.0"})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestImportOpenAISessions(t *testing.T) {
	s := store(t)
	rep := importSessionsFile(t, s, "openai-sessions.jsonl", "openai-tools")
	if len(rep.Created) != 3 || len(rep.Errors) != 1 || rep.Errors[0].Line != 4 || !strings.Contains(rep.Errors[0].Reason, `"zz"`) {
		t.Fatalf("report %+v", rep)
	}
	if len(rep.ToolSets) != 1 {
		t.Fatalf("tool sets %v", rep.ToolSets)
	}
	single, _ := s.Get(ctx, rep.Created[0])
	if single.State != curation.StateDraft || single.ToolSet != rep.ToolSets[0] || single.Provenance.Harness != "curation-mcp" ||
		single.Provenance.HarnessVersion != "0.1.0" || single.Provenance.SourceRef != "openai-sessions.jsonl:1" || single.Category != "shipping" {
		t.Fatalf("single-step session %+v", single)
	}
	if c := single.Messages[2].ToolCalls; len(c) != 1 || c[0].Name != "get_record" || string(c[0].Arguments) != `{"id":"r_33"}` || single.Messages[3].ToolCallID != "call_a" {
		t.Fatalf("call %+v", single.Messages)
	}
	multi, _ := s.Get(ctx, rep.Created[1])
	if n := len(multi.Messages); n != 8 || multi.Messages[1].Content != "I'll find it first." {
		t.Fatalf("multi-step: %d messages", n)
	}
	parallel, _ := s.Get(ctx, rep.Created[2])
	if c := parallel.Messages[1].ToolCalls; len(c) != 2 || parallel.Messages[3].ToolCallID != "c2" {
		t.Fatalf("parallel %+v", parallel.Messages)
	}
	ts, _ := s.ToolSet(ctx, rep.ToolSets[0])
	if ts.Harness != "curation-mcp" || ts.Label != "0.1.0" || len(ts.Tools) != 3 {
		t.Fatalf("tool set %+v", ts)
	}
}

func TestImportAnthropicSessionKeepsToolErrors(t *testing.T) {
	s := store(t)
	rep := importSessionsFile(t, s, "anthropic-sessions.jsonl", "anthropic")
	if len(rep.Created) != 1 || len(rep.Errors) != 0 {
		t.Fatalf("%+v", rep)
	}
	r, _ := s.Get(ctx, rep.Created[0])
	m := r.Messages
	if len(m) != 7 || m[0].Role != "system" || m[2].Content != "Checking r_40." || m[2].ToolCalls[0].ID != "toolu_1" {
		t.Fatalf("messages %+v", m)
	}
	if m[3].Role != "tool" || !m[3].IsError || m[3].ToolCallID != "toolu_1" || m[3].Content != "record r_40 not found" {
		t.Fatalf("tool error not kept: %+v", m[3])
	}
	if m[5].Content != `{"records":[{"id":"r_41"}]}` || m[5].IsError {
		t.Fatalf("block tool result: %+v", m[5])
	}
	// Same tools file as the OpenAI import: same tool set.
	rep2 := importSessionsFile(t, s, "openai-sessions.jsonl", "openai-tools")
	if rep2.ToolSets[0] != r.ToolSet {
		t.Fatal("identical tools got a new set")
	}
}

func TestImportRefusesServerSideLogs(t *testing.T) {
	s := store(t)
	_, err := ImportFile(ctx, s, examples+"mcp-server-log.jsonl", Mapping{Format: "openai-tools", ToolsFile: examples + "curation-tools.json"})
	if !errors.Is(err, ErrNotASession) || !strings.Contains(err.Error(), "harness client") {
		t.Fatalf("got %v", err)
	}
}

func TestImportReportsBadLinesAndContinues(t *testing.T) {
	s := store(t)
	path := filepath.Join(t.TempDir(), "mixed.jsonl")
	good := `{"messages":[{"role":"user","content":"q"},{"role":"assistant","content":"a"}]}`
	os.WriteFile(path, []byte(strings.Join([]string{
		good,
		`not json`,
		`{"messages":[{"role":"tool","tool_call_id":"c1","content":"{}"}]}`,
		`{"messages":[{"role":"user","content":"q"},{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"x","arguments":"[1,2]"}}]}]}`,
		good,
	}, "\n")+"\n"), 0o644)
	rep, err := ImportFile(ctx, s, path, Mapping{Format: "openai-tools", ToolsFile: examples + "curation-tools.json"})
	if err != nil {
		t.Fatal(err)
	}
	lines := []int{}
	for _, e := range rep.Errors {
		lines = append(lines, e.Line)
	}
	if len(rep.Created) != 2 || len(lines) != 3 || lines[0] != 2 || lines[1] != 3 || lines[2] != 4 {
		t.Fatalf("created %d errors %+v", len(rep.Created), rep.Errors)
	}
	if !strings.Contains(rep.Errors[1].Reason, "harness client") || !strings.Contains(rep.Errors[2].Reason, "not a JSON object") {
		t.Fatalf("reasons %+v", rep.Errors)
	}
	// Sessions need tool definitions.
	if rep, _ := ImportFile(ctx, s, path, Mapping{Format: "openai-tools"}); !strings.Contains(rep.Errors[0].Reason, "--tools") {
		t.Fatalf("missing tools not reported: %+v", rep.Errors)
	}
}

func TestParseToolDefShapes(t *testing.T) {
	for name, in := range map[string]string{
		"openai":    `[{"type":"function","function":{"name":"a","description":"d","parameters":{"type":"object"}}}]`,
		"mcp":       `{"tools":[{"name":"a","description":"d","inputSchema":{"type":"object"}}]}`,
		"anthropic": `[{"name":"a","description":"d","input_schema":{"type":"object"}}]`,
	} {
		defs, err := ParseToolDefs([]byte(in))
		if err != nil || len(defs) != 1 || defs[0].Name != "a" || defs[0].Description != "d" || string(defs[0].InputSchema) != `{"type":"object"}` {
			t.Errorf("%s: %+v %v", name, defs, err)
		}
	}
}

func store(t *testing.T) *curation.Store {
	s, _ := setup(t)
	return s
}
