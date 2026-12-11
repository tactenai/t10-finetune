package harness

import (
	"context"
	"fmt"
	"regexp"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/sales"
)

// OfflineExtractor is a keyword extractor posing as a model, for evaluating without keys or
// cost. It reads only what a model is given: the rendered context (roster lines) and the
// sentence, plus the pack named in the tool's description. It never sees snapshots or labels.
type OfflineExtractor struct {
	Label string                 // model name to report
	Packs map[string]*sales.Pack // by "<id>@<version>"
}

var packRef = regexp.MustCompile(`pack (\S+@\d+)`)

// Name implements Model.
func (o OfflineExtractor) Name() string {
	if o.Label == "" {
		return "offline-extractor"
	}
	return o.Label
}

// Step implements Model: one propose_mutations call, or a text answer if it can't.
func (o OfflineExtractor) Step(_ context.Context, req StepRequest) (StepResult, error) {
	var system, user string
	for _, m := range req.Messages {
		switch m.Role {
		case "system":
			system = m.Content
		case "user":
			user = m.Content
		}
	}
	var pack *sales.Pack
	for _, t := range req.Tools {
		if t.Name == sales.ToolName {
			if m := packRef.FindStringSubmatch(t.Description); m != nil {
				pack = o.Packs[m[1]]
			}
		}
	}
	_, utt, err := sales.ParseUserMessage(user)
	if pack == nil || err != nil {
		return StepResult{CostKnown: true, Message: curation.Message{Role: "assistant", Content: "(offline extractor) no pack or sentence to read"}}, nil
	}
	l := sales.BlindExtractWith(pack, sales.ParseRoster(system), utt)
	return StepResult{CostKnown: true, Message: curation.Message{Role: "assistant",
		ToolCalls: []curation.ToolCall{{ID: fmt.Sprintf("call_%d", len(req.Messages)), Name: sales.ToolName, Arguments: l.Args()}}}}, nil
}
