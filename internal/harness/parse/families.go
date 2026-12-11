package parse

import (
	"encoding/json"
	"errors"
	"strings"

	"t10-finetune/internal/curation"
)

// Hermes parses Qwen/Hermes-style calls:
//
//	some text
//	<tool_call>
//	{"name": "get_record", "arguments": {"id": "r_1"}}
//	</tool_call>
type Hermes struct{}

// Name implements Parser.
func (Hermes) Name() string { return "hermes" }

const (
	hermesOpen  = "<tool_call>"
	hermesClose = "</tool_call>"
)

// Parse implements Parser.
func (Hermes) Parse(text string) (string, []curation.ToolCall, error) {
	var content strings.Builder
	var calls []curation.ToolCall
	rest := text
	for {
		i := strings.Index(rest, hermesOpen)
		if i < 0 {
			if strings.Contains(rest, hermesClose) {
				return "", nil, &MalformedError{"hermes", len(calls), rest, errors.New("</tool_call> without <tool_call>")}
			}
			content.WriteString(rest)
			break
		}
		content.WriteString(rest[:i])
		rest = rest[i+len(hermesOpen):]
		j := strings.Index(rest, hermesClose)
		if j < 0 {
			return "", nil, &MalformedError{"hermes", len(calls), rest, errors.New("unclosed <tool_call>")}
		}
		body := rest[:j]
		rest = rest[j+len(hermesClose):]
		var raw struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(body)), &raw); err != nil {
			return "", nil, &MalformedError{"hermes", len(calls), body, err}
		}
		if raw.Name == "" {
			return "", nil, &MalformedError{"hermes", len(calls), body, errors.New("missing name")}
		}
		args, err := compactObject(raw.Arguments)
		if err != nil {
			return "", nil, &MalformedError{"hermes", len(calls), body, err}
		}
		calls = append(calls, curation.ToolCall{ID: callID(len(calls)), Name: raw.Name, Arguments: args})
	}
	return strings.TrimSpace(content.String()), calls, nil
}

// Format implements Parser.
func (Hermes) Format(content string, calls []curation.ToolCall) string {
	var b strings.Builder
	b.WriteString(content)
	for _, c := range calls {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		args := c.Arguments
		if len(args) == 0 {
			args = json.RawMessage("{}")
		}
		body, _ := json.Marshal(struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}{c.Name, args})
		b.WriteString(hermesOpen + "\n" + string(body) + "\n" + hermesClose)
	}
	return b.String()
}

// Llama3 parses Llama 3.1-style JSON calls: the whole completion is one JSON object
// {"name": ..., "parameters": {...}}, optionally after <|python_tag|>; several calls are
// separated by ";". Text that is not a call is the final answer.
type Llama3 struct{}

// Name implements Parser.
func (Llama3) Name() string { return "llama3" }

const pythonTag = "<|python_tag|>"

// Parse implements Parser.
func (Llama3) Parse(text string) (string, []curation.ToolCall, error) {
	t := strings.TrimSpace(text)
	tagged := strings.HasPrefix(t, pythonTag)
	t = strings.TrimSpace(strings.TrimPrefix(t, pythonTag))
	if !tagged && !strings.HasPrefix(t, "{") {
		return t, nil, nil // a plain answer
	}
	var calls []curation.ToolCall
	for _, part := range splitTopLevel(t, ';') {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		var raw struct {
			Name       string          `json:"name"`
			Parameters json.RawMessage `json:"parameters"`
			Arguments  json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal([]byte(part), &raw); err != nil {
			if !tagged && len(calls) == 0 {
				return t, nil, nil // JSON-looking prose, not a call
			}
			return "", nil, &MalformedError{"llama3", len(calls), part, err}
		}
		if raw.Name == "" {
			if !tagged && len(calls) == 0 {
				return t, nil, nil
			}
			return "", nil, &MalformedError{"llama3", len(calls), part, errors.New("missing name")}
		}
		a := raw.Parameters
		if len(a) == 0 {
			a = raw.Arguments
		}
		args, err := compactObject(a)
		if err != nil {
			return "", nil, &MalformedError{"llama3", len(calls), part, err}
		}
		calls = append(calls, curation.ToolCall{ID: callID(len(calls)), Name: raw.Name, Arguments: args})
	}
	return "", calls, nil
}

// Format implements Parser.
func (Llama3) Format(content string, calls []curation.ToolCall) string {
	if len(calls) == 0 {
		return content
	}
	var parts []string
	for _, c := range calls {
		args := c.Arguments
		if len(args) == 0 {
			args = json.RawMessage("{}")
		}
		b, _ := json.Marshal(struct {
			Name       string          `json:"name"`
			Parameters json.RawMessage `json:"parameters"`
		}{c.Name, args})
		parts = append(parts, string(b))
	}
	return strings.Join(parts, "; ")
}

// splitTopLevel splits s on sep outside JSON strings and brackets.
func splitTopLevel(s string, sep rune) []string {
	var out []string
	depth, inStr, esc, start := 0, false, false, 0
	for i, r := range s {
		switch {
		case esc:
			esc = false
		case inStr && r == '\\':
			esc = true
		case r == '"':
			inStr = !inStr
		case inStr:
		case r == '{' || r == '[':
			depth++
		case r == '}' || r == ']':
			depth--
		case r == sep && depth == 0:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}
