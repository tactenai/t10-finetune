package datasets

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"t10-finetune/internal/curation"
)

// Exporter writes canonical records in one provider's training format.
type Exporter interface {
	// Name identifies the format, e.g. "openai-chat".
	Name() string
	// Write writes records to w in the provider's format.
	Write(w io.Writer, recs []Record) error
}

var exporters = map[string]Exporter{}

// Register makes an exporter available by name. Provider packages call it from init.
func Register(e Exporter) { exporters[e.Name()] = e }

// Exporters lists registered format names.
func Exporters() []string {
	var out []string
	for k := range exporters {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// GetExporter returns a registered exporter.
func GetExporter(name string) (Exporter, error) {
	e, ok := exporters[name]
	if !ok {
		return nil, fmt.Errorf("unknown export format %q (have: %v)", name, Exporters())
	}
	return e, nil
}

// OpenAIChat is the chat-messages JSONL format used by OpenAI and most OpenAI-compatible
// fine-tuning services: one {"messages":[{"role","content"}...]} object per line.
type OpenAIChat struct{}

// Name implements Exporter.
func (OpenAIChat) Name() string { return "openai-chat" }

// Write implements Exporter.
func (OpenAIChat) Write(w io.Writer, recs []Record) error {
	enc := json.NewEncoder(w)
	for _, r := range recs {
		if err := enc.Encode(map[string]any{"messages": r.Messages}); err != nil {
			return err
		}
	}
	return nil
}

// SessionExporter is an exporter that can carry agent sessions: tool definitions, tool calls,
// tool results and which assistant turns are trained on.
type SessionExporter interface {
	Exporter
	WriteSessions(w io.Writer, recs []Record, toolSets map[string][]curation.ToolDef) error
}

// ErrNoToolSupport refuses exporting sessions in a format that can't represent them.
var ErrNoToolSupport = errors.New("this format can't carry tool calls")

// OpenAIChatTools writes the OpenAI chat fine-tuning format with tools: each line has the
// session's "tools" and its "messages" (assistant "tool_calls", role "tool" results), and
// every assistant message has "weight": 1 to train on it or 0 to keep it as context only.
type OpenAIChatTools struct{}

// Name implements Exporter.
func (OpenAIChatTools) Name() string { return "openai-chat-tools" }

// Write implements Exporter (records without tools).
func (e OpenAIChatTools) Write(w io.Writer, recs []Record) error {
	return e.WriteSessions(w, recs, nil)
}

// WriteSessions implements SessionExporter.
func (OpenAIChatTools) WriteSessions(w io.Writer, recs []Record, toolSets map[string][]curation.ToolDef) error {
	enc := json.NewEncoder(w)
	for _, r := range recs {
		msgs := curation.OpenAIMessages(r.Messages)
		for i, m := range r.Messages {
			if m.Role == "assistant" {
				weight := 0
				if m.Trained() {
					weight = 1
				}
				msgs[i]["weight"] = weight
			}
		}
		line := map[string]any{"messages": msgs}
		if r.ToolSet != "" {
			defs, ok := toolSets[r.ToolSet]
			if !ok {
				return fmt.Errorf("record %s: tool set %s is not in the dataset version", r.ID, r.ToolSet)
			}
			tools := make([]map[string]any, len(defs))
			for i, d := range defs {
				tools[i] = d.OpenAI()
			}
			line["tools"] = tools
		}
		if err := enc.Encode(line); err != nil {
			return err
		}
	}
	return nil
}

func init() {
	Register(OpenAIChat{})
	Register(OpenAIChatTools{})
}

// ExportResult lists the files written for upload.
type ExportResult struct {
	Format string            `json:"format"`
	Files  map[string]string `json:"files"` // split -> path
	Counts map[string]int    `json:"counts"`
}

// Export writes the train and validation splits in format e under dir. The test split is
// never exported: it is held out for evaluation.
func (v *Version) Export(e Exporter, dir string) (*ExportResult, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	res := &ExportResult{Format: e.Name(), Files: map[string]string{}, Counts: map[string]int{}}
	se, toolAware := e.(SessionExporter)
	sessions := 0
	for _, sp := range []string{Train, Val} {
		recs, err := v.Records(sp)
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			if r.IsSession() {
				sessions++
			}
		}
	}
	if sessions > 0 && !toolAware {
		return nil, fmt.Errorf("%w: %s can't export the %d agent sessions in this dataset; use openai-chat-tools", ErrNoToolSupport, e.Name(), sessions)
	}
	toolSets, err := v.ToolSets()
	if err != nil {
		return nil, err
	}
	for _, sp := range []string{Train, Val} {
		recs, err := v.Records(sp)
		if err != nil {
			return nil, err
		}
		if len(recs) == 0 {
			continue
		}
		path := filepath.Join(dir, fmt.Sprintf("%s.%s.jsonl", sp, e.Name()))
		f, err := os.Create(path)
		if err != nil {
			return nil, err
		}
		write := func() error { return e.Write(f, recs) }
		if toolAware {
			write = func() error { return se.WriteSessions(f, recs, toolSets) }
		}
		if err := write(); err != nil {
			f.Close()
			return nil, err
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
		res.Files[sp], res.Counts[sp] = path, len(recs)
	}
	return res, nil
}
