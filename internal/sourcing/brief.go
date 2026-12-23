package sourcing

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
)

// BriefPrompt writes one draft conversation from a person's description of the assistant.
var BriefPrompt = &llm.Prompt{ID: "brief-expand", Version: 1,
	System: `You create training examples for fine-tuning a chat model.
The person describes the assistant they want. Write one realistic conversation: a user's message and the assistant's reply, as that assistant would answer.
Vary the wording, the situation and the difficulty from one example to the next. Do not invent facts the description contradicts.
FORMAT: messages-json
Reply with only a JSON object: {"messages":[{"role":"user","content":"..."},{"role":"assistant","content":"..."}]}`,
	User: `The assistant:
"""
{{.Brief}}
"""
{{if .Topic}}Topic: {{.Topic}}
{{end}}{{if .Examples}}Examples of the tone and format wanted:
{{range .Examples}}---
{{range .Messages}}{{.Role}}: {{.Content}}
{{end}}{{end}}---
{{end}}{{if .Instructions}}Extra instructions: {{.Instructions}}
{{end}}Write one new example ({{.N}} of a batch, make it different from the others{{if .Topic}} on this topic{{end}}).`}

// BriefOptions configures generation from a brief.
type BriefOptions struct {
	Brief    string
	Topics   []string
	Examples []Example
	N        int
	Category string
}

// Example is one conversation shown to the model as a style example.
type Example struct {
	Messages []curation.Message
}

// ParseExamples reads conversations written as "User:" / "Assistant:" (or "System:") turns,
// separated by a line holding "---". A problem names its line.
func ParseExamples(text string) ([]Example, error) {
	var out []Example
	var cur []curation.Message
	flush := func(line int) error {
		if len(cur) == 0 {
			return nil
		}
		for i := range cur {
			cur[i].Content = strings.TrimSpace(cur[i].Content)
		}
		if err := curation.ValidateMessages(cur); err != nil {
			return fmt.Errorf("the conversation ending at line %d: %v", line, err)
		}
		out = append(out, Example{Messages: cur})
		cur = nil
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i, text := range lines {
		line := i + 1
		trimmed := strings.TrimSpace(text)
		if trimmed == "---" {
			if err := flush(line - 1); err != nil {
				return nil, err
			}
			continue
		}
		if role, rest, ok := turnPrefix(trimmed); ok {
			if role == "assistant" && (len(cur) == 0 || cur[len(cur)-1].Role == "system") {
				return nil, fmt.Errorf("line %d: an Assistant: turn needs a User: turn before it", line)
			}
			cur = append(cur, curation.Message{Role: role, Content: rest})
			continue
		}
		if len(cur) == 0 {
			if trimmed != "" {
				return nil, fmt.Errorf("line %d: text before the first User: or Assistant: turn", line)
			}
			continue
		}
		cur[len(cur)-1].Content += "\n" + text
	}
	if err := flush(len(lines)); err != nil {
		return nil, err
	}
	return out, nil
}

// TopicFor is the topic draft i (from 0) is written for: the topics in turn.
func TopicFor(topics []string, i int) string {
	if len(topics) == 0 {
		return ""
	}
	return topics[i%len(topics)]
}

// FromBrief writes up to N draft conversations from a description of the assistant, spreading
// them across the topics in turn. Replies that aren't a conversation are skipped and counted.
func (g *Generator) FromBrief(ctx context.Context, o BriefOptions) (*GenReport, error) {
	if strings.TrimSpace(o.Brief) == "" {
		return nil, errors.New("describe the assistant")
	}
	rep := &GenReport{}
	start := g.spent()
	defer func() { rep.CostUSD = g.spent() - start }()
	i := 0
	defer func() { g.tick(i, o.N) }()
	for ; i < o.N; i++ {
		g.tick(i, o.N)
		if err := cancelled(ctx, rep); err != nil {
			return rep, err
		}
		topic := TopicFor(o.Topics, i)
		res, err := g.Client.Run(ctx, "brief-expand", BriefPrompt, map[string]any{
			"Brief": o.Brief, "Topic": topic, "Examples": o.Examples, "N": i + 1, "Instructions": g.Instructions,
		})
		if err != nil {
			if err := stop(rep, err); err != nil {
				return rep, err
			}
			break
		}
		msgs, perr := ParseMessagesJSON(res.Text)
		if perr != nil {
			rep.Skipped++
			continue
		}
		ref := "brief"
		if topic != "" {
			ref = "brief: " + topic
		}
		rec, err := g.Store.CreateRecord(ctx, g.author("generator"), curation.NewRecord{
			Messages: msgs, Category: o.Category,
			Provenance: curation.Provenance{Origin: curation.OriginSynthetic, Model: res.Model, PromptVersion: res.PromptVersion, SourceRef: ref},
		})
		if errors.Is(err, curation.ErrInvalidMessages) {
			rep.Skipped++
			continue
		}
		if err != nil {
			return rep, err
		}
		rep.Created = append(rep.Created, rec.ID)
	}
	rep.CostUSD = g.spent() - start
	return rep, nil
}
