package sourcing

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/sales"
)

// ExtractionGenerator makes extraction records from a synthetic world: scenario-first (code
// builds the label, a teacher writes the sentence) or teacher-labelled.
type ExtractionGenerator struct {
	Store *curation.Store
	Pack  *sales.Pack
	World *sales.World
	// WorldPath is the world file (relative to the project), recorded as the task fixture.
	WorldPath string
	// Sandbox is the `sales` sandbox from configs/sandboxes.yaml; context is assembled through
	// its tools. Its Fixture and AsOf are set per scenario.
	Sandbox harness.SandboxConfig
	// TasksPath receives one task per scenario (verifier extraction_label).
	TasksPath string
	// Client is the teacher. Nil means --fake: template sentences, no model, no cost.
	Client *llm.Client
	// Weights per intent (coverage gaps); Batch is scenarios per teacher call (default 5).
	Weights map[string]float64
	Batch   int
	// Progress, when set, is told after each scenario (scenario-first: each batch) how many of
	// the total are done.
	Progress func(done, total int)
}

func (g *ExtractionGenerator) tick(done, total int) {
	if g.Progress != nil {
		g.Progress(done, total)
	}
}

// ExtractionReport summarizes a run.
type ExtractionReport struct {
	GenReport
	Scenarios  int            `json:"scenarios"`
	SkipReason map[string]int `json:"skip_reasons,omitempty"`
}

func (g *ExtractionGenerator) teacher() string {
	if g.Client == nil {
		return "template"
	}
	return g.Client.Model.Name()
}

// existingTasks counts the scenarios already in the task file (new ones continue after them).
func (g *ExtractionGenerator) existingTasks() (int, error) {
	b, err := os.ReadFile(g.TasksPath)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strings.Count(string(b), "\n"), nil
}

func (g *ExtractionGenerator) sampler() (*sales.Sampler, error) {
	have, err := g.existingTasks()
	if err != nil {
		return nil, err
	}
	h := sha256.Sum256([]byte(fmt.Sprintf("%s|%d", g.World.ID, have)))
	var seed int64
	for _, b := range h[:8] {
		seed = seed<<8 | int64(b)
	}
	s := sales.NewSampler(g.Pack, g.World, seed, sales.ScenarioOptions{Weights: g.Weights})
	s.Skip(have)
	return s, nil
}

// EstimatePromptChars is the size of one teacher call, for the cost estimate.
func (g *ExtractionGenerator) EstimatePromptChars() int {
	return len(sales.TeacherSystem(g.Pack)) + 400*g.batch()
}

func (g *ExtractionGenerator) batch() int {
	if g.Batch <= 0 {
		return 5
	}
	return g.Batch
}

// contextFor assembles the extractor context through the sales sandbox at recorded_at.
func (g *ExtractionGenerator) contextFor(ctx context.Context, at time.Time, scope sales.Scope) (string, error) {
	c := g.Sandbox
	c.Fixture, c.AsOf = g.WorldPath, at.Format(time.RFC3339)
	sb, err := harness.Open(ctx, c)
	if err != nil {
		return "", err
	}
	defer sb.Close()
	cx, err := sales.BuildContext(ctx, harness.SandboxCaller{Sandbox: sb}, g.Pack, scope)
	if err != nil {
		return "", err
	}
	return cx.System, nil
}

// Scenarios generates n scenario-first records.
func (g *ExtractionGenerator) Scenarios(ctx context.Context, n int) (*ExtractionReport, error) {
	rep := &ExtractionReport{SkipReason: map[string]int{}}
	s, err := g.sampler()
	if err != nil {
		return nil, err
	}
	ts, err := g.toolSet(ctx)
	if err != nil {
		return nil, err
	}
	g.tick(0, n)
	for done := 0; done < n; {
		// Cancelled between batches: what was made is kept.
		if err := cancelled(ctx, &rep.GenReport); err != nil {
			return rep, err
		}
		var batch []*sales.Scenario
		for len(batch) < g.batch() && done+len(batch) < n {
			sc, err := s.Next()
			if err != nil {
				return rep, err
			}
			batch = append(batch, sc)
		}
		rep.Scenarios += len(batch)
		drafts := map[string]sales.Draft{}
		if g.Client == nil {
			for _, sc := range batch {
				u, ev := sc.TemplateUtterance()
				drafts[sc.ID] = sales.Draft{ID: sc.ID, Utterance: u, Evidence: ev}
			}
		} else {
			res, err := g.Client.RunMessages(ctx, "extraction-utterance", sales.TeacherPromptVersion, []llm.Message{
				{Role: "system", Content: sales.TeacherSystem(g.Pack)}, {Role: "user", Content: sales.TeacherUser(batch)}})
			if err != nil {
				if err := stop(&rep.GenReport, err); err != nil {
					return rep, err
				}
				return rep, nil
			}
			rep.CostUSD += res.CostUSD
			ds, perr := sales.ParseDrafts(res.Text)
			if perr != nil {
				rep.Skipped += len(batch)
				rep.SkipReason["unparseable reply"] += len(batch)
			}
			for _, d := range ds {
				drafts[d.ID] = d
			}
		}
		for _, sc := range batch {
			done++
			d, ok := drafts[sc.ID]
			if !ok {
				if g.Client != nil && len(drafts) > 0 {
					rep.Skipped++
					rep.SkipReason["no reply for scenario"]++
				}
				continue
			}
			if why := sales.CheckDraft(sc, d); why != "" {
				rep.Skipped++
				rep.SkipReason[why]++
				continue
			}
			id, err := g.store(ctx, ts, sc, d)
			if err != nil {
				return rep, err
			}
			if id == "" {
				rep.Skipped++
				rep.SkipReason["label checks failed"]++
				continue
			}
			rep.Created = append(rep.Created, id)
		}
		g.tick(done, n)
	}
	return rep, nil
}

func (g *ExtractionGenerator) toolSet(ctx context.Context) (*curation.ToolSet, error) {
	def := sales.ToolDef(g.Pack)
	if err := g.Store.PinPackVersion(ctx, g.Pack.ID, g.Pack.Version, g.Pack.Hash()); err != nil {
		return nil, err
	}
	return g.Store.PutToolSet(ctx, Importer, sales.HarnessName, g.Pack.Ref(), []curation.ToolDef{{Name: def.Name, Description: def.Description, InputSchema: def.InputSchema}})
}

// store writes the scenario's task and its record. It returns "" (and stores nothing) if the
// label would fail its own checks, which means the draft changed the meaning.
func (g *ExtractionGenerator) store(ctx context.Context, ts *curation.ToolSet, sc *sales.Scenario, d sales.Draft) (string, error) {
	label, err := sc.LabelFor(d.Evidence)
	if err != nil {
		return "", nil
	}
	snap := sales.TakeSnapshot(g.World, sc.RecordedAt)
	if probs := sales.CheckLabel(sales.CheckInput{Pack: g.Pack, Snapshot: snap, Utterance: d.Utterance, RecordedAt: sc.RecordedAt, Args: label.Args(), Expected: &sc.Expected}); len(probs) > 0 {
		return "", nil
	}
	sys, err := g.contextFor(ctx, sc.RecordedAt, sc.Scope)
	if err != nil {
		return "", err
	}
	split := "train"
	if g.World.Split == sales.SplitEval {
		split = "test"
	}
	args, _ := json.Marshal(harness.ExtractionArgs{Scenario: sc.ID, Scope: sc.Scope, Expected: sc.Expected})
	task := harness.TaskSpec{Task: harness.Task{ID: sc.ID, Prompt: d.Utterance}, Sandbox: "sales", Fixture: g.WorldPath, AsOf: sc.RecordedAt.Format(time.RFC3339),
		Verifier: "extraction_label", VerifierArgs: args, Split: split, Category: sc.Category()}
	if err := appendJSONL(g.TasksPath, task); err != nil {
		return "", err
	}
	msgs := extractionMessages(sys, sc.RecordedAt, d.Utterance, label.Args())
	r, err := g.Store.CreateRecord(ctx, curation.Author{Name: "generator:" + g.teacher(), Kind: curation.System}, curation.NewRecord{
		Messages: msgs, Category: sc.Category(), ToolSet: ts.Hash,
		Provenance: curation.Provenance{Origin: curation.OriginSynthetic, Model: g.teacher(), PromptVersion: sales.TeacherPromptVersion, TaskID: sc.ID,
			Pack: g.Pack.ID, PackVersion: g.Pack.Version, World: g.World.ID, AsOf: sc.RecordedAt.Format(time.RFC3339), Scenario: sc.ID, Labeler: "code",
			SourceRef: g.WorldPath},
	})
	if err != nil {
		return "", err
	}
	return r.ID, nil
}

func extractionMessages(system string, at time.Time, utterance string, args json.RawMessage) []curation.Message {
	return []curation.Message{
		{Role: "system", Content: system},
		{Role: "user", Content: sales.UserMessage(at, utterance)},
		{Role: "assistant", ToolCalls: []curation.ToolCall{{ID: "call_1", Name: sales.ToolName, Arguments: args}}},
	}
}

// TeacherLabelled generates n records whose utterances are free-form and whose labels a
// teacher writes; they get structure checks only and are marked teacher:<model>.
func (g *ExtractionGenerator) TeacherLabelled(ctx context.Context, n int) (*ExtractionReport, error) {
	rep := &ExtractionReport{SkipReason: map[string]int{}}
	s, err := g.sampler()
	if err != nil {
		return nil, err
	}
	ts, err := g.toolSet(ctx)
	if err != nil {
		return nil, err
	}
	labeler := "teacher:" + g.teacher()
	i := 0
	defer func() { g.tick(i, n) }()
	for ; i < n; i++ {
		g.tick(i, n)
		if err := cancelled(ctx, &rep.GenReport); err != nil {
			return rep, err
		}
		sc, err := s.Next()
		if err != nil {
			return rep, err
		}
		rep.Scenarios++
		snap := sales.TakeSnapshot(g.World, sc.RecordedAt)
		sys, err := g.contextFor(ctx, sc.RecordedAt, sc.Scope)
		if err != nil {
			return rep, err
		}
		var utterance string
		var args json.RawMessage
		if g.Client == nil {
			// Offline: the template sentence, labelled by the template "teacher".
			u, ev := sc.TemplateUtterance()
			l, _ := sc.LabelFor(ev)
			utterance, args = u, l.Args()
		} else {
			res, err := g.Client.RunMessages(ctx, "extraction-freeform", "sales-freeform@1", []llm.Message{
				{Role: "system", Content: sales.FreeformSystem}, {Role: "user", Content: sales.FreeformUser(snap, i)}})
			if err != nil {
				if err := stop(&rep.GenReport, err); err != nil {
					return rep, err
				}
				return rep, nil
			}
			rep.CostUSD += res.CostUSD
			utterance = strings.TrimSpace(llm.StripFence(res.Text))
			lab, err := g.Client.RunMessages(ctx, "extraction-label", "sales-label@1", []llm.Message{
				{Role: "system", Content: sys + sales.LabelInstruction}, {Role: "user", Content: sales.UserMessage(sc.RecordedAt, utterance)}})
			if err != nil {
				if err := stop(&rep.GenReport, err); err != nil {
					return rep, err
				}
				return rep, nil
			}
			rep.CostUSD += lab.CostUSD
			if args, err = sales.ParseArgs(lab.Text); err != nil {
				rep.Skipped++
				rep.SkipReason["unparseable label"]++
				continue
			}
		}
		// Structure checks run in `ft quality run`; failing records stay drafts with their flags.
		var l sales.Label
		json.Unmarshal(args, &l)
		cat := "none"
		if len(l.Mutations) > 0 {
			cat = l.Mutations[0].Intent
		}
		r, err := g.Store.CreateRecord(ctx, curation.Author{Name: "generator:" + g.teacher(), Kind: curation.System}, curation.NewRecord{
			Messages: extractionMessages(sys, sc.RecordedAt, utterance, args), Category: cat + "/" + g.Pack.ID + "/teacher", ToolSet: ts.Hash,
			Provenance: curation.Provenance{Origin: curation.OriginSynthetic, Model: g.teacher(), PromptVersion: "sales-freeform@1",
				Pack: g.Pack.ID, PackVersion: g.Pack.Version, World: g.World.ID, AsOf: sc.RecordedAt.Format(time.RFC3339), Labeler: labeler, SourceRef: g.WorldPath},
		})
		if errors.Is(err, curation.ErrInvalidMessages) {
			rep.Skipped++
			rep.SkipReason["invalid messages"]++
			continue
		}
		if err != nil {
			return rep, err
		}
		rep.Created = append(rep.Created, r.ID)
	}
	return rep, nil
}

func appendJSONL(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return err
}
