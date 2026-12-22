package tunemodule

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/httpx"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/projectcfg"
)

// gateway is a model gateway that refuses until let in, and counts chat calls.
func gateway(t *testing.T, allowed *atomic.Bool) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowed.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"invalid API key"}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`))
			return
		}
		w.Write([]byte(`{"data":[]}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1"
}

func TestWorkerRecordsModelAccess(t *testing.T) {
	var allowed atomic.Bool
	t.Setenv("TUNE_LLM_URL", gateway(t, &allowed))
	t.Setenv("FT_LLM_BASE_URL", "")
	t.Setenv("FT_LLM_API_KEY", "")
	f := newWorkerFixture(t, nil)
	w := &Worker{Root: f.root, Files: f.w.Files, ID: "w-probe", Tokens: func(context.Context) (string, error) { return "svc-token", nil }}
	w.defaults()

	w.probeModels(t.Context())
	r, known := readModelAccess(w.Files.Root)
	if !known || r.State != llm.AccessRefused || r.Mode != llm.ModeGateway {
		t.Fatalf("after the probe: %+v %v", r, known)
	}
	if b, _ := os.ReadFile(filepath.Join(w.Files.Root, modelsFile)); strings.Contains(string(b), "svc-token") || strings.Contains(string(b), "127.0.0.1") {
		t.Fatalf("the record leaks: %s", b)
	}
	// The gateway is fixed: the next real call says so, without waiting for the probe.
	allowed.Store(true)
	c, err := w.client(projectcfg.Settings{}, "judge", false, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Model.Complete(t.Context(), llm.Request{Messages: []llm.Message{{Role: "user", Content: "hi"}}}); err != nil {
		t.Fatal(err)
	}
	if r, _ := readModelAccess(w.Files.Root); r.State != llm.AccessAvailable {
		t.Fatalf("after a call that worked: %+v", r)
	}
	// And refused again by a real call.
	allowed.Store(false)
	c.Model.Complete(t.Context(), llm.Request{Messages: []llm.Message{{Role: "user", Content: "hi"}}})
	if r, _ := readModelAccess(w.Files.Root); r.State != llm.AccessRefused {
		t.Fatalf("after a refused call: %+v", r)
	}
	// A stale record reads as unknown.
	writeModelAccess(w.Files.Root, llm.ProbeResult{State: llm.AccessRefused, Mode: llm.ModeGateway, At: time.Now().Add(-2 * time.Hour)})
	if _, known := readModelAccess(w.Files.Root); known {
		t.Fatal("a two-hour-old record is still trusted")
	}
}

func (f *workerFixture) access(state string, missing ...string) {
	f.t.Helper()
	if err := writeModelAccess(f.w.Files.Root, llm.ProbeResult{State: state, Mode: llm.ModeGateway, Missing: missing, At: time.Now().UTC()}); err != nil {
		f.t.Fatal(err)
	}
}

func TestJobsNeedingAModelAreRefusedUpFront(t *testing.T) {
	f := newWorkerFixture(t, nil)
	run := f.finishedRun()
	api := f.operator()
	start := func(kind, inputs string) (int, string) {
		return api("POST", "/v1/projects/sales/jobs", `{"kind":"`+kind+`","inputs":`+inputs+`}`)
	}
	evaluate := `{"run_id":"` + run + `"}`

	// Not checked yet: started as before.
	if code, body := start("evaluation.run", evaluate); code/100 != 2 {
		t.Fatalf("unknown access: %d %s", code, body)
	}
	f.p.CancelJob(t.Context(), f.newest("evaluation.run").ID)

	f.access(llm.AccessRefused)
	code, body := start("evaluation.run", evaluate)
	if code != 400 || !contains(body, `"field":"fake"`) || !contains(body, "gateway refuses") || !contains(body, "dry run") {
		t.Fatalf("refused access: %d %s", code, body)
	}
	for _, c := range []struct{ kind, inputs string }{
		{"source.generate.brief", `{"brief":"An order-tracking assistant"}`},
		{"quality.run", `{}`},
	} {
		if code, body := start(c.kind, c.inputs); code != 400 || !contains(body, `"field":"fake"`) {
			t.Errorf("%s: %d %s", c.kind, code, body)
		}
	}
	// The dry run and the free checks still start.
	for _, c := range []struct{ kind, inputs string }{
		{"evaluation.run", `{"run_id":"` + run + `","fake":true}`},
		{"quality.run", `{"no_judge":true}`},
		{"source.generate.brief", `{"brief":"An order-tracking assistant","fake":true}`},
	} {
		code, body := start(c.kind, c.inputs)
		if code/100 != 2 {
			t.Errorf("%s: %d %s", c.kind, code, body)
		}
		var j struct {
			ID string `json:"id"`
		}
		json.Unmarshal([]byte(body), &j)
		f.p.CancelJob(t.Context(), j.ID)
	}
	f.access(llm.AccessNotConfigured, "TUNE_LLM_URL")
	if code, body := start("evaluation.run", evaluate); code != 400 || !contains(body, "the worker has no TUNE_LLM_URL") {
		t.Fatalf("not configured: %d %s", code, body)
	}
	f.access(llm.AccessAvailable)
	if code, body := start("evaluation.run", evaluate); code/100 != 2 {
		t.Fatalf("available: %d %s", code, body)
	}
}

func (f *workerFixture) pageIn(path, token, lang string) string {
	f.t.Helper()
	req := httptest.NewRequest("GET", salesPages+path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept-Language", lang)
	rec := httptest.NewRecorder()
	f.handler().ServeHTTP(rec, req)
	return html.UnescapeString(rec.Body.String())
}

func TestReadinessIsShownBeforeStarting(t *testing.T) {
	f := newWorkerFixture(t, nil)
	// Nothing checked yet: the card says so, and forms don't warn about models.
	if p := f.page("", asOperator); !contains(p, "What this deployment can do") || !contains(p, "not checked yet") {
		t.Fatal("the overview doesn't say readiness is unknown")
	}
	if p := f.page("/start/evaluation.run", asOperator); contains(p, "can't start") {
		t.Fatal("a warning before anything was checked")
	}
	// Nothing configured: no model endpoint, no River key.
	t.Setenv("RIVER_API_KEY", "")
	t.Setenv("FT_RIVER_TRAIN_PRICE_PER_M", "")
	if err := writeReadiness(f.volume()); err != nil {
		t.Fatal(err)
	}
	f.access(llm.AccessNotConfigured, "TUNE_LLM_URL")
	p := f.page("", asOperator)
	for _, want := range []string{"Model access (judge, generation, evaluation)", "no model endpoint is set up: the worker has no TUNE_LLM_URL",
		"Training on river", "<code>RIVER_API_KEY</code>", "Training on fake", "Model access checked"} {
		if !contains(p, want) {
			t.Errorf("the overview lacks %q", want)
		}
	}
	if !regexp.MustCompile(`Training on fake</td><td class="nowrap"><span class="badge ok">available`).MatchString(p) {
		t.Error("the fake provider isn't shown as available")
	}
	// The project's fake settings can train, so the Train stage doesn't warn about river.
	if contains(p, "river not ready") {
		t.Error("the Train stage warns about river while fake can train")
	}
	// Forms that would call a model say so; the free checks' form explains the way round.
	if p := f.page("/start/evaluation.run", asOperator); !contains(p, "Without the dry run, this job can't start: no model endpoint is set up") {
		t.Error("the evaluation form doesn't warn")
	}
	if p := f.page("/start/quality.run", asOperator); !contains(p, "The free checks (skip the judge) and the dry run work meanwhile.") {
		t.Error("the quality form doesn't warn")
	}
	if p := f.page("/start/dataset.build", asOperator); contains(p, "this job can't start") {
		t.Error("a form that calls no model warns")
	}
	// The Fine-tune form names what the chosen settings' provider lacks.
	if p := f.page("/start/run.submit?settings=example-river", asOperator); !contains(p, "Runs with these settings can't start yet. The worker is missing: <code>RIVER_API_KEY</code>") {
		t.Error("the fine-tune form doesn't name the missing key")
	}
	if p := f.page("/start/run.submit?settings=example-fake", asOperator); contains(p, "can't start yet") {
		t.Error("the fake provider is said not to be ready")
	}
	// In Chinese.
	zh := f.pageIn("", asOperator, "zh-CN")
	for _, want := range []string{"当前部署的能力", "不可用", "训练服务商：river", "请由部署管理员设置。"} {
		if !contains(zh, want) {
			t.Errorf("no %q in Chinese", want)
		}
	}
	if p := f.pageIn("/start/evaluation.run", asOperator, "zh-CN"); !contains(p, "不使用试运行时无法启动：尚未配置模型服务。") {
		t.Error("the evaluation form's warning in Chinese")
	}
}

func TestAutomaticEvaluationWaitsForModelAccess(t *testing.T) {
	f := newWorkerFixture(t, nil)
	f.w.NoFollowUps = false
	f.access(llm.AccessRefused)
	run, _ := f.trainedRun(0.4, false) // a real run, not a dry run
	var last *curation.Job
	for range 6 {
		last = f.start("run.refresh", map[string]any{"run_id": run})
		f.runOne()
	}
	if n := len(f.kinds("evaluation.run")); n != 0 {
		t.Fatalf("%d evaluations queued without model access", n)
	}
	if log := f.job(last.ID).Log; !contains(log, "the evaluation of run "+run+" wasn't queued") || !contains(log, "model access isn't available") {
		t.Fatalf("the log doesn't say why:\n%s", log)
	}
	p := f.page("", asOperator)
	if !contains(p, "Run "+run+" finished. Evaluating it needs model access, which isn't available: the model gateway refuses") || contains(p, "/start/evaluation.run") {
		t.Fatal("the overview doesn't say model access is needed")
	}
	if zh := f.pageIn("", asOperator, "zh-CN"); !contains(zh, "评估需要模型访问，但目前不可用：模型网关拒绝了本模块的凭据") {
		t.Fatal("the step in Chinese")
	}
	// Once access works, the overview offers evaluating it.
	f.access(llm.AccessAvailable)
	if p := f.page("", asOperator); !contains(p, `href="`+salesPages+`/start/evaluation.run?run_id=`+run+`"`) {
		t.Fatal("evaluating isn't offered once access works")
	}
}

// With FT_LLM_PROBE=off the probe's refusal doesn't stand, while a real call's does.
func TestProbeCanBeTurnedOff(t *testing.T) {
	var allowed atomic.Bool
	t.Setenv("TUNE_LLM_URL", gateway(t, &allowed))
	t.Setenv("FT_LLM_BASE_URL", "")
	t.Setenv("FT_LLM_API_KEY", "")
	f := newWorkerFixture(t, nil)
	w := &Worker{Root: f.root, Files: f.w.Files, ID: "w-probe", Tokens: func(context.Context) (string, error) { return "svc-token", nil }}
	w.defaults()
	w.probeModels(t.Context())
	if r, _ := readModelAccess(w.Files.Root); r.State != llm.AccessRefused || r.FromCall {
		t.Fatalf("the probe: %+v", r)
	}
	t.Setenv("FT_LLM_PROBE", "off")
	w.probeModels(t.Context())
	if _, known := readModelAccess(w.Files.Root); known {
		t.Fatal("the probe's refusal still stands with the probe off")
	}
	w.noteAccess(&httpx.Error{Status: 403})
	w.probeModels(t.Context())
	if r, known := readModelAccess(w.Files.Root); !known || r.State != llm.AccessRefused || !r.FromCall {
		t.Fatalf("a real call's refusal was dropped: %+v %v", r, known)
	}
}
