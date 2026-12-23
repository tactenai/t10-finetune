package ops

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"t10-finetune/internal/agent"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/sales"
)

// CrossCheckInput re-extracts sales records blind with a second model (ft quality cross-check).
type CrossCheckInput struct {
	Config string `json:"config,omitempty"` // default configs/quality.yaml
	// Fake uses the offline keyword extractor instead of the judge model: no cost.
	Fake bool `json:"fake,omitempty"`
}

// CrossCheckResult counts a cross-check's outcomes.
type CrossCheckResult struct {
	Agree, Disagree, Skipped int
	Model                    string
	Stopped                  string
}

// CrossCheck has a second model extract each scenario-first record's utterance without
// seeing its label; disagreements get a priority flag, so they are reviewed first. It stops
// at the spend limit, or between records when cancelled, keeping the flags already set.
func CrossCheck(ctx context.Context, e *Env, in CrossCheckInput) (*CrossCheckResult, error) {
	qc, err := e.Quality(in.Config)
	if err != nil {
		return nil, err
	}
	env := harness.NewSalesEnv(qc)
	recs, err := e.Store.List(ctx, curation.Filter{States: []curation.State{curation.StateDraft, curation.StateNeedsReview}})
	if err != nil {
		return nil, err
	}
	var todo []*curation.Record
	for _, r := range recs {
		if r.Provenance.Pack != "" && r.Provenance.Labeler == "code" {
			todo = append(todo, r)
		}
	}
	var client *llm.Client
	if !in.Fake {
		if client, err = e.Client("judge"); err != nil {
			return nil, err
		}
		if err := e.Confirm(fmt.Sprintf("cross-check %d records", len(todo)), client.EstimateJob(len(todo), 6000), client.Budget.LimitUSD); err != nil {
			return nil, err
		}
	}
	res := &CrossCheckResult{Model: "offline keyword extractor"}
	if client != nil {
		res.Model = client.Model.Name()
	}
	progress := e.progress()
	var cancelled error
	for i, r := range todo {
		progress(i, len(todo))
		if cancelled = ctx.Err(); cancelled != nil {
			res.Stopped = "cancelled"
			break
		}
		p, snap, err := env.Snapshot(r)
		if err != nil {
			return res, fmt.Errorf("%s: %w", r.ID, err)
		}
		var sys, user string
		var args json.RawMessage
		for _, m := range r.Messages {
			switch {
			case m.Role == "system":
				sys = m.Content
			case m.Role == "user":
				user = m.Content
			case len(m.ToolCalls) > 0:
				args = m.ToolCalls[0].Arguments
			}
		}
		_, utt, err := sales.ParseUserMessage(user)
		if err != nil {
			res.Skipped++
			continue
		}
		var label, blind sales.Label
		json.Unmarshal(args, &label)
		if client == nil {
			blind = sales.BlindExtract(p, snap, utt)
		} else {
			out, err := client.RunMessages(ctx, "cross-check", "sales-crosscheck@1", []llm.Message{{Role: "system", Content: sys + sales.LabelInstruction}, {Role: "user", Content: user}})
			if err != nil {
				if errors.Is(err, llm.ErrBudgetExhausted) {
					res.Stopped = err.Error()
					fmt.Fprintf(e.Out, "stopped early: %v\n", err)
					break
				}
				if cancelled = ctx.Err(); cancelled != nil {
					res.Stopped = "cancelled"
					break
				}
				return res, err
			}
			raw, err := sales.ParseArgs(out.Text)
			if err != nil {
				res.Skipped++
				continue
			}
			json.Unmarshal(raw, &blind)
		}
		if err := e.Store.ClearRecordSignals(ctx, r.ID, curation.SignalPriority); err != nil {
			return res, err
		}
		if d := sales.Disagreement(label, blind); d != "" {
			res.Disagree++
			if err := e.Store.PutSignal(ctx, curation.Signal{RecordID: r.ID, Kind: curation.SignalPriority, Name: sales.FlagCrossCheck, Detail: d}); err != nil {
				return res, err
			}
		} else {
			res.Agree++
		}
	}
	if cancelled == nil {
		progress(len(todo), len(todo))
	}
	fmt.Fprintf(e.Out, "cross-checked %d records with %s: %d agree, %d disagree (flagged %s, reviewed first), %d skipped\n", res.Agree+res.Disagree, res.Model, res.Agree, res.Disagree, sales.FlagCrossCheck, res.Skipped)
	return res, cancelled
}

// BulkInput runs one agent instruction over many records (ft agent bulk start|continue).
type BulkInput struct {
	// Instruction and RecordIDs start a new batch; RecordIDs are in queue order.
	Instruction string   `json:"instruction,omitempty"`
	RecordIDs   []string `json:"record_ids,omitempty"`
	// Preview is how many records a new batch runs before stopping for review.
	Preview int `json:"preview,omitempty"`
	// BatchID continues an existing batch over the records it hasn't run.
	BatchID string `json:"batch_id,omitempty"`
}

// AgentBulk starts a batch (running its preview) or continues one, after Confirm. It stops at
// the spend limit, or between records when cancelled; what it didn't run stays for continue.
func AgentBulk(ctx context.Context, e *Env, in BulkInput) (*agent.BulkResult, error) {
	c, err := e.Client("agent")
	if err != nil {
		return nil, err
	}
	ag := &agent.Agent{Store: e.Store, Client: c, Progress: e.Progress}
	var res *agent.BulkResult
	if in.BatchID == "" {
		who, err := e.Reviewer()
		if err != nil {
			return nil, err
		}
		if len(in.RecordIDs) == 0 {
			return nil, fmt.Errorf("no records match")
		}
		est, err := ag.EstimateBulk(ctx, in.RecordIDs)
		if err != nil {
			return nil, err
		}
		if err := e.Confirm(fmt.Sprintf("agent instruction over %d records (preview %d first)", len(in.RecordIDs), in.Preview), est, c.Budget.LimitUSD); err != nil {
			return nil, err
		}
		res, err = ag.StartBulk(ctx, who, in.Instruction, in.RecordIDs, in.Preview)
		if res == nil {
			return nil, err
		}
		PrintBulk(e.Out, res)
		return res, err
	}
	b, err := e.Store.GetBatch(ctx, in.BatchID)
	if err != nil {
		return nil, err
	}
	done := map[string]bool{}
	for _, id := range b.DoneIDs {
		done[id] = true
	}
	var todo []string
	for _, id := range b.RecordIDs {
		if !done[id] {
			todo = append(todo, id)
		}
	}
	est, err := ag.EstimateBulk(ctx, todo)
	if err != nil {
		return nil, err
	}
	if err := e.Confirm(fmt.Sprintf("continue batch %s over %d records", b.ID, len(todo)), est, c.Budget.LimitUSD); err != nil {
		return nil, err
	}
	res, err = ag.ContinueBulk(ctx, in.BatchID, 0)
	if res == nil {
		return nil, err
	}
	PrintBulk(e.Out, res)
	return res, err
}

// PrintBulk prints a bulk pass's outcome as the CLI does.
func PrintBulk(w io.Writer, res *agent.BulkResult) {
	fmt.Fprintf(w, "batch %s: %d proposals, %d unchanged, %d failed, %d not yet run\n", res.Batch.ID, res.Proposed, res.NoChange, len(res.Failed), res.Remaining)
	for id, e := range res.Failed {
		fmt.Fprintf(w, "  %s: %s\n", id, e)
	}
	if res.Stopped != "" {
		fmt.Fprintf(w, "stopped early: %s\n", res.Stopped)
	}
	fmt.Fprintf(w, "review them at /batches/%s in the review app", res.Batch.ID)
	if res.Remaining > 0 {
		fmt.Fprintf(w, ", then: ft agent bulk continue %s", res.Batch.ID)
	}
	fmt.Fprintln(w)
}

// RoundInput runs a self-training round (ft round start).
type RoundInput struct {
	Tasks    string `json:"tasks"`
	RunID    string `json:"run_id,omitempty"` // use this run's tuned model
	Harness  string `json:"harness"`
	Attempts int    `json:"attempts"`
	MaxSteps int    `json:"max_steps"`
	Audit    struct {
		Share     float64 `json:"share"`
		Min       int     `json:"min"`
		MaxReject float64 `json:"max_reject"`
	} `json:"audit"`
	// Fake uses the offline dry-run agent: no cost.
	Fake bool `json:"fake,omitempty"`
}

// RoundStart runs the model (the run's tuned model, the configured agent model, or the dry-run
// agent) on every training task, stores each attempt as a draft session, and queues the
// verified clean ones with an audit sample. Cancelled, it stops between attempts and queues
// what it made.
func RoundStart(ctx context.Context, e *Env, in RoundInput) (*harness.RoundReport, error) {
	who, err := e.Reviewer()
	if err != nil {
		return nil, err
	}
	if in.Tasks == "" {
		return nil, fmt.Errorf("--tasks is required")
	}
	tasks, err := harness.LoadTasks(in.Tasks)
	if err != nil {
		return nil, err
	}
	b, _ := os.ReadFile(in.Tasks)
	ref := fmt.Sprintf("%s@%x", in.Tasks, sha256.Sum256(b))[:len(in.Tasks)+13]
	qc, err := e.Quality("")
	if err != nil {
		return nil, err
	}
	sandboxes, err := harness.LoadSandboxes(qc.Sandboxes)
	if err != nil {
		return nil, err
	}
	var model harness.Model
	var budget *llm.Budget
	switch {
	case in.Fake:
		model = harness.DryRun{}
	case in.RunID != "":
		m, err := LoadRun(e, in.RunID)
		if err != nil {
			return nil, err
		}
		budget = &llm.Budget{LimitUSD: e.SpendLimit}
		if _, model, err = AgentModels(e, m, "", "", "", budget); err != nil {
			return nil, err
		}
	default:
		if e.AgentModel == nil {
			return nil, fmt.Errorf("%w: no agent model", ErrNoEnv)
		}
		if model, budget, err = e.AgentModel("agent", e.SpendLimit); err != nil {
			return nil, err
		}
	}
	n := 0
	for _, t := range tasks {
		if t.Split != "test" {
			n++
		}
	}
	if n == 0 {
		return nil, fmt.Errorf("%s has no training tasks (every task has split test)", in.Tasks)
	}
	if !in.Fake {
		limit := e.SpendLimit
		if budget != nil {
			limit = budget.LimitUSD
		}
		if err := e.Confirm(fmt.Sprintf("round: %d tasks × %d attempts with %s", n, max(in.Attempts, 1), model.Name()), limit, limit); err != nil {
			return nil, err
		}
	}
	progress := e.progress()
	if budget != nil {
		progress = e.budgetProgress(budget)
	}
	audit := curation.NewRound{AuditShare: in.Audit.Share, AuditMin: in.Audit.Min, MaxAuditReject: in.Audit.MaxReject}
	rep, err := harness.RunRound(ctx, e.Store, harness.RoundOptions{Model: model, Tasks: tasks, TaskSetRef: ref,
		Sandboxes: sandboxes, Attempts: in.Attempts, Limits: harness.Limits{Steps: in.MaxSteps}, Quality: qc, Harness: in.Harness, Audit: audit, Created: who,
		Progress: progress})
	if rep == nil || rep.Round == nil || (err != nil && !errors.Is(err, context.Canceled)) {
		return rep, err
	}
	fmt.Fprintf(e.Out, "round %s (%s): %d sessions from %s — %d passed, %d failed, %d unverified; spent $%.4f\n",
		rep.Round.ID, rep.Round.Status, rep.Sessions, model.Name(), rep.Passed, rep.Failed, rep.Unverified, rep.SpendUSD)
	if rep.Stopped != "" {
		fmt.Fprintf(e.Out, "stopped early: %s (kept what it made)\n", rep.Stopped)
	}
	fmt.Fprintf(e.Out, "%d verified sessions queued for review; %d drawn for the audit. Decide those first, then `ft round approve %s`.\n", rep.Queued, rep.Audit, rep.Round.ID)
	return rep, err
}
