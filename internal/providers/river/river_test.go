package river

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/providers"
	"t10-finetune/internal/providers/providertest"
)

var ctx = context.Background()

func mocked(t *testing.T, extraEnv ...string) *Provider {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	mock, _ := filepath.Abs("testdata/mock")
	env := append([]string{"PYTHONPATH=" + mock, "RIVER_API_KEY=rv_test", "MOCK_RIVER_LOG=" + filepath.Join(t.TempDir(), "calls.jsonl")}, extraEnv...)
	return &Provider{Dir: t.TempDir(), Python: []string{"python3"}, Env: env}
}

func TestContract(t *testing.T) {
	providertest.Run(t, func(t *testing.T) providers.Provider { return mocked(t, "MOCK_RIVER_SLOW=0.3") },
		providertest.Options{Advance: func() { time.Sleep(50 * time.Millisecond) }, MaxPolls: 200})
}

func stage(t *testing.T, p *Provider, n int) providers.FileRef {
	t.Helper()
	path := filepath.Join(t.TempDir(), "train.jsonl")
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteString(`{"messages":[{"role":"user","content":"how long do refunds take"},{"role":"assistant","content":"within fourteen days"}]}` + "\n")
	}
	os.WriteFile(path, []byte(b.String()), 0o644)
	ref, err := p.UploadDataset(ctx, path, "train")
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func wait(t *testing.T, p *Provider, id string) providers.Job {
	t.Helper()
	for i := 0; i < 200; i++ {
		j, err := p.GetJob(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if j.Status.Terminal() {
			return j
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("job did not finish")
	return providers.Job{}
}

func calls(t *testing.T, p *Provider) []map[string]any {
	t.Helper()
	var path string
	for _, e := range p.Env {
		if strings.HasPrefix(e, "MOCK_RIVER_LOG=") {
			path = strings.TrimPrefix(e, "MOCK_RIVER_LOG=")
		}
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var m map[string]any
		json.Unmarshal(sc.Bytes(), &m)
		out = append(out, m)
	}
	return out
}

func TestTrainingLoopFollowsSpec(t *testing.T) {
	p := mocked(t)
	ref := stage(t, p, 10)
	job, err := p.CreateJob(ctx, providers.JobSpec{BaseModel: "Qwen/Qwen3.5-9B", Method: "lora", TrainFile: ref, Seed: 3, IdempotencyKey: "run-abc",
		Hyperparameters: providers.Hyperparameters{Epochs: 2, BatchSize: 4, LearningRate: 0.001, WarmupRatio: 0.5, LoRARank: 8, LoRAAlpha: 16}})
	if err != nil {
		t.Fatal(err)
	}
	done := wait(t, p, job.ID)
	if done.Status != providers.StatusSucceeded {
		t.Fatalf("job %+v", done)
	}
	var steps, saves int
	var lrs []float64
	for _, c := range calls(t, p) {
		switch c["event"] {
		case "create_model":
			if c["rank"] != 8.0 || c["alpha"] != 16.0 || c["seed"] != 3.0 || c["base_model"] != "Qwen/Qwen3.5-9B" {
				t.Errorf("create_model %+v", c)
			}
		case "optim_step":
			steps++
			lrs = append(lrs, c["lr"].(float64))
			if !strings.HasPrefix(c["key"].(string), "run-abc-step-") {
				t.Errorf("optim_step key %v", c["key"])
			}
		case "save_weights":
			saves++
			if c["mode"] != "inference" || c["immutable"] != true {
				t.Errorf("save %+v", c)
			}
		}
	}
	if steps != 6 || saves != 1 { // ceil(10/4)=3 steps x 2 epochs
		t.Fatalf("steps %d saves %d", steps, saves)
	}
	if !(lrs[0] < lrs[1] && lrs[2] == 0.001 && lrs[5] < lrs[3]) { // warmup then decay
		t.Fatalf("lr schedule %v", lrs)
	}
	res, err := p.FetchResult(ctx, job.ID)
	if err != nil || res.Type != providers.ResultAdapterWeights || res.ModelID != "river://mock-session/sampler_weights/final" {
		t.Fatalf("result %+v %v", res, err)
	}
	// Same idempotency key: no second training run.
	again, err := p.CreateJob(ctx, providers.JobSpec{BaseModel: "Qwen/Qwen3.5-9B", Method: "lora", TrainFile: ref, IdempotencyKey: "run-abc"})
	if err != nil || again.ID != job.ID || again.Status != providers.StatusSucceeded {
		t.Fatalf("idempotent create: %+v %v", again, err)
	}
}

func TestProviderErrorKeptVerbatim(t *testing.T) {
	p := mocked(t, "MOCK_RIVER_FAIL=1")
	job, err := p.CreateJob(ctx, providers.JobSpec{BaseModel: "Qwen/Qwen3.5-9B", Method: "lora", TrainFile: stage(t, p, 2), IdempotencyKey: "fail"})
	if err != nil {
		t.Fatal(err)
	}
	done := wait(t, p, job.ID)
	if done.Status != providers.StatusFailed || !strings.Contains(done.Message, "CUDA out of memory at microbatch 0") {
		t.Fatalf("%+v", done)
	}
}

func TestBadKeyAndDeadWorkerReported(t *testing.T) {
	p := mocked(t)
	p.Env = append(p.Env, "RIVER_API_KEY=wrong")
	job, _ := p.CreateJob(ctx, providers.JobSpec{BaseModel: "Qwen/Qwen3.5-9B", Method: "lora", TrainFile: stage(t, p, 1), IdempotencyKey: "badkey"})
	if done := wait(t, p, job.ID); done.Status != providers.StatusFailed || !strings.Contains(done.Message, "AuthenticationError") {
		t.Fatalf("%+v", done)
	}
	p2 := mocked(t)
	p2.Python = []string{"python3", "-c", "import sys; sys.exit(3)"} // worker dies without a status
	job2, err := p2.CreateJob(ctx, providers.JobSpec{BaseModel: "Qwen/Qwen3.5-9B", Method: "lora", TrainFile: stage(t, p2, 1), IdempotencyKey: "dead"})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if j, _ := p2.GetJob(ctx, job2.ID); j.Status != providers.StatusFailed || j.ProviderStatus != "worker_exited" {
		t.Fatalf("%+v", j)
	}
}

func TestRejectsWhatRiverCannotDo(t *testing.T) {
	p := mocked(t)
	ref := stage(t, p, 1)
	for name, spec := range map[string]providers.JobSpec{
		"full weight": {BaseModel: "Qwen/Qwen3.5-9B", Method: "full", TrainFile: ref},
		"rank 64":     {BaseModel: "Qwen/Qwen3.5-9B", Method: "lora", TrainFile: ref, Hyperparameters: providers.Hyperparameters{LoRARank: 64}},
		"bad option":  {BaseModel: "Qwen/Qwen3.5-9B", Method: "lora", TrainFile: ref, ProviderOptions: map[string]any{"use_magic": true}},
	} {
		if _, err := p.CreateJob(ctx, spec); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	caps, _ := p.Capabilities(ctx)
	for _, h := range caps.Hyperparameters {
		if h == "lora_dropout" {
			t.Error("lora_dropout declared but River's LoraConfig has no dropout")
		}
	}
}

func TestEstimateUnknownWithoutPrice(t *testing.T) {
	p := mocked(t)
	e, _ := p.EstimateCost(ctx, providers.JobSpec{}, providers.DatasetStats{TrainTokens: 1000})
	if e.Known || !strings.Contains(e.Basis, "FT_RIVER_TRAIN_PRICE_PER_M") {
		t.Fatalf("%+v", e)
	}
	p.PricePerM = 4
	e, _ = p.EstimateCost(ctx, providers.JobSpec{Hyperparameters: providers.Hyperparameters{Epochs: 2}}, providers.DatasetStats{TrainTokens: 1_000_000})
	if !e.Known || e.USD != 8 {
		t.Fatalf("%+v", e)
	}
}

func TestSamplerBaseAndCheckpoint(t *testing.T) {
	p := mocked(t)
	convs := [][]map[string]string{{{"role": "user", "content": "hi there"}}, {{"role": "user", "content": "refund?"}}}
	base, err := (&Sampler{P: p, BaseModel: "Qwen/Qwen3.5-9B"}).GenerateAll(ctx, convs, 0, 64)
	if err != nil || len(base) != 2 || !strings.HasPrefix(base[0], "base answer to: hi there") {
		t.Fatalf("%v %v", base, err)
	}
	tuned, err := (&Sampler{P: p, BaseModel: "Qwen/Qwen3.5-9B", Checkpoint: "river://x/sampler_weights/final"}).GenerateAll(ctx, convs, 0, 64)
	if err != nil || !strings.HasPrefix(tuned[1], "tuned answer to: refund?") {
		t.Fatalf("%v %v", tuned, err)
	}
}

func TestFactoryNeedsKey(t *testing.T) {
	t.Setenv("RIVER_API_KEY", "")
	if _, err := providers.New(Name); err == nil || !strings.Contains(err.Error(), "RIVER_API_KEY") {
		t.Fatalf("got %v", err)
	}
}

func TestSampleChatRendersToolsAndReturnsRawCalls(t *testing.T) {
	raw := "<tool_call>\n{\"name\": \"get_record\", \"arguments\": {\"id\": \"r_1\"}}\n</tool_call>"
	p := mocked(t, "MOCK_RIVER_SAMPLE_TEXT="+raw)
	tools := []map[string]any{curation.ToolDef{Name: "get_record", InputSchema: json.RawMessage(`{"type":"object"}`)}.OpenAI()}
	req := ChatRequest{Tools: tools, Messages: []curation.Message{
		{Role: "user", Content: "Fix r_1"},
		{Role: "assistant", ToolCalls: []curation.ToolCall{{ID: "call_1", Name: "list_records", Arguments: json.RawMessage(`{"state":"draft"}`)}}},
		{Role: "tool", ToolCallID: "call_1", Content: `{"records":[]}`},
	}}
	texts, err := (&Sampler{P: p, BaseModel: "Qwen/Qwen3.5-9B"}).ChatTexts(ctx, []ChatRequest{req}, 0, 256)
	if err != nil || len(texts) != 1 || texts[0] != raw {
		t.Fatalf("%q %v", texts, err)
	}
	// The prompt the mock saw has the tool list and the earlier call in template form.
	log := readLog(t, p)
	if !strings.Contains(log, `tools: [\"get_record\"]`) || !strings.Contains(log, `list_records`) {
		t.Fatalf("prompt missing tools or earlier call:\n%s", log)
	}
}

func TestSampleChatRendererWithoutTools(t *testing.T) {
	p := mocked(t, "MOCK_RIVER_NO_TOOLS=1")
	req := ChatRequest{Tools: []map[string]any{curation.ToolDef{Name: "x"}.OpenAI()}, Messages: []curation.Message{{Role: "user", Content: "hi"}}}
	_, err := (&Sampler{P: p, BaseModel: "Qwen/Qwen3.5-9B"}).ChatTexts(ctx, []ChatRequest{req}, 0, 64)
	if err == nil || !strings.Contains(err.Error(), "does not accept tool definitions") {
		t.Fatalf("got %v", err)
	}
}

func readLog(t *testing.T, p *Provider) string {
	t.Helper()
	for _, e := range p.Env {
		if path, ok := strings.CutPrefix(e, "MOCK_RIVER_LOG="); ok {
			b, _ := os.ReadFile(path)
			return string(b)
		}
	}
	t.Fatal("no mock log")
	return ""
}

func threeTurnSession() ChatRequest {
	off := false
	return ChatRequest{
		Tools: []map[string]any{curation.ToolDef{Name: "get_record"}.OpenAI()},
		Messages: []curation.Message{
			{Role: "user", Content: "fix r_1"},
			{Role: "assistant", ToolCalls: []curation.ToolCall{{ID: "call_1", Name: "get_record", Arguments: json.RawMessage(`{"id":"r_1"}`)}}},
			{Role: "tool", ToolCallID: "call_1", Content: "short answer"},
			{Role: "assistant", Content: "looked again", Train: &off, ToolCalls: []curation.ToolCall{{ID: "call_2", Name: "get_record", Arguments: json.RawMessage(`{"id":"r_1"}`)}}},
			{Role: "tool", ToolCallID: "call_2", Content: "same result"},
			{Role: "assistant", Content: "Proposed a fix."},
		},
	}
}

func TestWeightsOnlyOnKeptAssistantTurns(t *testing.T) {
	p := mocked(t)
	res, err := p.Weights(ctx, "Qwen/Qwen3.5-9B", []ChatRequest{threeTurnSession()})
	if err != nil {
		t.Fatal(err)
	}
	w := res[0]
	if len(w.Spans) != 3 || !w.Spans[0].Trained || w.Spans[1].Trained || !w.Spans[2].Trained {
		t.Fatalf("spans %+v", w.Spans)
	}
	inSpan := func(k int, trainedOnly bool) bool {
		for _, s := range w.Spans {
			if k >= s.Start && k < s.End && (!trainedOnly || s.Trained) {
				return true
			}
		}
		return false
	}
	for k, x := range w.Weights {
		if want := inSpan(k, true); (x == 1) != want {
			t.Fatalf("token %d weight %v, in kept assistant span: %v", k, x, want)
		}
	}
	// Nothing outside assistant turns (user, tool results, tool list) is weighted, and the
	// masked turn's tokens are present as context but unweighted.
	if w.Spans[1].End <= w.Spans[1].Start {
		t.Fatal("masked turn has no tokens")
	}
	for k := w.Spans[1].Start; k < w.Spans[1].End; k++ {
		if w.Weights[k] != 0 {
			t.Fatalf("masked turn token %d weighted", k)
		}
	}
}

func TestWeightsDetectUnstableTemplate(t *testing.T) {
	p := mocked(t, "MOCK_RIVER_UNSTABLE=1")
	_, err := p.Weights(ctx, "Qwen/Qwen3.5-9B", []ChatRequest{threeTurnSession()})
	if err == nil || !strings.Contains(err.Error(), "not prefix-stable") {
		t.Fatalf("got %v", err)
	}
}

func TestToolCallGateWithMock(t *testing.T) {
	call := "<tool_call>\n{\"name\": \"get_record\", \"arguments\": {\"id\": \"r_1\"}}\n</tool_call>"
	p := mocked(t, "MOCK_RIVER_SAMPLE_TEXT="+call)
	res, err := RunToolCallGate(ctx, p, "Qwen/Qwen3.5-9B")
	if err != nil {
		t.Fatal(err)
	}
	if res.RiverClient != "0.0-mock" || res.Parser != "hermes" || res.TrainedTokens == 0 || res.TrainedTokens >= res.TotalTokens {
		t.Fatalf("%+v", res)
	}
	path := filepath.Join(t.TempDir(), "gate.yaml")
	if err := RecordGate(path, res); err != nil {
		t.Fatal(err)
	}
	res.TrainedTokens = 1 // re-recording replaces, not duplicates
	RecordGate(path, res)
	g, err := LoadGateFile(path)
	if err != nil || len(g.Models) != 1 || g.Models[0].TrainedTokens != 1 {
		t.Fatalf("%+v %v", g, err)
	}
}

func TestToolCallGateFailures(t *testing.T) {
	cases := map[string]struct {
		model string
		env   []string
		want  string
	}{
		"no parser":        {"deepseek-ai/DeepSeek-V4-Flash-0731", nil, "parser"},
		"no tools":         {"Qwen/Qwen3.5-9B", []string{"MOCK_RIVER_NO_TOOLS=1"}, "does not accept tool definitions"},
		"unstable":         {"Qwen/Qwen3.5-9B", []string{"MOCK_RIVER_UNSTABLE=1"}, "not prefix-stable"},
		"training fails":   {"Qwen/Qwen3.5-9B", []string{"MOCK_RIVER_FAIL=1"}, "step 3"},
		"no call sampled":  {"Qwen/Qwen3.5-9B", []string{"MOCK_RIVER_SAMPLE_TEXT=It is a draft."}, "did not call get_record"},
		"malformed sample": {"Qwen/Qwen3.5-9B", []string{"MOCK_RIVER_SAMPLE_TEXT=<tool_call>{oops</tool_call>"}, "malformed"},
	}
	for name, c := range cases {
		_, err := RunToolCallGate(ctx, mocked(t, c.env...), c.model)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
	}
}

func TestToolTrainingOnlyForGatedModelsWithSameClientMajor(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "gate.yaml")
	t.Setenv("FT_RIVER_TOOLCALLS", gate)
	RecordGate(gate, GateResult{Model: "Qwen/Qwen3.5-9B", RiverClient: "0.9.1"})
	RecordGate(gate, GateResult{Model: "Qwen/Qwen3.6-35B-A3B-FP8", RiverClient: "1.0.0"})
	p := mocked(t) // the mock reports river-client 0.0-mock
	caps, err := p.Capabilities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, m := range caps.BaseModels {
		got[m.ID] = m.ToolTraining
	}
	if !got["Qwen/Qwen3.5-9B"] || got["Qwen/Qwen3.6-35B-A3B-FP8"] || got["deepseek-ai/DeepSeek-V4-Flash-0731"] || caps.SessionExportFormat != "openai-chat-tools" {
		t.Fatalf("%v %q", got, caps.SessionExportFormat)
	}
	// Without a gate file nothing qualifies.
	t.Setenv("FT_RIVER_TOOLCALLS", filepath.Join(t.TempDir(), "none.yaml"))
	caps, _ = mocked(t).Capabilities(ctx)
	for _, m := range caps.BaseModels {
		if m.ToolTraining {
			t.Fatalf("%s qualifies without a gate result", m.ID)
		}
	}
}

// In the module the River worker's job folders are in the project's folder on the artifact
// volume. The worker writes nowhere else: not the working directory, HOME, or bytecode next to
// the Python it imports.
func TestWritesOnlyUnderArtifactRoot(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	root, cwd, home := t.TempDir(), t.TempDir(), t.TempDir()
	mock, _ := filepath.Abs("testdata/mock")
	t.Chdir(cwd)
	t.Setenv("HOME", home)
	t.Setenv("RIVER_API_KEY", "rv_test")
	t.Setenv("FT_RIVER_DIR", "")
	vol := artifacts.Volume{Root: root}
	log := filepath.Join(t.TempDir(), "calls.jsonl")
	providertest.Run(t, func(t *testing.T) providers.Provider {
		p, err := providers.NewWith(Name, providers.Options{Dir: func(k artifacts.Kind) (string, error) { return vol.Dir("ten_a", "sales", k) }})
		if err != nil {
			t.Fatal(err)
		}
		rp := p.(*Provider)
		rp.Env = []string{"PYTHONPATH=" + mock, "MOCK_RIVER_LOG=" + log, "MOCK_RIVER_SLOW=0.3"}
		return rp
	}, providertest.Options{Advance: func() { time.Sleep(50 * time.Millisecond) }, MaxPolls: 200})
	for _, d := range []string{cwd, home} {
		if es, _ := os.ReadDir(d); len(es) != 0 {
			t.Fatalf("wrote outside the artifact root, in %s: %v", d, es[0].Name())
		}
	}
	if _, err := os.Stat(filepath.Join(mock, "__pycache__")); err == nil {
		t.Fatal("python wrote bytecode next to the mock client")
	}
	if es, _ := os.ReadDir(filepath.Join(root, "ten_a", "sales", "data", "river-jobs")); len(es) == 0 {
		t.Fatal("no job folders under the project's folder")
	}
}
