package providers

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"t10-finetune/internal/artifacts"
)

// JobStatus is the normalized job state. Every adapter maps its provider's states onto these.
type JobStatus string

const (
	StatusPending   JobStatus = "pending"
	StatusRunning   JobStatus = "running"
	StatusSucceeded JobStatus = "succeeded"
	StatusFailed    JobStatus = "failed"
	StatusCancelled JobStatus = "cancelled"
)

// Terminal reports whether the job has finished.
func (s JobStatus) Terminal() bool {
	return s == StatusSucceeded || s == StatusFailed || s == StatusCancelled
}

// Valid reports whether s is one of the normalized states.
func (s JobStatus) Valid() bool {
	switch s {
	case StatusPending, StatusRunning, StatusSucceeded, StatusFailed, StatusCancelled:
		return true
	}
	return false
}

// ResultType says what a finished job gives back.
type ResultType string

const (
	ResultHostedEndpoint ResultType = "hosted_endpoint" // a model id served by the provider
	ResultAdapterWeights ResultType = "adapter_weights" // LoRA adapter files to download
	ResultMergedWeights  ResultType = "merged_weights"  // full model weights to download
)

// Training methods.
const (
	MethodLoRA = "lora" // supervised fine-tuning of a LoRA adapter
	MethodFull = "full" // supervised full fine-tuning
)

// BaseModel is a model an adapter can fine-tune.
type BaseModel struct {
	ID         string `json:"id"`
	MaxContext int    `json:"max_context,omitempty"` // tokens; 0 = unknown
	// ToolTraining means the provider can train this model on agent sessions (tool calls,
	// with loss only on kept assistant turns).
	ToolTraining bool `json:"tool_training,omitempty"`
}

// Capabilities declare what an adapter supports. Runs are checked against them before any
// upload.
type Capabilities struct {
	BaseModels   []BaseModel `json:"base_models"`
	Methods      []string    `json:"methods"`
	ResultType   ResultType  `json:"result_type"`
	ExportFormat string      `json:"export_format"` // datasets exporter name
	// SessionExportFormat is the exporter for datasets containing agent sessions ("" if the
	// provider can't train on sessions).
	SessionExportFormat string `json:"session_export_format,omitempty"`
	// Hyperparameters lists the neutral hyperparameter names the adapter maps.
	Hyperparameters []string `json:"hyperparameters"`
	// Inference reports whether the tuned model can be called through an OpenAI-compatible
	// endpoint for evaluation.
	Inference bool `json:"inference"`
}

// SupportsModel reports whether id is a declared base model.
func (c Capabilities) SupportsModel(id string) (BaseModel, bool) {
	for _, m := range c.BaseModels {
		if m.ID == id {
			return m, true
		}
	}
	return BaseModel{}, false
}

// SupportsMethod reports whether method is declared.
func (c Capabilities) SupportsMethod(m string) bool {
	for _, x := range c.Methods {
		if x == m {
			return true
		}
	}
	return false
}

// Hyperparameters are provider-neutral training settings. Zero values mean "provider default".
type Hyperparameters struct {
	Epochs       int     `yaml:"epochs" json:"epochs,omitempty"`
	LearningRate float64 `yaml:"learning_rate" json:"learning_rate,omitempty"`
	BatchSize    int     `yaml:"batch_size" json:"batch_size,omitempty"`
	WarmupRatio  float64 `yaml:"warmup_ratio" json:"warmup_ratio,omitempty"`
	LoRARank     int     `yaml:"lora_rank" json:"lora_rank,omitempty"`
	LoRAAlpha    int     `yaml:"lora_alpha" json:"lora_alpha,omitempty"`
	LoRADropout  float64 `yaml:"lora_dropout" json:"lora_dropout,omitempty"`
}

// Set returns the neutral names of the fields that are set.
func (h Hyperparameters) Set() []string {
	var out []string
	for name, set := range map[string]bool{
		"epochs": h.Epochs != 0, "learning_rate": h.LearningRate != 0, "batch_size": h.BatchSize != 0,
		"warmup_ratio": h.WarmupRatio != 0, "lora_rank": h.LoRARank != 0, "lora_alpha": h.LoRAAlpha != 0,
		"lora_dropout": h.LoRADropout != 0,
	} {
		if set {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// FileRef is an uploaded dataset file.
type FileRef struct {
	ID    string `json:"id"`
	Split string `json:"split"`
	Bytes int64  `json:"bytes"`
}

// JobSpec is everything needed to start a job.
type JobSpec struct {
	BaseModel       string          `json:"base_model"`
	Method          string          `json:"method"`
	Hyperparameters Hyperparameters `json:"hyperparameters"`
	TrainFile       FileRef         `json:"train_file"`
	ValFile         *FileRef        `json:"val_file,omitempty"`
	Suffix          string          `json:"suffix,omitempty"` // name hint for the tuned model
	Seed            int64           `json:"seed,omitempty"`
	ProviderOptions map[string]any  `json:"provider_options,omitempty"`
	// IdempotencyKey identifies this run; adapters send it where the provider supports it.
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

// Job is a provider job in normalized form.
type Job struct {
	ID             string    `json:"id"`
	Status         JobStatus `json:"status"`
	ProviderStatus string    `json:"provider_status"`   // the provider's own state name
	Message        string    `json:"message,omitempty"` // provider's error or progress text, kept verbatim
	CreatedAt      time.Time `json:"created_at"`
	FinishedAt     time.Time `json:"finished_at,omitempty"`
	TrainedTokens  int64     `json:"trained_tokens,omitempty"`
}

// Result is what a succeeded job produced.
type Result struct {
	Type    ResultType `json:"type"`
	ModelID string     `json:"model_id,omitempty"` // hosted model id to call
	URL     string     `json:"url,omitempty"`      // download location for weights
	// InferenceBaseURL is the OpenAI-compatible endpoint serving ModelID, when there is one.
	InferenceBaseURL string `json:"inference_base_url,omitempty"`
	// InferenceKeyEnv names the environment variable holding the key for InferenceBaseURL.
	InferenceKeyEnv string `json:"inference_key_env,omitempty"`
}

// DatasetStats sizes a job for cost estimates.
type DatasetStats struct {
	TrainExamples int `json:"train_examples"`
	// TrainTokens counts every token sent for training (system prompt, tool definitions,
	// user turns, tool results and all assistant turns): what processing is billed on.
	TrainTokens int64 `json:"train_tokens"`
	ValTokens   int64 `json:"val_tokens"`
	// Agent sessions in the training split: how many, assistant turns trained on and masked,
	// and the tokens the loss is computed on (kept assistant turns only).
	Sessions      int   `json:"sessions,omitempty"`
	TrainedTurns  int   `json:"trained_turns,omitempty"`
	MaskedTurns   int   `json:"masked_turns,omitempty"`
	TrainedTokens int64 `json:"trained_tokens,omitempty"`
}

// Estimate is a cost estimate. Known is false when the provider publishes no usable price;
// runs then refuse to submit without an explicit override.
type Estimate struct {
	USD   float64 `json:"usd"`
	Known bool    `json:"known"`
	Basis string  `json:"basis"`
}

// Provider is a hosted fine-tuning service.
type Provider interface {
	Name() string
	Capabilities(ctx context.Context) (Capabilities, error)
	UploadDataset(ctx context.Context, path, split string) (FileRef, error)
	CreateJob(ctx context.Context, spec JobSpec) (Job, error)
	GetJob(ctx context.Context, id string) (Job, error)
	CancelJob(ctx context.Context, id string) (Job, error)
	FetchResult(ctx context.Context, id string) (Result, error)
	EstimateCost(ctx context.Context, spec JobSpec, stats DatasetStats) (Estimate, error)
}

// ErrJobNotFound is returned for unknown job ids.
var ErrJobNotFound = errors.New("job not found")

// ErrNotFinished is returned by FetchResult before a job succeeds.
var ErrNotFinished = errors.New("job has not succeeded")

// Options are where a provider keeps its files, for a caller that isn't a local project.
type Options struct {
	// Dir, when set, gives the folder for one kind of project file (artifacts.Store.Dir for
	// the project). A provider keeps its working files in its own kind's folder there. Unset,
	// it uses its environment variable or the local project's folder.
	Dir func(kind artifacts.Kind) (string, error)
}

// Factory builds a provider. It must read credentials with Credential and fail before any
// network call when they are missing.
type Factory func(Options) (Provider, error)

var registry = map[string]Factory{}

// Register makes a provider available by name. Adapter packages call it from init.
func Register(name string, f Factory) { registry[name] = f }

var missing = map[string]func() []string{}

// RegisterMissing adds what tells which of a provider's settings aren't set, by name.
func RegisterMissing(name string, f func() []string) { missing[name] = f }

// Missing are the names of the settings a provider needs that this process doesn't have. A
// provider that needs none has none missing.
func Missing(name string) []string {
	if f := missing[name]; f != nil {
		return f()
	}
	return nil
}

// Names lists registered providers.
func Names() []string {
	var out []string
	for k := range registry {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// New builds a registered provider.
func New(name string) (Provider, error) { return NewWith(name, Options{}) }

// NewWith builds a provider with options, such as the module's per-project folders.
func NewWith(name string, o Options) (Provider, error) {
	f, ok := registry[name]
	if !ok {
		return nil, fmt.Errorf("unknown provider %q (have: %s)", name, strings.Join(Names(), ", "))
	}
	return f(o)
}

// WorkDir resolves a provider's working folder: the options' folder for kind, else the
// environment variable env, else the local project's folder for kind.
func WorkDir(o Options, kind artifacts.Kind, env string) (string, error) {
	if o.Dir != nil {
		return o.Dir(kind)
	}
	if v := os.Getenv(env); v != "" {
		return v, nil
	}
	return kind.Rel(), nil
}

// Credential reads a credential from the environment only. A missing variable is an error
// naming it, returned before any network call. Credentials are never read from files,
// written to manifests, or logged.
func Credential(envVar string) (string, error) {
	v := strings.TrimSpace(os.Getenv(envVar))
	if v == "" {
		return "", fmt.Errorf("missing environment variable %s (set it in your shell; see .env.example)", envVar)
	}
	return v, nil
}
