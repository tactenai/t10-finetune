package eval

import (
	"context"
	"strings"

	"t10-finetune/internal/llm"
	"t10-finetune/internal/quality"
)

// FakeModel is an offline stand-in for a hosted model, used with the fake provider. It
// answers prompts it "knows" with the known answer and anything else with a generic reply.
// Give the tuned model the dataset's answers and both models the sanity answers to simulate
// a fine-tune that learned the task without forgetting general ability.
type FakeModel struct {
	ModelName string
	Knows     map[string]string // normalized last user message -> answer
}

// NewFakeModel builds a fake that knows the given records' answers.
func NewFakeModel(name string, sets ...[]Record) *FakeModel {
	f := &FakeModel{ModelName: name, Knows: map[string]string{}}
	for _, recs := range sets {
		for _, ex := range ExamplesFrom("", recs) {
			f.Knows[quality.Normalize(llm.LastUser(ex.Prompt))] = ex.Reference
		}
	}
	return f
}

// Name implements Model.
func (f *FakeModel) Name() string { return f.ModelName }

// Generate implements Model.
func (f *FakeModel) Generate(_ context.Context, msgs []llm.Message, _ Settings) (string, error) {
	if a, ok := f.Knows[quality.Normalize(llm.LastUser(msgs))]; ok {
		return a, nil
	}
	return "I'm not sure. " + strings.TrimSpace("Please check the help center."), nil
}
