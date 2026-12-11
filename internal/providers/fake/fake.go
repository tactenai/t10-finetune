// Package fake is an offline provider that simulates the full job lifecycle with no network
// and no cost. Job state lives in a directory so separate CLI invocations see the same jobs.
package fake

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/providers"
)

// Name is the provider name used in run configs.
const Name = "fake"

// PricePerMTokens is the simulated training price in USD per million tokens per epoch.
const PricePerMTokens = 2.0

// Provider is the fake adapter.
type Provider struct {
	Dir string
	// Steps is how many status polls a job spends running before it succeeds (default 2).
	Steps int
	mu    sync.Mutex
	now   func() time.Time
}

func init() {
	providers.Register(Name, func(o providers.Options) (providers.Provider, error) {
		dir, err := providers.WorkDir(o, artifacts.FakeProvider, "FT_FAKE_PROVIDER_DIR")
		if err != nil {
			return nil, err
		}
		return New(dir), nil
	})
}

// New returns a fake provider keeping state in dir.
func New(dir string) *Provider {
	return &Provider{Dir: dir, Steps: 2, now: func() time.Time { return time.Now().UTC() }}
}

type jobState struct {
	Job       providers.Job     `json:"job"`
	Spec      providers.JobSpec `json:"spec"`
	Polls     int               `json:"polls"`
	Fail      bool              `json:"fail"`
	Cancelled bool              `json:"cancelled"`
}

type state struct {
	Jobs       map[string]*jobState `json:"jobs"`
	Files      map[string]string    `json:"files"` // id -> sha256
	CreateCall int                  `json:"create_calls"`
}

func (p *Provider) load() (*state, error) {
	st := &state{Jobs: map[string]*jobState{}, Files: map[string]string{}}
	b, err := os.ReadFile(filepath.Join(p.Dir, "state.json"))
	if os.IsNotExist(err) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	return st, json.Unmarshal(b, st)
}

func (p *Provider) save(st *state) error {
	if err := os.MkdirAll(p.Dir, 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(st, "", "  ")
	tmp := filepath.Join(p.Dir, "state.json.tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(p.Dir, "state.json"))
}

func (p *Provider) with(fn func(*state) error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	st, err := p.load()
	if err != nil {
		return err
	}
	if err := fn(st); err != nil {
		return err
	}
	return p.save(st)
}

// Name implements providers.Provider.
func (p *Provider) Name() string { return Name }

// Capabilities implements providers.Provider.
func (p *Provider) Capabilities(context.Context) (providers.Capabilities, error) {
	return providers.Capabilities{
		BaseModels: []providers.BaseModel{
			{ID: "fake/llama-3.1-8b-instruct", MaxContext: 8192, ToolTraining: true},
			{ID: "fake/qwen2.5-7b-instruct", MaxContext: 32768, ToolTraining: true},
		},
		Methods:             []string{providers.MethodLoRA, providers.MethodFull},
		ResultType:          providers.ResultHostedEndpoint,
		ExportFormat:        "openai-chat",
		SessionExportFormat: "openai-chat-tools",
		Hyperparameters:     []string{"epochs", "learning_rate", "batch_size", "warmup_ratio", "lora_rank", "lora_alpha", "lora_dropout"},
		Inference:           true,
	}, nil
}

// UploadDataset implements providers.Provider.
func (p *Provider) UploadDataset(_ context.Context, path, split string) (providers.FileRef, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return providers.FileRef{}, err
	}
	sum := sha256.Sum256(b)
	id := "file-" + hex.EncodeToString(sum[:6])
	err = p.with(func(st *state) error { st.Files[id] = hex.EncodeToString(sum[:]); return nil })
	return providers.FileRef{ID: id, Split: split, Bytes: int64(len(b))}, err
}

// CreateJob implements providers.Provider. ProviderOptions "fail" (or the contract suite's
// "contract_force_failure") makes the job fail, for testing failure handling.
func (p *Provider) CreateJob(_ context.Context, spec providers.JobSpec) (providers.Job, error) {
	var job providers.Job
	err := p.with(func(st *state) error {
		if _, ok := st.Files[spec.TrainFile.ID]; !ok {
			return fmt.Errorf("training file %s was not uploaded", spec.TrainFile.ID)
		}
		st.CreateCall++
		id := fmt.Sprintf("ftjob-%04d", len(st.Jobs)+1)
		fail := spec.ProviderOptions["fail"] == true || spec.ProviderOptions["contract_force_failure"] == true
		job = providers.Job{ID: id, Status: providers.StatusPending, ProviderStatus: "queued", CreatedAt: p.now()}
		st.Jobs[id] = &jobState{Job: job, Spec: spec, Fail: fail}
		return nil
	})
	return job, err
}

// GetJob implements providers.Provider. Each poll moves the job one step forward.
func (p *Provider) GetJob(_ context.Context, id string) (providers.Job, error) {
	var job providers.Job
	err := p.with(func(st *state) error {
		js, ok := st.Jobs[id]
		if !ok {
			return fmt.Errorf("%s: %w", id, providers.ErrJobNotFound)
		}
		if !js.Job.Status.Terminal() {
			js.Polls++
			switch {
			case js.Polls <= 1:
				js.Job.Status, js.Job.ProviderStatus = providers.StatusRunning, "training"
			case js.Fail:
				js.Job.Status, js.Job.ProviderStatus = providers.StatusFailed, "error"
				js.Job.Message = "simulated failure: CUDA out of memory at step 12 (fake provider)"
				js.Job.FinishedAt = p.now()
			case js.Polls > p.Steps:
				js.Job.Status, js.Job.ProviderStatus = providers.StatusSucceeded, "completed"
				js.Job.FinishedAt = p.now()
				js.Job.TrainedTokens = js.Spec.TrainFile.Bytes / 4 * int64(max(js.Spec.Hyperparameters.Epochs, 1))
			default:
				js.Job.Status, js.Job.ProviderStatus = providers.StatusRunning, "training"
			}
		}
		job = js.Job
		return nil
	})
	return job, err
}

// CancelJob implements providers.Provider.
func (p *Provider) CancelJob(_ context.Context, id string) (providers.Job, error) {
	var job providers.Job
	err := p.with(func(st *state) error {
		js, ok := st.Jobs[id]
		if !ok {
			return fmt.Errorf("%s: %w", id, providers.ErrJobNotFound)
		}
		if !js.Job.Status.Terminal() {
			js.Job.Status, js.Job.ProviderStatus, js.Job.FinishedAt = providers.StatusCancelled, "cancelled", p.now()
		}
		job = js.Job
		return nil
	})
	return job, err
}

// FetchResult implements providers.Provider.
func (p *Provider) FetchResult(_ context.Context, id string) (providers.Result, error) {
	st, err := p.load()
	if err != nil {
		return providers.Result{}, err
	}
	js, ok := st.Jobs[id]
	if !ok {
		return providers.Result{}, fmt.Errorf("%s: %w", id, providers.ErrJobNotFound)
	}
	if js.Job.Status != providers.StatusSucceeded {
		return providers.Result{}, fmt.Errorf("%s is %s: %w", id, js.Job.Status, providers.ErrNotFinished)
	}
	return providers.Result{Type: providers.ResultHostedEndpoint, ModelID: js.Spec.BaseModel + ":ft-" + id, InferenceBaseURL: "fake://"}, nil
}

// EstimateCost implements providers.Provider.
func (p *Provider) EstimateCost(_ context.Context, spec providers.JobSpec, stats providers.DatasetStats) (providers.Estimate, error) {
	epochs := spec.Hyperparameters.Epochs
	if epochs == 0 {
		epochs = 3
	}
	tokens := float64(stats.TrainTokens) * float64(epochs)
	return providers.Estimate{USD: tokens / 1e6 * PricePerMTokens, Known: true,
		Basis: fmt.Sprintf("%.0f training tokens (%d epochs) at $%.2f/M (simulated)", tokens, epochs, PricePerMTokens)}, nil
}

// CreateCalls returns how many jobs were created (for idempotency tests).
func (p *Provider) CreateCalls() int {
	st, err := p.load()
	if err != nil {
		return -1
	}
	return st.CreateCall
}
