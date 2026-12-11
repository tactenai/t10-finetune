package tunemodule

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/ops"
	"t10-finetune/internal/projectcfg"
	"t10-finetune/internal/runs"
)

// What a job may be given in the module. The operations in internal/ops take file paths,
// endpoints and environment variable names, which is fine in the CLI, where a person runs them
// on their own machine. Here they run with the worker's rights, beside every tenant's files and
// the deployment's keys, so each kind has inputs of its own that can only name things in the
// project. The service checks them before it makes a job, and the worker again before it runs
// one. A field added to an operation isn't offered here until it's added below.

// JobInputs are what every job's inputs may hold besides its kind's own.
type JobInputs struct {
	Fake       bool    `json:"fake,omitempty"`        // the offline dry-run model: no keys, no cost
	SpendLimit float64 `json:"spend_limit,omitempty"` // stop at this many USD (default, and at most, the project's)
}

type seedsInputs struct {
	JobInputs
	SeedIDs      []string `json:"seed_ids"`
	N            int      `json:"n"`
	SeedsPerCall int      `json:"seeds_per_call"`
	Category     string   `json:"category"`
	Instructions string   `json:"instructions"`
}

type docsInputs struct {
	JobInputs
	Uploads      []string `json:"uploads"`
	PerPassage   int      `json:"per_passage"`
	MaxPassages  int      `json:"max_passages"`
	ChunkChars   int      `json:"chunk_chars"`
	Category     string   `json:"category"`
	Instructions string   `json:"instructions"`
}

type importInputs struct {
	JobInputs
	Upload         string `json:"upload"`
	Format         string `json:"format"` // jsonl, csv, transcript, openai-tools or anthropic; by default what the name suggests
	SystemField    string `json:"system_field"`
	UserField      string `json:"user_field"`
	AssistantField string `json:"assistant_field"`
	CategoryField  string `json:"category_field"`
	Category       string `json:"category"`
	ToolsUpload    string `json:"tools_upload"` // the tool definitions an agent session format needs
	Harness        string `json:"harness"`
	HarnessVersion string `json:"harness_version"`
	Again          bool   `json:"again"` // import a file that was already imported
}

type distillInputs struct {
	JobInputs
	Limit int `json:"limit"`
}

type qualityInputs struct {
	JobInputs
	NoJudge bool `json:"no_judge"`
	Rescore bool `json:"rescore"`
}

type buildInputs struct {
	JobInputs
	Seed  int64   `json:"seed"`
	Train float64 `json:"train"`
	Val   float64 `json:"val"`
	Test  float64 `json:"test"`
}

type submitInputs struct {
	JobInputs
	Settings string `json:"settings"` // run settings, by name
	From     string `json:"from"`     // or a run to run again
	Dataset  string `json:"dataset"`  // a dataset version, in place of the settings' own
}

type runInputs struct {
	JobInputs
	RunID string `json:"run_id"`
}

// jobScope is the project a job's inputs are checked against.
type jobScope struct {
	Store    *curation.Store // scoped to the project
	Settings projectcfg.Settings
	Dir      string // the project's folder on the artifact volume
}

// jobKind is one kind of job.
type jobKind struct {
	// fields are the input fields the kind accepts.
	fields []string
	// check refuses inputs the kind doesn't take, or that name something outside the project.
	check func(ctx context.Context, sc jobScope, in json.RawMessage) error
	// run checks the inputs again and runs the operation, in the project's folder.
	run func(ctx context.Context, sc jobScope, e *ops.Env, in json.RawMessage) (any, error)
}

// newKind makes a kind whose inputs are defaults overlaid with what was given.
func newKind[T any](defaults T, check func(context.Context, jobScope, T) error, run func(context.Context, jobScope, *ops.Env, T) (any, error)) jobKind {
	k := jobKind{fields: jsonFields(reflect.TypeFor[T]())}
	parse := func(ctx context.Context, sc jobScope, in json.RawMessage) (T, error) {
		x := defaults
		if err := decodeInputs(in, k.fields, &x); err != nil {
			return x, err
		}
		return x, check(ctx, sc, x)
	}
	k.check = func(ctx context.Context, sc jobScope, in json.RawMessage) error {
		_, err := parse(ctx, sc, in)
		return err
	}
	k.run = func(ctx context.Context, sc jobScope, e *ops.Env, in json.RawMessage) (any, error) {
		x, err := parse(ctx, sc, in)
		if err != nil {
			return nil, err
		}
		return run(ctx, sc, e, x)
	}
	return k
}

// jsonFields are the JSON names of a struct's fields, with its embedded structs' own.
func jsonFields(t reflect.Type) []string {
	var out []string
	for _, f := range reflect.VisibleFields(t) {
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" && name != "-" {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// errInvalidInputs is for inputs a job's kind doesn't take.
var errInvalidInputs = errors.New("invalid inputs")

// decodeInputs reads a job's inputs into into, refusing any field but the kind's.
func decodeInputs(in json.RawMessage, fields []string, into any) error {
	if len(in) == 0 {
		return nil
	}
	var given map[string]json.RawMessage
	if err := json.Unmarshal(in, &given); err != nil {
		return fmt.Errorf("%w: they must be a JSON object", errInvalidInputs)
	}
	var unknown []string
	for _, name := range slices.Sorted(maps.Keys(given)) {
		if !slices.Contains(fields, name) {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("%w: this job doesn't take %s (it takes %s)", errInvalidInputs, strings.Join(unknown, ", "), strings.Join(fields, ", "))
	}
	if err := json.Unmarshal(in, into); err != nil {
		return fmt.Errorf("%w: %v", errInvalidInputs, err)
	}
	return nil
}

// ---- What a name may refer to ----

var (
	plainID      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
	settingsName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
)

func notFound(what, name string) error {
	return fmt.Errorf("%s %q: %w", what, name, curation.ErrNotFound)
}

// has reports whether the project's folder holds a file at the slash-separated path rel. A
// symlink that leaves the folder isn't followed.
func (sc jobScope) has(rel string) bool {
	root, err := os.OpenRoot(sc.Dir)
	if err != nil {
		return false
	}
	defer root.Close()
	fi, err := root.Stat(filepath.FromSlash(rel))
	return err == nil && fi.Mode().IsRegular()
}

// run checks that id is one of the project's runs.
func (sc jobScope) run(id string) error {
	if id == "" {
		return fmt.Errorf("%w: a run is required", errInvalidInputs)
	}
	if !plainID.MatchString(id) || !sc.has(path.Join(string(artifacts.Runs), id, "manifest.json")) {
		return notFound("run", id)
	}
	return nil
}

// dataset checks that version is one of the project's dataset versions, in full, or "latest".
func (sc jobScope) dataset(version string) error {
	if version == "" || version == "latest" {
		return nil
	}
	if !plainID.MatchString(version) || !sc.has(path.Join(string(artifacts.Datasets), version, "manifest.json")) {
		return notFound("dataset version", version)
	}
	return nil
}

// settingsFile is the file, relative to the project's folder, of the run settings called name.
func (sc jobScope) settingsFile(name string) (string, error) {
	if settingsName.MatchString(name) {
		for _, rel := range []string{"configs/runs/" + name + ".yaml", "configs/" + name + ".yaml"} {
			if sc.has(rel) {
				return filepath.FromSlash(rel), nil
			}
		}
	}
	return "", notFound("run settings", name)
}

// settingsOf is the name in a run.submit action's config: the run settings' name, or their file
// in the project's configs folder. Anything else is kept as it is, which is the name of nothing.
func settingsOf(config string) string {
	name := strings.TrimPrefix(strings.TrimPrefix(config, "configs/"), "runs/")
	return strings.TrimSuffix(name, ".yaml")
}

// limit refuses a spend limit above the project's own, which its administrators set: the
// smallest of the model roles' and any others that apply (0 is no limit).
func (sc jobScope) limit(in JobInputs, role string, others ...float64) error {
	if in.SpendLimit < 0 || math.IsNaN(in.SpendLimit) {
		return fmt.Errorf("%w: spend_limit must not be negative", errInvalidInputs)
	}
	for _, most := range append(others, sc.Settings.Role(role).SpendLimit) {
		if most > 0 && in.SpendLimit > most {
			return fmt.Errorf("%w: spend_limit is $%.2f, above this project's limit of $%.2f", errInvalidInputs, in.SpendLimit, most)
		}
	}
	return nil
}

// ---- The kinds ----

// JobKinds are the jobs the worker runs, each through its operation in internal/ops.
var JobKinds = map[string]jobKind{
	"source.import": newKind(importInputs{}, checkImport, runImport),
	"source.generate.seeds": newKind(seedsInputs{},
		func(ctx context.Context, sc jobScope, x seedsInputs) error {
			for _, id := range x.SeedIDs {
				if _, err := sc.Store.Get(ctx, id); errors.Is(err, curation.ErrNotFound) {
					return notFound("record", id)
				} else if err != nil {
					return err
				}
			}
			return sc.limit(x.JobInputs, "llm")
		},
		func(ctx context.Context, _ jobScope, e *ops.Env, x seedsInputs) (any, error) {
			return ops.GenerateSeeds(ctx, e, ops.SeedsInput{SeedIDs: x.SeedIDs, N: x.N, SeedsPerCall: x.SeedsPerCall, Category: x.Category, Instructions: x.Instructions})
		}),
	"source.generate.docs": newKind(docsInputs{PerPassage: 3, ChunkChars: 1500},
		func(_ context.Context, sc jobScope, x docsInputs) error {
			if len(x.Uploads) == 0 {
				return fmt.Errorf("%w: give uploads, the documents to generate from", errInvalidInputs)
			}
			for _, id := range x.Uploads {
				u, err := sc.upload(id)
				if err != nil {
					return err
				}
				if !isDocument(u.Name) {
					return fmt.Errorf("%w: %s isn't a Markdown or text file", errInvalidInputs, u.Name)
				}
			}
			return sc.limit(x.JobInputs, "llm")
		},
		func(ctx context.Context, sc jobScope, e *ops.Env, x docsInputs) (any, error) {
			in := ops.DocsInput{Names: map[string]string{}, PerPassage: x.PerPassage, MaxPassages: x.MaxPassages, ChunkChars: x.ChunkChars, Category: x.Category, Instructions: x.Instructions}
			for _, id := range x.Uploads {
				u, err := sc.upload(id)
				if err != nil {
					return nil, err
				}
				p := sc.uploads().Path(id)
				in.Paths = append(in.Paths, p)
				in.Names[p] = u.Name
			}
			return ops.GenerateDocs(ctx, e, in)
		}),
	"source.distill": newKind(distillInputs{},
		func(_ context.Context, sc jobScope, x distillInputs) error { return sc.limit(x.JobInputs, "llm") },
		func(ctx context.Context, _ jobScope, e *ops.Env, x distillInputs) (any, error) {
			return ops.Distill(ctx, e, ops.DistillInput{Limit: x.Limit})
		}),
	"quality.run": newKind(qualityInputs{},
		func(_ context.Context, sc jobScope, x qualityInputs) error { return sc.limit(x.JobInputs, "judge") },
		func(ctx context.Context, _ jobScope, e *ops.Env, x qualityInputs) (any, error) {
			return nil, ops.QualityRun(ctx, e, ops.QualityInput{NoJudge: x.NoJudge, Rescore: x.Rescore})
		}),
	"dataset.build": newKind(buildInputs{Train: 0.8, Val: 0.1, Test: 0.1},
		func(context.Context, jobScope, buildInputs) error { return nil },
		func(ctx context.Context, _ jobScope, e *ops.Env, x buildInputs) (any, error) {
			v, err := ops.BuildDataset(ctx, e, ops.BuildInput{Seed: x.Seed, Train: x.Train, Val: x.Val, Test: x.Test}, nil)
			if err != nil {
				return nil, err
			}
			return map[string]any{"version": v.Manifest.Version, "counts": v.Manifest.Counts}, nil
		}),
	"run.submit": newKind(submitInputs{},
		func(_ context.Context, sc jobScope, x submitInputs) error {
			if (x.Settings == "") == (x.From == "") {
				return fmt.Errorf("%w: give either settings (run settings, by name) or from (a run to run again)", errInvalidInputs)
			}
			if x.From != "" {
				if x.Dataset != "" {
					return fmt.Errorf("%w: a run submitted again uses its own dataset version", errInvalidInputs)
				}
				return sc.run(x.From)
			}
			if _, err := sc.settingsFile(x.Settings); err != nil {
				return err
			}
			return sc.dataset(x.Dataset)
		},
		func(ctx context.Context, sc jobScope, e *ops.Env, x submitInputs) (any, error) {
			in := ops.SubmitInput{From: x.From, Dataset: x.Dataset}
			if x.Settings != "" {
				var err error
				if in.Config, err = sc.settingsFile(x.Settings); err != nil {
					return nil, err
				}
			}
			m, err := ops.SubmitRun(ctx, e, in)
			if m == nil {
				return nil, err
			}
			return map[string]any{"run_id": m.RunID, "provider_job": m.Job.ID, "status": m.Job.Status}, err
		}),
	"run.refresh": runKind(ops.RefreshRun),
	"run.cancel":  runKind(ops.CancelRun),
	"evaluation.run": newKind(runInputs{},
		func(_ context.Context, sc jobScope, x runInputs) error {
			if err := sc.run(x.RunID); err != nil {
				return err
			}
			if x.SpendLimit == 0 {
				return nil
			}
			// The given limit also replaces the one in the run's own evaluation settings.
			m, err := runs.Load(filepath.Join(sc.Dir, artifacts.Runs.Rel()), x.RunID)
			if err != nil {
				return err
			}
			var own []float64
			if c := m.Config.Eval.Rollout; c != nil {
				own = append(own, c.SpendLimitUSD)
			}
			if c := m.Config.Eval.Extraction; c != nil {
				own = append(own, c.SpendLimitUSD)
			}
			return sc.limit(x.JobInputs, "judge", own...)
		},
		func(ctx context.Context, _ jobScope, e *ops.Env, x runInputs) (any, error) {
			res, err := ops.EvalRun(ctx, e, ops.EvalInput{RunID: x.RunID})
			if res == nil || res.Decision == nil {
				return nil, err
			}
			return map[string]any{"run_id": res.RunID, "verdict": res.Decision.Verdict}, err
		}),
}

// runKind is a kind that does one thing to one run.
func runKind(op func(context.Context, *ops.Env, string) (*runs.Manifest, error)) jobKind {
	return newKind(runInputs{},
		func(_ context.Context, sc jobScope, x runInputs) error { return sc.run(x.RunID) },
		func(ctx context.Context, _ jobScope, e *ops.Env, x runInputs) (any, error) {
			m, err := op(ctx, e, x.RunID)
			if m == nil {
				return nil, err
			}
			return map[string]any{"run_id": m.RunID, "status": m.Job.Status}, err
		})
}

// lockFor is what a job may not run beside, in one project.
func lockFor(kind string, inputs json.RawMessage) string {
	if l, ok := jobLocks[kind]; ok {
		return l
	}
	var x struct {
		RunID    string `json:"run_id"`
		From     string `json:"from"`
		Settings string `json:"settings"`
	}
	json.Unmarshal(inputs, &x)
	return kind + ":" + cmp.Or(x.RunID, x.From, x.Settings) // one per run, or per run settings
}
