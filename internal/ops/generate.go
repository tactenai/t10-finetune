package ops

import (
	"context"
	"fmt"
	"os"
	"strings"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/quality"
	"t10-finetune/internal/sourcing"
)

// SeedsInput expands expert-written seeds into drafts (ft source generate seeds).
type SeedsInput struct {
	SeedIDs      []string `json:"seed_ids,omitempty"`
	SeedFile     string   `json:"seed_file,omitempty"`
	N            int      `json:"n"`
	SeedsPerCall int      `json:"seeds_per_call"`
	Category     string   `json:"category,omitempty"`
	Instructions string   `json:"instructions,omitempty"`
}

// GenerateSeeds imports a seed file (approving each seed that passes the automatic checks, as
// its reviewer's), then generates N drafts from the seeds.
func GenerateSeeds(ctx context.Context, e *Env, in SeedsInput) (*sourcing.GenReport, error) {
	ids := in.SeedIDs
	if in.SeedFile != "" {
		// Seed files are expert-written: import them as manual records by the reviewer.
		who, err := e.Reviewer()
		if err != nil {
			return nil, err
		}
		rep, err := sourcing.ImportFile(ctx, e.Store, in.SeedFile, sourcing.Mapping{Category: in.Category})
		if err != nil {
			return nil, err
		}
		if len(rep.Errors) > 0 {
			return nil, fmt.Errorf("%s: %d seed rows could not be read (first: line %d: %s)", in.SeedFile, len(rep.Errors), rep.Errors[0].Line, rep.Errors[0].Reason)
		}
		qc, err := e.Quality("")
		if err != nil {
			return nil, err
		}
		for _, id := range rep.Created {
			// Seeds count as reviewed by their author, but only once the automatic checks
			// pass: a seed copied from the test set must not become training data.
			st, err := quality.Recheck(ctx, e.Store, qc, id)
			if err != nil {
				return nil, err
			}
			if st.Excluded {
				fmt.Fprintf(e.Out, "seed %s flagged (%s): left as a draft, still used for generation\n", id, strings.Join(st.Flags, ", "))
				continue
			}
			if err := e.Store.SetState(ctx, who, id, curation.StateApproved, "expert-written seed"); err != nil {
				return nil, err
			}
		}
		ids = append(ids, rep.Created...)
		fmt.Fprintf(e.Out, "imported %d seeds from %s\n", len(rep.Created), in.SeedFile)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("give seeds with --seed-file or --seeds")
	}
	c, err := e.Client("llm")
	if err != nil {
		return nil, err
	}
	est := c.EstimateJob(in.N, 600*min(in.SeedsPerCall, len(ids))+400)
	if err := e.Confirm(fmt.Sprintf("generate %d drafts from %d seeds", in.N, len(ids)), est, c.Budget.LimitUSD); err != nil {
		return nil, err
	}
	g := &sourcing.Generator{Store: e.Store, Client: c, Instructions: in.Instructions, Progress: e.Progress}
	rep, err := g.ExpandSeeds(ctx, sourcing.SeedOptions{SeedIDs: ids, N: in.N, SeedsPerCall: in.SeedsPerCall, Category: in.Category})
	return rep, reportGen(e, rep, err, "created")
}

// BriefInput writes drafts from a description of the assistant (ft source generate brief).
type BriefInput struct {
	Brief        string   `json:"brief"`
	Topics       []string `json:"topics,omitempty"`
	Examples     string   `json:"examples,omitempty"`
	N            int      `json:"n"`
	Category     string   `json:"category,omitempty"`
	Instructions string   `json:"instructions,omitempty"`
}

// GenerateBrief writes N drafts from a brief, spread across its topics.
func GenerateBrief(ctx context.Context, e *Env, in BriefInput) (*sourcing.GenReport, error) {
	if strings.TrimSpace(in.Brief) == "" {
		return nil, fmt.Errorf("describe the assistant")
	}
	examples, err := sourcing.ParseExamples(in.Examples)
	if err != nil {
		return nil, fmt.Errorf("examples: %w", err)
	}
	c, err := e.Client("llm")
	if err != nil {
		return nil, err
	}
	est := c.EstimateJob(in.N, len(in.Brief)+len(in.Examples)+800)
	what := fmt.Sprintf("generate %d drafts from a brief", in.N)
	if len(in.Topics) > 0 {
		what += fmt.Sprintf(" across %d topics", len(in.Topics))
	}
	if err := e.Confirm(what, est, c.Budget.LimitUSD); err != nil {
		return nil, err
	}
	g := &sourcing.Generator{Store: e.Store, Client: c, Instructions: in.Instructions, Progress: e.Progress}
	rep, err := g.FromBrief(ctx, sourcing.BriefOptions{Brief: in.Brief, Topics: in.Topics, Examples: examples, N: in.N, Category: in.Category})
	return rep, reportGen(e, rep, err, "created")
}

// DocsInput generates question-and-answer drafts grounded in documents (ft source generate docs).
type DocsInput struct {
	Paths []string `json:"paths"`
	// Names are what the drafts call a path's document (by default its file name).
	Names        map[string]string `json:"-"`
	PerPassage   int               `json:"per_passage"`
	MaxPassages  int               `json:"max_passages,omitempty"`
	ChunkChars   int               `json:"chunk_chars"`
	Category     string            `json:"category,omitempty"`
	Instructions string            `json:"instructions,omitempty"`
}

// GenerateDocs generates drafts from document passages.
func GenerateDocs(ctx context.Context, e *Env, in DocsInput) (*sourcing.GenReport, error) {
	passages := 0
	for _, f := range in.Paths {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		passages += len(sourcing.SplitPassages(string(data), in.ChunkChars))
	}
	if in.MaxPassages > 0 && passages > in.MaxPassages {
		passages = in.MaxPassages
	}
	c, err := e.Client("llm")
	if err != nil {
		return nil, err
	}
	est := c.EstimateJob(passages, in.ChunkChars+500)
	if err := e.Confirm(fmt.Sprintf("generate about %d Q&A drafts from %d passages", passages*in.PerPassage, passages), est, c.Budget.LimitUSD); err != nil {
		return nil, err
	}
	g := &sourcing.Generator{Store: e.Store, Client: c, Instructions: in.Instructions, Progress: e.Progress}
	rep, err := g.GenerateFromDocuments(ctx, sourcing.DocOptions{Paths: in.Paths, Names: in.Names, PerPassage: in.PerPassage, MaxPassages: in.MaxPassages, ChunkChars: in.ChunkChars, Category: in.Category})
	return rep, reportGen(e, rep, err, "created")
}

// DistillInput has a teacher model answer drafts that have no answer yet (ft source distill).
type DistillInput struct {
	Limit int `json:"limit,omitempty"`
}

// Distill answers waiting drafts with the teacher model.
func Distill(ctx context.Context, e *Env, in DistillInput) (*sourcing.GenReport, error) {
	recs, err := e.Store.List(ctx, curation.Filter{States: []curation.State{curation.StateDraft}})
	if err != nil {
		return nil, err
	}
	todo, chars := 0, 0
	for _, r := range recs {
		if sourcing.NeedsAnswer(r) {
			todo++
			for _, m := range r.Messages {
				chars += len(m.Content)
			}
		}
	}
	if in.Limit > 0 && todo > in.Limit {
		todo = in.Limit
	}
	if todo == 0 {
		fmt.Fprintln(e.Out, "no draft records are waiting for an answer")
		return &sourcing.GenReport{}, nil
	}
	c, err := e.Client("llm")
	if err != nil {
		return nil, err
	}
	if err := e.Confirm(fmt.Sprintf("distill answers for %d records", todo), c.EstimateJob(todo, chars/max(todo, 1)+200), c.Budget.LimitUSD); err != nil {
		return nil, err
	}
	g := &sourcing.Generator{Store: e.Store, Client: c, Progress: e.Progress}
	rep, err := g.Distill(ctx, sourcing.DistillOptions{Limit: in.Limit})
	return rep, reportGen(e, rep, err, "answered")
}

func reportGen(e *Env, rep *sourcing.GenReport, err error, verb string) error {
	if rep != nil {
		fmt.Fprintf(e.Out, "%s %d draft records, skipped %d unusable replies, spent $%.4f\n", verb, len(rep.Created), rep.Skipped, rep.CostUSD)
		if rep.Stopped != "" {
			fmt.Fprintf(e.Out, "stopped early: %s (records made so far are kept)\n", rep.Stopped)
		}
	}
	return err
}
