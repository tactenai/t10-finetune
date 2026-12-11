package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/quality"
	"t10-finetune/internal/sales"
)

// SalesEnv loads what the sales label checks need: packs, worlds and scenario tasks.
// It caches by file modification time, so a long-running review app sees new tasks.
type SalesEnv struct {
	Config quality.Config

	mu     sync.Mutex
	packs  map[string]*sales.Pack
	worlds map[string]cached[*sales.World]
	tasks  map[string]cached[map[string]TaskSpec]
}

type cached[T any] struct {
	mod time.Time
	v   T
}

// NewSalesEnv prepares the checks for a project's quality config.
func NewSalesEnv(qc quality.Config) *SalesEnv {
	return &SalesEnv{Config: qc, worlds: map[string]cached[*sales.World]{}, tasks: map[string]cached[map[string]TaskSpec]{}}
}

// AttachSalesChecks adds the sales label checks to a quality config that sets
// extraction.packs. Other projects are unchanged.
func AttachSalesChecks(qc *quality.Config) *SalesEnv {
	if qc.Extraction.Packs == "" {
		return nil
	}
	env := NewSalesEnv(*qc)
	qc.Rules.Checks = append(qc.Rules.Checks, env.Check)
	return env
}

// Packs returns the project's packs.
func (e *SalesEnv) Packs() (map[string]*sales.Pack, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.packs == nil {
		p, err := sales.LoadPacks(e.Config.Extraction.Packs)
		if err != nil {
			return nil, err
		}
		e.packs = p
	}
	return e.packs, nil
}

// Pack returns the pack a record names, refusing a different version.
func (e *SalesEnv) Pack(id string, version int) (*sales.Pack, error) {
	packs, err := e.Packs()
	if err != nil {
		return nil, err
	}
	p, ok := packs[id]
	if !ok {
		return nil, fmt.Errorf("pack %s is not in %s", id, e.Config.Extraction.Packs)
	}
	if version != 0 && p.Version != version {
		return nil, fmt.Errorf("pack %s: records were made under version %d, %s has version %d", id, version, e.Config.Extraction.Packs, p.Version)
	}
	return p, nil
}

// WorldPath is where a world file lives.
func (e *SalesEnv) WorldPath(id string) string {
	return filepath.Join(e.Config.Extraction.Worlds, id+".json")
}

// World loads a world by id.
func (e *SalesEnv) World(id string) (*sales.World, error) {
	path := e.WorldPath(id)
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("world %s: %w", id, err)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if c, ok := e.worlds[path]; ok && c.mod.Equal(fi.ModTime()) {
		return c.v, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	w, err := sales.DecodeWorld(b)
	if err != nil {
		return nil, err
	}
	e.worlds[path] = cached[*sales.World]{fi.ModTime(), w}
	return w, nil
}

// Task finds a scenario task in the configured task sets.
func (e *SalesEnv) Task(id string) (TaskSpec, bool, error) {
	qc := e.Config
	qc.ExpandGlobs()
	for _, path := range append(append([]string{}, qc.TaskSets...), qc.HeldOutTasks...) {
		fi, err := os.Stat(path)
		if err != nil {
			continue
		}
		e.mu.Lock()
		c, ok := e.tasks[path]
		e.mu.Unlock()
		if !ok || !c.mod.Equal(fi.ModTime()) {
			ts, err := LoadTasks(path)
			if err != nil {
				return TaskSpec{}, false, err
			}
			m := map[string]TaskSpec{}
			for _, t := range ts {
				m[t.ID] = t
			}
			c = cached[map[string]TaskSpec]{fi.ModTime(), m}
			e.mu.Lock()
			e.tasks[path] = c
			e.mu.Unlock()
		}
		if t, ok := c.v[id]; ok {
			return t, true, nil
		}
	}
	return TaskSpec{}, false, nil
}

// Snapshot is the snapshot a record was made against.
func (e *SalesEnv) Snapshot(r *curation.Record) (*sales.Pack, *sales.Snapshot, error) {
	p, err := e.Pack(r.Provenance.Pack, r.Provenance.PackVersion)
	if err != nil {
		return nil, nil, err
	}
	w, err := e.World(r.Provenance.World)
	if err != nil {
		return nil, nil, err
	}
	at, err := time.Parse(time.RFC3339, r.Provenance.AsOf)
	if err != nil {
		return nil, nil, fmt.Errorf("as_of %q: %w", r.Provenance.AsOf, err)
	}
	return p, sales.TakeSnapshot(w, at), nil
}

// Problems runs the label checks for an extraction record with the given messages (its
// current ones, or a reviewer's proposed edit). humanEdited skips equality with the
// generated label.
func (e *SalesEnv) Problems(ctx context.Context, r *curation.Record, msgs []curation.Message, humanEdited bool) ([]sales.Problem, error) {
	p, snap, err := e.Snapshot(r)
	if err != nil {
		return nil, err
	}
	var args ExtractionArgs
	if r.Provenance.TaskID != "" {
		t, ok, err := e.Task(r.Provenance.TaskID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return []sales.Problem{{Flag: "unknown_scenario", Mutation: -1, Detail: fmt.Sprintf("scenario task %s is not in the task sets", r.Provenance.TaskID)}}, nil
		}
		if err := json.Unmarshal(t.VerifierArgs, &args); err != nil {
			return nil, fmt.Errorf("task %s: %w", t.ID, err)
		}
	} else {
		args.TeacherLabelled = true
	}
	lim := sales.CheckInput{MinChars: e.Config.Extraction.MinChars, MaxChars: e.Config.Extraction.MaxChars}
	for _, pat := range e.Config.Rules.ExtraRefusals {
		if re, err := regexp.Compile(pat); err == nil {
			lim.Refusals = append(lim.Refusals, re)
		}
	}
	return ExtractionLabelChecks(p, snap, msgs, args, humanEdited, lim), nil
}

// Check is the quality.RecordCheck: label problems become rule flags.
func (e *SalesEnv) Check(ctx context.Context, s *curation.Store, r *curation.Record) ([]quality.RuleFinding, error) {
	if r.Provenance.Pack == "" {
		return nil, nil
	}
	p, err := e.Pack(r.Provenance.Pack, r.Provenance.PackVersion)
	if err != nil {
		return nil, err
	}
	if err := s.PinPackVersion(ctx, p.ID, p.Version, p.Hash()); err != nil {
		return nil, err
	}
	edited, err := HumanEdited(ctx, s, r.ID)
	if err != nil {
		return nil, err
	}
	probs, err := e.Problems(ctx, r, r.Messages, edited)
	if err != nil {
		return nil, err
	}
	var out []quality.RuleFinding
	for _, pr := range probs {
		out = append(out, quality.RuleFinding{Rule: pr.Flag, Detail: pr.String()})
	}
	return out, nil
}

// HumanEdited reports whether a reviewer wrote the record's current revision.
func HumanEdited(ctx context.Context, s *curation.Store, id string) (bool, error) {
	revs, err := s.Revisions(ctx, id)
	if err != nil {
		if errors.Is(err, curation.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return len(revs) > 1 && revs[len(revs)-1].Author.Kind == curation.Human, nil
}
