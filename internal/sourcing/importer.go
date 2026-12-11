package sourcing

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"t10-finetune/internal/curation"
)

// Mapping declares how source fields become chat messages.
type Mapping struct {
	// Format is "jsonl", "csv" or "transcript" for chat data, or "openai-tools" or
	// "anthropic" for agent sessions. Empty means infer from the file extension (chat only).
	Format string `yaml:"format"`
	// ToolsFile holds the tool definitions the harness offered (sessions only): an OpenAI
	// tools list, an MCP tools/list result, or Anthropic tool definitions.
	ToolsFile string `yaml:"tools_file"`
	// Harness and HarnessVersion are recorded in each session's provenance.
	Harness        string `yaml:"harness"`
	HarnessVersion string `yaml:"harness_version"`
	// MessagesField names a JSONL field already holding [{role, content}] (default "messages").
	MessagesField string `yaml:"messages_field"`
	// SystemField, UserField, AssistantField name columns/fields for single-turn data.
	SystemField    string `yaml:"system_field"`
	UserField      string `yaml:"user_field"`
	AssistantField string `yaml:"assistant_field"`
	// CategoryField optionally names a field holding the record's category.
	CategoryField string `yaml:"category_field"`
	// Category is applied to every record when CategoryField is empty.
	Category string `yaml:"category"`
	// Project is the project importing (format ft-records refuses its own records).
	Project string `yaml:"-"`
}

// RowError is a source row that could not be mapped.
type RowError struct {
	Line   int    `json:"line"`
	Reason string `json:"reason"`
}

// ImportReport summarizes an import.
type ImportReport struct {
	File     string     `json:"file"`
	Created  []string   `json:"created"`
	Errors   []RowError `json:"errors"`
	ToolSets []string   `json:"tool_sets,omitempty"` // tool-set hashes the sessions reference
}

// Importer is the system author for imported records.
var Importer = curation.Author{Name: "importer", Kind: curation.System}

// ImportFile reads path with mapping m and adds each mappable row as a draft record.
// Rows that cannot be mapped are reported with their line numbers and skipped.
func ImportFile(ctx context.Context, s *curation.Store, path string, m Mapping) (*ImportReport, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	format := m.Format
	if format == "openai-tools" || format == "anthropic" {
		return importSessions(ctx, s, f, path, m)
	}
	if format == FormatRecords {
		return importRecords(ctx, s, f, path, m.Project)
	}
	if format == "" {
		switch strings.ToLower(filepath.Ext(path)) {
		case ".jsonl", ".ndjson":
			format = "jsonl"
		case ".csv":
			format = "csv"
		case ".txt", ".md":
			format = "transcript"
		default:
			return nil, fmt.Errorf("cannot infer format of %s; set mapping format", path)
		}
	}
	var rows []row
	switch format {
	case "jsonl":
		rows, err = readJSONL(f, m)
	case "csv":
		rows, err = readCSV(f, m)
	case "transcript":
		rows, err = readTranscript(f)
	default:
		return nil, fmt.Errorf("unknown format %q", format)
	}
	if err != nil {
		return nil, err
	}
	rep := &ImportReport{File: path}
	base := filepath.Base(path)
	for _, r := range rows {
		if r.err != "" {
			rep.Errors = append(rep.Errors, RowError{Line: r.line, Reason: r.err})
			continue
		}
		cat := r.category
		if cat == "" {
			cat = m.Category
		}
		rec, err := s.CreateRecord(ctx, Importer, curation.NewRecord{
			Messages:   r.msgs,
			Category:   cat,
			Provenance: curation.Provenance{Origin: curation.OriginImport, SourceRef: fmt.Sprintf("%s:%d", base, r.line)},
		})
		if err != nil {
			if errors.Is(err, curation.ErrInvalidMessages) {
				rep.Errors = append(rep.Errors, RowError{Line: r.line, Reason: err.Error()})
				continue
			}
			return rep, err
		}
		rep.Created = append(rep.Created, rec.ID)
	}
	return rep, nil
}

type row struct {
	line     int
	msgs     []curation.Message
	category string
	err      string
}

func fieldsToMessages(get func(string) (string, bool), m Mapping) ([]curation.Message, string) {
	uf := m.UserField
	if uf == "" {
		return nil, "mapping has no user_field"
	}
	var msgs []curation.Message
	if m.SystemField != "" {
		if v, ok := get(m.SystemField); ok && strings.TrimSpace(v) != "" {
			msgs = append(msgs, curation.Message{Role: "system", Content: v})
		}
	}
	u, ok := get(uf)
	if !ok || strings.TrimSpace(u) == "" {
		return nil, fmt.Sprintf("missing or empty %q", uf)
	}
	msgs = append(msgs, curation.Message{Role: "user", Content: u})
	if m.AssistantField != "" {
		// A missing answer is allowed: distillation can fill it later.
		if a, ok := get(m.AssistantField); ok && strings.TrimSpace(a) != "" {
			msgs = append(msgs, curation.Message{Role: "assistant", Content: a})
		}
	}
	return msgs, ""
}

func readJSONL(r io.Reader, m Mapping) ([]row, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	mf := m.MessagesField
	if mf == "" {
		mf = "messages"
	}
	var out []row
	for line := 1; sc.Scan(); line++ {
		text := strings.TrimSpace(sc.Text())
		if text == "" {
			continue
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal([]byte(text), &obj); err != nil {
			out = append(out, row{line: line, err: "invalid JSON: " + err.Error()})
			continue
		}
		get := func(k string) (string, bool) {
			raw, ok := obj[k]
			if !ok {
				return "", false
			}
			var s string
			if json.Unmarshal(raw, &s) != nil {
				return "", false
			}
			return s, true
		}
		r := row{line: line}
		if m.CategoryField != "" {
			r.category, _ = get(m.CategoryField)
		}
		if raw, ok := obj[mf]; ok && m.UserField == "" {
			if err := json.Unmarshal(raw, &r.msgs); err != nil {
				r.err = fmt.Sprintf("%q is not a list of {role, content}", mf)
			}
		} else {
			r.msgs, r.err = fieldsToMessages(get, m)
		}
		out = append(out, r)
	}
	return out, sc.Err()
}

func readCSV(r io.Reader, m Mapping) ([]row, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	header, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("read CSV header: %w", err)
	}
	idx := map[string]int{}
	for i, h := range header {
		idx[strings.TrimSpace(h)] = i
	}
	for _, f := range []string{m.UserField, m.AssistantField, m.SystemField, m.CategoryField} {
		if _, ok := idx[f]; f != "" && !ok {
			return nil, fmt.Errorf("CSV has no column %q (columns: %s)", f, strings.Join(header, ", "))
		}
	}
	var out []row
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		line, _ := cr.FieldPos(0)
		if err != nil {
			out = append(out, row{line: line, err: err.Error()})
			continue
		}
		get := func(k string) (string, bool) {
			i, ok := idx[k]
			if !ok || i >= len(rec) {
				return "", false
			}
			return rec[i], true
		}
		r := row{line: line}
		if m.CategoryField != "" {
			r.category, _ = get(m.CategoryField)
		}
		r.msgs, r.err = fieldsToMessages(get, m)
		out = append(out, r)
	}
	return out, nil
}

// readTranscript parses plain-text conversations. Each turn starts with "User:",
// "Assistant:" or "System:" (any case); following lines continue the turn. A line of
// "---" separates conversations. The row's line is where the conversation starts.
func readTranscript(r io.Reader) ([]row, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	var out []row
	cur := row{}
	flush := func() {
		if cur.line == 0 {
			return
		}
		for i := range cur.msgs {
			cur.msgs[i].Content = strings.TrimSpace(cur.msgs[i].Content)
		}
		if cur.err == "" && len(cur.msgs) == 0 {
			cur.err = "conversation has no turns"
		}
		out = append(out, cur)
		cur = row{}
	}
	for line := 1; sc.Scan(); line++ {
		text := sc.Text()
		trimmed := strings.TrimSpace(text)
		if trimmed == "---" {
			flush()
			continue
		}
		if cur.line == 0 {
			if trimmed == "" {
				continue
			}
			cur.line = line
		}
		if role, rest, ok := turnPrefix(trimmed); ok {
			cur.msgs = append(cur.msgs, curation.Message{Role: role, Content: rest})
			continue
		}
		if len(cur.msgs) == 0 {
			if cur.err == "" {
				cur.err = fmt.Sprintf("line %d: text before the first User:/Assistant:/System: turn", line)
			}
			continue
		}
		cur.msgs[len(cur.msgs)-1].Content += "\n" + text
	}
	flush()
	return out, sc.Err()
}

func turnPrefix(s string) (role, rest string, ok bool) {
	for _, r := range []string{"user", "assistant", "system"} {
		if len(s) > len(r) && strings.EqualFold(s[:len(r)], r) && s[len(r)] == ':' {
			return r, strings.TrimSpace(s[len(r)+1:]), true
		}
	}
	return "", "", false
}
