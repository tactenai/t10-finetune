package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
)

// Agent proposes edits, bulk transformations, variants and guideline additions. Every write
// it makes is a proposal, a draft, or a pending suggestion: it has no operation that edits an
// existing record directly or changes a review decision.
type Agent struct {
	Store  *curation.Store
	Client *llm.Client
	// Corrections is how many recent reviewer corrections to show as examples (default 5).
	Corrections int
	// Progress, when set, is told after each record of a bulk pass how many are done.
	Progress func(done, total int)
}

// ErrCannotDecide is returned when asked to approve or reject: only people decide.
var ErrCannotDecide = errors.New("the agent cannot approve or reject records; only a reviewer can")

// ErrNoChange means the model returned the record unchanged.
var ErrNoChange = errors.New("the agent proposed no change")

// Author is the agent's identity in the audit trail.
func (a *Agent) Author() curation.Author {
	return curation.Author{Name: "agent:" + a.Client.Model.Name(), Kind: curation.Agent}
}

var decisionRe = []*regexp.Regexp{
	// "approve these", "please reject r_1", "accept all proposals"
	regexp.MustCompile(`(?i)^\s*(?:please\s+)?(?:approve|reject|accept)\b`),
	// "mark them approved", "set state to rejected", "move to approved"
	regexp.MustCompile(`(?i)\b(?:mark|set|move|change)\b.{0,40}\b(?:approved|rejected|needs[_ ]changes)\b`),
}

// asksForDecision reports whether an instruction asks the agent to make a review decision.
func asksForDecision(instruction string) bool {
	for _, re := range decisionRe {
		if re.MatchString(instruction) {
			return true
		}
	}
	return false
}

var editPrompt = &llm.Prompt{ID: "agent-edit", Version: 1,
	System: `You help expert reviewers fix training examples for a chat model.
Apply the reviewer's instruction to the record. Change only what the instruction asks; keep everything else exactly as it is.
{{if .Guidelines}}Follow these reviewer guidelines (v{{.GuidelineVersion}}):
{{.Guidelines}}
{{end}}{{if .Corrections}}Reviewers recently made these corrections to similar records; follow the same standards:
{{range .Corrections}}- before: {{.Before}}
  after:  {{.After}}
{{end}}{{end}}FORMAT: edit-json
Reply with only a JSON object: {"messages":[{"role":"...","content":"..."}...], "explanation":"<one sentence on what you changed>"}`,
	User: `{{if .Passage}}<source_passage>
{{.Passage}}
</source_passage>
{{end}}<record>
{{.RecordJSON}}
</record>
<instruction>
{{.Instruction}}
</instruction>`}

var variantsPrompt = &llm.Prompt{ID: "agent-variants", Version: 1,
	System: `You create new training examples derived from an approved example.
Each variant must be a correct, high-quality example in its own right: rephrase the user's request, change details, or make it harder, while keeping the same task and standards.
{{if .Guidelines}}Reviewer guidelines (v{{.GuidelineVersion}}):
{{.Guidelines}}
{{end}}FORMAT: variants-json
Reply with only a JSON array: [{"messages":[{"role":"...","content":"..."}...]}, ...]`,
	User: `{{if .Passage}}<source_passage>
{{.Passage}}
</source_passage>
{{end}}<record>
{{.RecordJSON}}
</record>
Write {{.N}} variants.`}

var guidelinePrompt = &llm.Prompt{ID: "agent-guideline", Version: 1,
	System: `You help reviewers keep their guidelines up to date.
Below are corrections reviewers made to training examples. Find the most common kind of correction and write ONE short guideline rule that would have prevented it.
Current guidelines:
{{if .Guidelines}}{{.Guidelines}}{{else}}(none yet){{end}}
FORMAT: guideline-json
Reply with only a JSON object: {"addition":"<one rule, one sentence>","evidence":"<which corrections show this, briefly>"}`,
	User: `{{range .Corrections}}- before: {{.Before}}
  after:  {{.After}}{{if .Reason}}
  reviewer's note: {{.Reason}}{{end}}
{{end}}`}

type correction struct{ Before, After, Reason string }

func (a *Agent) context(ctx context.Context, category string) (guidelines string, version int, corr []correction, err error) {
	if g, err := a.Store.CurrentGuideline(ctx, curation.GuidelineReview); err == nil {
		guidelines, version = g.Body, g.Version
	} else if !errors.Is(err, curation.ErrNotFound) {
		return "", 0, nil, err
	}
	n := a.Corrections
	if n == 0 {
		n = 5
	}
	pairs, err := a.Store.HumanCorrections(ctx, category, n)
	if err != nil {
		return "", 0, nil, err
	}
	for _, p := range pairs {
		corr = append(corr, correction{Before: lastAnswer(p[0].Messages), After: lastAnswer(p[1].Messages), Reason: p[1].Reason})
	}
	return guidelines, version, corr, nil
}

func lastAnswer(msgs []curation.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" {
			return oneLine(msgs[i].Content, 300)
		}
	}
	return ""
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// Propose asks the model to apply instruction to one record and stores the result as a
// pending proposal against the record's current revision.
func (a *Agent) Propose(ctx context.Context, recordID, instruction string) (*curation.Proposal, error) {
	return a.propose(ctx, recordID, instruction, "")
}

func (a *Agent) propose(ctx context.Context, recordID, instruction, batchID string) (*curation.Proposal, error) {
	if asksForDecision(instruction) {
		return nil, ErrCannotDecide
	}
	rec, err := a.Store.Get(ctx, recordID)
	if err != nil {
		return nil, err
	}
	guide, gv, corr, err := a.context(ctx, rec.Category)
	if err != nil {
		return nil, err
	}
	recJSON, _ := json.MarshalIndent(rec.Messages, "", "  ")
	res, err := a.Client.Run(ctx, "agent-edit", editPrompt, map[string]any{
		"Guidelines": guide, "GuidelineVersion": gv, "Corrections": corr,
		"Passage": rec.Provenance.Passage, "RecordJSON": string(recJSON), "Instruction": instruction,
	})
	if err != nil {
		return nil, err
	}
	var out struct {
		Messages    []curation.Message `json:"messages"`
		Explanation string             `json:"explanation"`
	}
	if err := json.Unmarshal([]byte(llm.StripFence(res.Text)), &out); err != nil {
		return nil, fmt.Errorf("agent reply was not valid JSON: %w", err)
	}
	if err := curation.ValidateMessages(out.Messages); err != nil {
		return nil, fmt.Errorf("agent reply: %w", err)
	}
	if sameMessages(out.Messages, rec.Messages) {
		return nil, ErrNoChange
	}
	return a.Store.CreateProposal(ctx, a.Author(), curation.ProposalInput{
		RecordID: rec.ID, BaseRev: rec.RevisionID, Messages: out.Messages, Explanation: out.Explanation,
		BatchID: batchID, Model: res.Model, CostUSD: res.CostUSD,
	})
}

func sameMessages(a, b []curation.Message) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Role != b[i].Role || strings.TrimSpace(a[i].Content) != strings.TrimSpace(b[i].Content) {
			return false
		}
	}
	return true
}

// BulkResult reports one pass over a batch.
type BulkResult struct {
	Batch     *curation.Batch
	Proposed  int
	NoChange  int
	Failed    map[string]string // record id → error
	Remaining int               // records in the batch not yet processed
	Stopped   string
}

// StartBulk records a bulk instruction over the given records and runs it on the first
// preview records only, so a reviewer can check the results before the whole set runs.
func (a *Agent) StartBulk(ctx context.Context, by curation.Author, instruction string, ids []string, preview int) (*BulkResult, error) {
	if asksForDecision(instruction) {
		return nil, ErrCannotDecide
	}
	if len(ids) == 0 {
		return nil, errors.New("no records match")
	}
	b, err := a.Store.CreateBatch(ctx, by, instruction, a.Client.Model.Name(), ids)
	if err != nil {
		return nil, err
	}
	return a.ContinueBulk(ctx, b.ID, preview)
}

// ContinueBulk runs the batch's instruction on up to limit records (0 = all) that have no
// proposal in this batch yet.
func (a *Agent) ContinueBulk(ctx context.Context, batchID string, limit int) (*BulkResult, error) {
	b, err := a.Store.GetBatch(ctx, batchID)
	if err != nil {
		return nil, err
	}
	done := map[string]bool{}
	for _, id := range b.DoneIDs {
		done[id] = true
	}
	res := &BulkResult{Batch: b, Failed: map[string]string{}}
	total := 0
	for _, id := range b.RecordIDs {
		if !done[id] {
			total++
		}
	}
	if limit > 0 && total > limit {
		total = limit
	}
	ran := 0
	tick := func() {
		if a.Progress != nil {
			a.Progress(ran, total)
		}
	}
	tick()
	var cancelled error
	for _, id := range b.RecordIDs {
		if done[id] {
			continue
		}
		if limit > 0 && ran >= limit {
			res.Remaining++
			continue
		}
		if res.Stopped == "" && ctx.Err() != nil {
			// Cancelled between records: the rest stays for `continue`.
			cancelled, res.Stopped = ctx.Err(), "cancelled"
		}
		if res.Stopped != "" {
			res.Remaining++
			continue
		}
		_, err := a.propose(ctx, id, b.Instruction, b.ID)
		switch {
		case err == nil:
			res.Proposed++
		case errors.Is(err, ErrNoChange):
			res.NoChange++
		case errors.Is(err, llm.ErrBudgetExhausted), ctx.Err() != nil:
			if ctx.Err() != nil {
				cancelled, res.Stopped = ctx.Err(), "cancelled"
			} else {
				res.Stopped = err.Error()
			}
			res.Remaining++
			continue // not processed: a later run picks it up
		default:
			res.Failed[id] = err.Error()
		}
		if err := a.Store.MarkBatchDone(ctx, b.ID, id); err != nil {
			return res, err
		}
		ran++
		tick()
	}
	return res, cancelled
}

// EstimateBulk is the worst-case cost of running instruction over the records.
func (a *Agent) EstimateBulk(ctx context.Context, ids []string) (float64, error) {
	recs, err := a.Store.List(ctx, curation.Filter{IDs: ids})
	if err != nil {
		return 0, err
	}
	chars := 0
	for _, r := range recs {
		for _, m := range r.Messages {
			chars += len(m.Content)
		}
		chars += len(r.Provenance.Passage)
	}
	return a.Client.EstimateJob(len(recs), chars/max(len(recs), 1)+1500), nil
}

// Variants creates n draft records derived from an approved record. They enter the store as
// drafts linked to the parent and go through quality checks and review like any draft.
func (a *Agent) Variants(ctx context.Context, recordID string, n int) ([]string, error) {
	rec, err := a.Store.Get(ctx, recordID)
	if err != nil {
		return nil, err
	}
	if rec.State != curation.StateApproved {
		return nil, fmt.Errorf("variants are made from approved records; %s is %s", rec.ID, rec.State)
	}
	guide, gv, _, err := a.context(ctx, rec.Category)
	if err != nil {
		return nil, err
	}
	recJSON, _ := json.MarshalIndent(rec.Messages, "", "  ")
	res, err := a.Client.Run(ctx, "agent-variants", variantsPrompt, map[string]any{
		"Guidelines": guide, "GuidelineVersion": gv, "Passage": rec.Provenance.Passage, "RecordJSON": string(recJSON), "N": n,
	})
	if err != nil {
		return nil, err
	}
	var out []struct {
		Messages []curation.Message `json:"messages"`
	}
	if err := json.Unmarshal([]byte(llm.StripFence(res.Text)), &out); err != nil {
		return nil, fmt.Errorf("agent reply was not valid JSON: %w", err)
	}
	var ids []string
	for i, v := range out {
		if i >= n {
			break
		}
		r, err := a.Store.CreateRecord(ctx, a.Author(), curation.NewRecord{
			Messages: v.Messages, Category: rec.Category,
			Provenance: curation.Provenance{Origin: curation.OriginVariant, SourceRef: rec.Provenance.SourceRef, Passage: rec.Provenance.Passage,
				Model: res.Model, PromptVersion: res.PromptVersion, ParentIDs: []string{rec.ID}},
		})
		if errors.Is(err, curation.ErrInvalidMessages) {
			continue
		}
		if err != nil {
			return ids, err
		}
		ids = append(ids, r.ID)
	}
	return ids, nil
}

// MinCorrections is how many reviewer corrections must exist before the agent suggests a rule.
const MinCorrections = 3

// SuggestGuideline looks at recent reviewer corrections and stores one suggested guideline
// addition as pending. A person must accept it before it becomes part of the guidelines.
func (a *Agent) SuggestGuideline(ctx context.Context, category string) (*curation.GuidelineSuggestion, error) {
	guide, _, _, err := a.context(ctx, category)
	if err != nil {
		return nil, err
	}
	pairs, err := a.Store.HumanCorrections(ctx, category, 30)
	if err != nil {
		return nil, err
	}
	if len(pairs) < MinCorrections {
		return nil, fmt.Errorf("need at least %d reviewer corrections to find a pattern; found %d", MinCorrections, len(pairs))
	}
	var corr []correction
	for _, p := range pairs {
		corr = append(corr, correction{Before: lastAnswer(p[0].Messages), After: lastAnswer(p[1].Messages), Reason: p[1].Reason})
	}
	res, err := a.Client.Run(ctx, "agent-guideline", guidelinePrompt, map[string]any{"Guidelines": guide, "Corrections": corr})
	if err != nil {
		return nil, err
	}
	var out struct{ Addition, Evidence string }
	if err := json.Unmarshal([]byte(llm.StripFence(res.Text)), &out); err != nil {
		return nil, fmt.Errorf("agent reply was not valid JSON: %w", err)
	}
	return a.Store.SuggestGuideline(ctx, a.Author(), curation.GuidelineReview, out.Addition, fmt.Sprintf("%s (from %d corrections)", out.Evidence, len(pairs)))
}
