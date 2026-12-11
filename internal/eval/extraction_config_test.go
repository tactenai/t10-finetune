package eval

import (
	"strings"
	"testing"
)

func TestValidateExtraction(t *testing.T) {
	base := Config{Mode: "extraction", Metrics: []MetricConfig{{Name: "exact", Type: "exact_match"}}, SanitySet: "s.jsonl",
		Extraction: &ExtractionConfig{Gold: []string{"data/gold/c74111-3.jsonl"}}}
	gate := Gate{MinF1Improvement: 0.05, HeldOutFloor: 0.3, MaxHeldOutDrop: 0.05, MaxSanityDrop: 0.05}
	if errs := Validate(base, gate); len(errs) != 0 {
		t.Fatalf("valid config: %v", errs)
	}
	empty := base
	empty.Extraction = &ExtractionConfig{}
	if errs := Validate(empty, gate); len(errs) != 1 || !strings.Contains(errs[0], "eval.extraction.gold") {
		t.Fatalf("empty gold: %v", errs)
	}
	bad := gate
	bad.HeldOutFloor, bad.MaxGuessIncrease = 1.5, -0.1
	errs := Validate(base, bad)
	if len(errs) != 2 || !strings.Contains(strings.Join(errs, ";"), "gate.held_out_floor") || !strings.Contains(strings.Join(errs, ";"), "gate.max_guess_increase") {
		t.Fatalf("out of range: %v", errs)
	}
	if (&ExtractionConfig{}).SandboxName() != "sales" {
		t.Fatal("default sandbox")
	}
	chat := Config{Metrics: []MetricConfig{{Name: "exact", Type: "exact_match"}}, SanitySet: "s.jsonl"}
	if errs := Validate(chat, Gate{Metric: "exact"}); len(errs) != 0 {
		t.Fatalf("chat: %v", errs)
	}
}
