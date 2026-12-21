package tunemodule

import (
	"encoding/json"
	"html"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/projectcfg"
	"t10-finetune/internal/runs"
)

func (f *workerFixture) dir() string { return filepath.Join(f.volume(), admin.TenantID, "sales") }

func (f *workerFixture) scope() jobScope { return jobScope{Store: f.p, Dir: f.dir()} }

func (f *workerFixture) write(rel, text string) {
	f.t.Helper()
	p := filepath.Join(f.dir(), rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *workerFixture) read(rel string) string {
	b, err := os.ReadFile(filepath.Join(f.dir(), rel))
	if err != nil {
		return ""
	}
	return string(b)
}

const salesPages = "/t/ten_acme/p/sales"

// submit posts a page's form as someone and returns where it led ("" when the page was drawn
// again) and the page.
func (f *workerFixture) submit(path, token string, v url.Values) (to, page string) {
	f.t.Helper()
	req := httptest.NewRequest("POST", salesPages+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	f.handler().ServeHTTP(rec, req)
	to, _ = url.QueryUnescape(rec.Header().Get("Location"))
	return to, html.UnescapeString(rec.Body.String())
}

func (f *workerFixture) page(path, token string) string {
	f.t.Helper()
	_, body := call(f.t, f.handler(), "GET", salesPages+path, token, "")
	return html.UnescapeString(body)
}

var (
	inputTag  = regexp.MustCompile(`<input([^>]*)>`)
	selectTag = regexp.MustCompile(`(?s)<select name="([^"]+)"[^>]*>(.*?)</select>`)
	chosen    = regexp.MustCompile(`<option value="([^"]*)" selected>`)
	attr      = regexp.MustCompile(`(\w+)="([^"]*)"`)
)

// formOf is what a browser would send for a page's form, unchanged.
func (f *workerFixture) formOf(path, token string) url.Values {
	f.t.Helper()
	_, page := call(f.t, f.handler(), "GET", salesPages+path, token, "")
	v := url.Values{}
	for _, m := range inputTag.FindAllStringSubmatch(page, -1) {
		a := map[string]string{}
		for _, x := range attr.FindAllStringSubmatch(m[1], -1) {
			a[x[1]] = html.UnescapeString(x[2])
		}
		if a["name"] != "" && (a["type"] != "checkbox" || strings.Contains(m[1], " checked")) {
			v.Add(a["name"], a["value"])
		}
	}
	for _, m := range selectTag.FindAllStringSubmatch(page, -1) {
		for _, c := range chosen.FindAllStringSubmatch(m[2], -1) {
			v.Add(m[1], html.UnescapeString(c[1]))
		}
	}
	return v
}

func TestCopyAndChangeRunSettings(t *testing.T) {
	f := newWorkerFixture(t, nil)
	before := f.read("configs/example-river.yaml")
	list := f.page("/run-settings", asOperator)
	for _, want := range []string{"example-river", "example-fake", "example-fake-agent", "/run-settings/new?from=example-river"} {
		if !strings.Contains(list, want) {
			t.Errorf("the list lacks %s", want)
		}
	}
	if strings.Contains(list, "/run-settings/quality") || strings.Contains(list, "/run-settings/sandboxes") {
		t.Error("other config files are listed")
	}
	v := f.formOf("/run-settings/new?from=example-river", asOperator)
	v.Set("settings_name", "returns-v2")
	v.Set("hyperparameters.epochs", "3")
	if to, page := f.submit("/run-settings/new", asOperator, v); !strings.Contains(to, "/run-settings/returns-v2?notice") {
		t.Fatalf("not saved: %q %s", to, page)
	}
	got := f.read("configs/runs/returns-v2.yaml")
	cfg, err := runs.ParseConfigIn([]byte(got), f.dir())
	if err != nil || cfg.Hyperparameters.Epochs != 3 || cfg.ProviderOptions["grad_clip_norm"] != 1.0 || cfg.Hyperparameters.LearningRate != 0.0001 {
		t.Fatalf("%v\n%s", err, got)
	}
	// Only the epochs changed: comments and what the form doesn't show are still there.
	if strings.Replace(got, "epochs: 3", "epochs: 2", 1) != normalized(t, before) || !strings.Contains(got, "# River supports 1-32") {
		t.Fatalf("more changed than the epochs:\n%s", got)
	}
	if f.read("configs/example-river.yaml") != before {
		t.Fatal("the original changed")
	}
	// The name is taken now.
	if _, page := f.submit("/run-settings/new", asOperator, v); !strings.Contains(page, "already has run settings with this name") {
		t.Fatal("a second one with the same name")
	}
	for _, bad := range []string{"", "new", "../x", "Returns", "quality", "a/b"} {
		v.Set("settings_name", bad)
		if to, _ := f.submit("/run-settings/new", asOperator, v); to != "" {
			t.Errorf("name %q accepted: %s", bad, to)
		}
	}
	// A reviewer sees them, and can't change them.
	page := f.page("/run-settings/returns-v2", asReviewer)
	if !strings.Contains(page, "Qwen/Qwen3.5-9B") || !strings.Contains(page, "<fieldset disabled") || strings.Contains(page, ">Save<") {
		t.Fatal("the reviewer's page")
	}
	w := f.formOf("/run-settings/returns-v2", asOperator)
	w.Set("hyperparameters.epochs", "9")
	f.submit("/run-settings/returns-v2", asReviewer, w)
	f.submit("/run-settings/returns-v2/delete", asReviewer, w)
	if f.read("configs/runs/returns-v2.yaml") != got {
		t.Fatal("a reviewer changed them")
	}
	if to, _ := f.submit("/run-settings/returns-v2/delete", asOperator, w); !strings.Contains(to, "Deleted") || f.read("configs/runs/returns-v2.yaml") != "" {
		t.Fatalf("delete: %s", to)
	}
}

// normalized is YAML as the form writes it when nothing is changed.
func normalized(t *testing.T, s string) string {
	t.Helper()
	b, _, err := editRunSettings([]byte(s), url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRunSettingsProblemsShowTogether(t *testing.T) {
	f := newWorkerFixture(t, nil)
	f.outside("tasks.jsonl", `{"id":"secret-task"}`)
	before := f.read("configs/example-fake.yaml")
	try := func(set url.Values) string {
		t.Helper()
		v := f.formOf("/run-settings/example-fake", asOperator)
		for k, x := range set {
			v[k] = x
		}
		to, page := f.submit("/run-settings/example-fake", asOperator, v)
		if to != "" || f.read("configs/example-fake.yaml") != before {
			t.Fatalf("%v was saved: %s", set, to)
		}
		return page
	}
	page := try(url.Values{"spend_cap_usd": {""}, "hyperparameters.epochs": {"200"}, "hyperparameters.learning_rate": {"fast"}, "eval.metrics[0].name": {""}})
	for _, want := range []string{"required and must be positive", "must be between 0 (provider default) and 100", "must be a number", `value="200"`, `value="fast"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, c := range []struct{ field, value, want string }{
		{"eval.sanity_set", "configs/nope.jsonl", "isn't in the project"},
		{"eval.sanity_set", "../../ten_other/sales/tasks.jsonl", "isn't in the project"},
		{"eval.sanity_set", "/etc/passwd", "isn't in the project"},
		{"eval.sanity_set", "configs/quality.yaml", "isn't a JSONL file of conversations"},
		{"dataset", "../../../ten_other", "not a dataset version"},
		{"spend_cap_usd", "NaN", "must be a number"},
		{"spend_cap_usd", "1e400", "must be a number"},
	} {
		if page := try(url.Values{c.field: {c.value}}); !strings.Contains(page, c.want) || strings.Contains(page, f.volume()) {
			t.Errorf("%s = %q: no %q, or the page names the volume's folder", c.field, c.value, c.want)
		}
	}
	// Another tenant's task set is never opened, whose errors could quote it.
	if page := try(url.Values{"eval.mode": {"rollout"}, "eval.rollout.tasks": {"../../ten_other/sales/tasks.jsonl"}}); !strings.Contains(page, "isn't in the project") || strings.Contains(page, "secret-task") {
		t.Error("a task set outside the project")
	}
	up := f.upload("tasks.jsonl", `{"id":"mine"}`)
	if page := try(url.Values{"eval.mode": {"rollout"}, "eval.rollout.tasks": {"data/sources/" + up}}); !strings.Contains(page, "an uploaded file can't be used here") {
		t.Error("an uploaded task set")
	}
}

// Every problem the validator can report is shown: beside its field, or above the form.
func TestEveryProblemHasAPlace(t *testing.T) {
	var all []string
	for _, y := range []string{
		"", "nope: 1\nprovider: x\nmethod: y\nhyperparameters: {epochs: -1, learning_rate: 2, batch_size: -1, warmup_ratio: 2, lora_dropout: 3}\nmax_tokens: -1\neval: {mode: z, temperature: 9, sanity_metric: q, metrics: [{name: '', type: odd}, {name: a, type: regex}, {name: a, type: judge}]}\ngate: {min_improvement: 2, max_sanity_drop: 2}",
		"method: full\nhyperparameters: {lora_rank: 8}\neval: {mode: rollout, rollout: {attempts: -1, spend_limit_usd: -1, limits: {steps: -1}}, metrics: [{name: a, type: judge}]}\ngate: {metric: zz, min_success_improvement: 2, max_invalid_call_increase: 2}",
		"eval: {mode: rollout}", "eval: {mode: extraction}",
		"eval: {mode: extraction, extraction: {gold: [a], limit: -1}}\ngate: {min_f1_improvement: 2, max_guess_increase: 2, max_invalid_increase: 2, held_out_floor: 2, max_held_out_drop: 2}",
		"eval: {metrics: [{name: a, type: judge}]}\ngate: {metric: zz}",
	} {
		_, err := runs.ParseConfigIn([]byte(y), t.TempDir())
		if err == nil {
			t.Fatalf("accepted %q", y)
		}
		all = append(all, problemsOf(err)...)
	}
	byField, general := problemsByField(all, 3)
	shown := len(general)
	for _, p := range byField {
		shown += len(p)
	}
	// Only what has no field of its own is general.
	for _, g := range general {
		if !strings.HasPrefix(g, "line ") && !strings.HasPrefix(g, "eval.metrics: ") && !strings.HasPrefix(g, "eval.rollout") && !strings.HasPrefix(g, "eval.extraction: ") {
			t.Errorf("no field for %q", g)
		}
	}
	if len(byField) < 25 || shown == 0 {
		t.Fatalf("%d fields with problems", len(byField))
	}
	for _, p := range all {
		field, why, _ := strings.Cut(p, ": ")
		field = strings.Replace(field, "lora_*", "lora_rank", 1)
		if !strings.Contains(strings.Join(byField[field], "\n"), why) && !strings.Contains(strings.Join(general, "\n"), p) {
			t.Errorf("lost %q", p)
		}
	}
}

func TestTwoEditorsOfRunSettings(t *testing.T) {
	f := newWorkerFixture(t, nil)
	a := f.formOf("/run-settings/example-fake", asOperator)
	b := f.formOf("/run-settings/example-fake", asOperator)
	a.Set("hyperparameters.epochs", "4")
	b.Set("hyperparameters.epochs", "5")
	if to, page := f.submit("/run-settings/example-fake", asOperator, a); !strings.Contains(to, "notice") {
		t.Fatalf("first: %s %s", to, page)
	}
	if to, _ := f.submit("/run-settings/example-fake", asOperator, b); !strings.Contains(to, "someone else changed") {
		t.Fatalf("second: %s", to)
	}
	if got := f.read("configs/example-fake.yaml"); !strings.Contains(got, "epochs: 4") {
		t.Fatalf("the first save was lost:\n%s", got)
	}
}

// Two saves at the same moment both passed the page's check: the store keeps the first.
func TestSaveRefusesAStaleHash(t *testing.T) {
	f := newWorkerFixture(t, nil)
	sc := f.scope()
	rs, err := sc.runSettings("example-fake")
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.saveRunSettings("example-fake", rs.hash(), append(rs.YAML, "# a\n"...)); err != nil {
		t.Fatal(err)
	}
	if err := sc.saveRunSettings("example-fake", rs.hash(), append(rs.YAML, "# b\n"...)); err != errSettingsChanged {
		t.Fatalf("%v", err)
	}
	if err := sc.deleteRunSettings("example-fake", rs.hash()); err != errSettingsChanged || !strings.HasSuffix(f.read("configs/example-fake.yaml"), "# a\n") {
		t.Fatalf("%v", err)
	}
}

func TestRunSettingsValuesStayText(t *testing.T) {
	for _, name := range []string{"123", "true", "null", "a: b", "# x", "- x", "~", "模型", `"q"`, "x\ny"} {
		b, problems, err := editRunSettings([]byte(newRunSettings), url.Values{"name": {name}, "eval.metrics[0].name": {"exact"}, "eval.metrics[0].type": {"exact_match"},
			"eval.metrics[1].name": {"terms"}, "eval.metrics[1].type": {"regex"}, "eval.metrics[1].pattern": {`^\d+: "x"$`}})
		if err != nil || len(problems) != 0 {
			t.Fatal(err, problems)
		}
		var c runs.Config
		cfg, _ := runs.ParseConfigIn([]byte(strings.Replace(string(b), `sanity_set: ""`, "sanity_set: s.jsonl", 1)), t.TempDir())
		if cfg == nil {
			t.Fatalf("%q: %s", name, b)
		}
		if c = *cfg; c.Name != name || len(c.Eval.Metrics) != 2 || c.Eval.Metrics[1].Pattern != `^\d+: "x"$` {
			t.Errorf("%q became %q\n%s", name, c.Name, b)
		}
	}
}

// New settings in a project whose template has none use an uploaded set of questions.
func TestNewRunSettingsWithAnUploadedSanitySet(t *testing.T) {
	f := newWorkerFixture(t, nil)
	id := f.upload("general.jsonl", `{"messages":[{"role":"user","content":"2+2?"},{"role":"assistant","content":"4"}]}`+"\n")
	v := f.formOf("/run-settings/new", asOperator)
	v.Set("settings_name", "first")
	v.Set("name", "first-model")
	if to, page := f.submit("/run-settings/new", asOperator, v); to != "" || !strings.Contains(page, "general-ability checks catch forgetting") || !strings.Contains(page, "general.jsonl") {
		t.Fatalf("saved without questions: %s", to)
	}
	v.Set("eval.sanity_set", "data/sources/"+id)
	if to, page := f.submit("/run-settings/new", asOperator, v); !strings.Contains(to, "/run-settings/first?") {
		t.Fatalf("%s %s", to, page)
	}
	if code, body := call(t, f.handler(), "DELETE", "/v1/projects/sales/uploads/"+id, asOperator, ""); code != 400 || !strings.Contains(body, "first") {
		t.Fatalf("a file in use was deleted: %d %s", code, body)
	}
	if _, body := call(t, f.handler(), "GET", "/v1/projects/sales/run-settings", asReviewer, ""); !strings.Contains(body, `"first"`) {
		t.Fatalf("API list: %s", body)
	}
}

func TestARunTrainsWhatWasConfirmed(t *testing.T) {
	f := newWorkerFixture(t, nil)
	if code, body := f.post("run.submit", `{"settings":"example-fake"}`); code != 400 || !strings.Contains(body, "no dataset version yet") {
		t.Fatalf("without a dataset: %d %s", code, body)
	}
	f.start("dataset.build", map[string]any{"seed": 1})
	f.runOne()
	ds, _ := f.p.Artifacts(t.Context(), curation.ArtifactDataset)
	first := ds[0].Key
	for _, given := range []string{`{"settings":"example-fake","fixed":{"config":"x","dataset":"y"}}`, `{"fixed":{}}`} {
		if code, body := f.post("run.submit", given); code != 400 || !strings.Contains(body, "fixed") {
			t.Fatalf("a person gave what only the service may: %d %s", code, body)
		}
	}
	_, body := f.post("run.submit", `{"settings":"example-fake"}`)
	var j struct{ ID string }
	json.Unmarshal([]byte(body), &j)
	f.runOne()
	if got := f.job(j.ID); got.State != curation.JobAwaiting {
		t.Fatalf("%s %s", got.State, got.Error)
	}
	// A newer dataset, and different settings, before the person confirms.
	f.start("dataset.build", map[string]any{"seed": 2})
	f.runOne()
	v := f.formOf("/run-settings/example-fake", asOperator)
	v.Set("hyperparameters.epochs", "7")
	if to, page := f.submit("/run-settings/example-fake", asOperator, v); !strings.Contains(to, "notice") {
		t.Fatalf("edit: %s %s", to, page)
	}
	_, body = call(t, f.handler(), "GET", "/v1/projects/sales/jobs/"+j.ID, asOperator, "")
	var view struct {
		Token string `json:"confirm_token"`
	}
	json.Unmarshal([]byte(body), &view)
	// The inputs the person gave still confirm it.
	if code, body := call(t, f.handler(), "POST", "/v1/projects/sales/jobs/"+j.ID+"/confirm", asOperator, `{"token":"`+view.Token+`","inputs":{"settings":"example-fake"}}`); code != 202 {
		t.Fatalf("confirm: %d %s", code, body)
	}
	f.runOne()
	var res struct {
		RunID string `json:"run_id"`
	}
	json.Unmarshal(f.job(j.ID).Result, &res)
	m, err := runs.Load(filepath.Join(f.dir(), "runs"), res.RunID)
	if err != nil {
		t.Fatalf("%v (%s)", err, f.job(j.ID).Error)
	}
	if m.DatasetVersion != first || m.Config.Hyperparameters.Epochs == 7 {
		t.Fatalf("trained on %s (estimated for %s) for %d epochs", m.DatasetVersion, first, m.Config.Hyperparameters.Epochs)
	}
}

func TestSettingsFileOutsideTheProjectNeverRuns(t *testing.T) {
	f := newWorkerFixture(t, nil)
	f.outside("tasks.jsonl", `{"id":"secret-task"}`)
	f.start("dataset.build", map[string]any{"seed": 1})
	f.runOne()
	bad := strings.Replace(f.read("configs/example-fake.yaml"), "configs/eval/sanity.jsonl", "../../ten_other/sales/tasks.jsonl", 1)
	f.write("configs/bad.yaml", bad)
	if code, body := f.post("run.submit", `{"settings":"bad"}`); code != 400 || !strings.Contains(body, "isn't in the project") {
		t.Fatalf("%d %s", code, body)
	}
	// Nor from the queue.
	ds, _ := f.p.Artifacts(t.Context(), curation.ArtifactDataset)
	j := f.start("run.submit", map[string]any{"settings": "bad", "fixed": map[string]any{"config": bad, "dataset": ds[0].Key}})
	f.runOne()
	if got := f.job(j.ID); got.State != curation.JobFailed || !strings.Contains(got.Error, "isn't in the project") {
		t.Fatalf("%s %s", got.State, got.Error)
	}
}

func TestProviderReadiness(t *testing.T) {
	f := newWorkerFixture(t, nil)
	f.start("dataset.build", map[string]any{"seed": 1})
	f.runOne()
	if page := f.page("/run-settings/example-river", asOperator); !strings.Contains(page, "no worker has reported yet") {
		t.Fatal("readiness isn't known, and the page doesn't say so")
	}
	check := func(key, price string, missing ...string) {
		t.Helper()
		t.Setenv("RIVER_API_KEY", key)
		t.Setenv("FT_RIVER_TRAIN_PRICE_PER_M", price)
		if err := writeReadiness(f.volume()); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(filepath.Join(f.volume(), readinessFile))
		if key != "" && strings.Contains(string(b), key) {
			t.Fatalf("the key's value is in the file: %s", b)
		}
		page := f.page("/run-settings/example-river", asOperator)
		code, body := f.post("run.submit", `{"settings":"example-river"}`)
		if len(missing) == 0 {
			if strings.Contains(page, "can't start yet") || code != 202 {
				t.Fatalf("ready, but %d %s", code, body)
			}
			return
		}
		for _, m := range missing {
			if !strings.Contains(page, "<code>"+m+"</code>") || code != 400 || !strings.Contains(body, m) {
				t.Errorf("missing %s isn't said: %d %s", m, code, body)
			}
		}
	}
	check("", "", "RIVER_API_KEY", "FT_RIVER_TRAIN_PRICE_PER_M")
	check("stand-in-river-key", "", "FT_RIVER_TRAIN_PRICE_PER_M")
	if page := f.page("/run-settings/example-fake", asOperator); strings.Contains(page, "can't start yet") {
		t.Error("the offline provider needs nothing")
	}
	check("stand-in-river-key", "1.5")
}

func TestModelSettings(t *testing.T) {
	var got atomic.Value
	f := newWorkerFixture(t, func(s projectcfg.Settings, role string, fake bool, limit float64) (*llm.Client, error) {
		c := s.Role(role)
		got.Store([2]any{c.Model, c.SpendLimit})
		return slowModels(0, llm.Pricing{InputPerM: 1, OutputPerM: 1}, c.SpendLimit)(s, role, fake, limit)
	})
	asAdmin := "person@usr_a:tune:read,tune:admin"
	tenant := f.root.For(curation.Scope{Tenant: admin.TenantID})
	row, _ := tenant.ProjectRow(t.Context(), "sales")
	row.Settings.LLM.APIKeyEnv, row.Settings.LLM.BaseURLEnv = "SECRET_KEY_NAME", "SECRET_URL_NAME"
	if err := tenant.SetProjectSettings(t.Context(), "sales", row.Settings); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{asAdmin, asOperator, asReviewer} {
		if page := f.page("/model-settings", who); strings.Contains(page, "SECRET_") || !strings.Contains(page, `name="judge.spend_limit"`) || strings.Contains(page, "<fieldset disabled") == (who == asAdmin) {
			t.Errorf("%s's page", who)
		}
	}
	v := f.formOf("/model-settings", asAdmin)
	if v.Get("judge.same") != "true" {
		t.Fatalf("the judge has no settings of its own, and the form says otherwise: %v", v)
	}
	// An operator can't raise a limit.
	w := url.Values{"hash": v["hash"], "llm.spend_limit": {"500"}}
	f.submit("/model-settings", asOperator, w)
	if row, _ = tenant.ProjectRow(t.Context(), "sales"); row.Settings.LLM.SpendLimit != 5 {
		t.Fatalf("an operator raised the limit to %v", row.Settings.LLM.SpendLimit)
	}
	v.Del("judge.same")
	v.Set("judge.model", "smart")
	v.Set("judge.spend_limit", "-1")
	v.Set("judge.temperature", "warm")
	if to, page := f.submit("/model-settings", asAdmin, v); to != "" || !strings.Contains(page, "must be a number, 0 or more") || !strings.Contains(page, "must be between 0 and 2") || !strings.Contains(page, `value="warm"`) {
		t.Fatalf("bad values: %s", to)
	}
	v.Set("judge.spend_limit", "3")
	v.Set("judge.temperature", "0")
	if to, page := f.submit("/model-settings", asAdmin, v); !strings.Contains(to, "notice") {
		t.Fatalf("%s %s", to, page)
	}
	row, _ = tenant.ProjectRow(t.Context(), "sales")
	if s := row.Settings; s.Judge == nil || s.Judge.Model != "smart" || s.Judge.APIKeyEnv != "SECRET_KEY_NAME" || s.LLM.Model != "" || s.LLM.SpendLimit != 5 || s.Agent != nil || len(s.Reviewers) != 1 {
		t.Fatalf("%+v", s)
	}
	if to, _ := f.submit("/model-settings", asAdmin, v); !strings.Contains(to, "Someone else changed") {
		t.Fatalf("an old form was saved: %s", to)
	}
	// The next quality job uses them.
	j := f.awaiting()
	if got.Load() != [2]any{"smart", 3.0} || !strings.Contains(string(f.job(j.ID).Estimate), `"limit_usd":3`) {
		t.Fatalf("the job used %v: %s", got.Load(), f.job(j.ID).Estimate)
	}
}
