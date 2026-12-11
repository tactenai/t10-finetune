// Package projectcfg is a fine-tune project's settings: what ft.yaml holds in a local
// workspace, and what the t10 module keeps in its projects table. Domain code reads them
// through Source, so it doesn't know which it runs in.
package projectcfg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"t10-finetune/internal/llm"
)

// Settings are a project's shared settings.
type Settings struct {
	// Reviewers lists who may make review changes in this project; empty allows anyone
	// locally. In the module they are user IDs, and empty allows no one.
	Reviewers []string `yaml:"reviewers"`
	// Operators lists who may build datasets and start jobs in the review app.
	Operators []string   `yaml:"operators"`
	LLM       LLMConfig  `yaml:"llm"`
	Judge     *LLMConfig `yaml:"judge"` // defaults to LLM
	Agent     *LLMConfig `yaml:"agent"` // defaults to LLM
}

// LLMConfig selects a model for generation, judging or the agent.
type LLMConfig struct {
	Model       string      `yaml:"model"`
	BaseURLEnv  string      `yaml:"base_url_env"` // default FT_LLM_BASE_URL
	APIKeyEnv   string      `yaml:"api_key_env"`  // default FT_LLM_API_KEY
	Pricing     llm.Pricing `yaml:"pricing"`
	MaxTokens   int         `yaml:"max_tokens"`
	Temperature float64     `yaml:"temperature"`
	SpendLimit  float64     `yaml:"spend_limit_usd"` // per job; 0 = unlimited
}

// Role returns the model settings for "llm", "judge" or "agent".
func (s *Settings) Role(role string) LLMConfig {
	switch {
	case role == "judge" && s.Judge != nil:
		return *s.Judge
	case role == "agent" && s.Agent != nil:
		return *s.Agent
	}
	return s.LLM
}

// Source gives a project's settings.
type Source interface {
	Settings(ctx context.Context) (*Settings, error)
}

// Files reads settings from YAML files, later files overriding earlier ones, as a local
// project's ft.yaml and ft.local.yaml. Missing files are skipped; unknown keys are errors,
// except the per-person ones a local file may hold (Extra).
type Files struct {
	Paths []string
	// Extra receives the keys Settings doesn't have, such as the CLI's `reviewer:`. Nil
	// refuses them.
	Extra any
}

// Settings reads the files.
func (f Files) Settings(context.Context) (*Settings, error) {
	s := &Settings{}
	for _, path := range f.Paths {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := Decode(data, s, f.Extra); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	return s, nil
}

// settingsKeys are the top-level keys Settings owns.
var settingsKeys = map[string]bool{"reviewers": true, "operators": true, "llm": true, "judge": true, "agent": true}

// Decode reads YAML into s and the other top-level keys into extra (which may be nil),
// refusing keys neither has. Each part is decoded strictly, so a misspelled key is an error.
func Decode(data []byte, s *Settings, extra any) error {
	if extra == nil {
		return strictDecode(data, s)
	}
	var keys map[string]yaml.Node
	if err := yaml.Unmarshal(data, &keys); err != nil {
		return err
	}
	mine, theirs := map[string]yaml.Node{}, map[string]yaml.Node{}
	for k, v := range keys {
		if settingsKeys[k] {
			mine[k] = v
		} else {
			theirs[k] = v
		}
	}
	if err := reencode(mine, s); err != nil {
		return err
	}
	return reencode(theirs, extra)
}

func reencode(m map[string]yaml.Node, dst any) error {
	if len(m) == 0 {
		return nil
	}
	b, err := yaml.Marshal(m)
	if err != nil {
		return err
	}
	return strictDecode(b, dst)
}

func strictDecode(data []byte, dst any) error {
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(dst); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// Marshal writes settings as the YAML a project row or ft.yaml holds, without the reviewer
// and operator lists (a project row keeps those in their own columns).
func Marshal(s *Settings) ([]byte, error) {
	c := *s
	c.Reviewers, c.Operators = nil, nil
	return yaml.Marshal(struct {
		LLM   LLMConfig  `yaml:"llm"`
		Judge *LLMConfig `yaml:"judge,omitempty"`
		Agent *LLMConfig `yaml:"agent,omitempty"`
	}{c.LLM, c.Judge, c.Agent})
}

// ProjectFiles are a local project's settings files: the workspace's ft.local.yaml (a
// person's settings for every project), then the project's ft.yaml and ft.local.yaml.
func ProjectFiles(workspaceRoot, dir string) []string {
	paths := []string{filepath.Join(dir, "ft.yaml"), filepath.Join(dir, "ft.local.yaml")}
	if workspaceRoot != "" {
		paths = append([]string{filepath.Join(workspaceRoot, "ft.local.yaml")}, paths...)
	}
	return paths
}
