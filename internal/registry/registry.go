package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/eval"
	"t10-finetune/internal/providers"
	"t10-finetune/internal/runs"
	"t10-finetune/internal/scan"
)

// Record is the registry entry for one run. It is safe to commit: it holds no credentials.
type Record struct {
	RunID string `json:"run_id"`
	// Project is the project the run was made in (empty for older entries).
	Project        string                     `json:"project,omitempty"`
	Name           string                     `json:"name"`
	Provider       string                     `json:"provider"`
	AdapterVersion string                     `json:"adapter_version"`
	JobID          string                     `json:"job_id"`
	BaseModel      string                     `json:"base_model"`
	Method         string                     `json:"method"`
	DatasetVersion string                     `json:"dataset_version"`
	Seed           int64                      `json:"seed"`
	Replica        int                        `json:"replica,omitempty"`
	ReproducedFrom string                     `json:"reproduced_from,omitempty"`
	Config         runs.Config                `json:"config"`
	Status         providers.JobStatus        `json:"status"`
	ProviderStatus string                     `json:"provider_status,omitempty"`
	Message        string                     `json:"message,omitempty"`
	ResultType     providers.ResultType       `json:"result_type,omitempty"`
	ModelID        string                     `json:"model_id,omitempty"`
	ArtifactURL    string                     `json:"artifact_url,omitempty"`
	Test           map[string]eval.Comparison `json:"test_metrics,omitempty"`
	Sanity         map[string]eval.Comparison `json:"sanity_metrics,omitempty"`
	Judge          *eval.JudgeInfo            `json:"judge,omitempty"`
	Decision       string                     `json:"decision,omitempty"` // promote, reject, or "" if not evaluated
	// Extraction summarizes an extraction evaluation (sales capture extractors).
	Extraction   *ExtractionSummary `json:"extraction,omitempty"`
	Reasons      []string           `json:"reasons,omitempty"`
	CostEstimate float64            `json:"cost_estimate_usd"`
	SubmittedAt  time.Time          `json:"submitted_at"`
	FinishedAt   time.Time          `json:"finished_at,omitempty"`
	RegisteredAt time.Time          `json:"registered_at"`
}

// Promoted reports whether the gate promoted this run.
func (r *Record) Promoted() bool { return r.Decision == "promote" }

// FromRun builds a record from a run's manifest and, if present, its evaluation.
func FromRun(runsDir, runID string) (*Record, error) {
	m, err := runs.Load(runsDir, runID)
	if err != nil {
		return nil, err
	}
	r := &Record{
		RunID: m.RunID, Project: m.Project, Name: m.Config.Name, Provider: m.Provider, AdapterVersion: m.AdapterVersion, JobID: m.Job.ID,
		BaseModel: m.Config.BaseModel, Method: m.Config.Method, DatasetVersion: m.DatasetVersion, Seed: m.Config.Seed,
		Replica: m.Replica, ReproducedFrom: m.ReproducedFrom, Config: m.Config, Status: m.Job.Status,
		ProviderStatus: m.Job.ProviderStatus, Message: m.Job.Message, CostEstimate: m.Estimate.USD,
		SubmittedAt: m.SubmittedAt, FinishedAt: m.FinishedAt, RegisteredAt: time.Now().UTC(),
	}
	if m.Result != nil {
		r.ResultType, r.ModelID, r.ArtifactURL = m.Result.Type, m.Result.ModelID, m.Result.URL
	}
	if res, err := eval.LoadResults(filepath.Join(runsDir, m.RunID, "eval")); err == nil {
		r.Test, r.Sanity, r.Judge = res.Test, res.Sanity, res.Judge
		if x := res.Extraction; x != nil {
			r.Extraction = summarizeExtraction(x)
		}
		if res.Decision != nil {
			r.Decision, r.Reasons = res.Decision.Verdict, res.Decision.Reasons
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return r, nil
}

// Save writes registry/<run-id>.json, refusing if it would contain a credential.
func Save(dir string, r *Record) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if scan.HasSecret(string(b)) {
		return fmt.Errorf("refusing to register %s: the record would contain a credential", r.RunID)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, r.RunID+".json"), append(b, '\n'), 0o644)
}

// All returns every registered record, newest first.
func All(dir string) ([]*Record, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Record
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		var r Record
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		out = append(out, &r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SubmittedAt.After(out[j].SubmittedAt) })
	return out, nil
}

// Find returns the record for a run id or model id.
func Find(dir, ref string) (*Record, error) {
	all, err := All(dir)
	if err != nil {
		return nil, err
	}
	for _, r := range all {
		if r.RunID == ref || (r.ModelID != "" && r.ModelID == ref) {
			return r, nil
		}
	}
	return nil, fmt.Errorf("no registered run or model %q", ref)
}

// Promoted lists records the gate promoted.
func Promoted(dir string) ([]*Record, error) {
	all, err := All(dir)
	if err != nil {
		return nil, err
	}
	var out []*Record
	for _, r := range all {
		if r.Promoted() {
			out = append(out, r)
		}
	}
	return out, nil
}

// ForDataset lists runs that trained on a dataset version (hash or prefix).
func ForDataset(dir, version string) ([]*Record, error) {
	all, err := All(dir)
	if err != nil {
		return nil, err
	}
	var out []*Record
	for _, r := range all {
		if strings.HasPrefix(r.DatasetVersion, version) {
			out = append(out, r)
		}
	}
	return out, nil
}

// TrainingRecord is one training example behind a model, traced into curation.
type TrainingRecord struct {
	Round      string            `json:"round,omitempty"`
	ID         string            `json:"id"`
	Split      string            `json:"split"`
	RevisionID int64             `json:"revision_id"`
	Origin     curation.Origin   `json:"origin"`
	Source     string            `json:"source,omitempty"`
	ApprovedBy string            `json:"approved_by"`
	Guideline  int               `json:"guideline_version"`
	Revisions  []curation.Author `json:"revision_authors"`
}

// Lineage is the full trail from a model to the people who approved its data.
type Lineage struct {
	Record  *Record           `json:"run"`
	Dataset datasets.Manifest `json:"dataset"`
	Records []TrainingRecord  `json:"records"`
	Rounds  []RoundLineage    `json:"rounds,omitempty"`
}

// RoundLineage is a self-training round that contributed training records.
type RoundLineage struct {
	ID        string   `json:"id"`
	Model     string   `json:"model"` // the model that generated the round
	TaskSet   string   `json:"task_set"`
	Records   int      `json:"records"`  // records from this round in the training splits
	Auditors  []string `json:"auditors"` // reviewers who decided the round's audit sample
	StartedBy string   `json:"started_by"`
}

// TraceLineage follows a registered run or model back to its dataset version, provider job,
// and each training record's revision history and approver. Records are limited to the
// splits that were uploaded (train and val).
func TraceLineage(ctx context.Context, regDir, datasetRoot string, s *curation.Store, ref string) (*Lineage, error) {
	r, err := Find(regDir, ref)
	if err != nil {
		return nil, err
	}
	v, err := datasets.Resolve(datasetRoot, r.DatasetVersion)
	if err != nil {
		return nil, err
	}
	l := &Lineage{Record: r, Dataset: v.Manifest}
	for _, sp := range []string{datasets.Train, datasets.Val} {
		recs, err := v.Records(sp)
		if err != nil {
			return nil, err
		}
		for _, dr := range recs {
			tr := TrainingRecord{ID: dr.ID, Split: sp, RevisionID: dr.Metadata.RevisionID, Origin: dr.Metadata.Provenance.Origin, Source: dr.Metadata.Provenance.SourceRef}
			if s != nil {
				changes, err := s.StateChanges(ctx, dr.ID)
				if err != nil && !errors.Is(err, curation.ErrNotFound) {
					return nil, err
				}
				for _, c := range changes {
					if c.To == curation.StateApproved {
						tr.ApprovedBy, tr.Guideline = c.Author.Name, c.GuidelineVersion
					}
				}
				revs, err := s.Revisions(ctx, dr.ID)
				if err != nil {
					return nil, err
				}
				for _, rv := range revs {
					if rv.ID > dr.Metadata.RevisionID {
						break // later edits are not in this dataset version
					}
					tr.Revisions = append(tr.Revisions, rv.Author)
				}
			}
			tr.Round = dr.Metadata.Provenance.Round
			l.Records = append(l.Records, tr)
		}
	}
	if s != nil {
		if err := l.addRounds(ctx, s); err != nil {
			return nil, err
		}
	}
	return l, nil
}

// addRounds summarizes the rounds the training records came from.
func (l *Lineage) addRounds(ctx context.Context, s *curation.Store) error {
	counts := map[string]int{}
	var order []string
	for _, tr := range l.Records {
		if tr.Round == "" {
			continue
		}
		if counts[tr.Round] == 0 {
			order = append(order, tr.Round)
		}
		counts[tr.Round]++
	}
	sort.Strings(order)
	for _, id := range order {
		rd, err := s.Round(ctx, id)
		if err != nil {
			l.Rounds = append(l.Rounds, RoundLineage{ID: id, Records: counts[id], Model: "(round not in this store)"})
			continue
		}
		rl := RoundLineage{ID: id, Model: rd.Model, TaskSet: rd.TaskSet, Records: counts[id], StartedBy: rd.CreatedBy}
		recs, err := s.RoundRecords(ctx, id)
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, r := range recs {
			sigs, _ := s.Signals(ctx, r.ID)
			audited := false
			for _, g := range sigs {
				audited = audited || (g.Kind == curation.SignalAudit && g.Name == "round")
			}
			if !audited {
				continue
			}
			changes, _ := s.StateChanges(ctx, r.ID)
			for _, c := range changes {
				if (c.To == curation.StateApproved || c.To == curation.StateRejected) && c.Author.Kind == curation.Human && !seen[c.Author.Name] {
					seen[c.Author.Name] = true
					rl.Auditors = append(rl.Auditors, c.Author.Name)
				}
			}
		}
		sort.Strings(rl.Auditors)
		l.Rounds = append(l.Rounds, rl)
	}
	return nil
}

// SecretFinding is a credential found in a committed file.
type SecretFinding struct {
	Path  string `json:"path"`
	Match string `json:"match"`
	Name  string `json:"name"`
}

// ScanForSecrets walks dirs and reports likely credentials in any file. Run it in CI over
// registry/, runs/ and dataset outputs to keep committed files secret-free.
func ScanForSecrets(dirs ...string) ([]SecretFinding, error) {
	var out []SecretFinding
	for _, d := range dirs {
		err := filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if e.IsDir() {
				return nil
			}
			info, err := e.Info()
			if err != nil || info.Size() > 64<<20 {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for _, f := range scan.Text(string(b)) {
				if f.Kind == "secret" {
					out = append(out, SecretFinding{Path: p, Match: f.Match, Name: f.Name})
				}
			}
			return nil
		})
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

// ExtractionSummary is what the registry keeps of an extraction evaluation: the gold files the
// model was judged on, and the headline numbers for base and tuned.
type ExtractionSummary struct {
	Gold         []eval.GoldFile `json:"gold"`
	Training     PackF1          `json:"training"`
	Packs        []PackF1        `json:"packs"`
	BaseGuessed  float64         `json:"base_guessed_rate"`
	TunedGuessed float64         `json:"tuned_guessed_rate"`
	BaseInvalid  float64         `json:"base_invalid_rate"`
	TunedInvalid float64         `json:"tuned_invalid_rate"`
}

// PackF1 is mutation F1 for one pack (or the pooled training packs).
type PackF1 struct {
	Pack    string  `json:"pack"`
	HeldOut bool    `json:"held_out,omitempty"`
	Items   int     `json:"items"`
	BaseF1  float64 `json:"base_f1"`
	TunedF1 float64 `json:"tuned_f1"`
}

// SummarizeExtraction is an extraction evaluation's gold files and F1 per pack, held-out
// packs marked, as the registry keeps it.
func SummarizeExtraction(x *eval.ExtractionResults) *ExtractionSummary { return summarizeExtraction(x) }

func summarizeExtraction(x *eval.ExtractionResults) *ExtractionSummary {
	s := &ExtractionSummary{Gold: x.Gold,
		Training:    PackF1{Pack: "training packs", Items: x.TrainingTuned.Items, BaseF1: x.TrainingBase.F1, TunedF1: x.TrainingTuned.F1},
		BaseGuessed: x.Base.Overall.GuessedRate, TunedGuessed: x.Tuned.Overall.GuessedRate,
		BaseInvalid: x.Base.Overall.InvalidRate, TunedInvalid: x.Tuned.Overall.InvalidRate}
	var packs []string
	for p := range x.Tuned.ByPack {
		packs = append(packs, p)
	}
	sort.Strings(packs)
	for _, p := range packs {
		held := false
		for _, h := range x.HeldOutPacks {
			held = held || h == p
		}
		s.Packs = append(s.Packs, PackF1{Pack: p, HeldOut: held, Items: x.Tuned.ByPack[p].Items, BaseF1: x.Base.ByPack[p].F1, TunedF1: x.Tuned.ByPack[p].F1})
	}
	return s
}
