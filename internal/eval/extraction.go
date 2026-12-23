package eval

import (
	"bufio"
	"context"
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

// ExtractionItem is one gold item with what is needed to rebuild its context.
type ExtractionItem struct {
	File      string // the gold file it came from
	Item      sales.GoldItem
	Pack      *sales.Pack
	World     *sales.World
	WorldPath string
}

// ExtractionOutput is one model's answer to one gold item, saved so scores can be recomputed.
type ExtractionOutput struct {
	File       string          `json:"file"`
	Item       string          `json:"item"`
	Pack       string          `json:"pack"`
	Model      string          `json:"model"` // base or tuned
	ModelName  string          `json:"model_name"`
	Raw        string          `json:"raw,omitempty"`  // the model's text, when it wrote some
	Args       json.RawMessage `json:"args,omitempty"` // the propose_mutations arguments; absent: no call
	ParseError string          `json:"parse_error,omitempty"`
	CostUSD    float64         `json:"cost_usd"`
	CostKnown  bool            `json:"cost_known"`
}

// GoldFile describes a gold file used in an evaluation.
type GoldFile struct {
	Path        string `json:"path"`
	SHA256      string `json:"sha256"`
	Items       int    `json:"items"`
	Pack        string `json:"pack"`
	PackVersion int    `json:"pack_version"`
	HeldOut     bool   `json:"held_out"`
}

// ExtractionResults is the extraction part of an evaluation.
type ExtractionResults struct {
	Gold         []GoldFile              `json:"gold"`
	HeldOutPacks []string                `json:"held_out_packs,omitempty"`
	Base         sales.ExtractionMetrics `json:"base"`
	Tuned        sales.ExtractionMetrics `json:"tuned"`
	// TrainingBase and TrainingTuned pool the packs that are not held out (the gate's F1).
	TrainingBase  sales.Metrics `json:"training_base"`
	TrainingTuned sales.Metrics `json:"training_tuned"`
	Stopped       string        `json:"stopped,omitempty"`
	Dir           string        `json:"dir"`
}

// ExtractionRunner asks the base and the tuned model for one propose_mutations call per gold
// item, in the context the item's snapshot gives through the sales sandbox.
type ExtractionRunner struct {
	Base, Tuned harness.Model
	Items       []ExtractionItem
	Sandbox     harness.SandboxConfig // the sales sandbox; fixture and as_of set per item
	Temperature float64
	MaxTokens   int
	OutDir      string // outputs go to OutDir/extraction/outputs.jsonl
	// Progress, when set, is told after each gold item how many of the total are done.
	Progress func(done, total int)
}

// Run calls both models on every item and saves the outputs. It stops at the spend limit,
// keeping what ran, and reports why. Cancelled (ctx done), it stops between items, saves the
// outputs so far and returns the context's error.
func (r *ExtractionRunner) Run(ctx context.Context) ([]ExtractionOutput, string, error) {
	var outs []ExtractionOutput
	stopped := ""
	maxTok := r.MaxTokens
	if maxTok == 0 {
		maxTok = 1024
	}
	tick := func(done int) {
		if r.Progress != nil {
			r.Progress(done, len(r.Items))
		}
	}
items:
	for i, it := range r.Items {
		tick(i)
		if err := ctx.Err(); err != nil {
			if serr := SaveExtractionOutputs(filepath.Join(r.OutDir, "extraction", "outputs.jsonl"), outs); serr != nil {
				return nil, "", serr
			}
			return outs, "cancelled", err
		}
		msgs, err := r.prompt(ctx, it)
		if err != nil {
			return nil, "", fmt.Errorf("%s item %s: %w", it.File, it.Item.ID, err)
		}
		def := sales.ToolDef(it.Pack)
		tools := []curation.ToolDef{{Name: def.Name, Description: def.Description, InputSchema: def.InputSchema}}
		for _, side := range []struct {
			label string
			m     harness.Model
		}{{"base", r.Base}, {"tuned", r.Tuned}} {
			res, err := side.m.Step(ctx, harness.StepRequest{Messages: msgs, Tools: tools, Temperature: r.Temperature, MaxTokens: maxTok})
			if errors.Is(err, llm.ErrBudgetExhausted) {
				stopped = err.Error()
				break items
			}
			if err != nil {
				return nil, "", fmt.Errorf("%s model on %s: %w", side.label, it.Item.ID, err)
			}
			o := ExtractionOutput{File: it.File, Item: it.Item.ID, Pack: it.Item.Pack, Model: side.label, ModelName: side.m.Name(),
				Raw: firstNonEmpty(res.Raw, res.Message.Content), ParseError: res.ParseError, CostUSD: res.CostUSD, CostKnown: res.CostKnown}
			for _, c := range res.Message.ToolCalls {
				if c.Name == sales.ToolName {
					o.Args = c.Arguments
					break
				}
			}
			outs = append(outs, o)
		}
		tick(i + 1)
	}
	if err := SaveExtractionOutputs(filepath.Join(r.OutDir, "extraction", "outputs.jsonl"), outs); err != nil {
		return nil, "", err
	}
	return outs, stopped, nil
}

// prompt is the context and sentence the extractor gets, built through the sandbox tools.
func (r *ExtractionRunner) prompt(ctx context.Context, it ExtractionItem) ([]curation.Message, error) {
	at, err := time.Parse(time.RFC3339, it.Item.RecordedAt)
	if err != nil {
		return nil, fmt.Errorf("recorded_at: %w", err)
	}
	asOf := it.Item.AsOf
	if asOf == "" {
		asOf = it.Item.RecordedAt
	}
	c := r.Sandbox
	c.Fixture, c.AsOf = it.WorldPath, asOf
	sb, err := harness.Open(ctx, c)
	if err != nil {
		return nil, err
	}
	defer sb.Close()
	cx, err := sales.BuildContext(ctx, harness.SandboxCaller{Sandbox: sb}, it.Pack, it.Item.Scope)
	if err != nil {
		return nil, err
	}
	return []curation.Message{{Role: "system", Content: cx.System}, {Role: "user", Content: sales.UserMessage(at, it.Item.Utterance)}}, nil
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if strings.TrimSpace(x) != "" {
			return x
		}
	}
	return ""
}

// ScoreExtraction scores saved outputs against their gold items.
func ScoreExtraction(items []ExtractionItem, outs []ExtractionOutput, heldOut []string, gold []GoldFile) *ExtractionResults {
	byKey := map[string]ExtractionItem{}
	for _, it := range items {
		byKey[it.File+"|"+it.Item.ID] = it
	}
	var base, tuned []sales.ItemScore
	for _, o := range outs {
		it, ok := byKey[o.File+"|"+o.Item]
		if !ok {
			continue
		}
		asOf := it.Item.AsOf
		if asOf == "" {
			asOf = it.Item.RecordedAt
		}
		at, _ := time.Parse(time.RFC3339, asOf)
		s := sales.ScoreItem(it.Pack, sales.TakeSnapshot(it.World, at), it.Item, o.Args)
		if o.Model == "base" {
			base = append(base, s)
		} else {
			tuned = append(tuned, s)
		}
	}
	var training []string
	for _, p := range append(sales.PackNames(base), sales.PackNames(tuned)...) {
		if !containsStr(heldOut, p) && !containsStr(training, p) {
			training = append(training, p)
		}
	}
	return &ExtractionResults{Gold: gold, HeldOutPacks: heldOut, Base: sales.Aggregate(base), Tuned: sales.Aggregate(tuned),
		TrainingBase: sales.Pooled(base, training), TrainingTuned: sales.Pooled(tuned, training)}
}

func containsStr(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// SaveExtractionOutputs writes outputs as JSONL.
func SaveExtractionOutputs(path string, outs []ExtractionOutput) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, o := range outs {
		if err := enc.Encode(o); err != nil {
			return err
		}
	}
	return nil
}

// LoadExtractionOutputs reads saved outputs.
func LoadExtractionOutputs(path string) ([]ExtractionOutput, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []ExtractionOutput
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var o ExtractionOutput
		if err := json.Unmarshal(sc.Bytes(), &o); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, sc.Err()
}

// decideExtraction applies the extractor gate.
func decideExtraction(x *ExtractionResults, g Gate, d *Decision) {
	if x.Stopped != "" {
		d.note("evaluation ended early (" + x.Stopped + "); results cover what ran")
	}
	b, t := x.TrainingBase, x.TrainingTuned
	switch delta := t.F1 - b.F1; {
	case t.Items == 0 || b.Items == 0:
		d.fail("no gold items from training packs: F1 could not be compared")
	case delta < g.MinF1Improvement-1e-9:
		d.fail(fmt.Sprintf("mutation F1 (training packs): tuned %.3f vs base %.3f (%+.3f) is short of the required +%.3f", t.F1, b.F1, delta, g.MinF1Improvement))
	default:
		d.pass(fmt.Sprintf("mutation F1 (training packs): tuned %.3f vs base %.3f (%+.3f, required +%.3f)", t.F1, b.F1, delta, g.MinF1Improvement))
	}
	bo, to := x.Base.Overall, x.Tuned.Overall
	if to.AmbiguousItems == 0 {
		d.note("guessed-when-should-ask: no ambiguous gold items, unchecked")
	} else if rise := to.GuessedRate - bo.GuessedRate; rise > g.MaxGuessIncrease+1e-9 {
		d.fail(fmt.Sprintf("guessed-when-should-ask: tuned %.3f vs base %.3f rises %.3f, more than the allowed %.3f", to.GuessedRate, bo.GuessedRate, rise, g.MaxGuessIncrease))
	} else {
		d.pass(fmt.Sprintf("guessed-when-should-ask: tuned %.3f vs base %.3f (allowed rise %.3f)", to.GuessedRate, bo.GuessedRate, g.MaxGuessIncrease))
	}
	if rise := to.InvalidRate - bo.InvalidRate; rise > g.MaxInvalidIncrease+1e-9 {
		d.fail(fmt.Sprintf("invalid calls: tuned %.3f vs base %.3f rises %.3f, more than the allowed %.3f", to.InvalidRate, bo.InvalidRate, rise, g.MaxInvalidIncrease))
	} else {
		d.pass(fmt.Sprintf("invalid calls: tuned %.3f vs base %.3f (allowed rise %.3f)", to.InvalidRate, bo.InvalidRate, g.MaxInvalidIncrease))
	}
	for _, p := range x.HeldOutPacks {
		tp, ok1 := x.Tuned.ByPack[p]
		bp, ok2 := x.Base.ByPack[p]
		if !ok1 || !ok2 || tp.Items == 0 {
			d.note(fmt.Sprintf("held-out pack %s: no gold items, unchecked", p))
			continue
		}
		ok := true
		if tp.F1 < g.HeldOutFloor-1e-9 {
			ok = false
			d.fail(fmt.Sprintf("held-out pack %s: tuned F1 %.3f is below the floor %.3f", p, tp.F1, g.HeldOutFloor))
		}
		if drop := bp.F1 - tp.F1; drop > g.MaxHeldOutDrop+1e-9 {
			ok = false
			d.fail(fmt.Sprintf("held-out pack %s: tuned F1 %.3f vs base %.3f drops %.3f, more than the allowed %.3f", p, tp.F1, bp.F1, drop, g.MaxHeldOutDrop))
		}
		if ok {
			d.pass(fmt.Sprintf("held-out pack %s: tuned F1 %.3f vs base %.3f (floor %.3f, allowed drop %.3f)", p, tp.F1, bp.F1, g.HeldOutFloor, g.MaxHeldOutDrop))
		} else {
			d.Promote = false
		}
	}
}
