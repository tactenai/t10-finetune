package tunemodule

import (
	"bytes"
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
	"strconv"
	"strings"
	"unicode/utf8"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/ops"
	"t10-finetune/internal/projectcfg"
	"t10-finetune/internal/runs"
	"t10-finetune/internal/sourcing"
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

type briefInputs struct {
	JobInputs
	Brief        string   `json:"brief"`
	Topics       []string `json:"topics"`
	Examples     string   `json:"examples"`
	N            int      `json:"n"`
	Category     string   `json:"category"`
	Instructions string   `json:"instructions"`
}

// Limits on a brief job's text: each call carries all of it.
const (
	briefMaxN        = 500
	briefMaxChars    = 4000
	briefMaxExamples = 8000
	briefMaxTopics   = 50
	briefMaxTopic    = 200
)

func checkBrief(_ context.Context, sc jobScope, x briefInputs) error {
	switch n := utf8.RuneCountInString(x.Brief); {
	case strings.TrimSpace(x.Brief) == "":
		return invalid("brief", "describe the assistant: what it's for, who asks it and how it answers")
	case n > briefMaxChars:
		return invalid("brief", "the description is %d characters; at most %d", n, briefMaxChars)
	}
	if x.N < 1 || x.N > briefMaxN {
		return invalid("n", "ask for between 1 and %d drafts", briefMaxN)
	}
	if len(x.Topics) > briefMaxTopics {
		return invalid("topics", "%d topics; at most %d", len(x.Topics), briefMaxTopics)
	}
	for i, t := range x.Topics {
		if strings.TrimSpace(t) == "" {
			return invalid("topics", "topic %d is empty", i+1)
		}
		if n := utf8.RuneCountInString(t); n > briefMaxTopic {
			return invalid("topics", "topic %d is %d characters; at most %d", i+1, n, briefMaxTopic)
		}
	}
	if n := utf8.RuneCountInString(x.Examples); n > briefMaxExamples {
		return invalid("examples", "the examples are %d characters; at most %d", n, briefMaxExamples)
	}
	if _, err := sourcing.ParseExamples(x.Examples); err != nil {
		return invalid("examples", "%v", err)
	}
	return sc.limit(x.JobInputs, "llm")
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
	// Fixed is what the job trains with, kept when it is made. Nobody can give it.
	Fixed *fixedRun `json:"fixed,omitempty" given:"never"`
}

// fixedRun is the run settings and dataset version a run was started with, so what a person
// confirms is what runs, whatever is edited or built in between.
type fixedRun struct {
	Config  string `json:"config"`  // the run settings' YAML
	Dataset string `json:"dataset"` // a full version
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
	// defaults are the values a field has when it isn't given, as JSON gives them.
	defaults map[string]any
	// check refuses inputs the kind doesn't take, or that name something outside the project.
	check func(ctx context.Context, sc jobScope, in json.RawMessage) error
	// run checks the inputs again and runs the operation, in the project's folder.
	run func(ctx context.Context, sc jobScope, e *ops.Env, in json.RawMessage) (any, error)
	// fix, for a kind that has it, adds to checked inputs what must not change before it runs.
	fix func(sc jobScope, in json.RawMessage) (json.RawMessage, error)
}

// newKind makes a kind whose inputs are defaults overlaid with what was given.
func newKind[T any](defaults T, check func(context.Context, jobScope, T) error, run func(context.Context, jobScope, *ops.Env, T) (any, error)) jobKind {
	given, kept := jsonFields(reflect.TypeFor[T]())
	k := jobKind{fields: given, defaults: map[string]any{}}
	if b, err := json.Marshal(defaults); err == nil {
		json.Unmarshal(b, &k.defaults)
	}
	parse := func(ctx context.Context, sc jobScope, in json.RawMessage, fields []string) (T, error) {
		x := defaults
		if err := decodeInputs(in, fields, &x); err != nil {
			return x, err
		}
		return x, check(ctx, sc, x)
	}
	k.check = func(ctx context.Context, sc jobScope, in json.RawMessage) error {
		_, err := parse(ctx, sc, in, given)
		return err
	}
	k.run = func(ctx context.Context, sc jobScope, e *ops.Env, in json.RawMessage) (any, error) {
		x, err := parse(ctx, sc, in, slices.Concat(given, kept))
		if err != nil {
			return nil, err
		}
		return run(ctx, sc, e, x)
	}
	return k
}

// jsonFields are the JSON names of a struct's fields, with its embedded structs' own: those a
// person may give, and those only the service keeps in a job.
func jsonFields(t reflect.Type) (given, kept []string) {
	for _, f := range reflect.VisibleFields(t) {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch {
		case name == "" || name == "-":
		case f.Tag.Get("given") == "never":
			kept = append(kept, name)
		default:
			given = append(given, name)
		}
	}
	slices.Sort(given)
	return given, kept
}

// errInvalidInputs is for inputs a job's kind doesn't take.
var errInvalidInputs = errors.New("invalid inputs")

// fieldError is a problem with one input field, so a form can show it beside that field. It is
// still the error it wraps (errInvalidInputs, or not found) for the API.
type fieldError struct {
	field string
	err   error
}

func (e *fieldError) Error() string { return e.err.Error() }
func (e *fieldError) Unwrap() error { return e.err }

// onField marks err, if any, as a problem with field.
func onField(field string, err error) error {
	if err == nil {
		return nil
	}
	return &fieldError{field, err}
}

// invalid is a problem with field's value.
func invalid(field, format string, a ...any) error {
	return onField(field, fmt.Errorf("%w: "+format, append([]any{errInvalidInputs}, a...)...))
}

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
		return invalid("run_id", "a run is required")
	}
	if !plainID.MatchString(id) || !sc.has(path.Join(string(artifacts.Runs), id, "manifest.json")) {
		return onField("run_id", notFound("run", id))
	}
	return nil
}

// dataset checks that version is one of the project's dataset versions, in full, or "latest".
func (sc jobScope) dataset(version string) error {
	if version == "" || version == "latest" {
		return nil
	}
	if !plainID.MatchString(version) || !sc.has(path.Join(string(artifacts.Datasets), version, "manifest.json")) {
		return onField("dataset", notFound("dataset version", version))
	}
	return nil
}

// settingsOf is the name in a run.submit action's config: the run settings' name, or their file
// in the project's configs folder. Anything else is kept as it is, which is the name of nothing.
func settingsOf(config string) string {
	name := strings.TrimPrefix(strings.TrimPrefix(config, "configs/"), "runs/")
	return strings.TrimSuffix(name, ".yaml")
}

// fixRun reads a run's settings and works out its dataset version.
func (sc jobScope) fixRun(x submitInputs) (fixedRun, error) {
	var out fixedRun
	rs, err := sc.runSettings(x.Settings)
	if err != nil {
		return out, onField("settings", err)
	}
	out.Config = string(rs.YAML)
	cfg, err := sc.parseFixed(fixedRun{Config: out.Config, Dataset: "latest"})
	if err != nil {
		return out, onField("settings", err)
	}
	if err := sc.providerReady(cfg.Provider); err != nil {
		return out, onField("settings", err)
	}
	want := cmp.Or(x.Dataset, cfg.Dataset)
	if !plainID.MatchString(want) {
		return out, onField("dataset", notFound("dataset version", want))
	}
	v, err := datasets.Resolve(filepath.Join(sc.Dir, artifacts.Datasets.Rel()), want)
	if err != nil {
		if want == "latest" {
			return out, invalid("dataset", "this project has no dataset version yet; build one first")
		}
		return out, onField("dataset", notFound("dataset version", want))
	}
	out.Dataset = v.Manifest.Version
	return out, nil
}

// parseFixed checks fixed run settings: valid, naming no file outside the project.
func (sc jobScope) parseFixed(x fixedRun) (*runs.Config, error) {
	cfg, err := runs.ParseConfigIn([]byte(x.Config), sc.Dir)
	if err != nil {
		return nil, fmt.Errorf("%w: these run settings can't be used: %s", errInvalidInputs, strings.Join(problemsOf(err), "; "))
	}
	if !plainID.MatchString(x.Dataset) {
		return nil, notFound("dataset version", x.Dataset)
	}
	return cfg, nil
}

// limit refuses a spend limit above the project's own, which its administrators set: the
// smallest of the model roles' and any others that apply (0 is no limit).
func (sc jobScope) limit(in JobInputs, role string, others ...float64) error {
	if in.SpendLimit < 0 || math.IsNaN(in.SpendLimit) {
		return invalid("spend_limit", "spend_limit must not be negative")
	}
	for _, most := range append(others, sc.Settings.Role(role).SpendLimit) {
		if most > 0 && in.SpendLimit > most {
			return invalid("spend_limit", "spend_limit is $%.2f, above this project's limit of $%.2f", in.SpendLimit, most)
		}
	}
	return nil
}

// ---- The kinds ----

// JobKinds are the jobs the worker runs, each through its operation in internal/ops.
var JobKinds = map[string]jobKind{
	"source.import": newKind(importInputs{}, checkImport, runImport),
	"source.generate.seeds": newKind(seedsInputs{N: 50, SeedsPerCall: 3},
		func(ctx context.Context, sc jobScope, x seedsInputs) error {
			if len(x.SeedIDs) == 0 {
				return invalid("seed_ids", "choose at least one record as a seed")
			}
			if x.N < 1 {
				return invalid("n", "ask for at least one draft")
			}
			if x.SeedsPerCall < 1 {
				return invalid("seeds_per_call", "show at least one seed in each prompt")
			}
			for _, id := range x.SeedIDs {
				if _, err := sc.Store.Get(ctx, id); errors.Is(err, curation.ErrNotFound) {
					return onField("seed_ids", notFound("record", id))
				} else if err != nil {
					return err
				}
			}
			return sc.limit(x.JobInputs, "llm")
		},
		func(ctx context.Context, _ jobScope, e *ops.Env, x seedsInputs) (any, error) {
			return ops.GenerateSeeds(ctx, e, ops.SeedsInput{SeedIDs: x.SeedIDs, N: x.N, SeedsPerCall: x.SeedsPerCall, Category: x.Category, Instructions: x.Instructions})
		}),
	"source.generate.brief": newKind(briefInputs{N: 20}, checkBrief,
		func(ctx context.Context, _ jobScope, e *ops.Env, x briefInputs) (any, error) {
			topics := make([]string, len(x.Topics))
			for i, t := range x.Topics {
				topics[i] = strings.TrimSpace(t)
			}
			return ops.GenerateBrief(ctx, e, ops.BriefInput{Brief: x.Brief, Topics: topics, Examples: x.Examples, N: x.N, Category: x.Category, Instructions: x.Instructions})
		}),
	"source.generate.docs": newKind(docsInputs{PerPassage: 3, ChunkChars: 1500},
		func(_ context.Context, sc jobScope, x docsInputs) error {
			if len(x.Uploads) == 0 {
				return invalid("uploads", "give uploads, the documents to generate from")
			}
			for _, id := range x.Uploads {
				u, err := sc.upload(id)
				if err != nil {
					return onField("uploads", err)
				}
				if !isDocument(u.Name) {
					return invalid("uploads", "%s isn't a Markdown or text file", u.Name)
				}
			}
			if x.PerPassage < 1 {
				return invalid("per_passage", "ask for at least one question per passage")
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
		func(_ context.Context, _ jobScope, x buildInputs) error {
			for _, sh := range []struct {
				name string
				v    float64
			}{{"train", x.Train}, {"val", x.Val}, {"test", x.Test}} {
				if sh.v < 0 || sh.v > 1 || math.IsNaN(sh.v) {
					return invalid(sh.name, "%s must be between 0 and 1", sh.name)
				}
			}
			if sum := x.Train + x.Val + x.Test; math.Abs(sum-1) > 0.001 {
				return invalid("train", "train, val and test must add up to 1 (they add up to %s)", strconv.FormatFloat(sum, 'f', -1, 64))
			}
			return nil
		},
		func(ctx context.Context, _ jobScope, e *ops.Env, x buildInputs) (any, error) {
			v, err := ops.BuildDataset(ctx, e, ops.BuildInput{Seed: x.Seed, Train: x.Train, Val: x.Val, Test: x.Test}, nil)
			if err != nil {
				return nil, err
			}
			return map[string]any{"version": v.Manifest.Version, "counts": v.Manifest.Counts}, nil
		}),
	"run.submit": withFix(newKind(submitInputs{},
		func(_ context.Context, sc jobScope, x submitInputs) error {
			if (x.Settings == "") == (x.From == "") {
				return invalid("settings", "give either settings (run settings, by name) or from (a run to run again)")
			}
			if x.From != "" {
				if x.Dataset != "" {
					return invalid("dataset", "a run submitted again uses its own dataset version")
				}
				if err := sc.run(x.From); err != nil {
					var fe *fieldError
					if errors.As(err, &fe) {
						fe.field = "from"
					}
					return err
				}
				m, err := runs.Load(filepath.Join(sc.Dir, artifacts.Runs.Rel()), x.From)
				if err != nil {
					return err
				}
				return onField("from", sc.providerReady(m.Provider))
			}
			if x.Fixed != nil { // the worker's check: the settings may have changed since
				_, err := sc.parseFixed(*x.Fixed)
				return err
			}
			if err := sc.dataset(x.Dataset); err != nil {
				return err
			}
			_, err := sc.fixRun(x)
			return err
		},
		func(ctx context.Context, sc jobScope, e *ops.Env, x submitInputs) (any, error) {
			in := ops.SubmitInput{From: x.From}
			if x.Settings != "" {
				if x.Fixed == nil { // a job that wasn't started through the service
					fixed, err := sc.fixRun(x)
					if err != nil {
						return nil, err
					}
					x.Fixed = &fixed
				}
				in.ConfigText, in.Dataset = []byte(x.Fixed.Config), x.Fixed.Dataset
			}
			m, err := ops.SubmitRun(ctx, e, in)
			if m == nil {
				return nil, err
			}
			return map[string]any{"run_id": m.RunID, "provider_job": m.Job.ID, "status": m.Job.Status}, err
		}), func(sc jobScope, in json.RawMessage) (json.RawMessage, error) {
		var x submitInputs
		if err := json.Unmarshal(in, &x); err != nil || x.Settings == "" {
			return in, err
		}
		fixed, err := sc.fixRun(x)
		if err != nil {
			return nil, err
		}
		return withKey(in, "fixed", fixed)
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

func withFix(k jobKind, fix func(jobScope, json.RawMessage) (json.RawMessage, error)) jobKind {
	k.fix = fix
	return k
}

// withKey is the JSON object in with key set to v, or left out when v is nil.
func withKey(in json.RawMessage, key string, v any) (json.RawMessage, error) {
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(in))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	if delete(m, key); v != nil {
		m[key] = v
	}
	return json.Marshal(m)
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
