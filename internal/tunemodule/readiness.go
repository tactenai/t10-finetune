package tunemodule

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/llm"
	"t10-finetune/internal/providers"
)

// Which training providers can be used is known only to the worker: the keys are in its
// environment, not the service's. It records, for each provider, the names of the settings that
// aren't set, never a value, in a file at the artifact volume's root. (A tenant's folder can't
// have this name: they don't start with a dot.)
const readinessFile = ".providers.json"

func writeReadiness(root string) error {
	m := map[string][]string{}
	for _, n := range providers.Names() {
		m[n] = append([]string{}, providers.Missing(n)...)
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(root, readinessFile+".tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(root, readinessFile))
}

// allProviders is every provider's missing settings, as the worker last recorded; known is
// false when no worker has.
func (sc jobScope) allProviders() (map[string][]string, bool) {
	root := filepath.Dir(filepath.Dir(sc.Dir))
	b, err := os.ReadFile(filepath.Join(root, readinessFile))
	if err != nil {
		return nil, false
	}
	var m map[string][]string
	if json.Unmarshal(b, &m) != nil {
		return nil, false
	}
	return m, true
}

// providerMissing are the settings a provider lacks, as the worker last recorded; known is
// false when no worker has.
func (sc jobScope) providerMissing(name string) (missing []string, known bool) {
	root := filepath.Dir(filepath.Dir(sc.Dir)) // <root>/<tenant>/<project>
	b, err := os.ReadFile(filepath.Join(root, readinessFile))
	if err != nil {
		return nil, false
	}
	var m map[string][]string
	if json.Unmarshal(b, &m) != nil {
		return nil, false
	}
	missing, known = m[name]
	return missing, known
}

// providerReady refuses a run on a provider that can't be used. When that isn't known, the
// worker finds out.
func (sc jobScope) providerReady(name string) error {
	if missing, _ := sc.providerMissing(name); len(missing) > 0 {
		return fmt.Errorf("%w: %s can't be used yet: the worker has no %s; whoever runs this deployment sets it", errInvalidInputs, name, strings.Join(missing, " or "))
	}
	return nil
}

// Whether model access works is known only to the worker too: it probes the endpoint jobs use
// and records the state, the mode and the names of missing settings in another file beside
// it, never a credential or an address.
const modelsFile = ".models.json"

// AccessStale is how old a model access record may be before it reads as unknown.
var AccessStale = time.Hour

func writeModelAccess(root string, r llm.ProbeResult) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(root, modelsFile+".tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(root, modelsFile))
}

// readModelAccess is the worker's last model access record under root; known is false when
// there is none, or it is older than AccessStale.
func readModelAccess(root string) (r llm.ProbeResult, known bool) {
	b, err := os.ReadFile(filepath.Join(root, modelsFile))
	if err != nil || json.Unmarshal(b, &r) != nil || r.State == "" {
		return llm.ProbeResult{}, false
	}
	if time.Since(r.At) > AccessStale {
		return r, false
	}
	return r, true
}

// modelAccess is the record for the project's volume.
func (sc jobScope) modelAccess() (llm.ProbeResult, bool) {
	return readModelAccess(filepath.Dir(filepath.Dir(sc.Dir)))
}

// probeModels records whether model access works.
func (w *Worker) probeModels(ctx context.Context) {
	if os.Getenv("FT_LLM_PROBE") == "off" {
		// An endpoint that refuses to list models may still serve them: then only real calls
		// say whether model access works, and a refusal from the probe must not stand.
		if last, known := readModelAccess(w.Files.Root); known && last.State != llm.AccessAvailable && !last.FromCall {
			os.Remove(filepath.Join(w.Files.Root, modelsFile))
		}
		return
	}
	r := llm.Probe(ctx, w.Tokens)
	if err := writeModelAccess(w.Files.Root, r); err != nil {
		w.Logf("worker: model access wasn't recorded: %v", err)
	}
}

// noteAccess records what a real model call said about access: refused for 401 or 403,
// available when it worked. Other failures say nothing about the credentials. It writes only
// when the state changes, or the record is about to go stale.
func (w *Worker) noteAccess(err error) {
	var state string
	switch s := llm.AccessState(err); {
	case err == nil:
		state = llm.AccessAvailable
	case s == llm.AccessRefused:
		state = s
	default:
		return
	}
	if last, _ := readModelAccess(w.Files.Root); last.State == state && time.Since(last.At) < AccessStale/2 {
		return
	}
	mode := llm.ModeGateway
	if os.Getenv("FT_LLM_BASE_URL") != "" || os.Getenv("FT_LLM_API_KEY") != "" {
		mode = llm.ModeDirect
	}
	if err := writeModelAccess(w.Files.Root, llm.ProbeResult{State: state, Mode: mode, At: time.Now().UTC(), FromCall: true}); err != nil && w.Logf != nil {
		w.Logf("worker: model access wasn't recorded: %v", err)
	}
}

// watched is a model whose calls tell the worker whether access works.
type watched struct {
	llm.Model
	note func(error)
}

func (m watched) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	r, err := m.Model.Complete(ctx, req)
	m.note(err)
	return r, err
}

// needsModel says, for the kinds that can call a model, whether given inputs would call a
// real one: not with the dry run, and for quality not without the judge.
var needsModel = map[string]func(json.RawMessage) bool{
	"quality.run": func(in json.RawMessage) bool {
		var x qualityInputs
		json.Unmarshal(in, &x)
		return !x.Fake && !x.NoJudge
	},
	"source.generate.seeds": notFake,
	"source.generate.docs":  notFake,
	"source.generate.brief": notFake,
	"source.distill":        notFake,
	"evaluation.run":        notFake,
}

func notFake(in json.RawMessage) bool {
	var x JobInputs
	json.Unmarshal(in, &x)
	return !x.Fake
}

// modelUnavailable says why model access can't be used, or "" when it can or isn't known.
func modelUnavailable(r llm.ProbeResult, known bool) string {
	if !known {
		return ""
	}
	direct := r.Mode == llm.ModeDirect
	switch r.State {
	case llm.AccessRefused:
		if direct {
			return "the direct model endpoint refuses the module's key (FT_LLM_API_KEY)"
		}
		return "the model gateway refuses the module's credentials; until that is fixed upstream, a direct endpoint can be set (FT_LLM_BASE_URL and FT_LLM_API_KEY)"
	case llm.AccessUnreachable:
		if direct {
			return "the direct model endpoint (FT_LLM_BASE_URL) doesn't answer"
		}
		return "the model gateway (TUNE_LLM_URL) doesn't answer"
	case llm.AccessNotConfigured:
		return "no model endpoint is set up: the worker has no " + strings.Join(r.Missing, " or ")
	}
	return ""
}

// modelReady refuses a job that would call a model when the worker found access unavailable.
func (sc jobScope) modelReady(kind string, in json.RawMessage) error {
	need, ok := needsModel[kind]
	if !ok || !need(in) {
		return nil
	}
	if why := modelUnavailable(sc.modelAccess()); why != "" {
		return invalid("fake", "model access isn't available: %s. Whoever runs this deployment sets it. Meanwhile, the dry run (fake) tries this without a model", why)
	}
	return nil
}

func init() {
	for kind := range needsModel {
		k, ok := JobKinds[kind]
		if !ok {
			continue
		}
		check := k.check
		k.check = func(ctx context.Context, sc jobScope, in json.RawMessage) error {
			if err := check(ctx, sc, in); err != nil {
				return err
			}
			return sc.modelReady(kind, in)
		}
		JobKinds[kind] = k
	}
}

// providerNotice says that runs on a provider can't start, naming what the worker lacks, or
// that no worker has reported; "" when the provider is ready.
func providerNotice(v module.View, missing []string, known bool) template.HTML {
	switch {
	case len(missing) > 0:
		names := make([]string, len(missing))
		for i, m := range missing {
			names[i] = "<code>" + template.HTMLEscapeString(m) + "</code>"
		}
		return template.HTML(`<div class="notice warn">` + template.HTMLEscapeString(v.T("Runs with these settings can't start yet. The worker is missing:", "使用这些设置的任务暂时无法启动。工作进程缺少：")) +
			" " + strings.Join(names, " ") + " " + template.HTMLEscapeString(v.T("Whoever runs this deployment sets it.", "请由部署管理员设置。")) + `</div>`)
	case !known:
		return template.HTML(`<div class="notice warn">` + template.HTMLEscapeString(v.T("Whether this provider is ready isn't known: no worker has reported yet.", "尚不清楚该服务商是否就绪：还没有工作进程上报。")) + `</div>`)
	}
	return ""
}

// modelNotice says, on the form of a job that can call a model, that model access isn't
// available; "" when it is or isn't known.
func modelNotice(v module.View, kind string, r llm.ProbeResult, known bool) template.HTML {
	if _, ok := needsModel[kind]; !ok {
		return ""
	}
	why := modelUnavailable(r, known)
	if why == "" {
		return ""
	}
	var zh string
	switch r.State {
	case llm.AccessRefused:
		zh = "模型服务拒绝了本模块的凭据。"
	case llm.AccessUnreachable:
		zh = "模型服务没有响应。"
	default:
		zh = "尚未配置模型服务。"
	}
	what := "Without the dry run, this job can't start: " + why + ". Whoever runs this deployment sets it. The dry run works meanwhile."
	if kind == "quality.run" {
		what = "With the judge, this job can't start: " + why + ". Whoever runs this deployment sets it. The free checks (skip the judge) and the dry run work meanwhile."
	}
	zhWhat := "不使用试运行时无法启动：" + zh + "请由部署管理员设置。在此之前可以使用试运行。"
	if kind == "quality.run" {
		zhWhat = "使用评审模型时无法启动：" + zh + "请由部署管理员设置。在此之前可以使用免费检查（跳过评审模型）或试运行。"
	}
	return template.HTML(`<div class="notice warn">` + template.HTMLEscapeString(v.T(what, zhWhat)) + `</div>`)
}

// capability is one line of what a deployment can do.
type capability struct {
	Name    string
	Ready   bool
	Known   bool
	Why     string   // why not, for model access
	Missing []string // settings the worker lacks
}

// capabilities are model access and each training provider, as the worker last recorded,
// with when model access was checked ("" when it hasn't been).
func (sc jobScope) capabilities(v module.View) (caps []capability, checked string) {
	r, known := sc.modelAccess()
	m := capability{Name: v.T("Model access (judge, generation, evaluation)", "模型访问（评审、生成、评估）"), Known: known, Ready: known && r.State == llm.AccessAvailable}
	if known && !m.Ready {
		m.Why, m.Missing = accessWhy(v, r, known), r.Missing
	}
	if known {
		checked = stamp(r.At)
	}
	caps = append(caps, m)
	ps, pk := sc.allProviders()
	names := make([]string, 0, len(ps))
	for n := range ps {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		caps = append(caps, capability{Name: v.T("Training on ", "训练服务商：") + n, Known: pk, Ready: pk && len(ps[n]) == 0, Missing: ps[n]})
	}
	return caps, checked
}

// accessWhy is modelUnavailable in the viewer's language.
func accessWhy(v module.View, r llm.ProbeResult, known bool) string {
	en := modelUnavailable(r, known)
	if en == "" {
		return ""
	}
	var zh string
	switch {
	case r.State == llm.AccessRefused && r.Mode == llm.ModeDirect:
		zh = "直连模型服务拒绝了本模块的密钥（FT_LLM_API_KEY）"
	case r.State == llm.AccessRefused:
		zh = "模型网关拒绝了本模块的凭据；在上游修复之前，可以设置直连模型服务（FT_LLM_BASE_URL 和 FT_LLM_API_KEY）"
	case r.State == llm.AccessUnreachable && r.Mode == llm.ModeDirect:
		zh = "直连模型服务（FT_LLM_BASE_URL）没有响应"
	case r.State == llm.AccessUnreachable:
		zh = "模型网关（TUNE_LLM_URL）没有响应"
	default:
		zh = "尚未配置模型服务：工作进程缺少 " + strings.Join(r.Missing, " 或 ")
	}
	return v.T(en, zh)
}
