package sourcing

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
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
	// Tools are the tool definitions themselves, in place of ToolsFile.
	Tools []byte `yaml:"-"`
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
	// RequireAnswer reports a row whose AssistantField is empty instead of importing the
	// question alone for distillation to answer.
	RequireAnswer bool `yaml:"-"`
	// Project is the project importing (format ft-records refuses its own records).
	Project string `yaml:"-"`

	limit int // read only this many rows (Preview); 0 reads all
}

func (m Mapping) full(rows int) bool { return m.limit > 0 && rows >= m.limit }

func (m Mapping) sessions() bool { return m.Format == "openai-tools" || m.Format == "anthropic" }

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
	return Import(ctx, s, f, path, m)
}

// Import is ImportFile for data that is read from r. name is the file's name: it suggests the
// format, and its last part is what each record's provenance names.
func Import(ctx context.Context, s *curation.Store, r io.Reader, name string, m Mapping) (*ImportReport, error) {
	r = skipBOM(r)
	if m.sessions() {
		return importSessions(ctx, s, r, name, m)
	}
	if m.Format == FormatRecords {
		return importRecords(ctx, s, r, name, m.Project)
	}
	rows, err := readRows(r, name, m)
	if err != nil {
		return nil, err
	}
	rep := &ImportReport{File: name}
	base := filepath.Base(name)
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

// FormatOf is the chat format a file's name suggests, or "".
func FormatOf(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".jsonl", ".ndjson":
		return "jsonl"
	case ".csv":
		return "csv"
	case ".txt", ".md":
		return "transcript"
	}
	return ""
}

// readRows reads chat data in the mapping's format, or the one the name suggests.
func readRows(r io.Reader, name string, m Mapping) ([]row, error) {
	format := m.Format
	if format == "" {
		if format = FormatOf(name); format == "" {
			return nil, fmt.Errorf("cannot infer format of %s; set mapping format", name)
		}
	}
	switch format {
	case "jsonl":
		return readJSONL(r, m)
	case "csv":
		return readCSV(r, m)
	case "transcript":
		return readTranscript(r, m)
	}
	return nil, fmt.Errorf("unknown format %q", format)
}

// PreviewRow is a source row as an import would read it: its messages, or why it can't be used.
type PreviewRow struct {
	Line     int
	Messages []curation.Message
	Category string
	Problem  string
}

// Preview reads the first n rows as Import would, and adds nothing.
func Preview(r io.Reader, name string, m Mapping, n int) ([]PreviewRow, error) {
	m.limit = n
	r = skipBOM(r)
	var out []PreviewRow
	add := func(line int, msgs []curation.Message, category, problem string) {
		if problem == "" {
			if err := curation.ValidateMessages(msgs); err != nil {
				problem = err.Error()
			}
		}
		if category == "" {
			category = m.Category
		}
		out = append(out, PreviewRow{Line: line, Messages: msgs, Category: category, Problem: problem})
	}
	if m.sessions() {
		err := readSessions(r, m, func(x session) error {
			problem := ""
			if x.err != nil {
				problem = x.err.Error()
			}
			add(x.line, x.msgs, x.category, problem)
			return nil
		})
		return out, err
	}
	rows, err := readRows(r, name, m)
	for _, x := range rows {
		add(x.line, x.msgs, x.category, x.err)
	}
	return out, err
}

// Columns are the columns of a CSV file, or the fields of a JSONL file's first object. Other
// formats have none.
func Columns(r io.Reader, format string) ([]string, error) {
	r = skipBOM(r)
	switch format {
	case "csv":
		cr := csv.NewReader(r)
		header, err := cr.Read()
		if err != nil {
			return nil, fmt.Errorf("read CSV header: %w", err)
		}
		for i := range header {
			header[i] = strings.TrimSpace(header[i])
		}
		return header, nil
	case "jsonl":
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		for sc.Scan() {
			var obj map[string]json.RawMessage
			if json.Unmarshal(sc.Bytes(), &obj) == nil && len(obj) > 0 {
				return slices.Sorted(maps.Keys(obj)), nil
			}
		}
		return nil, sc.Err()
	}
	return nil, nil
}

// skipBOM drops the byte-order mark that Excel puts before a UTF-8 CSV, which would otherwise
// be part of the first column's name.
func skipBOM(r io.Reader) io.Reader {
	b := bufio.NewReader(r)
	if p, _ := b.Peek(3); string(p) == "\uFEFF" {
		b.Discard(3)
	}
	return b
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
		// A missing answer is allowed, unless the mapping requires one: distillation can fill
		// it later.
		if a, ok := get(m.AssistantField); ok && strings.TrimSpace(a) != "" {
			msgs = append(msgs, curation.Message{Role: "assistant", Content: a})
		} else if m.RequireAnswer {
			return msgs, fmt.Sprintf("missing or empty %q", m.AssistantField)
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
	for line := 1; !m.full(len(out)) && sc.Scan(); line++ {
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
	for !m.full(len(out)) {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			var pe *csv.ParseError
			if !errors.As(err, &pe) {
				return out, err // reading failed, not this row
			}
			out = append(out, row{line: pe.StartLine, err: err.Error()})
			continue
		}
		line, _ := cr.FieldPos(0)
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
func readTranscript(r io.Reader, m Mapping) ([]row, error) {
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
	for line := 1; !m.full(len(out)) && sc.Scan(); line++ {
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
