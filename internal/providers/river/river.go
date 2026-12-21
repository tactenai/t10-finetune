// Package river adapts River AI, a client-driven training API, to the provider interface.
//
// River has no dataset upload or job API: the client runs the training loop through its
// Python client. This adapter makes the job local. UploadDataset stages the file,
// CreateJob starts a detached Python worker (worker.py, embedded) that tokenizes with the
// model's chat renderer, trains a LoRA, saves an inference checkpoint and writes
// status.json; GetJob reads that status. Evaluation samples through the same worker.
package river

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/providers"
)

// Name is the provider name used in run configs.
const Name = "river"

// Version is recorded in run manifests; bump it when worker behavior changes.
const Version = "1"

//go:embed worker.py
var workerSource []byte

// BaseModels are those River's models guide listed when this adapter was written. Access is
// per account; `client.get_capabilities()` is authoritative.
var BaseModels = []providers.BaseModel{
	{ID: "Qwen/Qwen3.5-9B"},
	{ID: "Qwen/Qwen3.6-35B-A3B-FP8"},
	{ID: "Qwen/Qwen3.8-27B-FP8"},
	{ID: "Qwen/Qwen3.5-122B-A10B-FP8"},
	{ID: "Qwen/Qwen3.5-397B-A17B-FP8"},
	{ID: "deepseek-ai/DeepSeek-V4-Flash-0731"},
	{ID: "nvidia/NVIDIA-Nemotron-3.5-Lightning-30B-A3B-NVFP4"},
	{ID: "nvidia/GLM-5.2-NVFP4"},
	{ID: "nvidia/Kimi-K2.6-NVFP4"},
	{ID: "zai-org/GLM-5.3-Flash"},
	{ID: "XiaomiMiMo/MiMo-V2.6-Flash-RL"},
	{ID: "XiaomiMiMo/MiMo-V2.6-Pro-RL"},
	{ID: "ricursiveAI/Ripple-65B-Preview-NVFP4", MaxContext: 262144},
	{ID: "meta-models/Muse-Spark-Open-816B-A42B-NVFP4", MaxContext: 262144},
}

// allowedOptions are provider_options the worker understands.
var allowedOptions = map[string]bool{
	"train_attn": true, "train_mlp": true, "train_unembed": true, "max_length": true,
	"grad_clip_norm": true, "weight_decay": true, "project": true,
}

// Provider is the River adapter.
type Provider struct {
	Dir    string   // job directories live here
	Python []string // interpreter command, e.g. ["python3"]

	versionOnce   sync.Once
	clientVersion string
	Env           []string // extra environment for the worker (tests point PYTHONPATH at a mock)
	// PricePerM is USD per million training tokens; 0 = unknown (River's docs publish none).
	PricePerM float64
}

func init() {
	providers.RegisterMissing(Name, func() []string {
		var out []string
		// Without the price there is no estimate to confirm, so the module can't start a run.
		for _, v := range []string{"RIVER_API_KEY", "FT_RIVER_TRAIN_PRICE_PER_M"} {
			if strings.TrimSpace(os.Getenv(v)) == "" {
				out = append(out, v)
			}
		}
		return out
	})
	providers.Register(Name, func(o providers.Options) (providers.Provider, error) {
		if _, err := providers.Credential("RIVER_API_KEY"); err != nil {
			return nil, err
		}
		dir, err := providers.WorkDir(o, artifacts.RiverJobs, "FT_RIVER_DIR")
		if err != nil {
			return nil, err
		}
		p := &Provider{Dir: dir, Python: strings.Fields(os.Getenv("FT_RIVER_PYTHON"))}
		if len(p.Python) == 0 {
			p.Python = []string{"python3"}
		}
		if v := os.Getenv("FT_RIVER_TRAIN_PRICE_PER_M"); v != "" {
			f, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return nil, fmt.Errorf("FT_RIVER_TRAIN_PRICE_PER_M: %w", err)
			}
			p.PricePerM = f
		}
		return p, nil
	})
}

// Name implements providers.Provider.
func (p *Provider) Name() string { return Name }

// Version implements runs.Versioned.
func (p *Provider) Version() string { return Version }

// Capabilities implements providers.Provider. Only LoRA: a full-weight SFT run on River
// cannot save a checkpoint to sample from, so it could not be evaluated.
func (p *Provider) Capabilities(ctx context.Context) (providers.Capabilities, error) {
	return providers.Capabilities{
		BaseModels:          p.modelsWithGate(ctx),
		SessionExportFormat: "openai-chat-tools",
		Methods:             []string{providers.MethodLoRA},
		ResultType:          providers.ResultAdapterWeights,
		ExportFormat:        "openai-chat",
		Hyperparameters:     []string{"epochs", "learning_rate", "batch_size", "warmup_ratio", "lora_rank", "lora_alpha"},
		Inference:           true,
	}, nil
}

// UploadDataset stages the file locally: River takes training data inline in each step.
func (p *Provider) UploadDataset(_ context.Context, path, split string) (providers.FileRef, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return providers.FileRef{}, err
	}
	sum := sha256.Sum256(b)
	id := "staged-" + hex.EncodeToString(sum[:8])
	dir := filepath.Join(p.Dir, "files")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return providers.FileRef{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), b, 0o644); err != nil {
		return providers.FileRef{}, err
	}
	return providers.FileRef{ID: id, Split: split, Bytes: int64(len(b))}, nil
}

type jobFile struct {
	providers.JobSpec
	Python []string `json:"-"`
}

type status struct {
	State         string   `json:"state"`
	PID           int      `json:"pid"`
	Message       string   `json:"message"`
	Step          int      `json:"step"`
	TotalSteps    int      `json:"total_steps"`
	Loss          *float64 `json:"loss"`
	Checkpoint    string   `json:"checkpoint"`
	TrainedTokens int64    `json:"trained_tokens"`
	SessionID     string   `json:"session_id"`
	UpdatedAt     float64  `json:"updated_at"`
}

func (p *Provider) jobDir(id string) string { return filepath.Join(p.Dir, id) }

// CreateJob starts the worker. The idempotency key names the job directory, so creating the
// same run twice returns the existing job instead of training twice.
func (p *Provider) CreateJob(ctx context.Context, spec providers.JobSpec) (providers.Job, error) {
	var bad []string
	for k := range spec.ProviderOptions {
		if !allowedOptions[k] {
			bad = append(bad, k)
		}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		return providers.Job{}, fmt.Errorf("river: unknown provider_options %s (supported: max_length, train_attn, train_mlp, train_unembed, grad_clip_norm, weight_decay, project)", strings.Join(bad, ", "))
	}
	if spec.Method != providers.MethodLoRA {
		return providers.Job{}, fmt.Errorf("river: only lora can be evaluated (a full-weight SFT run cannot save a sampling checkpoint)")
	}
	if r := spec.Hyperparameters.LoRARank; r < 0 || r > 32 {
		return providers.Job{}, fmt.Errorf("river: lora_rank %d is outside River's supported 1-32", r)
	}
	src := filepath.Join(p.Dir, "files", spec.TrainFile.ID+".jsonl")
	if _, err := os.Stat(src); err != nil {
		return providers.Job{}, fmt.Errorf("training file %s was not staged: %w", spec.TrainFile.ID, err)
	}
	if err := p.preRunCheck(ctx, spec.BaseModel, src); err != nil {
		return providers.Job{}, fmt.Errorf("river: not started: %w", err)
	}
	id := "river-" + safe(spec.IdempotencyKey)
	if spec.IdempotencyKey == "" {
		id = fmt.Sprintf("river-%d", time.Now().UnixNano())
	}
	dir := p.jobDir(id)
	if _, err := os.Stat(filepath.Join(dir, "spec.json")); err == nil {
		return p.GetJob(context.Background(), id)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return providers.Job{}, err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return providers.Job{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, "train.jsonl"), data, 0o644); err != nil {
		return providers.Job{}, err
	}
	sb, _ := json.MarshalIndent(spec, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "spec.json"), sb, 0o644); err != nil {
		return providers.Job{}, err
	}
	worker := filepath.Join(dir, "worker.py")
	if err := os.WriteFile(worker, workerSource, 0o644); err != nil {
		return providers.Job{}, err
	}
	logf, err := os.Create(filepath.Join(dir, "worker.log"))
	if err != nil {
		return providers.Job{}, err
	}
	defer logf.Close()
	args := append(append([]string{}, p.Python[1:]...), worker, "train", "--dir", dir)
	cmd := exec.Command(p.Python[0], args...)
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.Env = workerEnv(p.Env)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // survives the CLI exiting
	if err := cmd.Start(); err != nil {
		return providers.Job{}, fmt.Errorf("start River worker with %q: %w (set FT_RIVER_PYTHON to a Python 3.12+ with river-client installed)", p.Python[0], err)
	}
	os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(cmd.Process.Pid)), 0o644)
	go cmd.Wait() // reap the child if this process outlives it
	return providers.Job{ID: id, Status: providers.StatusPending, ProviderStatus: "starting", CreatedAt: time.Now().UTC()}, nil
}

func safe(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (p *Provider) readStatus(id string) (*status, error) {
	dir := p.jobDir(id)
	if _, err := os.Stat(filepath.Join(dir, "spec.json")); err != nil {
		return nil, fmt.Errorf("%s: %w", id, providers.ErrJobNotFound)
	}
	st := &status{State: "starting"}
	b, err := os.ReadFile(filepath.Join(dir, "status.json"))
	if err == nil {
		if err := json.Unmarshal(b, st); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if st.PID == 0 {
		if pb, err := os.ReadFile(filepath.Join(dir, "pid")); err == nil {
			st.PID, _ = strconv.Atoi(strings.TrimSpace(string(pb)))
		}
	}
	return st, nil
}

func alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// GetJob implements providers.Provider.
func (p *Provider) GetJob(_ context.Context, id string) (providers.Job, error) {
	st, err := p.readStatus(id)
	if err != nil {
		return providers.Job{}, err
	}
	j := providers.Job{ID: id, ProviderStatus: st.State, Message: st.Message, TrainedTokens: st.TrainedTokens}
	if fi, err := os.Stat(filepath.Join(p.jobDir(id), "spec.json")); err == nil {
		j.CreatedAt = fi.ModTime().UTC()
	}
	switch st.State {
	case "starting":
		j.Status = providers.StatusPending
	case "running", "saving":
		j.Status = providers.StatusRunning
		if st.TotalSteps > 0 {
			j.Message = fmt.Sprintf("step %d/%d", st.Step, st.TotalSteps)
			if st.Loss != nil {
				j.Message += fmt.Sprintf(", loss %.4f", *st.Loss)
			}
		}
	case "succeeded":
		j.Status = providers.StatusSucceeded
	case "cancelled":
		j.Status = providers.StatusCancelled
	default:
		j.Status = providers.StatusFailed
	}
	if !j.Status.Terminal() && !alive(st.PID) && st.PID != 0 {
		// The worker is gone without reporting an end state.
		j.Status, j.ProviderStatus = providers.StatusFailed, "worker_exited"
		j.Message = "the River worker exited without finishing; last lines of worker.log: " + tail(filepath.Join(p.jobDir(id), "worker.log"), 5)
	}
	if j.Status.Terminal() {
		if fi, err := os.Stat(filepath.Join(p.jobDir(id), "status.json")); err == nil {
			j.FinishedAt = fi.ModTime().UTC()
		}
	}
	return j, nil
}

func tail(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "(no log)"
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}

// CancelJob asks the worker to stop after its current step.
func (p *Provider) CancelJob(ctx context.Context, id string) (providers.Job, error) {
	st, err := p.readStatus(id)
	if err != nil {
		return providers.Job{}, err
	}
	dir := p.jobDir(id)
	if err := os.WriteFile(filepath.Join(dir, "cancel"), nil, 0o644); err != nil {
		return providers.Job{}, err
	}
	j, err := p.GetJob(ctx, id)
	if err != nil || j.Status.Terminal() {
		return j, err
	}
	// Wait briefly for the worker to notice; if it is stuck in a call, stop it.
	for i := 0; i < 50 && alive(st.PID); i++ {
		if j, _ = p.GetJob(ctx, id); j.Status.Terminal() {
			return j, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	if alive(st.PID) {
		syscall.Kill(-st.PID, syscall.SIGTERM)
	}
	b, _ := json.Marshal(map[string]any{"state": "cancelled", "pid": st.PID, "message": "cancelled by user", "updated_at": float64(time.Now().Unix())})
	os.WriteFile(filepath.Join(dir, "status.json"), b, 0o644)
	return p.GetJob(ctx, id)
}

// FetchResult returns the checkpoint. Evaluation samples it through the worker.
func (p *Provider) FetchResult(ctx context.Context, id string) (providers.Result, error) {
	st, err := p.readStatus(id)
	if err != nil {
		return providers.Result{}, err
	}
	if st.State != "succeeded" || st.Checkpoint == "" {
		return providers.Result{}, fmt.Errorf("%s is %s: %w", id, st.State, providers.ErrNotFinished)
	}
	return providers.Result{Type: providers.ResultAdapterWeights, ModelID: st.Checkpoint, URL: st.Checkpoint, InferenceBaseURL: "river://", InferenceKeyEnv: "RIVER_API_KEY"}, nil
}

// EstimateCost uses FT_RIVER_TRAIN_PRICE_PER_M when set. River's docs publish no
// per-token training price, so without it the estimate is unknown and runs need an
// explicit --allow-unknown-cost.
func (p *Provider) EstimateCost(_ context.Context, spec providers.JobSpec, stats providers.DatasetStats) (providers.Estimate, error) {
	epochs := max(spec.Hyperparameters.Epochs, 1)
	tokens := float64(stats.TrainTokens) * float64(epochs)
	if p.PricePerM <= 0 {
		return providers.Estimate{Known: false, Basis: fmt.Sprintf("%.0f training tokens; River publishes no per-token training price: set FT_RIVER_TRAIN_PRICE_PER_M from your River console", tokens)}, nil
	}
	return providers.Estimate{USD: tokens / 1e6 * p.PricePerM, Known: true,
		Basis: fmt.Sprintf("%.0f training tokens (%d epochs) at $%.2f/M (FT_RIVER_TRAIN_PRICE_PER_M)", tokens, epochs, p.PricePerM)}, nil
}

// Sampler generates with a base model or a checkpoint through the worker, in one batch.
type Sampler struct {
	P          *Provider
	BaseModel  string
	Checkpoint string // empty = the base model
	Label      string
}

// Name returns the model label.
func (s *Sampler) Name() string { return s.Label }

// GenerateAll samples one completion per conversation.
func (s *Sampler) GenerateAll(ctx context.Context, convs [][]map[string]string, temperature float64, maxTokens int) ([]string, error) {
	reqs := make([]any, len(convs))
	for i, c := range convs {
		reqs[i] = map[string]any{"messages": c}
	}
	return s.run(ctx, "sample", reqs, temperature, maxTokens)
}

// ChatRequest is one agent-step prompt: the session so far and the tools offered.
type ChatRequest struct {
	Messages []curation.Message `json:"messages"`
	Tools    []map[string]any   `json:"tools,omitempty"` // OpenAI function-tool shape
}

// ChatTexts samples one raw completion per request, rendering tool definitions with the
// base model's chat template. The text keeps the model's tool-call markup for parsing.
func (s *Sampler) ChatTexts(ctx context.Context, reqs []ChatRequest, temperature float64, maxTokens int) ([]string, error) {
	in := make([]any, len(reqs))
	for i, r := range reqs {
		in[i] = r
	}
	return s.run(ctx, "sample-chat", in, temperature, maxTokens)
}

func (s *Sampler) run(ctx context.Context, command string, reqs []any, temperature float64, maxTokens int) ([]string, error) {
	dir, err := os.MkdirTemp("", "river-sample-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	worker := filepath.Join(dir, "worker.py")
	if err := os.WriteFile(worker, workerSource, 0o644); err != nil {
		return nil, err
	}
	var in bytes.Buffer
	for _, r := range reqs {
		b, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		in.Write(append(b, '\n'))
	}
	args := append(append([]string{}, s.P.Python[1:]...), worker, command, "--base-model", s.BaseModel,
		"--temperature", strconv.FormatFloat(temperature, 'f', -1, 64), "--max-tokens", strconv.Itoa(maxTokens))
	if s.Checkpoint != "" {
		args = append(args, "--checkpoint", s.Checkpoint)
	}
	cmd := exec.CommandContext(ctx, s.P.Python[0], args...)
	cmd.Env = workerEnv(s.P.Env)
	cmd.Stdin = &in
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("River sampling failed: %v: %s", err, lastLines(errb.String(), 3))
	}
	var texts []string
	sc := bufio.NewScanner(&out)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var r struct{ Text string }
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			return nil, err
		}
		texts = append(texts, r.Text)
	}
	if len(texts) != len(reqs) {
		return nil, fmt.Errorf("River sampling returned %d outputs for %d prompts", len(texts), len(reqs))
	}
	return texts, nil
}

// lastLines keeps the end of a Python traceback, where the actual error is.
func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}

// Span is one assistant turn's token range in a rendered session.
type Span struct {
	Message int  `json:"message"`
	Start   int  `json:"start"`
	End     int  `json:"end"`
	Trained bool `json:"trained"`
}

// SessionWeights is a session tokenized with the base model's template, with per-token
// training weights (1 only on kept assistant turns).
type SessionWeights struct {
	InputIDs []int     `json:"input_ids"`
	Weights  []float64 `json:"weights"`
	Spans    []Span    `json:"spans"`
	Turns    []string  `json:"turns"` // each assistant turn as the template renders it
}

// Weights renders and tokenizes sessions through the worker (no network calls), returning
// the token weights training would use. It fails, naming the model, when the renderer
// cannot render tools, has no tokenizer, or is not prefix-stable.
func (p *Provider) Weights(ctx context.Context, baseModel string, reqs []ChatRequest) ([]SessionWeights, error) {
	lines := make([][]byte, len(reqs))
	for i, r := range reqs {
		b, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		lines[i] = b
	}
	return p.weightsRaw(ctx, baseModel, lines)
}

// weightsRaw is Weights for rows already in a training-file shape.
func (p *Provider) weightsRaw(ctx context.Context, baseModel string, lines [][]byte) ([]SessionWeights, error) {
	dir, err := os.MkdirTemp("", "river-weights-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	worker := filepath.Join(dir, "worker.py")
	if err := os.WriteFile(worker, workerSource, 0o644); err != nil {
		return nil, err
	}
	var in bytes.Buffer
	for _, b := range lines {
		in.Write(append(b, '\n'))
	}
	args := append(append([]string{}, p.Python[1:]...), worker, "weights", "--base-model", baseModel)
	cmd := exec.CommandContext(ctx, p.Python[0], args...)
	cmd.Env = workerEnv(p.Env)
	cmd.Stdin = &in
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("rendering sessions for %s failed: %s", baseModel, lastLines(errb.String(), 1))
	}
	var res []SessionWeights
	dec := json.NewDecoder(&out)
	for dec.More() {
		var w SessionWeights
		if err := dec.Decode(&w); err != nil {
			return nil, err
		}
		res = append(res, w)
	}
	return res, nil
}

// workerEnv is the Python worker's environment: this process's, the provider's extra
// settings, and no bytecode caches, so the worker writes only in its job folder (the module's
// image has a read-only filesystem).
func workerEnv(extra []string) []string {
	return append(append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1"), extra...)
}
