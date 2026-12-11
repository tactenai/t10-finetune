// Package toolschema checks tool-call arguments against a tool's JSON input schema. The
// harness runner and the session quality rules both use it, so a call counted invalid in a
// rollout is the same call flagged in review.
package toolschema

import (
	"encoding/json"
	"fmt"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"

	"t10-finetune/internal/curation"
)

var (
	mu    sync.Mutex
	cache = map[string]*jsonschema.Resolved{}
)

func resolve(schema json.RawMessage) (*jsonschema.Resolved, error) {
	key := string(schema)
	mu.Lock()
	defer mu.Unlock()
	if r, ok := cache[key]; ok {
		return r, nil
	}
	var s jsonschema.Schema
	if len(schema) > 0 {
		if err := json.Unmarshal(schema, &s); err != nil {
			return nil, fmt.Errorf("tool schema is not valid JSON Schema: %w", err)
		}
	}
	r, err := s.Resolve(nil)
	if err != nil {
		return nil, fmt.Errorf("tool schema cannot be used: %w", err)
	}
	cache[key] = r
	return r, nil
}

// Validate checks that args is a JSON object matching the tool's input schema.
func Validate(def curation.ToolDef, args json.RawMessage) error {
	return ValidateSchema(def.InputSchema, args)
}

// ValidateSchema checks that args is a JSON object matching a JSON Schema.
func ValidateSchema(schema, args json.RawMessage) error {
	var v any
	if err := json.Unmarshal(args, &v); err != nil {
		return fmt.Errorf("arguments are not JSON: %w", err)
	}
	if _, ok := v.(map[string]any); !ok {
		return fmt.Errorf("arguments must be a JSON object")
	}
	r, err := resolve(schema)
	if err != nil {
		return err
	}
	if err := r.Validate(v); err != nil {
		return err
	}
	return nil
}
