package projectcfg

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFilesLaterOverridesAndExtra(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "ft.yaml"), []byte("reviewers: [felix]\noperators: [ana]\nllm:\n  model: m1\n  spend_limit_usd: 5\njudge:\n  model: j1\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "ft.local.yaml"), []byte("reviewer: felix\nllm:\n  model: m2\n"), 0o644)
	var extra struct {
		Reviewer string `yaml:"reviewer"`
	}
	s, err := Files{Paths: ProjectFiles("", dir), Extra: &extra}.Settings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if extra.Reviewer != "felix" || s.LLM.Model != "m2" || s.Reviewers[0] != "felix" || s.Operators[0] != "ana" {
		t.Fatalf("%+v %+v", s, extra)
	}
	if s.Role("judge").Model != "j1" || s.Role("agent").Model != "m2" {
		t.Fatalf("roles: %+v", s)
	}
}

func TestUnknownKeyRefused(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "ft.yaml"), []byte("reviewrs: [felix]\n"), 0o644)
	var extra struct {
		Reviewer string `yaml:"reviewer"`
	}
	_, err := Files{Paths: ProjectFiles("", dir), Extra: &extra}.Settings(context.Background())
	if err == nil || !strings.Contains(err.Error(), "reviewrs") {
		t.Fatalf("got %v", err)
	}
	if _, err := (Files{Paths: []string{filepath.Join(dir, "ft.yaml")}}).Settings(context.Background()); err == nil {
		t.Fatal("unknown key accepted without Extra")
	}
}

func TestMarshalLeavesOutMembers(t *testing.T) {
	in := &Settings{Reviewers: []string{"usr_1"}, Operators: []string{"usr_2"}, LLM: LLMConfig{Model: "smart", SpendLimit: 3}}
	b, err := Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "usr_") {
		t.Fatalf("members in settings: %s", b)
	}
	var out Settings
	if err := Decode(b, &out, nil); err != nil || out.LLM.Model != "smart" || out.LLM.SpendLimit != 3 {
		t.Fatalf("%+v %v", out, err)
	}
}
