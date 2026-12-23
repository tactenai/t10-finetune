package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/ops"
	"t10-finetune/internal/runs"
)

// Local kinds: the jobs `review serve` runs for a workspace's projects, and that CLI commands
// record. Their inputs name things in the project (a run, a config file under the project's
// folder, records) and never an endpoint, a key or a path outside it: a form fills them in.

// Local is a local project, to check a job's inputs against.
type Local struct {
	Store *curation.Store // scoped to the project
	Dir   string          // the project's folder
}

// Common are what every local job's inputs may hold besides its kind's own.
type Common struct {
	Fake       bool    `json:"fake,omitempty"`        // the offline dry-run model: no keys, no cost
	SpendLimit float64 `json:"spend_limit,omitempty"` // stop at this many USD (default: the project's)
}

// CommonOf reads the common inputs of a job.
func CommonOf(in json.RawMessage) Common {
	var c Common
	json.Unmarshal(in, &c)
	return c
}

var plainID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

func notFound(what, name string) error {
	return fmt.Errorf("%s %q: %w", what, name, curation.ErrNotFound)
}

// file checks that rel names a regular file in the project's folder, relative and inside it.
func (l Local) file(field, rel string) error {
	if rel == "" {
		return nil
	}
	clean := path.Clean(filepath.ToSlash(rel))
	if path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return Invalid(field, "%s must be a file in the project's folder", rel)
	}
	root, err := os.OpenRoot(l.Dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if fi, err := root.Stat(filepath.FromSlash(clean)); err != nil || !fi.Mode().IsRegular() {
		return OnField(field, notFound("file", rel))
	}
	return nil
}

// run checks that id is one of the project's runs.
func (l Local) run(field, id string) error {
	if id == "" {
		return Invalid(field, "a run is required")
	}
	if !plainID.MatchString(id) {
		return OnField(field, notFound("run", id))
	}
	if err := l.file(field, path.Join("runs", id, "manifest.json")); err != nil {
		return OnField(field, notFound("run", id))
	}
	return nil
}

func (l Local) records(ctx context.Context, field string, ids []string) error {
	for _, id := range ids {
		if _, err := l.Store.Get(ctx, id); errors.Is(err, curation.ErrNotFound) {
			return OnField(field, notFound("record", id))
		} else if err != nil {
			return err
		}
	}
	return nil
}

func spend(c Common) error {
	if c.SpendLimit < 0 || math.IsNaN(c.SpendLimit) {
		return Invalid("spend_limit", "spend_limit must not be negative")
	}
	return nil
}

type qualityIn struct {
	Common
	Config  string `json:"config"`
	NoJudge bool   `json:"no_judge"`
	Rescore bool   `json:"rescore"`
}

type crossCheckIn struct {
	Common
	Config string `json:"config"`
}

type bulkIn struct {
	Common
	Instruction string   `json:"instruction"`
	RecordIDs   []string `json:"record_ids"`
	Preview     int      `json:"preview"`
	BatchID     string   `json:"batch_id"`
}

type roundIn struct {
	Common
	Tasks          string  `json:"tasks"`
	RunID          string  `json:"run_id"`
	Harness        string  `json:"harness"`
	Attempts       int     `json:"attempts"`
	MaxSteps       int     `json:"max_steps"`
	AuditShare     float64 `json:"audit_share"`
	AuditMin       int     `json:"audit_min"`
	MaxAuditReject float64 `json:"max_audit_reject"`
}

type runIn struct {
	Common
	RunID string `json:"run_id"`
}

type resubmitIn struct {
	Common
	From string `json:"from"`
}

type submitIn struct {
	Common
	Config  string `json:"config"`
	Dataset string `json:"dataset"`
}

type extractionIn struct {
	Common
	World string `json:"world"`
	N     int    `json:"n"`
	Mode  string `json:"mode"`
	Batch int    `json:"batch"`
}

type seedsIn struct {
	Common
	SeedIDs      []string `json:"seed_ids"`
	N            int      `json:"n"`
	SeedsPerCall int      `json:"seeds_per_call"`
	Category     string   `json:"category"`
	Instructions string   `json:"instructions"`
}

type briefIn struct {
	Common
	Brief        string   `json:"brief"`
	Topics       []string `json:"topics"`
	Examples     string   `json:"examples"`
	N            int      `json:"n"`
	Category     string   `json:"category"`
	Instructions string   `json:"instructions"`
}

type distillIn struct {
	Common
	Limit int `json:"limit"`
}

// manifestResult is what a run job's result shows.
func manifestResult(runID, provider string, status any) map[string]any {
	return map[string]any{"run_id": runID, "provider_job": provider, "status": status}
}

// LocalKinds are the jobs a local project runs, each through its operation in internal/ops.
var LocalKinds = map[string]Kind[Local]{
	"source.generate.extraction": NewKind(extractionIn{N: 20, Mode: "scenario", Batch: 5},
		func(_ context.Context, _ Local, x extractionIn) error {
			if !plainID.MatchString(x.World) {
				return Invalid("world", "choose a world")
			}
			if x.N < 1 {
				return Invalid("n", "ask for at least one record")
			}
			if x.Mode != "scenario" && x.Mode != "teacher-labelled" {
				return Invalid("mode", "the mode is scenario or teacher-labelled")
			}
			if x.Batch < 1 {
				return Invalid("batch", "at least one scenario per call")
			}
			return spend(x.Common)
		},
		func(ctx context.Context, _ Local, e *ops.Env, x extractionIn) (any, error) {
			return ops.GenerateExtraction(ctx, e, ops.ExtractionInput{World: x.World, N: x.N, Mode: x.Mode, Batch: x.Batch, Fake: x.Fake}, nil)
		}),
	"source.generate.seeds": NewKind(seedsIn{N: 50, SeedsPerCall: 3},
		func(ctx context.Context, l Local, x seedsIn) error {
			if len(x.SeedIDs) == 0 {
				return Invalid("seed_ids", "choose at least one record as a seed")
			}
			if x.N < 1 {
				return Invalid("n", "ask for at least one draft")
			}
			if x.SeedsPerCall < 1 {
				return Invalid("seeds_per_call", "show at least one seed in each prompt")
			}
			if err := l.records(ctx, "seed_ids", x.SeedIDs); err != nil {
				return err
			}
			return spend(x.Common)
		},
		func(ctx context.Context, _ Local, e *ops.Env, x seedsIn) (any, error) {
			return ops.GenerateSeeds(ctx, e, ops.SeedsInput{SeedIDs: x.SeedIDs, N: x.N, SeedsPerCall: x.SeedsPerCall, Category: x.Category, Instructions: x.Instructions})
		}),
	"source.generate.brief": NewKind(briefIn{N: 20},
		func(_ context.Context, _ Local, x briefIn) error {
			if strings.TrimSpace(x.Brief) == "" {
				return Invalid("brief", "describe the assistant: what it's for, who asks it and how it answers")
			}
			if x.N < 1 {
				return Invalid("n", "ask for at least one draft")
			}
			return spend(x.Common)
		},
		func(ctx context.Context, _ Local, e *ops.Env, x briefIn) (any, error) {
			return ops.GenerateBrief(ctx, e, ops.BriefInput{Brief: x.Brief, Topics: x.Topics, Examples: x.Examples, N: x.N, Category: x.Category, Instructions: x.Instructions})
		}),
	"source.distill": NewKind(distillIn{},
		func(_ context.Context, _ Local, x distillIn) error { return spend(x.Common) },
		func(ctx context.Context, _ Local, e *ops.Env, x distillIn) (any, error) {
			return ops.Distill(ctx, e, ops.DistillInput{Limit: x.Limit})
		}),
	"quality.run": NewKind(qualityIn{},
		func(_ context.Context, l Local, x qualityIn) error {
			if err := l.file("config", x.Config); err != nil {
				return err
			}
			return spend(x.Common)
		},
		func(ctx context.Context, _ Local, e *ops.Env, x qualityIn) (any, error) {
			return nil, ops.QualityRun(ctx, e, ops.QualityInput{Config: x.Config, NoJudge: x.NoJudge, Rescore: x.Rescore})
		}),
	"quality.cross-check": NewKind(crossCheckIn{},
		func(_ context.Context, l Local, x crossCheckIn) error {
			if err := l.file("config", x.Config); err != nil {
				return err
			}
			return spend(x.Common)
		},
		func(ctx context.Context, _ Local, e *ops.Env, x crossCheckIn) (any, error) {
			return ops.CrossCheck(ctx, e, ops.CrossCheckInput{Config: x.Config, Fake: x.Fake})
		}),
	"agent.bulk": NewKind(bulkIn{Preview: 5},
		func(ctx context.Context, l Local, x bulkIn) error {
			if x.BatchID == "" {
				if strings.TrimSpace(x.Instruction) == "" {
					return Invalid("instruction", "say what to change, in plain language")
				}
				if len(x.RecordIDs) == 0 {
					return Invalid("record_ids", "no records to run over")
				}
				if err := l.records(ctx, "record_ids", x.RecordIDs); err != nil {
					return err
				}
			} else if !plainID.MatchString(x.BatchID) {
				return OnField("batch_id", notFound("batch", x.BatchID))
			}
			if x.Preview < 0 {
				return Invalid("preview", "preview must not be negative")
			}
			return spend(x.Common)
		},
		func(ctx context.Context, _ Local, e *ops.Env, x bulkIn) (any, error) {
			return ops.AgentBulk(ctx, e, ops.BulkInput{Instruction: x.Instruction, RecordIDs: x.RecordIDs, Preview: x.Preview, BatchID: x.BatchID})
		}),
	"round.start": NewKind(roundIn{Harness: "curation-mcp", Attempts: 4, MaxSteps: 12, AuditShare: 0.2, AuditMin: 5, MaxAuditReject: 0.2},
		func(_ context.Context, l Local, x roundIn) error {
			if x.Tasks == "" {
				return Invalid("tasks", "choose a task set")
			}
			if err := l.file("tasks", x.Tasks); err != nil {
				return err
			}
			if x.RunID != "" {
				if err := l.run("run_id", x.RunID); err != nil {
					return err
				}
			}
			if x.Attempts < 1 || x.MaxSteps < 1 {
				return Invalid("attempts", "at least one attempt of at least one step")
			}
			if x.AuditShare < 0 || x.AuditShare > 1 || x.MaxAuditReject < 0 || x.MaxAuditReject > 1 {
				return Invalid("audit_share", "shares are between 0 and 1")
			}
			return spend(x.Common)
		},
		func(ctx context.Context, _ Local, e *ops.Env, x roundIn) (any, error) {
			in := ops.RoundInput{Tasks: x.Tasks, RunID: x.RunID, Harness: x.Harness, Attempts: x.Attempts, MaxSteps: x.MaxSteps, Fake: x.Fake}
			in.Audit.Share, in.Audit.Min, in.Audit.MaxReject = x.AuditShare, x.AuditMin, x.MaxAuditReject
			return ops.RoundStart(ctx, e, in)
		}),
	"run.submit": NewKind(submitIn{},
		func(_ context.Context, l Local, x submitIn) error {
			if x.Config == "" {
				return Invalid("config", "choose a run config")
			}
			if err := l.file("config", x.Config); err != nil {
				return err
			}
			if x.Dataset != "" && x.Dataset != "latest" && !plainID.MatchString(x.Dataset) {
				return OnField("dataset", notFound("dataset version", x.Dataset))
			}
			return nil
		},
		func(ctx context.Context, _ Local, e *ops.Env, x submitIn) (any, error) {
			m, err := ops.SubmitRun(ctx, e, ops.SubmitInput{Config: x.Config, Dataset: x.Dataset})
			if m == nil {
				return nil, err
			}
			return manifestResult(m.RunID, m.Job.ID, m.Job.Status), err
		}),
	"run.resubmit": NewKind(resubmitIn{},
		func(_ context.Context, l Local, x resubmitIn) error { return l.run("from", x.From) },
		func(ctx context.Context, _ Local, e *ops.Env, x resubmitIn) (any, error) {
			m, err := ops.SubmitRun(ctx, e, ops.SubmitInput{From: x.From})
			if m == nil {
				return nil, err
			}
			return manifestResult(m.RunID, m.Job.ID, m.Job.Status), err
		}),
	"run.refresh": localRunKind(ops.RefreshRun),
	"run.cancel":  localRunKind(ops.CancelRun),
	"evaluation.run": NewKind(runIn{},
		func(_ context.Context, l Local, x runIn) error {
			if err := l.run("run_id", x.RunID); err != nil {
				return err
			}
			return spend(x.Common)
		},
		func(ctx context.Context, _ Local, e *ops.Env, x runIn) (any, error) {
			res, err := ops.EvalRun(ctx, e, ops.EvalInput{RunID: x.RunID})
			if res == nil || res.Decision == nil {
				return nil, err
			}
			return map[string]any{"run_id": res.RunID, "verdict": res.Decision.Verdict}, err
		}),
}

// Free are the local kinds that never cost money: they only ask a provider how a run is
// doing, or ask it to stop. Every other kind can spend.
var Free = map[string]bool{"run.refresh": true, "run.cancel": true}

// StartLocal checks a job's inputs against its project and queues it for the project's
// runner. A job holding the same lock refuses it (curation.ErrJobConflict).
func StartLocal(ctx context.Context, l Local, kind string, inputs json.RawMessage, by curation.Author) (*curation.Job, error) {
	k, ok := LocalKinds[kind]
	if !ok {
		return nil, fmt.Errorf("%w: unknown job kind %q", ErrInvalidInputs, kind)
	}
	if len(inputs) == 0 {
		inputs = json.RawMessage(`{}`)
	}
	if err := k.Check(ctx, l, inputs); err != nil {
		return nil, err
	}
	if k.Fix != nil {
		var err error
		if inputs, err = k.Fix(l, inputs); err != nil {
			return nil, err
		}
	}
	return l.Store.CreateJob(ctx, kind, LockFor(kind, inputs), inputs, map[string]any{}, by)
}

func localRunKind(op func(context.Context, *ops.Env, string) (*runs.Manifest, error)) Kind[Local] {
	return NewKind(runIn{},
		func(_ context.Context, l Local, x runIn) error { return l.run("run_id", x.RunID) },
		func(ctx context.Context, _ Local, e *ops.Env, x runIn) (any, error) {
			m, err := op(ctx, e, x.RunID)
			if m == nil {
				return nil, err
			}
			return map[string]any{"run_id": m.RunID, "status": m.Job.Status}, err
		})
}
