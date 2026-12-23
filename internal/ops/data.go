package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/sales"
	"t10-finetune/internal/sourcing"
)

// datasetIn resolves a dataset version under root ("" for the project's dataset folder).
func (e *Env) datasetIn(root, ref string) (*datasets.Version, error) {
	if root == "" {
		return ResolveDataset(e, ref)
	}
	o := *e
	o.RunOptions.DatasetRoot = root
	return ResolveDataset(&o, ref)
}

// ValidateInput checks a dataset version (ft data validate).
type ValidateInput struct {
	Root      string `json:"root,omitempty"` // default data/canonical
	Version   string `json:"version"`
	MaxTokens int    `json:"max_tokens"` // 0 = no limit
}

// ValidateResult is what a validation found.
type ValidateResult struct {
	Version string           `json:"version"`
	Issues  []datasets.Issue `json:"issues"`
}

// ValidateDataset checks record shape, ids, token length and cross-split leaks. It prints each
// issue, and fails naming the count when there are any.
func ValidateDataset(e *Env, in ValidateInput) (*ValidateResult, error) {
	v, err := e.datasetIn(in.Root, in.Version)
	if err != nil {
		return nil, err
	}
	issues, err := v.Validate(datasets.ValidateOptions{MaxTokens: in.MaxTokens})
	if err != nil {
		return nil, err
	}
	res := &ValidateResult{Version: v.Manifest.Version, Issues: issues}
	for _, is := range issues {
		fmt.Fprintf(e.Out, "%s %s: %s\n", is.Split, is.RecordID, is.Problem)
	}
	if len(issues) > 0 {
		return res, fmt.Errorf("%d issues in %s", len(issues), v.Manifest.Version)
	}
	fmt.Fprintf(e.Out, "%s is valid\n", v.Manifest.Version)
	return res, nil
}

// ExportInput writes a dataset version's train and validation splits for a provider
// (ft data export).
type ExportInput struct {
	Root           string `json:"root,omitempty"`
	Version        string `json:"version"`
	Format         string `json:"format"`
	OutDir         string `json:"-"` // default data/exports/<version>; the app never sets it
	AllowSensitive bool   `json:"allow_sensitive,omitempty"`
	MaxTokens      int    `json:"max_tokens"`
}

// ExportDataset validates the version, refuses it if it has issues or (unless allowed) secrets
// or personal data, and writes the splits. The test split is never exported.
func ExportDataset(e *Env, in ExportInput) (*datasets.ExportResult, error) {
	v, err := e.datasetIn(in.Root, in.Version)
	if err != nil {
		return nil, err
	}
	issues, err := v.Validate(datasets.ValidateOptions{MaxTokens: in.MaxTokens})
	if err != nil {
		return nil, err
	}
	if len(issues) > 0 {
		return nil, fmt.Errorf("%d validation issues; run `ft data validate %s`", len(issues), v.Manifest.Version)
	}
	findings, err := v.CheckUpload(in.AllowSensitive)
	for _, f := range findings {
		for _, m := range f.Matches {
			fmt.Fprintf(e.Out, "sensitive: %s %s: %s %s\n", f.Split, f.RecordID, m.Name, m.Match)
		}
	}
	if err != nil {
		return nil, err
	}
	ex, err := datasets.GetExporter(in.Format)
	if err != nil {
		return nil, err
	}
	dir := in.OutDir
	if dir == "" {
		dir = filepath.Join(artifacts.Exports.Rel(), v.Manifest.Version)
	}
	res, err := v.Export(ex, dir)
	if err != nil {
		return nil, err
	}
	for _, sp := range []string{datasets.Train, datasets.Val} {
		if p := res.Files[sp]; p != "" {
			fmt.Fprintf(e.Out, "%s: %s (%d records)\n", sp, p, res.Counts[sp])
		}
	}
	return res, nil
}

// Backup writes a dated copy of the store into dir ("" for data/backups) and returns its path.
func Backup(ctx context.Context, e *Env, dir string) (string, error) {
	if dir == "" {
		dir = artifacts.Backups.Rel()
	}
	p, err := e.Store.Backup(ctx, dir)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(e.Out, "backed up to %s\n", p)
	return p, nil
}

// ExportRecords writes the project's records in the given states (none: all) as ft-records
// JSONL to w, for another project's import, and returns how many.
func ExportRecords(ctx context.Context, e *Env, states []string, w io.Writer) (int, error) {
	var sts []curation.State
	for _, st := range states {
		if !curation.State(st).Valid() {
			return 0, fmt.Errorf("unknown state %q", st)
		}
		sts = append(sts, curation.State(st))
	}
	if e.Project == "" {
		return 0, fmt.Errorf("records can only be moved between named projects: run `ft project migrate NAME` first")
	}
	return sourcing.ExportRecords(ctx, e.Store, e.Project, sts, w)
}

// ImportFiles imports files as draft records (ft source import), printing a line per file,
// and returns each file's report.
func ImportFiles(ctx context.Context, e *Env, paths []string, m sourcing.Mapping) ([]*sourcing.ImportReport, error) {
	m.Project = e.Project
	var reps []*sourcing.ImportReport
	for _, f := range paths {
		rep, err := sourcing.ImportFile(ctx, e.Store, f, m)
		if err != nil {
			return reps, err
		}
		reps = append(reps, rep)
		fmt.Fprintf(e.Out, "%s: %d records imported, %d rows skipped\n", f, len(rep.Created), len(rep.Errors))
		if len(rep.ToolSets) > 0 {
			fmt.Fprintf(e.Out, "  tool sets: %s\n", strings.Join(rep.ToolSets, ", "))
		}
		for _, er := range rep.Errors {
			fmt.Fprintf(e.Out, "  line %d: %s\n", er.Line, er.Reason)
		}
	}
	return reps, nil
}

// GoldExportInput writes gold files (ft data gold export).
type GoldExportInput struct {
	Pack      string   `json:"pack,omitempty"`
	RecordIDs []string `json:"record_ids,omitempty"`
}

// GoldFile is one written gold file and its contamination set.
type GoldFile struct {
	Path     string `json:"path"`
	EvalPath string `json:"eval_path"`
	Items    int    `json:"items"`
}

// GoldExport writes approved records from evaluation worlds as gold files, one per pack
// version, each with its contamination set. Given record ids, every one must be an approved
// record from an evaluation world. rel shows a path as the person knows it.
func GoldExport(ctx context.Context, e *Env, in GoldExportInput, rel func(string) string) ([]GoldFile, error) {
	qc, err := e.Quality("")
	if err != nil {
		return nil, err
	}
	if qc.Extraction.Gold == "" {
		return nil, fmt.Errorf("this project has no gold directory (extraction.gold in %s)", DefaultQualityConfig)
	}
	env := harness.NewSalesEnv(qc)
	var recs []*curation.Record
	if len(in.RecordIDs) > 0 {
		if recs, err = e.Store.List(ctx, curation.Filter{IDs: in.RecordIDs}); err != nil {
			return nil, err
		}
		var bad []string
		for _, r := range recs {
			switch {
			case r.Provenance.World == "":
				bad = append(bad, r.ID+" is not a sales extraction record")
			case sales.SplitOfWorld(r.Provenance.World) != sales.SplitEval:
				bad = append(bad, fmt.Sprintf("%s comes from training world %s; gold items come only from evaluation worlds", r.ID, r.Provenance.World))
			case r.State != curation.StateApproved:
				bad = append(bad, fmt.Sprintf("%s is %s, not approved", r.ID, r.State))
			}
		}
		if len(recs) != len(in.RecordIDs) {
			bad = append(bad, fmt.Sprintf("found %d of %d records", len(recs), len(in.RecordIDs)))
		}
		if len(bad) > 0 {
			return nil, fmt.Errorf("gold export refused:\n  %s", strings.Join(bad, "\n  "))
		}
	} else {
		all, err := e.Store.List(ctx, curation.Filter{States: []curation.State{curation.StateApproved}})
		if err != nil {
			return nil, err
		}
		for _, r := range all {
			if sales.SplitOfWorld(r.Provenance.World) == sales.SplitEval && (in.Pack == "" || r.Provenance.Pack == in.Pack) {
				recs = append(recs, r)
			}
		}
	}
	byPack := map[string][]sales.GoldItem{}
	for _, r := range recs {
		it, err := GoldItem(env, r)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", r.ID, err)
		}
		key := sales.GoldFileName(it.Pack, it.PackVersion)
		byPack[key] = append(byPack[key], it)
	}
	if len(byPack) == 0 {
		fmt.Fprintln(e.Out, "no approved records from evaluation worlds yet: generate from an eval world, review, then export")
		return nil, nil
	}
	if err := os.MkdirAll(qc.Extraction.Gold, 0o755); err != nil {
		return nil, err
	}
	var names []string
	for k := range byPack {
		names = append(names, k)
	}
	sort.Strings(names)
	var files []GoldFile
	for _, name := range names {
		items := byPack[name]
		path := filepath.Join(qc.Extraction.Gold, name)
		if err := os.WriteFile(path, sales.EncodeGold(items), 0o644); err != nil {
			return files, err
		}
		evalPath := filepath.Join(qc.Extraction.Gold, sales.EvalFileName(items[0].Pack, items[0].PackVersion))
		if err := os.WriteFile(evalPath, sales.EncodeEvalSet(items), 0o644); err != nil {
			return files, err
		}
		files = append(files, GoldFile{Path: path, EvalPath: evalPath, Items: len(items)})
		fmt.Fprintf(e.Out, "%s: %d gold items (contamination set %s)\n", rel(path), len(items), rel(evalPath))
	}
	fmt.Fprintln(e.Out, "run `ft quality run` so training records that copy a gold utterance are flagged eval_overlap")
	return files, nil
}

// GoldProblem is one finding of a gold check.
type GoldProblem struct {
	File    string `json:"file"`
	Item    string `json:"item"`
	Problem string `json:"problem"`
}

func (p GoldProblem) String() string { return fmt.Sprintf("%s item %s: %s", p.File, p.Item, p.Problem) }

// GoldCheckResult is what checking gold files found.
type GoldCheckResult struct {
	Total    int           `json:"total"`
	Problems []GoldProblem `json:"problems"`
}

// GoldCheck checks gold files (exported or written by experts) against their worlds with the
// label checks. It fails listing every problem when there are any.
func GoldCheck(e *Env, paths []string) (*GoldCheckResult, error) {
	qc, err := e.Quality("")
	if err != nil {
		return nil, err
	}
	env := harness.NewSalesEnv(qc)
	res := &GoldCheckResult{}
	add := func(path, id, problem string) {
		res.Problems = append(res.Problems, GoldProblem{File: path, Item: id, Problem: problem})
	}
	for _, path := range paths {
		items, err := sales.LoadGold(path)
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			res.Total++
			p, err := env.Pack(it.Pack, it.PackVersion)
			if err != nil {
				add(path, it.ID, err.Error())
				continue
			}
			w, err := env.World(it.World)
			if err != nil {
				add(path, it.ID, err.Error())
				continue
			}
			if sales.SplitOfWorld(w.ID) != sales.SplitEval {
				add(path, it.ID, fmt.Sprintf("world %s is a training world", w.ID))
			}
			for _, pr := range sales.CheckGoldItem(p, w, it) {
				add(path, it.ID, pr.String())
			}
		}
	}
	if len(res.Problems) > 0 {
		lines := make([]string, len(res.Problems))
		for i, p := range res.Problems {
			lines[i] = p.String()
		}
		return res, fmt.Errorf("%d problems in %d gold items:\n  %s", len(res.Problems), res.Total, strings.Join(lines, "\n  "))
	}
	fmt.Fprintf(e.Out, "%d gold items pass the label checks\n", res.Total)
	return res, nil
}

// GoldItem turns an approved extraction record into a gold item. The expected answer is the
// record's approved label (a reviewer's edit included).
func GoldItem(env *harness.SalesEnv, r *curation.Record) (sales.GoldItem, error) {
	pv := r.Provenance
	it := sales.GoldItem{ID: r.ID, Pack: pv.Pack, PackVersion: pv.PackVersion, World: pv.World, AsOf: pv.AsOf, Source: r.ID}
	for _, m := range r.Messages {
		switch {
		case m.Role == "user":
			at, utt, err := sales.ParseUserMessage(m.Content)
			if err != nil {
				return it, err
			}
			it.Utterance, it.RecordedAt = utt, at.Format("2006-01-02T15:04:05Z07:00")
		case len(m.ToolCalls) == 1:
			if err := json.Unmarshal(m.ToolCalls[0].Arguments, &it.Expected); err != nil {
				return it, err
			}
		}
	}
	if pv.TaskID != "" {
		t, ok, err := env.Task(pv.TaskID)
		if err != nil {
			return it, err
		}
		if ok {
			var args harness.ExtractionArgs
			if err := json.Unmarshal(t.VerifierArgs, &args); err != nil {
				return it, err
			}
			it.Scope, it.Ambiguous, it.Dates = args.Scope, args.Expected.Ambiguous, args.Expected.Dates
		}
	}
	return it, nil
}
