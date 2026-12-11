package river

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"t10-finetune/internal/providers"
)

// TestLiveSmoke trains a tiny LoRA on River's smallest listed model for one step and samples
// the checkpoint. It spends real (small) money, so it only runs when asked:
//
//	FT_LIVE=1 RIVER_API_KEY=rv_... FT_RIVER_PYTHON=python3.12 go test ./internal/providers/river -run TestLiveSmoke -v
//
// FT_LIVE_RIVER_MODEL overrides the base model if your account lacks the default.
func TestLiveSmoke(t *testing.T) {
	if os.Getenv("FT_LIVE") != "1" || os.Getenv("RIVER_API_KEY") == "" {
		t.Skip("set FT_LIVE=1 and RIVER_API_KEY to run against River")
	}
	py := strings.Fields(os.Getenv("FT_RIVER_PYTHON"))
	if len(py) == 0 {
		py = []string{"python3"}
	}
	model := os.Getenv("FT_LIVE_RIVER_MODEL")
	if model == "" {
		model = "Qwen/Qwen3.5-9B"
	}
	p := &Provider{Dir: t.TempDir(), Python: py}
	data := filepath.Join(t.TempDir(), "train.jsonl")
	os.WriteFile(data, []byte(`{"messages":[{"role":"user","content":"What is the refund window?"},{"role":"assistant","content":"30 days from delivery."}]}`+"\n"), 0o644)
	ref, err := p.UploadDataset(ctx, data, "train")
	if err != nil {
		t.Fatal(err)
	}
	job, err := p.CreateJob(ctx, providers.JobSpec{BaseModel: model, Method: providers.MethodLoRA, TrainFile: ref,
		Hyperparameters: providers.Hyperparameters{Epochs: 1, BatchSize: 1, LearningRate: 1e-4, LoRARank: 4}, IdempotencyKey: "live-smoke-" + time.Now().Format("20060102T150405")})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Minute)
	var j providers.Job
	for time.Now().Before(deadline) {
		if j, err = p.GetJob(ctx, job.ID); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: %s %s", j.Status, j.ProviderStatus, j.Message)
		if j.Status.Terminal() {
			break
		}
		time.Sleep(15 * time.Second)
	}
	if j.Status != providers.StatusSucceeded {
		t.Fatalf("job ended %s: %s (see %s)", j.Status, j.Message, filepath.Join(p.Dir, job.ID, "worker.log"))
	}
	res, err := p.FetchResult(ctx, job.ID)
	if err != nil || !strings.HasPrefix(res.ModelID, "river://") {
		t.Fatalf("result %+v %v", res, err)
	}
	out, err := (&Sampler{P: p, BaseModel: model, Checkpoint: res.ModelID}).GenerateAll(ctx, [][]map[string]string{{{"role": "user", "content": "What is the refund window?"}}}, 0, 32)
	if err != nil || len(out) != 1 {
		t.Fatalf("sample: %v %v", out, err)
	}
	t.Logf("checkpoint %s answered: %q", res.ModelID, out[0])
}

// TestLiveToolCalls runs the tool-call gate against River for one base model and, if it
// passes, records the model in configs/providers/river-toolcalls.yaml (commit that file).
// It trains one LoRA step and samples once, so it costs a little:
//
//	FT_LIVE=1 RIVER_API_KEY=rv_... FT_RIVER_PYTHON=python3.12 go test ./internal/providers/river -run TestLiveToolCalls -v
//
// FT_LIVE_RIVER_MODEL picks the base model (default Qwen/Qwen3.5-9B).
func TestLiveToolCalls(t *testing.T) {
	if os.Getenv("FT_LIVE") != "1" || os.Getenv("RIVER_API_KEY") == "" {
		t.Skip("set FT_LIVE=1 and RIVER_API_KEY to run the tool-call gate against River")
	}
	py := strings.Fields(os.Getenv("FT_RIVER_PYTHON"))
	if len(py) == 0 {
		py = []string{"python3"}
	}
	model := os.Getenv("FT_LIVE_RIVER_MODEL")
	if model == "" {
		model = "Qwen/Qwen3.5-9B"
	}
	res, err := RunToolCallGate(ctx, &Provider{Dir: t.TempDir(), Python: py}, model)
	if err != nil {
		t.Fatalf("%s failed the tool-call gate: %v", model, err)
	}
	path := filepath.Join("..", "..", "..", DefaultGateFile)
	if err := RecordGate(path, res); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s passed (river-client %s, %d of %d tokens trained); recorded in %s", model, res.RiverClient, res.TrainedTokens, res.TotalTokens, DefaultGateFile)
}
