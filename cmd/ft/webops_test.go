package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

// leafCommands are the CLI's runnable commands, as `ft a b`.
func leafCommands(root *cobra.Command) []string {
	var out []string
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if c.Hidden || c.Name() == "help" || c.Name() == "completion" {
			return
		}
		if !c.HasAvailableSubCommands() {
			out = append(out, c.CommandPath())
		}
		for _, s := range c.Commands() {
			walk(s)
		}
	}
	walk(root)
	slices.Sort(out)
	return out
}

var mapRow = regexp.MustCompile("(?m)^\\| `(ft [^`]+)` \\| ([^|]*) \\|")

// commandMapProblems compares the command map in docs/web-operations.md with the CLI.
func commandMapProblems(root *cobra.Command, doc string) []string {
	rows := map[string]string{}
	var problems []string
	for _, m := range mapRow.FindAllStringSubmatch(doc, -1) {
		if _, dup := rows[m[1]]; dup {
			problems = append(problems, m[1]+": mapped twice")
		}
		rows[m[1]] = strings.TrimSpace(m[2])
		if rows[m[1]] == "" {
			problems = append(problems, m[1]+": says neither where it is in the app nor why it's CLI only")
		}
	}
	cmds := leafCommands(root)
	for _, c := range cmds {
		if _, ok := rows[c]; !ok {
			problems = append(problems, c+": no row in docs/web-operations.md")
		}
	}
	for c := range rows {
		if !slices.Contains(cmds, c) {
			problems = append(problems, c+": mapped, but the CLI has no such command")
		}
	}
	slices.Sort(problems)
	return problems
}

// TestWebOperationsMap: every CLI command has a row in the command map, and every row names
// a command. A command added without a row fails it.
func TestWebOperationsMap(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "web-operations.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for _, p := range commandMapProblems(newRootCmd(), doc) {
		t.Error(p)
	}
	if !strings.Contains(doc, "| `ft job list` |") {
		t.Error("the map has no `ft job` rows")
	}

	// A new command, unmapped, is caught.
	root := newRootCmd()
	for _, c := range root.Commands() {
		if c.Name() == "data" {
			c.AddCommand(&cobra.Command{Use: "shrink", Run: func(*cobra.Command, []string) {}})
		}
	}
	if p := commandMapProblems(root, doc); !slices.Contains(p, "ft data shrink: no row in docs/web-operations.md") {
		t.Errorf("an unmapped command isn't caught: %v", p)
	}
	if p := commandMapProblems(newRootCmd(), doc+"| `ft data shrink` | Operate | |\n"); !slices.Contains(p, "ft data shrink: mapped, but the CLI has no such command") {
		t.Errorf("a row for no command isn't caught: %v", p)
	}
}

// web drives the served app through HTTP as a browser does: the page's CSRF token on every
// POST, same-origin headers, no redirects followed. Its first error sticks, so a flow run off
// the test's goroutine can stop and report it.
type web struct {
	host, base string
	c          *http.Client
	token      string
	err        error
}

var csrfField = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

func (w *web) fail(format string, a ...any) {
	if w.err == nil {
		w.err = fmt.Errorf(format, a...)
	}
}

func (w *web) get(path string) string {
	if w.err != nil {
		return ""
	}
	resp, err := w.c.Get(w.host + w.base + path)
	if err != nil {
		w.fail("GET %s: %v", path, err)
		return ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		w.fail("GET %s: %d\n%s", path, resp.StatusCode, b)
	}
	if m := csrfField.FindSubmatch(b); m != nil {
		w.token = string(m[1])
	}
	return string(b)
}

// post sends a form and returns the body and, for a redirect, where to.
func (w *web) post(path string, form url.Values) (string, string) {
	if w.err != nil {
		return "", ""
	}
	if form == nil {
		form = url.Values{}
	}
	form.Set("csrf_token", w.token)
	req, _ := http.NewRequest("POST", w.host+w.base+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", w.host)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := w.c.Do(req)
	if err != nil {
		w.fail("POST %s: %v", path, err)
		return "", ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 && resp.StatusCode != http.StatusSeeOther {
		w.fail("POST %s: %d\n%s", path, resp.StatusCode, b)
	}
	return string(b), resp.Header.Get("Location")
}

// done posts an Operate action and checks its result page.
func (w *web) done(path string, form url.Values, want ...string) string {
	body, _ := w.post(path, form)
	if w.err == nil && !strings.Contains(body, `tag good">done`) {
		w.fail("%s refused:\n%s", path, body)
	}
	for _, s := range want {
		if w.err == nil && !strings.Contains(body, s) {
			w.fail("%s: no %q in\n%s", path, s, body)
		}
	}
	return body
}

var jobID = regexp.MustCompile(`/jobs/(job_[0-9a-f]+)`)

// job starts a job from its form and waits for it to succeed; it returns the job's page.
func (w *web) job(kind string, form url.Values) string {
	w.get("/start/" + kind)
	_, loc := w.post("/start/"+kind, form)
	m := jobID.FindStringSubmatch(loc)
	if w.err != nil {
		return ""
	}
	if m == nil {
		w.fail("start %s: redirected to %q", kind, loc)
		return ""
	}
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(25 * time.Millisecond) {
		body := w.get("/jobs/" + m[1])
		switch {
		case w.err != nil:
			return ""
		case strings.Contains(body, `tag good">succeeded`):
			return body
		case strings.Contains(body, `tag bad">`):
			w.fail("job %s (%s) ended:\n%s", m[1], kind, body)
			return ""
		}
	}
	w.fail("job %s (%s) didn't finish", m[1], kind)
	return ""
}

// approveQueue approves every record waiting for review from its record page.
func (w *web) approveQueue() int {
	n := 0
	rec := regexp.MustCompile(regexp.QuoteMeta(w.base) + `/records/([A-Za-z0-9_-]+)\?`)
	for range 50 {
		ms := rec.FindAllStringSubmatch(w.get("/queue?all=1"), -1)
		if len(ms) == 0 || w.err != nil {
			break
		}
		for _, m := range ms {
			w.get("/records/" + m[1])
			w.post("/records/"+m[1]+"/approve", nil)
			n++
		}
	}
	return n
}

// TestWebOperations runs a sales project from the review app alone, through HTTP with the
// page's token: worlds, records, review, gold, a dataset, a fake fine-tune and its evaluation,
// then the runs, registry and lineage pages.
func TestWebOperations(t *testing.T) {
	_, dir := salesProject(t)
	t.Setenv("FT_FAKE_PROVIDER_DIR", filepath.Join(dir, "fake-provider"))
	path := filepath.Join(dir, "ft.yaml")
	b, _ := os.ReadFile(path)
	os.WriteFile(path, []byte(strings.Replace(string(b), "operators: []", "operators: [felix]", 1)), 0o644)

	var runID string
	old := serveReview
	serveReview = func(ln net.Listener, h http.Handler) error {
		hs := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
		go hs.Serve(ln)
		defer hs.Close()
		w := &web{host: "http://" + ln.Addr().String(), base: "/p/sales",
			c: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}

		w.get("/ops")
		w.done("/ops/world", url.Values{"pack": {"c74111"}, "seed": {"1"}, "split": {"train"}}, "/p/sales/sales/worlds/train-c74111-1")
		w.done("/ops/world", url.Values{"pack": {"c74111"}, "seed": {"2"}, "split": {"eval"}})
		w.done("/ops/world", url.Values{"pack": {"meddicc-demo"}, "seed": {"2"}, "split": {"eval"}})
		w.job("source.generate.extraction", url.Values{"world": {"train-c74111-1"}, "n": {"30"}, "fake": {"true"}})
		w.job("source.generate.extraction", url.Values{"world": {"eval-c74111-2"}, "n": {"8"}, "fake": {"true"}})
		w.job("source.generate.extraction", url.Values{"world": {"eval-meddicc-demo-2"}, "n": {"6"}, "fake": {"true"}})
		w.job("quality.run", url.Values{"fake": {"true"}})
		if n := w.approveQueue(); w.err == nil && n < 20 {
			w.fail("approved only %d records", n)
		}
		w.done("/ops/gold-export", nil, "data/gold/c74111-3.jsonl", "data/gold/meddicc-demo-1.jsonl")
		if body := w.get("/gold/c74111-3.jsonl/check"); w.err == nil && !strings.Contains(body, "items pass") {
			w.fail("gold check:\n%s", body)
		}
		w.job("quality.run", url.Values{"fake": {"true"}})
		built := w.done("/ops/build", url.Values{"seed": {"0"}, "train": {"0.8"}, "val": {"0.1"}, "test": {"0.1"}})
		version := regexp.MustCompile(`/p/sales/datasets/([0-9a-f]+)"`).FindStringSubmatch(built)
		if w.err == nil && version == nil {
			w.fail("no dataset version in\n%s", built)
		}
		if w.err == nil {
			w.get("/datasets/" + version[1] + "/validate")
		}

		sub := w.job("run.submit", url.Values{"config": {"configs/extractor-fake.yaml"}, "fake": {"true"}})
		if m := regexp.MustCompile(`/p/sales/runs/([A-Za-z0-9_.-]+)"`).FindStringSubmatch(sub); m != nil {
			runID = m[1]
		} else if w.err == nil {
			w.fail("the submit job links no run:\n%s", sub)
		}
		for i := 0; w.err == nil && i < 20; i++ {
			if strings.Contains(w.get("/runs/"+runID), `State: <span class="tag good">succeeded`) {
				break
			}
			w.job("run.refresh", url.Values{"run_id": {runID}})
		}
		w.job("evaluation.run", url.Values{"run_id": {runID}, "fake": {"true"}})
		run := w.get("/runs/" + runID)
		for _, s := range []string{"Mutation F1 per pack", "meddicc-demo", "held out", "data/gold/c74111-3.jsonl", "Gate"} {
			if w.err == nil && !strings.Contains(run, s) {
				w.fail("run page: no %q in\n%s", s, run)
			}
		}
		w.done("/ops/register", url.Values{"run_id": {runID}})
		if reg := w.get("/registry"); w.err == nil && !strings.Contains(reg, "/p/sales/registry/"+runID) {
			w.fail("registry page:\n%s", reg)
		}
		lin := w.get("/registry/" + runID)
		for _, s := range []string{"Lineage", "approved by", "felix", version[1], "Training records"} {
			if w.err == nil && !strings.Contains(lin, s) {
				w.fail("lineage page: no %q in\n%s", s, lin)
			}
		}
		if body := w.get("/jobs"); w.err == nil && strings.Count(body, `tag good">succeeded`) < 8 {
			w.fail("jobs page:\n%s", body)
		}
		return w.err
	}
	defer func() { serveReview = old }()
	ft(t, "review", "serve", "--addr", "127.0.0.1:0", "--no-agent")
	if _, err := os.Stat(filepath.Join(dir, "runs", runID, "eval", "results.json")); err != nil {
		t.Errorf("no evaluation saved: %v", err)
	}
}
