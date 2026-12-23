package reviewapp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/jobs"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/ops"
	"t10-finetune/internal/quality"
)

var sameOrigin = http.Header{"Sec-Fetch-Site": {"same-origin"}}

// jobsFixture is a local app with a sales project, alice as its operator, and a runner whose
// model is the dry-run one (priced, so an estimate shows), each call taking slow.
func jobsFixture(t *testing.T, fake bool) (*fixture, string, *jobs.LocalRunner, *atomic.Int64) {
	t.Helper()
	f, dir := local(t)
	w := salesProject(t, f, dir)
	// The sandbox reads the project's own configs folder.
	if err := os.CopyFS(filepath.Join(dir, "configs"), os.DirFS(filepath.Join("..", "..", "templates", "sales-extractor", "configs"))); err != nil {
		t.Fatal(err)
	}
	f.s.SetOperators([]string{alice.Name})
	f.srv.Jobs = &LocalJobs{Fake: fake}
	var slow atomic.Int64
	qc := f.srv.Quality
	r := &jobs.LocalRunner{ID: "serve:test", Fake: fake, Heartbeat: 10 * time.Millisecond, Poll: 5 * time.Millisecond,
		Projects: []jobs.LocalProject{{Dir: dir, Store: f.s, Env: func(_ *curation.Job, _ bool, spent func(float64)) (*ops.Env, error) {
			return &ops.Env{Store: f.s,
				Quality: func(string) (quality.Config, error) { return qc, nil },
				Client: func(string) (*llm.Client, error) {
					m := &llm.Fake{ModelName: "dry-run", Respond: func(req llm.Request) (string, error) {
						time.Sleep(time.Duration(slow.Load()))
						return llm.DryRunResponder(req)
					}}
					return &llm.Client{Model: m, Pricing: llm.Pricing{InputPerM: 1, OutputPerM: 2}, Budget: &llm.Budget{LimitUSD: 5},
						Record: func(_ string, res llm.Result) { spent(res.CostUSD) }}, nil
				}}, nil
		}}}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); r.Stop(done, 5*time.Second) })
	return f, w.ID, r, &slow
}

var jobLink = regexp.MustCompile(`/jobs/(job_[A-Za-z0-9_-]+)`)

// startJob posts a job form and returns the new job's id from the redirect.
func (f *fixture) startJob(t *testing.T, kind string, form url.Values) string {
	t.Helper()
	code, body, h := f.postBody(t, "/start/"+kind, form, sameOrigin)
	m := jobLink.FindStringSubmatch(h.Get("Location"))
	if code != http.StatusSeeOther || m == nil {
		t.Fatalf("start %s: %d %s\n%s", kind, code, h.Get("Location"), body)
	}
	return m[1]
}

func waitJob(t *testing.T, st *curation.Store, id string, ok func(*curation.Job) bool) *curation.Job {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		j, err := st.Job(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if ok(j) {
			return j
		}
		if time.Now().After(deadline) || (finished(j.State) && j.State != curation.JobCancelled && !ok(j)) {
			t.Fatalf("job %s stuck at %s (%s) %s", id, j.State, j.Progress, j.Error)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func inState(s curation.JobState) func(*curation.Job) bool {
	return func(j *curation.Job) bool { return j.State == s }
}

func drafts(t *testing.T, st *curation.Store) int {
	rs, err := st.List(ctx, curation.Filter{States: []curation.State{curation.StateDraft}})
	if err != nil {
		t.Fatal(err)
	}
	return len(rs)
}

// TestJobsEndToEnd: generate 5 fake records as a job and watch it succeed; cancel a second
// job mid-way; a paid job waits with its estimate, and its token is refused once its inputs
// are edited, which starts a new estimate.
func TestJobsEndToEnd(t *testing.T) {
	f, world, _, slow := jobsFixture(t, false)

	code, body := f.get(t, "/start/source.generate.extraction")
	if code != 200 || !strings.Contains(body, `<option value="`+world+`">`) || !strings.Contains(body, `placeholder="20"`) || !strings.Contains(body, ">Start</button>") {
		t.Fatalf("form %d:\n%s", code, body)
	}
	if code, body, _ = f.postBody(t, "/start/source.generate.extraction", url.Values{"world": {world}, "n": {"many"}}, sameOrigin); code != 400 || !strings.Contains(body, "isn&#39;t a whole number") {
		t.Fatalf("a bad n: %d\n%s", code, body)
	}
	if code, body, _ = f.postBody(t, "/start/source.generate.extraction", url.Values{"world": {"../etc"}, "fake": {"true"}}, sameOrigin); code != 400 {
		t.Fatalf("a missing world: %d\n%s", code, body)
	}

	// 1. Five fake records.
	id := f.startJob(t, "source.generate.extraction", url.Values{"world": {world}, "n": {"5"}, "fake": {"true"}})
	j := waitJob(t, f.s, id, inState(curation.JobSucceeded))
	if n := drafts(t, f.s); n != 5 || !strings.HasPrefix(j.Progress, "5/5") {
		t.Fatalf("drafts %d, progress %q", n, j.Progress)
	}
	_, body = f.get(t, "/jobs/"+id)
	if !strings.Contains(body, `tag good">succeeded`) || !strings.Contains(body, "The new drafts") || strings.Contains(body, `hx-trigger="every 2s"`) {
		t.Errorf("finished job page:\n%s", body)
	}
	if _, body = f.get(t, "/jobs"); !strings.Contains(body, `href="/jobs/`+id+`"`) || !strings.Contains(body, `href="/start/run.submit"`) {
		t.Errorf("jobs page:\n%s", body)
	}

	// 2. A long job, cancelled mid-way; while it runs, its page polls.
	slow.Store(int64(20 * time.Millisecond))
	id2 := f.startJob(t, "source.generate.extraction", url.Values{"world": {world}, "n": {"200"}, "batch": {"1"}, "fake": {"true"}})
	waitJob(t, f.s, id2, func(j *curation.Job) bool { return j.State == curation.JobRunning && drafts(t, f.s) > 5 })
	req, _ := http.NewRequest("GET", f.ts.URL+"/jobs/"+id2, nil)
	req.Header.Set("HX-Request", "true")
	resp, err := f.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	frag := readAll(resp)
	if !strings.Contains(frag, `hx-trigger="every 2s"`) || strings.Contains(frag, "<html") || !strings.Contains(frag, ">Cancel</button>") {
		t.Errorf("polled fragment:\n%s", frag)
	}
	if code, _, _ := f.postBody(t, "/jobs/"+id2+"/cancel", nil, nil); code != http.StatusSeeOther {
		t.Fatalf("cancel: %d", code)
	}
	waitJob(t, f.s, id2, inState(curation.JobCancelled))
	slow.Store(0)
	if n := drafts(t, f.s); n <= 5 || n >= 205 {
		t.Errorf("cancelled mid-way, yet %d drafts", n)
	}

	// 3. A paid job waits for its estimate to be confirmed.
	id3 := f.startJob(t, "source.generate.extraction", url.Values{"world": {world}, "n": {"3"}})
	waitJob(t, f.s, id3, inState(curation.JobAwaiting))
	_, body = f.get(t, "/jobs/"+id3)
	tok := regexp.MustCompile(`name="token" value="([0-9a-f]+)"`).FindStringSubmatch(body)
	if tok == nil || !strings.Contains(body, "Confirm the estimate") || !strings.Contains(body, "generate 3 extraction records") || !strings.Contains(body, "spend limit of <b>$5.00</b>") {
		t.Fatalf("confirm page:\n%s", body)
	}
	// Edited inputs: the token is refused, the job cancelled, and a new estimate started.
	code, body, h := f.postBody(t, "/jobs/"+id3+"/confirm", url.Values{"token": {tok[1]}, "world": {world}, "n": {"4"}}, sameOrigin)
	m := jobLink.FindStringSubmatch(h.Get("Location"))
	if code != http.StatusSeeOther || m == nil || m[1] == id3 || !strings.Contains(h.Get("Location"), "changed="+id3) {
		t.Fatalf("confirm with edited inputs: %d %s\n%s", code, h.Get("Location"), body)
	}
	if j := waitJob(t, f.s, id3, inState(curation.JobCancelled)); j.Estimate == nil {
		t.Error("lost the estimate")
	}
	id4 := m[1]
	waitJob(t, f.s, id4, inState(curation.JobAwaiting))
	_, body = f.get(t, "/jobs/"+id4+"?changed="+id3)
	if !strings.Contains(body, "estimate was refused") || !strings.Contains(body, "generate 4 extraction records") {
		t.Errorf("the new estimate's page:\n%s", body)
	}
	// The old token, even with the old inputs, starts nothing.
	if code, _, _ := f.postBody(t, "/jobs/"+id3+"/confirm", url.Values{"token": {tok[1]}, "world": {world}, "n": {"3"}}, sameOrigin); code != http.StatusConflict {
		t.Errorf("old token again: %d", code)
	}
	// Confirmed as estimated, it runs.
	tok4 := regexp.MustCompile(`name="token" value="([0-9a-f]+)"`).FindStringSubmatch(body)
	if code, _, _ := f.postBody(t, "/jobs/"+id4+"/confirm", url.Values{"token": {tok4[1]}, "world": {world}, "n": {"4"}}, sameOrigin); code != http.StatusSeeOther {
		t.Fatalf("confirm: %d", code)
	}
	waitJob(t, f.s, id4, inState(curation.JobSucceeded))
	if code, _, _ := f.postBody(t, "/jobs/"+id4+"/confirm", url.Values{"token": {tok4[1]}, "world": {world}, "n": {"4"}}, sameOrigin); code != http.StatusConflict {
		t.Errorf("a used token: %d", code)
	}
}

// TestJobsServeFake: serve --fake makes every job a dry run, so a paid kind queues at once.
func TestJobsServeFake(t *testing.T) {
	f, world, _, _ := jobsFixture(t, true)
	_, body := f.get(t, "/start/source.generate.extraction")
	if !strings.Contains(body, `name="fake" value="true" checked disabled`) || !strings.Contains(body, "started with --fake") {
		t.Fatalf("form:\n%s", body)
	}
	id := f.startJob(t, "source.generate.extraction", url.Values{"world": {world}, "n": {"2"}})
	waitJob(t, f.s, id, inState(curation.JobSucceeded))
}

// TestJobsNeedProviders: a kind missing its settings says which, by name, and has no Start
// button; no page shows a key set where the app runs.
func TestJobsNeedProviders(t *testing.T) {
	const key = "sk-test-0123456789abcdef"
	t.Setenv("FT_LLM_API_KEY", key)
	f, world, _, _ := jobsFixture(t, false)
	f.srv.Jobs.Needs = func(kind string, _ json.RawMessage) []string {
		var missing []string
		for _, v := range []string{"FT_LLM_BASE_URL", "FT_LLM_API_KEY"} {
			if os.Getenv(v) == "" {
				missing = append(missing, v)
			}
		}
		return missing
	}
	_, body := f.get(t, "/start/source.generate.extraction")
	if !strings.Contains(body, "<code>FT_LLM_BASE_URL</code>") || strings.Contains(body, "<code>FT_LLM_API_KEY</code>") || strings.Contains(body, ">Start</button>") {
		t.Fatalf("form:\n%s", body)
	}
	if code, body, _ := f.postBody(t, "/start/source.generate.extraction", url.Values{"world": {world}}, sameOrigin); code != http.StatusConflict || !strings.Contains(body, "FT_LLM_BASE_URL") {
		t.Fatalf("start without settings: %d\n%s", code, body)
	}
	// A dry run needs nothing.
	id := f.startJob(t, "source.generate.extraction", url.Values{"world": {world}, "n": {"1"}, "fake": {"true"}})
	waitJob(t, f.s, id, inState(curation.JobSucceeded))
	for _, p := range []string{"/jobs", "/jobs/" + id, "/ops", "/sales", "/runs", "/registry", "/queue"} {
		if _, body := f.get(t, p); strings.Contains(body, key) {
			t.Errorf("%s shows the key", p)
		}
	}
	for kind := range jobs.LocalKinds {
		if _, body := f.get(t, "/start/"+kind); strings.Contains(body, key) {
			t.Errorf("the %s form shows the key", kind)
		}
	}
}

func readAll(resp *http.Response) string {
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

// TestJobTimesAreLocal: job pages show when a job started in the server's time zone, as the
// run and dataset pages do, not in the store's UTC.
func TestJobTimesAreLocal(t *testing.T) {
	old := time.Local
	time.Local = time.FixedZone("UTC+5:30", 5*3600+1800) // an offset no test machine is in by chance
	t.Cleanup(func() { time.Local = old })
	f, world, _, _ := jobsFixture(t, true)
	id := f.startJob(t, "source.generate.extraction", url.Values{"world": {world}, "n": {"2"}})
	j := waitJob(t, f.s, id, inState(curation.JobSucceeded))
	local, utc := j.CreatedAt.In(time.Local), j.CreatedAt.UTC()
	if _, body := f.get(t, "/jobs/"+id); !strings.Contains(body, local.Format("Jan 2 15:04:05")) || strings.Contains(body, utc.Format("Jan 2 15:04:05")) {
		t.Errorf("job page doesn't show %s (local):\n%s", local.Format("Jan 2 15:04:05"), body)
	}
	if _, body := f.get(t, "/jobs"); !strings.Contains(body, local.Format("Jan 2 15:04")) || strings.Contains(body, utc.Format("Jan 2 15:04")) {
		t.Errorf("jobs list doesn't show %s (local):\n%s", local.Format("Jan 2 15:04"), body)
	}
}
