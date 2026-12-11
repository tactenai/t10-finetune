package runs

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/workspace"
	"time"

	"t10-finetune/internal/datasets"
	"t10-finetune/internal/providers"
	"t10-finetune/internal/scan"
)

// Manifest is everything needed to reproduce and audit a run. It is written at submit time
// and updated as the job progresses. It never contains credentials.
type Manifest struct {
	RunID string `json:"run_id"`
	// Project is the project the run was submitted from (empty for runs made before
	// projects, which belong to the project they sit in).
	Project        string                 `json:"project,omitempty"`
	InputsHash     string                 `json:"inputs_hash"`
	Replica        int                    `json:"replica"` // >0 for an intentional re-run of the same inputs
	ReproducedFrom string                 `json:"reproduced_from,omitempty"`
	Config         Config                 `json:"config"`
	DatasetVersion string                 `json:"dataset_version"`
	Provider       string                 `json:"provider"`
	AdapterVersion string                 `json:"adapter_version"`
	ExportFormat   string                 `json:"export_format"`
	Files          []providers.FileRef    `json:"files"`
	Stats          providers.DatasetStats `json:"stats"`
	Estimate       providers.Estimate     `json:"estimate"`
	Job            providers.Job          `json:"job"`
	Result         *providers.Result      `json:"result,omitempty"`
	SubmittedAt    time.Time              `json:"submitted_at"`
	UpdatedAt      time.Time              `json:"updated_at"`
	FinishedAt     time.Time              `json:"finished_at,omitempty"`
}

// Status is the run's current job status.
func (m *Manifest) Status() providers.JobStatus { return m.Job.Status }

// Options are the paths and switches a run uses.
type Options struct {
	RunsDir     string // default runs
	DatasetRoot string // default data/canonical
	// Project is the selected project: its datasets only, recorded in the manifest.
	Project string
	// AllowSensitive uploads even when the pre-upload scan finds secrets or personal data.
	AllowSensitive bool
	// AllowUnknownCost submits even when the provider gives no usable estimate.
	AllowUnknownCost bool
}

func (o *Options) defaults() {
	if o.RunsDir == "" {
		o.RunsDir = "runs"
	}
	if o.DatasetRoot == "" {
		o.DatasetRoot = artifacts.Datasets.Rel()
	}
}

// Versioned adapters report their version for the manifest.
type Versioned interface{ Version() string }

// Plan is a checked, ready-to-submit run. Building a plan uploads nothing.
type Plan struct {
	Config   *Config
	Provider providers.Provider
	Caps     providers.Capabilities
	Version  *datasets.Version
	Export   *datasets.ExportResult
	Stats    providers.DatasetStats
	Estimate providers.Estimate
	RunID    string
	Inputs   string
	Replica  int
	Existing *Manifest // a run with the same inputs already exists
	Findings []datasets.Finding
	// Sessions counts agent sessions in the uploaded splits; ExportFormat is the exporter used.
	Sessions     int
	ExportFormat string
	opts         Options
}

// RefusalError is a pre-submit check that failed. Nothing was uploaded or billed.
type RefusalError struct{ Reason string }

func (e *RefusalError) Error() string { return "not submitted: " + e.Reason }

func refuse(format string, a ...any) error { return &RefusalError{Reason: fmt.Sprintf(format, a...)} }

// Prepare runs every check that can fail before money is spent: config against the
// adapter's capabilities, dataset validation, the sensitive-content scan, export, and the
// cost estimate against the spend cap. replica > 0 marks an intentional re-run.
func Prepare(ctx context.Context, c *Config, p providers.Provider, replica int, o Options) (*Plan, error) {
	o.defaults()
	plan := &Plan{Config: c, Provider: p, Replica: replica, opts: o}
	caps, err := p.Capabilities(ctx)
	if err != nil {
		return nil, err
	}
	plan.Caps = caps
	model, ok := caps.SupportsModel(c.BaseModel)
	if !ok {
		var ids []string
		for _, m := range caps.BaseModels {
			ids = append(ids, m.ID)
		}
		return nil, refuse("%s does not offer base model %q (it has: %s)", p.Name(), c.BaseModel, strings.Join(ids, ", "))
	}
	if !caps.SupportsMethod(c.Method) {
		return nil, refuse("%s does not support method %q (it has: %s)", p.Name(), c.Method, strings.Join(caps.Methods, ", "))
	}
	supported := map[string]bool{}
	for _, h := range caps.Hyperparameters {
		supported[h] = true
	}
	for _, h := range c.Hyperparameters.Set() {
		if !supported[h] {
			return nil, refuse("%s does not support hyperparameter %q", p.Name(), h)
		}
	}

	if plan.Version, err = datasets.Resolve(o.DatasetRoot, c.Dataset); err != nil {
		return nil, refuse("%v", err)
	}
	if err := workspace.CheckProject("dataset", plan.Version.Manifest.Version, plan.Version.Manifest.Project, o.Project); err != nil {
		return nil, refuse("%v", err)
	}
	maxTok := c.MaxTokens
	if maxTok == 0 {
		maxTok = model.MaxContext
	}
	issues, err := plan.Version.Validate(datasets.ValidateOptions{MaxTokens: maxTok})
	if err != nil {
		return nil, err
	}
	if len(issues) > 0 {
		return nil, refuse("dataset %s has %d validation issues (first: %s %s: %s); run `ft data validate %s`",
			plan.Version.Manifest.Version, len(issues), issues[0].Split, issues[0].RecordID, issues[0].Problem, plan.Version.Manifest.Version)
	}
	if plan.Findings, err = plan.Version.CheckUpload(o.AllowSensitive); err != nil {
		return nil, refuse("%v", err)
	}

	plan.Inputs, plan.RunID = inputsHash(c, plan.Version.Manifest.Version, p, replica)
	if m, err := Load(o.RunsDir, plan.RunID); err == nil {
		plan.Existing = m
	}

	format := caps.ExportFormat
	if plan.Sessions, err = countSessions(plan.Version); err != nil {
		return nil, err
	}
	if plan.Sessions > 0 {
		if !model.ToolTraining || caps.SessionExportFormat == "" {
			var ok []string
			for _, m := range caps.BaseModels {
				if m.ToolTraining && caps.SessionExportFormat != "" {
					ok = append(ok, m.ID)
				}
			}
			supported := "none"
			if len(ok) > 0 {
				supported = strings.Join(ok, ", ")
			}
			hint := ""
			if p.Name() == "river" {
				hint = "; a River model qualifies once it passes the tool-call gate (see docs/providers.md)"
			}
			return nil, refuse("dataset %s has %d agent sessions, and %s can't train %s on tool calls (models that can: %s)%s",
				plan.Version.Manifest.Version, plan.Sessions, p.Name(), c.BaseModel, supported, hint)
		}
		format = caps.SessionExportFormat
	}
	plan.ExportFormat = format
	exp, err := datasets.GetExporter(format)
	if err != nil {
		return nil, err
	}
	if plan.Export, err = plan.Version.Export(exp, filepath.Join(o.RunsDir, plan.RunID, "export")); err != nil {
		return nil, err
	}
	if plan.Stats, err = stats(plan.Export); err != nil {
		return nil, err
	}
	spec := plan.jobSpec(providers.FileRef{}, nil)
	if plan.Estimate, err = p.EstimateCost(ctx, spec, plan.Stats); err != nil {
		return nil, err
	}
	if !plan.Estimate.Known && !o.AllowUnknownCost {
		return nil, refuse("%s gives no usable cost estimate (%s); confirm with --allow-unknown-cost", p.Name(), plan.Estimate.Basis)
	}
	if plan.Estimate.USD > c.SpendCapUSD {
		return nil, refuse("estimated cost $%.2f exceeds spend_cap_usd $%.2f (%s)", plan.Estimate.USD, c.SpendCapUSD, plan.Estimate.Basis)
	}
	return plan, nil
}

func (p *Plan) jobSpec(train providers.FileRef, val *providers.FileRef) providers.JobSpec {
	return providers.JobSpec{
		BaseModel: p.Config.BaseModel, Method: p.Config.Method, Hyperparameters: p.Config.Hyperparameters,
		TrainFile: train, ValFile: val, Suffix: p.Config.Name, Seed: p.Config.Seed,
		ProviderOptions: p.Config.ProviderOptions, IdempotencyKey: p.RunID,
	}
}

// inputsHash identifies a run by everything that determines its result.
func inputsHash(c *Config, dataset string, p providers.Provider, replica int) (string, string) {
	av := "1"
	if v, ok := p.(Versioned); ok {
		av = v.Version()
	}
	in := struct {
		Config         Config `json:"config"`
		Dataset        string `json:"dataset"`
		Provider       string `json:"provider"`
		AdapterVersion string `json:"adapter_version"`
		Replica        int    `json:"replica"`
	}{*c, dataset, p.Name(), av, replica}
	in.Config.Dataset = dataset // a prefix and the full hash are the same input
	b, _ := json.Marshal(in)
	sum := sha256.Sum256(b)
	h := hex.EncodeToString(sum[:])
	return h, "run-" + h[:12]
}

func stats(exp *datasets.ExportResult) (providers.DatasetStats, error) {
	var st providers.DatasetStats
	est := datasets.CharEstimator{}
	for sp, path := range exp.Files {
		f, err := os.Open(path)
		if err != nil {
			return st, err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		for sc.Scan() {
			n := int64(est.Count(sc.Text()))
			if sp == datasets.Train {
				st.TrainTokens += n
				st.TrainExamples++
				sessionStats(&st, sc.Bytes(), est)
			} else {
				st.ValTokens += n
			}
		}
		f.Close()
		if err := sc.Err(); err != nil {
			return st, err
		}
	}
	return st, nil
}

// ErrNotConfirmed is returned when a billed submit was not explicitly confirmed.
var ErrNotConfirmed = errors.New("not submitted: billed jobs need explicit confirmation (--yes)")

// Submit uploads the exported files and creates the job, then writes the manifest. If a run
// with the same inputs is active or succeeded, it returns that run and starts nothing.
// confirmed must be true: the caller asks the user first.
func Submit(ctx context.Context, plan *Plan, confirmed bool) (*Manifest, bool, error) {
	if m := plan.Existing; m != nil && (m.Status() != providers.StatusFailed && m.Status() != providers.StatusCancelled) {
		return m, false, nil
	}
	if !confirmed {
		return nil, false, ErrNotConfirmed
	}
	var files []providers.FileRef
	var train providers.FileRef
	var val *providers.FileRef
	for _, sp := range []string{datasets.Train, datasets.Val} {
		path := plan.Export.Files[sp]
		if path == "" {
			continue
		}
		ref, err := plan.Provider.UploadDataset(ctx, path, sp)
		if err != nil {
			return nil, false, fmt.Errorf("upload %s: %w", sp, err)
		}
		files = append(files, ref)
		if sp == datasets.Train {
			train = ref
		} else {
			r := ref
			val = &r
		}
	}
	if train.ID == "" {
		return nil, false, errors.New("dataset has no training records")
	}
	now := time.Now().UTC()
	m := &Manifest{
		RunID: plan.RunID, Project: plan.opts.Project, InputsHash: plan.Inputs, Replica: plan.Replica, Config: *plan.Config,
		DatasetVersion: plan.Version.Manifest.Version, Provider: plan.Provider.Name(), AdapterVersion: adapterVersion(plan.Provider),
		ExportFormat: plan.ExportFormat, Files: files, Stats: plan.Stats, Estimate: plan.Estimate, SubmittedAt: now, UpdatedAt: now,
	}
	m.Config.Dataset = m.DatasetVersion
	// Write the manifest before creating the job, so a crash after creation cannot lose the
	// record that a billed job may exist.
	m.Job = providers.Job{Status: providers.StatusPending, ProviderStatus: "submitting"}
	if err := Save(plan.opts.RunsDir, m); err != nil {
		return nil, false, err
	}
	job, err := plan.Provider.CreateJob(ctx, plan.jobSpec(train, val))
	if err != nil {
		m.Job = providers.Job{Status: providers.StatusFailed, ProviderStatus: "create_failed", Message: err.Error()}
		m.UpdatedAt = time.Now().UTC()
		Save(plan.opts.RunsDir, m)
		return m, true, fmt.Errorf("create job: %w (check the provider console before retrying: the job may exist)", err)
	}
	m.Job = job
	m.UpdatedAt = time.Now().UTC()
	return m, true, Save(plan.opts.RunsDir, m)
}

func adapterVersion(p providers.Provider) string {
	if v, ok := p.(Versioned); ok {
		return v.Version()
	}
	return "1"
}

// Refresh polls the provider, updates the manifest, and fetches the result on success.
func Refresh(ctx context.Context, p providers.Provider, runsDir string, m *Manifest) error {
	if m.Job.ID == "" || m.Job.Status.Terminal() && (m.Job.Status != providers.StatusSucceeded || m.Result != nil) {
		return nil
	}
	job, err := p.GetJob(ctx, m.Job.ID)
	if err != nil {
		return err
	}
	m.Job = job
	if job.Status == providers.StatusSucceeded && m.Result == nil {
		res, err := p.FetchResult(ctx, job.ID)
		if err != nil {
			return err
		}
		m.Result = &res
	}
	if job.Status.Terminal() && m.FinishedAt.IsZero() {
		m.FinishedAt = time.Now().UTC()
	}
	m.UpdatedAt = time.Now().UTC()
	return Save(runsDir, m)
}

// Cancel cancels the provider job and records the final status.
func Cancel(ctx context.Context, p providers.Provider, runsDir string, m *Manifest) error {
	if m.Job.Status.Terminal() {
		return fmt.Errorf("run %s already %s", m.RunID, m.Job.Status)
	}
	job, err := p.CancelJob(ctx, m.Job.ID)
	if err != nil {
		return err
	}
	m.Job = job
	m.UpdatedAt = time.Now().UTC()
	if job.Status.Terminal() {
		m.FinishedAt = m.UpdatedAt
	}
	return Save(runsDir, m)
}

// Save writes runs/<id>/manifest.json, refusing if it would contain a credential.
func Save(runsDir string, m *Manifest) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if scan.HasSecret(string(b)) {
		return errors.New("refusing to write a run manifest that contains a credential (check provider_options)")
	}
	dir := filepath.Join(runsDir, m.RunID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "manifest.json.tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "manifest.json"))
}

// Load reads a run's manifest by id.
func Load(runsDir, runID string) (*Manifest, error) {
	return LoadFile(filepath.Join(runsDir, runID, "manifest.json"))
}

// LoadFile reads a manifest from a path.
func LoadFile(path string) (*Manifest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &m, nil
}

// List returns all run manifests, newest first.
func List(runsDir string) ([]*Manifest, error) {
	entries, err := os.ReadDir(runsDir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Manifest
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if m, err := Load(runsDir, e.Name()); err == nil {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SubmittedAt.After(out[j].SubmittedAt) })
	return out, nil
}

// NextReplica returns the replica number for an intentional re-run of m's inputs.
func NextReplica(runsDir string, m *Manifest) (int, error) {
	all, err := List(runsDir)
	if err != nil {
		return 0, err
	}
	n := m.Replica
	for _, x := range all {
		if x.Config.Name == m.Config.Name && x.DatasetVersion == m.DatasetVersion && x.Replica > n {
			n = x.Replica
		}
	}
	return n + 1, nil
}

// countSessions counts agent sessions in the splits a run uploads.
func countSessions(v *datasets.Version) (int, error) {
	n := 0
	for _, sp := range []string{datasets.Train, datasets.Val} {
		recs, err := v.Records(sp)
		if err != nil {
			return 0, err
		}
		for _, r := range recs {
			if r.IsSession() {
				n++
			}
		}
	}
	return n, nil
}

// sessionStats adds one exported training line's session figures: turns weighted 1 are
// trained on, weight 0 are masked.
func sessionStats(st *providers.DatasetStats, line []byte, est datasets.CharEstimator) {
	var row struct {
		Tools    []json.RawMessage `json:"tools"`
		Messages []struct {
			Role      string          `json:"role"`
			Content   *string         `json:"content"`
			ToolCalls json.RawMessage `json:"tool_calls"`
			Weight    *int            `json:"weight"`
		} `json:"messages"`
	}
	if json.Unmarshal(line, &row) != nil {
		return
	}
	session := len(row.Tools) > 0
	for _, m := range row.Messages {
		session = session || m.Role == "tool" || len(m.ToolCalls) > 0
	}
	if !session {
		return
	}
	st.Sessions++
	for _, m := range row.Messages {
		if m.Role != "assistant" {
			continue
		}
		if m.Weight != nil && *m.Weight == 0 {
			st.MaskedTurns++
			continue
		}
		st.TrainedTurns++
		text := string(m.ToolCalls)
		if m.Content != nil {
			text += *m.Content
		}
		st.TrainedTokens += int64(est.Count(text))
	}
}
