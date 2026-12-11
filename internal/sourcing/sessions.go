package sourcing

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"t10-finetune/internal/curation"
)

// ErrNotASession is reported for logs that have tool traffic but no task or no assistant
// turns, such as an MCP server's own call log: the server never sees the conversation, so
// complete sessions have to be logged by the harness client.
var ErrNotASession = errors.New("not a complete session (no task or no assistant turns): sessions must be logged by the harness client, not the tool server")

// session is one line of a session log: a session ready to add, or why it can't be.
type session struct {
	line     int
	msgs     []curation.Message
	tools    []curation.ToolDef
	category string
	taskID   string
	err      error
}

// readSessions reads JSONL agent sessions in OpenAI or Anthropic message format and gives each
// to fn. Each line is {"messages": [...], "tools": [...]?, "system": ...?, "category": ...?};
// "tools" on a line overrides the mapping's.
func readSessions(r io.Reader, m Mapping, fn func(session) error) error {
	name, defs := m.ToolsFile, m.Tools
	if len(defs) == 0 && name != "" {
		var err error
		if defs, err = os.ReadFile(name); err != nil {
			return err
		}
	}
	var defaultTools []curation.ToolDef
	if len(defs) > 0 {
		var err error
		if defaultTools, err = ParseToolDefs(defs); err != nil {
			return fmt.Errorf("%s: %w", cmp.Or(name, "tool definitions"), err)
		}
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	n := 0
	for line := 1; !m.full(n) && sc.Scan(); line++ {
		text := bytes.TrimSpace(sc.Bytes())
		if len(text) == 0 {
			continue
		}
		n++
		x := parseSession(text, m.Format, defaultTools)
		x.line = line
		if err := fn(x); err != nil {
			return err
		}
	}
	return sc.Err()
}

func parseSession(text []byte, format string, defaultTools []curation.ToolDef) session {
	var raw struct {
		Messages json.RawMessage `json:"messages"`
		Tools    json.RawMessage `json:"tools"`
		System   json.RawMessage `json:"system"`
		Category string          `json:"category"`
		TaskID   string          `json:"task_id"`
	}
	if err := json.Unmarshal(text, &raw); err != nil {
		return session{err: fmt.Errorf("not a JSON object: %w", err)}
	}
	x := session{category: raw.Category, taskID: raw.TaskID, tools: defaultTools}
	if format == "anthropic" {
		x.msgs, x.err = fromAnthropic(raw.Messages, raw.System)
	} else {
		x.msgs, x.err = fromOpenAI(raw.Messages)
	}
	if x.err != nil {
		return x
	}
	if x.err = completeSession(x.msgs); x.err != nil {
		return x
	}
	if len(raw.Tools) > 0 {
		var err error
		if x.tools, err = ParseToolDefs(raw.Tools); err != nil {
			x.err = fmt.Errorf("tools: %w", err)
			return x
		}
	}
	if len(x.tools) == 0 {
		x.err = errors.New("no tool definitions: pass --tools with the tools the harness offered (or a \"tools\" field per line)")
	}
	return x
}

// importSessions adds the sessions of a log as drafts.
func importSessions(ctx context.Context, s *curation.Store, r io.Reader, path string, m Mapping) (*ImportReport, error) {
	rep := &ImportReport{File: path}
	base := filepath.Base(path)
	seenSets := map[string]bool{}
	notSession := 0
	err := readSessions(r, m, func(x session) error {
		skip := func(err error) error {
			rep.Errors = append(rep.Errors, RowError{Line: x.line, Reason: err.Error()})
			if errors.Is(err, ErrNotASession) {
				notSession++
			}
			return nil
		}
		if x.err != nil {
			return skip(x.err)
		}
		ts, err := s.PutToolSet(ctx, Importer, m.Harness, m.HarnessVersion, x.tools)
		if err != nil {
			return skip(fmt.Errorf("tools: %w", err))
		}
		rec, err := s.CreateRecord(ctx, Importer, curation.NewRecord{Messages: x.msgs, Category: cmp.Or(x.category, m.Category), ToolSet: ts.Hash,
			Provenance: curation.Provenance{Origin: curation.OriginImport, SourceRef: fmt.Sprintf("%s:%d", base, x.line),
				Harness: m.Harness, HarnessVersion: m.HarnessVersion, TaskID: x.taskID}})
		if errors.Is(err, curation.ErrInvalidMessages) {
			return skip(err)
		}
		if err != nil {
			return err
		}
		rep.Created = append(rep.Created, rec.ID)
		if !seenSets[ts.Hash] {
			seenSets[ts.Hash] = true
			rep.ToolSets = append(rep.ToolSets, ts.Hash)
		}
		return nil
	})
	if err != nil {
		return rep, err
	}
	if len(rep.Created) == 0 && notSession > 0 && notSession == len(rep.Errors) {
		return rep, fmt.Errorf("%s: %w", path, ErrNotASession)
	}
	return rep, nil
}

// completeSession requires a task (a user message) and at least one assistant turn.
func completeSession(msgs []curation.Message) error {
	user, assistant := false, false
	for _, m := range msgs {
		user = user || m.Role == "user"
		assistant = assistant || m.Role == "assistant"
	}
	if !user || !assistant {
		return ErrNotASession
	}
	return nil
}

// textOf accepts a string, null, or a list of content blocks and returns their text.
func textOf(raw json.RawMessage) (string, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, nil
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return "", fmt.Errorf("content is neither text nor content blocks")
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" || b.Type == "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n"), nil
}

// argumentsObject accepts arguments as a JSON object or as a string holding one (OpenAI).
func argumentsObject(raw json.RawMessage) (json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	var s string
	if json.Unmarshal(raw, &s) == nil {
		raw = json.RawMessage(strings.TrimSpace(s))
	}
	if len(raw) == 0 {
		return json.RawMessage("{}"), nil
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, fmt.Errorf("arguments are not a JSON object: %s", truncate(string(raw), 80))
	}
	var b bytes.Buffer
	json.Compact(&b, raw)
	return b.Bytes(), nil
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// fromOpenAI converts OpenAI chat messages (with tool_calls and role "tool").
func fromOpenAI(raw json.RawMessage) ([]curation.Message, error) {
	var in []struct {
		Role       string          `json:"role"`
		Content    json.RawMessage `json:"content"`
		ToolCallID string          `json:"tool_call_id"`
		ToolCalls  []struct {
			ID       string `json:"id"`
			Type     string `json:"type"`
			Function struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("messages: %w", err)
	}
	var out []curation.Message
	for i, m := range in {
		text, err := textOf(m.Content)
		if err != nil {
			return nil, fmt.Errorf("message %d: %w", i+1, err)
		}
		msg := curation.Message{Role: m.Role, Content: text, ToolCallID: m.ToolCallID}
		for j, c := range m.ToolCalls {
			args, err := argumentsObject(c.Function.Arguments)
			if err != nil {
				return nil, fmt.Errorf("message %d, tool call %d (%s): %w", i+1, j+1, c.Function.Name, err)
			}
			msg.ToolCalls = append(msg.ToolCalls, curation.ToolCall{ID: c.ID, Name: c.Function.Name, Arguments: args})
		}
		out = append(out, msg)
	}
	return out, nil
}

// fromAnthropic converts Anthropic messages: assistant text and tool_use blocks become one
// assistant message with tool calls; tool_result blocks in a user turn become tool
// messages (keeping is_error), followed by any user text in that turn. Thinking blocks are
// not kept.
func fromAnthropic(raw, system json.RawMessage) ([]curation.Message, error) {
	var in []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("messages: %w", err)
	}
	var out []curation.Message
	if sys, err := textOf(system); err != nil {
		return nil, fmt.Errorf("system: %w", err)
	} else if strings.TrimSpace(sys) != "" {
		out = append(out, curation.Message{Role: "system", Content: sys})
	}
	type block struct {
		Type      string          `json:"type"`
		Text      string          `json:"text"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Input     json.RawMessage `json:"input"`
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
		IsError   bool            `json:"is_error"`
	}
	for i, m := range in {
		var s string
		if json.Unmarshal(m.Content, &s) == nil {
			out = append(out, curation.Message{Role: m.Role, Content: s})
			continue
		}
		var blocks []block
		if err := json.Unmarshal(m.Content, &blocks); err != nil {
			return nil, fmt.Errorf("message %d: content is neither text nor blocks", i+1)
		}
		var texts []string
		switch m.Role {
		case "assistant":
			msg := curation.Message{Role: "assistant"}
			for _, b := range blocks {
				switch b.Type {
				case "text":
					texts = append(texts, b.Text)
				case "tool_use":
					args, err := argumentsObject(b.Input)
					if err != nil {
						return nil, fmt.Errorf("message %d, tool_use %s: %w", i+1, b.Name, err)
					}
					msg.ToolCalls = append(msg.ToolCalls, curation.ToolCall{ID: b.ID, Name: b.Name, Arguments: args})
				}
			}
			msg.Content = strings.Join(texts, "\n")
			out = append(out, msg)
		case "user":
			for _, b := range blocks {
				switch b.Type {
				case "tool_result":
					content, err := textOf(b.Content)
					if err != nil {
						return nil, fmt.Errorf("message %d, tool_result for %s: %w", i+1, b.ToolUseID, err)
					}
					out = append(out, curation.Message{Role: "tool", ToolCallID: b.ToolUseID, Content: content, IsError: b.IsError})
				case "text":
					texts = append(texts, b.Text)
				}
			}
			if len(texts) > 0 {
				out = append(out, curation.Message{Role: "user", Content: strings.Join(texts, "\n")})
			}
		default:
			return nil, fmt.Errorf("message %d: unknown role %q", i+1, m.Role)
		}
	}
	return out, nil
}

// ParseToolDefs reads tool definitions in any of the common shapes: an OpenAI tools list
// ([{"type":"function","function":{...}}]), an MCP tools/list result ({"tools":[{name,
// description, inputSchema}]}), Anthropic tool definitions ([{name, description,
// input_schema}]), or a list of t10 ToolDefs.
func ParseToolDefs(b []byte) ([]curation.ToolDef, error) {
	b = bytes.TrimSpace(b)
	var wrapped struct {
		Tools json.RawMessage `json:"tools"`
	}
	if len(b) > 0 && b[0] == '{' {
		if err := json.Unmarshal(b, &wrapped); err != nil || len(wrapped.Tools) == 0 {
			return nil, errors.New(`expected a list of tools or {"tools": [...]}`)
		}
		b = wrapped.Tools
	}
	var items []struct {
		Name             string          `json:"name"`
		Description      string          `json:"description"`
		InputSchema      json.RawMessage `json:"inputSchema"`
		InputSchemaSnake json.RawMessage `json:"input_schema"`
		Parameters       json.RawMessage `json:"parameters"`
		Function         *struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
		} `json:"function"`
	}
	if err := json.Unmarshal(b, &items); err != nil {
		return nil, fmt.Errorf("tool definitions: %w", err)
	}
	var out []curation.ToolDef
	for i, it := range items {
		d := curation.ToolDef{Name: it.Name, Description: it.Description}
		switch {
		case it.Function != nil:
			d = curation.ToolDef{Name: it.Function.Name, Description: it.Function.Description, InputSchema: it.Function.Parameters}
		case len(it.InputSchema) > 0:
			d.InputSchema = it.InputSchema
		case len(it.InputSchemaSnake) > 0:
			d.InputSchema = it.InputSchemaSnake
		default:
			d.InputSchema = it.Parameters
		}
		if d.Name == "" {
			return nil, fmt.Errorf("tool %d has no name", i+1)
		}
		out = append(out, d)
	}
	return out, nil
}
