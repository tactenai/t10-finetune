// Package parse turns a model's raw completion text into an assistant message with tool
// calls, for base models whose sampling API returns text (River). Each chat-template family
// writes calls its own way; a parser is registered per family and models map to families by
// name. A model without a parser cannot be used for rollouts.
package parse

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"t10-finetune/internal/curation"
)

// ErrNoParser means no tool-call format is registered for a base model.
var ErrNoParser = errors.New("no tool-call parser for this base model")

// Parser extracts tool calls from completion text and writes them back in the same format.
type Parser interface {
	// Name identifies the template family, e.g. "hermes".
	Name() string
	// Parse returns the text outside tool calls and the calls in order. Malformed calls are
	// an error: the caller records them as invalid calls rather than guessing.
	Parse(text string) (content string, calls []curation.ToolCall, err error)
	// Format renders calls the way the model emits them (used to check round trips).
	Format(content string, calls []curation.ToolCall) string
}

// MalformedError describes a call that could not be parsed, with the offending text.
type MalformedError struct {
	Family string
	Index  int
	Text   string
	Err    error
}

func (e *MalformedError) Error() string {
	t := e.Text
	if len(t) > 200 {
		t = t[:200] + "…"
	}
	return fmt.Sprintf("%s tool call %d is malformed (%v): %s", e.Family, e.Index+1, e.Err, t)
}

func (e *MalformedError) Unwrap() error { return e.Err }

var (
	families = map[string]Parser{}
	prefixes = map[string]string{} // model id prefix (lowercase) -> family
)

// Register adds a parser family.
func Register(p Parser) { families[p.Name()] = p }

// MapModels maps base model id prefixes (case-insensitive) to a registered family.
func MapModels(family string, modelPrefixes ...string) {
	for _, m := range modelPrefixes {
		prefixes[strings.ToLower(m)] = family
	}
}

// For returns the parser for a base model, choosing the longest matching prefix.
func For(model string) (Parser, error) {
	m := strings.ToLower(model)
	best := ""
	for p := range prefixes {
		if strings.HasPrefix(m, p) && len(p) > len(best) {
			best = p
		}
	}
	if best == "" {
		return nil, fmt.Errorf("%s: %w", model, ErrNoParser)
	}
	return families[prefixes[best]], nil
}

// Families lists the registered families with their model prefixes, for error messages.
func Families() map[string][]string {
	out := map[string][]string{}
	for p, f := range prefixes {
		out[f] = append(out[f], p)
	}
	for f := range out {
		sort.Strings(out[f])
	}
	return out
}

func callID(i int) string { return fmt.Sprintf("call_%d", i+1) }

// compactObject checks that raw is a JSON object and returns it compacted.
func compactObject(raw []byte) (json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return json.RawMessage("{}"), nil
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("arguments are not a JSON object: %w", err)
	}
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func init() {
	Register(Hermes{})
	Register(Llama3{})
	// Qwen 2.5 and later use Hermes-style <tool_call> blocks.
	MapModels("hermes", "Qwen/", "NousResearch/Hermes")
	MapModels("llama3", "meta-llama/Llama-3.1", "meta-llama/Llama-3.2", "meta-llama/Llama-3.3", "meta-llama/Meta-Llama-3.1")
}
