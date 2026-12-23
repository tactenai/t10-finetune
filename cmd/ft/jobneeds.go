package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/providers"
	"t10-finetune/internal/runs"

	"gopkg.in/yaml.v3"
)

// jobRoles are the model roles each job kind calls ("" none of the project's own).
var jobRoles = map[string][]string{
	"source.generate.extraction": {"llm"},
	"source.generate.seeds":      {"llm"},
	"source.generate.brief":      {"llm"},
	"source.distill":             {"llm"},
	"quality.run":                {"judge"},
	"quality.cross-check":        {"judge"},
	"agent.bulk":                 {"agent"},
	"round.start":                {"agent"},
}

// jobNeeds says what a job kind lacks to run for real where serve runs: ft.yaml model keys
// and environment variables, by name; never a value.
func jobNeeds(cfg *Config, dir string) func(kind string, in json.RawMessage) []string {
	return func(kind string, in json.RawMessage) []string {
		var x struct {
			NoJudge bool   `json:"no_judge"`
			Config  string `json:"config"`
			RunID   string `json:"run_id"`
			From    string `json:"from"`
		}
		json.Unmarshal(in, &x)
		var missing []string
		add := func(names ...string) {
			for _, n := range names {
				if n != "" && !strings.Contains(strings.Join(missing, "\x00"), n) {
					missing = append(missing, n)
				}
			}
		}
		for _, role := range jobRoles[kind] {
			if role == "judge" && x.NoJudge {
				continue
			}
			add(roleMissing(cfg, role)...)
		}
		provider := ""
		switch kind {
		case "run.submit":
			// Only its provider: the job reports anything else wrong with the config.
			if b, err := os.ReadFile(filepath.Join(dir, filepath.Clean("/"+x.Config))); x.Config != "" && err == nil {
				var rc struct {
					Provider string `yaml:"provider"`
				}
				if yaml.Unmarshal(b, &rc) == nil {
					provider = rc.Provider
				}
			}
		case "run.resubmit", "run.refresh", "run.cancel", "evaluation.run":
			id := x.RunID
			if kind == "run.resubmit" {
				id = x.From
			}
			if id != "" {
				if m, err := runs.Load(filepath.Join(dir, artifacts.Runs.Rel()), id); err == nil {
					provider = m.Provider
				}
			}
		}
		if provider != "" && provider != "fake" {
			add(providers.Missing(provider)...)
		}
		return missing
	}
}

// roleMissing are a model role's missing settings: its model in ft.yaml, then its endpoint
// and key variables.
func roleMissing(cfg *Config, role string) []string {
	lc := cfg.Role(role)
	var missing []string
	if lc.Model == "" {
		key := role
		if role != "llm" && cfg.Role("llm").Model == "" {
			key = "llm"
		}
		missing = append(missing, key+".model in ft.yaml")
	}
	urlEnv, keyEnv := lc.BaseURLEnv, lc.APIKeyEnv
	if urlEnv == "" {
		urlEnv = "FT_LLM_BASE_URL"
	}
	if keyEnv == "" {
		keyEnv = "FT_LLM_API_KEY"
	}
	for _, v := range []string{urlEnv, keyEnv} {
		if os.Getenv(v) == "" {
			missing = append(missing, v)
		}
	}
	return missing
}
