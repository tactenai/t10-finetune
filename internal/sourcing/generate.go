package sourcing

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
)

// Versioned prompts. Bump Version whenever the text changes; the ref is stored in provenance.
var (
	SeedExpandPrompt = &llm.Prompt{ID: "seed-expand", Version: 1,
		System: `You create training examples for fine-tuning a chat model.
Study the seed examples: match their task, tone, format and quality, but vary the topic, wording and difficulty.
FORMAT: messages-json
Reply with only a JSON object: {"messages":[{"role":"user","content":"..."},{"role":"assistant","content":"..."}]}`,
		User: `Seed examples:
{{range .Seeds}}---
{{range .Messages}}{{.Role}}: {{.Content}}
{{end}}{{end}}---
{{if .Instructions}}Extra instructions: {{.Instructions}}
{{end}}Write one new example ({{.N}} of a batch, make it different from the seeds).`}

	DocQAPrompt = &llm.Prompt{ID: "doc-qa", Version: 1,
		System: `You create question-and-answer training examples grounded in a source passage.
Every answer must be fully supported by the passage. Do not add facts that are not in it.
FORMAT: qa-list-json
Reply with only a JSON array: [{"question":"...","answer":"..."}]`,
		User: `Source passage:
"""
{{.Passage}}
"""
{{if .Instructions}}Extra instructions: {{.Instructions}}
{{end}}Write {{.K}} distinct question-and-answer pairs a user might ask about this passage.`}

	DistillPrompt = &llm.Prompt{ID: "distill", Version: 1,
		System: `{{if .System}}{{.System}}{{else}}You are a helpful, accurate assistant. Answer the user's request as well as possible.{{end}}`,
		User:   `{{.User}}`}
)

// Generator runs model-based sourcing jobs against the store.
type Generator struct {
	Store  *curation.Store
	Client *llm.Client
	// Instructions are extra guidance appended to every prompt (e.g. from a sourcing config).
	Instructions string
	// Progress, when set, is told after each item how many of the total are done.
	Progress func(done, total int)
}

// tick reports progress after an item.
func (g *Generator) tick(done, total int) {
	if g.Progress != nil {
		g.Progress(done, total)
	}
}

// cancelled stops between items when ctx is done: what was made so far is kept, and the
// report says why it stopped.
func cancelled(ctx context.Context, rep *GenReport) error {
	if err := ctx.Err(); err != nil {
		rep.Stopped = "cancelled"
		return err
	}
	return nil
}

// GenReport summarizes a generation job. Records created before a stop are kept.
type GenReport struct {
	Created []string `json:"created"`
	Skipped int      `json:"skipped"` // model replies that could not be parsed into valid records
	Stopped string   `json:"stopped,omitempty"`
	CostUSD float64  `json:"cost_usd"`
}

func (g *Generator) author(prefix string) curation.Author {
	return curation.Author{Name: prefix + ":" + g.Client.Model.Name(), Kind: curation.System}
}

// stop converts a budget error into a recorded stop; other errors are returned.
func stop(rep *GenReport, err error) error {
	if errors.Is(err, llm.ErrBudgetExhausted) {
		rep.Stopped = err.Error()
		return nil
	}
	return err
}

// SeedOptions configures seed expansion.
type SeedOptions struct {
	SeedIDs      []string
	N            int
	SeedsPerCall int // how many seeds each prompt shows (default 3)
	Category     string
}

// ExpandSeeds generates up to N draft records from the given seed records. Each new record
// links to the seeds its prompt showed and to the prompt version.
func (g *Generator) ExpandSeeds(ctx context.Context, o SeedOptions) (*GenReport, error) {
	if len(o.SeedIDs) == 0 {
		return nil, errors.New("no seed records given")
	}
	seeds, err := g.Store.List(ctx, curation.Filter{IDs: o.SeedIDs})
	if err != nil {
		return nil, err
	}
	if len(seeds) != len(o.SeedIDs) {
		return nil, fmt.Errorf("found %d of %d seed records", len(seeds), len(o.SeedIDs))
	}
	per := o.SeedsPerCall
	if per <= 0 {
		per = 3
	}
	if per > len(seeds) {
		per = len(seeds)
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
		var shown []*curation.Record
		var parents []string
		for j := 0; j < per; j++ {
			s := seeds[(i*per+j)%len(seeds)]
			shown = append(shown, s)
			parents = append(parents, s.ID)
		}
		res, err := g.Client.Run(ctx, "seed-expand", SeedExpandPrompt, map[string]any{
			"Seeds": shown, "N": i + 1, "Instructions": g.Instructions,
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
		cat := o.Category
		if cat == "" {
			cat = shown[0].Category
		}
		rec, err := g.Store.CreateRecord(ctx, g.author("generator"), curation.NewRecord{
			Messages: msgs, Category: cat,
			Provenance: curation.Provenance{Origin: curation.OriginSynthetic, Model: res.Model, PromptVersion: res.PromptVersion, ParentIDs: parents},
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
	return rep, nil
}

// DocOptions configures document-grounded generation.
type DocOptions struct {
	Paths       []string
	Names       map[string]string // what records call a path's document; its file name by default
	PerPassage  int               // Q&A pairs requested per passage (default 3)
	MaxPassages int               // 0 = all
	ChunkChars  int               // passage size (default 1500)
	Category    string
}

// GenerateFromDocuments splits documents into passages and generates Q&A drafts grounded in
// each, storing the document path and passage on every record.
func (g *Generator) GenerateFromDocuments(ctx context.Context, o DocOptions) (*GenReport, error) {
	k := o.PerPassage
	if k <= 0 {
		k = 3
	}
	rep := &GenReport{}
	start := g.spent()
	defer func() { rep.CostUSD = g.spent() - start }()
	texts := make([]string, len(o.Paths))
	total := 0
	for i, path := range o.Paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return rep, err
		}
		texts[i] = string(data)
		total += len(SplitPassages(texts[i], o.ChunkChars))
	}
	if o.MaxPassages > 0 && total > o.MaxPassages {
		total = o.MaxPassages
	}
	done := 0
	defer func() { g.tick(done, total) }()
	for i, path := range o.Paths {
		name := cmp.Or(o.Names[path], filepath.Base(path))
		for pi, passage := range SplitPassages(texts[i], o.ChunkChars) {
			if o.MaxPassages > 0 && done >= o.MaxPassages {
				break
			}
			g.tick(done, total)
			if err := cancelled(ctx, rep); err != nil {
				return rep, err
			}
			done++
			res, err := g.Client.Run(ctx, "doc-qa", DocQAPrompt, map[string]any{"Passage": passage, "K": k, "Instructions": g.Instructions})
			if err != nil {
				done--
				if err := stop(rep, err); err != nil {
					return rep, err
				}
				return rep, nil
			}
			pairs, perr := parseQAList(res.Text)
			if perr != nil {
				rep.Skipped++
				continue
			}
			for _, qa := range pairs {
				rec, err := g.Store.CreateRecord(ctx, g.author("generator"), curation.NewRecord{
					Messages: []curation.Message{{Role: "user", Content: qa.Question}, {Role: "assistant", Content: qa.Answer}},
					Category: o.Category,
					Provenance: curation.Provenance{Origin: curation.OriginDocument, SourceRef: fmt.Sprintf("%s#passage-%d", name, pi+1),
						Passage: passage, Model: res.Model, PromptVersion: res.PromptVersion},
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
		}
	}
	return rep, nil
}

// DistillOptions configures distillation.
type DistillOptions struct {
	IDs   []string // empty = all draft records whose last message is from the user
	Limit int
}

// NeedsAnswer reports whether a record's last message is a user turn awaiting an answer.
func NeedsAnswer(r *curation.Record) bool {
	return len(r.Messages) > 0 && r.Messages[len(r.Messages)-1].Role == "user"
}

// Distill asks the teacher model to answer records that have prompts but no final answer.
// The answer is added as a new revision authored by "teacher:<model>", marking it model-generated.
func (g *Generator) Distill(ctx context.Context, o DistillOptions) (*GenReport, error) {
	f := curation.Filter{IDs: o.IDs}
	if len(o.IDs) == 0 {
		f.States = []curation.State{curation.StateDraft}
	}
	recs, err := g.Store.List(ctx, f)
	if err != nil {
		return nil, err
	}
	var todo []*curation.Record
	for _, r := range recs {
		if NeedsAnswer(r) && (o.Limit <= 0 || len(todo) < o.Limit) {
			todo = append(todo, r)
		}
	}
	rep := &GenReport{}
	start := g.spent()
	defer func() { rep.CostUSD = g.spent() - start }()
	i := 0
	defer func() { g.tick(i, len(todo)) }()
	for ; i < len(todo); i++ {
		r := todo[i]
		g.tick(i, len(todo))
		if err := cancelled(ctx, rep); err != nil {
			return rep, err
		}
		var msgs []llm.Message
		for _, m := range r.Messages {
			msgs = append(msgs, llm.Message{Role: m.Role, Content: m.Content})
		}
		if msgs[0].Role != "system" {
			sys, _ := DistillPrompt.Render(map[string]string{"System": "", "User": ""})
			msgs = append([]llm.Message{sys[0]}, msgs...)
		}
		res, err := g.Client.RunMessages(ctx, "distill", DistillPrompt.Ref(), msgs)
		if err != nil {
			if err := stop(rep, err); err != nil {
				return rep, err
			}
			break
		}
		if strings.TrimSpace(res.Text) == "" {
			rep.Skipped++
			continue
		}
		next := append(append([]curation.Message{}, r.Messages...), curation.Message{Role: "assistant", Content: strings.TrimSpace(res.Text)})
		teacher := curation.Author{Name: "teacher:" + res.Model, Kind: curation.System}
		if _, err := g.Store.AddRevision(ctx, teacher, r.ID, next, "model-generated answer ("+res.PromptVersion+")"); err != nil {
			return rep, err
		}
		rep.Created = append(rep.Created, r.ID)
	}
	return rep, nil
}

func (g *Generator) spent() float64 {
	if g.Client.Budget == nil {
		return 0
	}
	return g.Client.Budget.Spent()
}

// SplitPassages splits text on blank lines and packs paragraphs into passages of about
// size characters (default 1500).
func SplitPassages(text string, size int) []string {
	if size <= 0 {
		size = 1500
	}
	var out []string
	var cur strings.Builder
	for _, para := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n") {
		para = strings.TrimSpace(para)
		if para == "" {
			continue
		}
		if cur.Len() > 0 && cur.Len()+len(para) > size {
			out = append(out, cur.String())
			cur.Reset()
		}
		if cur.Len() > 0 {
			cur.WriteString("\n\n")
		}
		cur.WriteString(para)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// ParseMessagesJSON parses {"messages":[...]} from a model reply.
func ParseMessagesJSON(text string) ([]curation.Message, error) {
	var out struct {
		Messages []curation.Message `json:"messages"`
	}
	if err := json.Unmarshal([]byte(llm.StripFence(text)), &out); err != nil {
		return nil, err
	}
	if err := curation.ValidateMessages(out.Messages); err != nil {
		return nil, err
	}
	return out.Messages, nil
}

type qaPair struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

func parseQAList(text string) ([]qaPair, error) {
	var out []qaPair
	if err := json.Unmarshal([]byte(llm.StripFence(text)), &out); err != nil {
		return nil, err
	}
	return out, nil
}
