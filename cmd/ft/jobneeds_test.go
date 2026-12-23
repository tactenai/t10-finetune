package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"t10-finetune/internal/projectcfg"
)

// TestJobNeeds: a kind lists the settings it lacks by name, a judge-free quality run doesn't
// need the judge, a fake-provider run needs nothing, and a set key is never named or shown.
func TestJobNeeds(t *testing.T) {
	const secret = "sk-live-do-not-show-0123"
	t.Setenv("FT_LLM_BASE_URL", "")
	t.Setenv("FT_LLM_API_KEY", secret)
	t.Setenv("RIVER_API_KEY", "")
	dir := t.TempDir()
	cfg := &Config{Settings: projectcfg.Settings{LLM: projectcfg.LLMConfig{Model: "teacher-1"}}}
	needs := jobNeeds(cfg, dir)
	got := needs("source.generate.extraction", nil)
	if !slices.Equal(got, []string{"FT_LLM_BASE_URL"}) {
		t.Errorf("extraction needs %v", got)
	}
	if got := needs("quality.run", json.RawMessage(`{"no_judge":true}`)); len(got) != 0 {
		t.Errorf("a judge-free quality run needs %v", got)
	}
	cfg.Judge = &projectcfg.LLMConfig{APIKeyEnv: "JUDGE_KEY"}
	if got := needs("quality.run", nil); !slices.Equal(got, []string{"judge.model in ft.yaml", "FT_LLM_BASE_URL", "JUDGE_KEY"}) {
		t.Errorf("quality run needs %v", got)
	}
	os.MkdirAll(filepath.Join(dir, "configs"), 0o755)
	os.WriteFile(filepath.Join(dir, "configs", "fake.yaml"), []byte("name: x\nbase_model: b\nprovider: fake\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "configs", "river.yaml"), []byte("name: x\nbase_model: b\nprovider: river\n"), 0o644)
	if got := needs("run.submit", json.RawMessage(`{"config":"configs/fake.yaml"}`)); len(got) != 0 {
		t.Errorf("a fake-provider run needs %v", got)
	}
	if got := needs("run.submit", json.RawMessage(`{"config":"configs/river.yaml"}`)); !slices.Contains(got, "RIVER_API_KEY") {
		t.Errorf("a river run needs %v", got)
	}
	for _, kind := range []string{"source.generate.seeds", "quality.run", "agent.bulk", "run.submit"} {
		for _, n := range needs(kind, nil) {
			if n == secret {
				t.Errorf("%s names the key's value", kind)
			}
		}
	}
}
