package runs

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	"t10-finetune/internal/eval"
	"t10-finetune/internal/providers"
)

// Config fully defines a fine-tuning run. One YAML file per run.
type Config struct {
	Name            string                    `yaml:"name" json:"name"`
	Provider        string                    `yaml:"provider" json:"provider"`
	BaseModel       string                    `yaml:"base_model" json:"base_model"`
	Method          string                    `yaml:"method" json:"method"`
	Hyperparameters providers.Hyperparameters `yaml:"hyperparameters" json:"hyperparameters"`
	ProviderOptions map[string]any            `yaml:"provider_options,omitempty" json:"provider_options,omitempty"`
	Dataset         string                    `yaml:"dataset" json:"dataset"`                           // version hash or unique prefix
	MaxTokens       int                       `yaml:"max_tokens,omitempty" json:"max_tokens,omitempty"` // per example; default the model's context
	SpendCapUSD     float64                   `yaml:"spend_cap_usd" json:"spend_cap_usd"`
	Seed            int64                     `yaml:"seed" json:"seed"`
	Eval            eval.Config               `yaml:"eval" json:"eval"`
	Gate            eval.Gate                 `yaml:"gate" json:"gate"`
}

// ConfigError lists every invalid field.
type ConfigError struct{ Problems []string }

func (e *ConfigError) Error() string {
	return "invalid run config:\n  - " + strings.Join(e.Problems, "\n  - ")
}

// LoadConfig reads and validates a run config. Unknown fields are errors, so a typo
// never silently falls back to a default.
func LoadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseConfig(b)
}

// ParseConfig parses and validates YAML.
func ParseConfig(b []byte) (*Config, error) {
	var c Config
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	var problems []string
	if err := dec.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		var te *yaml.TypeError
		if !errors.As(err, &te) {
			return nil, &ConfigError{Problems: []string{err.Error()}} // not parseable YAML
		}
		problems = append(problems, te.Errors...) // unknown or mistyped fields; keep checking the rest
	}
	if err := c.Validate(); err != nil {
		problems = append(problems, err.(*ConfigError).Problems...)
	}
	if len(problems) > 0 {
		return nil, &ConfigError{Problems: problems}
	}
	return &c, nil
}

// Validate checks every field and reports all problems at once. It makes no network calls.
func (c *Config) Validate() error {
	var p []string
	req := func(field, v string) {
		if strings.TrimSpace(v) == "" {
			p = append(p, field+": required")
		}
	}
	req("name", c.Name)
	req("provider", c.Provider)
	req("base_model", c.BaseModel)
	req("dataset", c.Dataset)
	if c.Provider != "" {
		known := false
		for _, n := range providers.Names() {
			if n == c.Provider {
				known = true
			}
		}
		if !known {
			p = append(p, fmt.Sprintf("provider: unknown provider %q (have: %s)", c.Provider, strings.Join(providers.Names(), ", ")))
		}
	}
	switch c.Method {
	case providers.MethodLoRA, providers.MethodFull:
	case "":
		p = append(p, "method: required (lora or full)")
	default:
		p = append(p, fmt.Sprintf("method: %q is not lora or full", c.Method))
	}
	h := c.Hyperparameters
	if h.Epochs < 0 || h.Epochs > 100 {
		p = append(p, "hyperparameters.epochs: must be between 0 (provider default) and 100")
	}
	if h.LearningRate < 0 || h.LearningRate >= 1 {
		p = append(p, "hyperparameters.learning_rate: must be in [0, 1)")
	}
	if h.BatchSize < 0 {
		p = append(p, "hyperparameters.batch_size: must not be negative")
	}
	if h.WarmupRatio < 0 || h.WarmupRatio >= 1 {
		p = append(p, "hyperparameters.warmup_ratio: must be in [0, 1)")
	}
	if h.LoRARank < 0 || h.LoRAAlpha < 0 || h.LoRADropout < 0 || h.LoRADropout >= 1 {
		p = append(p, "hyperparameters.lora_*: must not be negative; lora_dropout below 1")
	}
	if c.Method == providers.MethodFull && (h.LoRARank != 0 || h.LoRAAlpha != 0 || h.LoRADropout != 0) {
		p = append(p, "hyperparameters.lora_*: only apply to method lora")
	}
	if c.MaxTokens < 0 {
		p = append(p, "max_tokens: must not be negative")
	}
	if c.SpendCapUSD <= 0 {
		p = append(p, "spend_cap_usd: required and must be positive")
	}
	p = append(p, eval.Validate(c.Eval, c.Gate)...)
	if len(p) > 0 {
		return &ConfigError{Problems: p}
	}
	return nil
}
