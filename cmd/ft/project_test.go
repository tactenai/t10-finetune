package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/eval"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/jobs"
	"t10-finetune/internal/runs"
	"t10-finetune/internal/workspace"
	"t10-finetune/templates"
)

// ftOut runs a command and returns its output and error.
func ftOut(t *testing.T, args ...string) (string, error) {
	t.Helper()
	defer keepCwd(t)()
	var out bytes.Buffer
	cmd := newRootCmd()
	cmd.SetArgs(args)
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetIn(strings.NewReader(""))
	err := cmd.ExecuteContext(context.Background())
	return out.String(), err
}

// newScratchWorkspace makes an empty workspace and changes into it.
func newScratchWorkspace(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	root, _ = filepath.EvalSymlinks(root)
	t.Chdir(root)
	t.Setenv("FT_PROJECT", "")
	return root
}

func TestProjectNewScenario(t *testing.T) {
	root := newScratchWorkspace(t)
	out := ft(t, "project", "new", "acme-orders", "--template", "order-management")
	if !strings.Contains(out, "created project acme-orders from template order-management at projects/acme-orders") {
		t.Fatalf("%s", out)
	}
	dir := filepath.Join(root, "projects", "acme-orders")
	for _, f := range []string{"ft.yaml", "configs/quality.yaml", "configs/sandboxes.yaml", "data/examples/faq.csv", "data/tasks/curation-train.jsonl", "data/fixtures/curation-sandbox.jsonl"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("missing %s: %v", f, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, workspace.Marker)); err != nil {
		t.Fatal("workspace marker not written")
	}
	s, err := curation.Open(filepath.Join(dir, "data", "curation.db"))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Project(context.Background()); got != "acme-orders" {
		t.Fatalf("store marked %q", got)
	}
	s.Close()
	// Existing and malformed names are refused.
	if _, err := ftOut(t, "project", "new", "acme-orders"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("existing name: %v", err)
	}
	for _, bad := range []string{"Acme", "acme_orders", "acme orders"} {
		if _, err := ftOut(t, "project", "new", bad); err == nil || !strings.Contains(err.Error(), "kebab-case") {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	if _, err := ftOut(t, "project", "new", "x", "--template", "nope"); err == nil || !strings.Contains(err.Error(), "unknown template") {
		t.Fatalf("template: %v", err)
	}
}

func TestProjectListAndShow(t *testing.T) {
	newScratchWorkspace(t)
	if out := ft(t, "project", "list"); !strings.Contains(out, "no projects yet") {
		t.Fatalf("%s", out)
	}
	ft(t, "project", "new", "order-management", "--template", "order-management")
	ft(t, "project", "new", "sales", "--template", "sales-extractor")
	t.Setenv("FT_REVIEWER", "alice")
	ft(t, "--project", "order-management", "source", "import", "data/examples/faq.csv", "--user-field", "question", "--assistant-field", "answer", "--category-field", "topic")
	out := ft(t, "project", "list")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "order-management") || !strings.HasPrefix(lines[1], "sales") {
		t.Fatalf("%s", out)
	}
	if !strings.Contains(lines[0], "draft 3") || !strings.Contains(lines[0], "datasets 0 · runs 0") || strings.Contains(lines[0], "last activity —") {
		t.Fatalf("order-management line: %s", lines[0])
	}
	if !strings.Contains(lines[1], "needs_review 0 · draft 0") || !strings.Contains(lines[1], "last activity —") {
		t.Fatalf("sales line: %s", lines[1])
	}
	show := ft(t, "--project", "sales", "project", "show")
	if !strings.Contains(show, "project:   sales") || !strings.Contains(show, "reviewers: anyone") || !strings.Contains(show, "operators: none") {
		t.Fatalf("%s", show)
	}
}

// TestProjectOperators: a project with no operators: list has no operators; a listed name is
// an operator for the review app, and only that name.
func TestProjectOperators(t *testing.T) {
	root := newScratchWorkspace(t)
	ft(t, "project", "new", "sales", "--template", "sales-extractor")
	cfg, err := loadConfigIn(filepath.Join(root, "projects", "sales"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Operators) != 0 {
		t.Fatalf("operators %v", cfg.Operators)
	}
	path := filepath.Join(root, "projects", "sales", "ft.yaml")
	b, _ := os.ReadFile(path)
	os.WriteFile(path, []byte(strings.Replace(string(b), "operators: []", "operators: [felix]", 1)), 0o644)
	if cfg, err = loadConfigIn(filepath.Join(root, "projects", "sales")); err != nil {
		t.Fatal(err)
	}
	s, err := curation.OpenProject(filepath.Join(t.TempDir(), "c.db"), "sales")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.SetOperators(cfg.Operators)
	felix, bob := curation.Author{Name: "felix", Kind: curation.Human}, curation.Author{Name: "bob", Kind: curation.Human}
	if !s.CanOperate(felix) || s.CanOperate(bob) {
		t.Fatalf("operators %v", s.Operators())
	}
	if show := ft(t, "--project", "sales", "project", "show"); !strings.Contains(show, "operators: felix\n") {
		t.Fatalf("%s", show)
	}
}

// TestProjectSelection covers the selection rules through the CLI: ambiguous at the root,
// the enclosing project from a subdirectory, --project and FT_PROJECT.
func TestProjectSelection(t *testing.T) {
	root := newScratchWorkspace(t)
	ft(t, "project", "new", "order-management", "--template", "order-management")
	t.Setenv("FT_REVIEWER", "alice")
	// One project: used without naming it.
	if out := ft(t, "project", "show"); !strings.Contains(out, "project:   order-management") {
		t.Fatalf("%s", out)
	}
	ft(t, "project", "new", "sales", "--template", "sales-extractor")

	_, err := ftOut(t, "data", "build")
	var amb *workspace.AmbiguousError
	if !errors.As(err, &amb) || !strings.Contains(err.Error(), "order-management, sales") || !strings.Contains(err.Error(), "--project") {
		t.Fatalf("ambiguous: %v", err)
	}

	t.Chdir(filepath.Join(root, "projects", "order-management", "data"))
	if out := ft(t, "project", "show"); !strings.Contains(out, "project:   order-management") {
		t.Fatalf("inside project: %s", out)
	}
	if out := ft(t, "--project", "sales", "project", "show"); !strings.Contains(out, "project:   sales") {
		t.Fatalf("flag: %s", out)
	}
	t.Chdir(root)
	t.Setenv("FT_PROJECT", "sales")
	if out := ft(t, "project", "show"); !strings.Contains(out, "project:   sales") {
		t.Fatalf("env: %s", out)
	}
	// Default paths resolve inside the project; nothing is written at the workspace root.
	ft(t, "--project", "sales", "quality", "run", "--fake", "--yes")
	if _, err := os.Stat(filepath.Join(root, "data")); err == nil {
		t.Fatal("a command wrote data/ at the workspace root")
	}
	if _, err := os.Stat(filepath.Join(root, "projects", "sales", "data", "curation.db")); err != nil {
		t.Fatal(err)
	}
}

func TestRootLayoutNotice(t *testing.T) {
	work := t.TempDir()
	t.Chdir(work)
	os.MkdirAll("data", 0o755)
	s, _ := curation.Open("data/curation.db")
	s.Close()
	old := showNotices
	showNotices = func(*cobra.Command) bool { return true }
	defer func() { showNotices = old }()
	out, err := ftOut(t, "data", "list")
	if err != nil || !strings.Contains(out, "ft project migrate NAME") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// TestCopiedStoreRefused: a store copied from another project fails naming both projects.
func TestCopiedStoreRefused(t *testing.T) {
	root := newScratchWorkspace(t)
	ft(t, "project", "new", "order-management", "--template", "order-management")
	ft(t, "project", "new", "sales", "--template", "sales-extractor")
	src := filepath.Join(root, "projects", "order-management", "data", "curation.db")
	dst := filepath.Join(root, "projects", "sales", "data", "curation.db")
	os.Remove(dst)
	if err := curation.CopyStore(context.Background(), src, dst); err != nil {
		t.Fatal(err)
	}
	_, err := ftOut(t, "--project", "sales", "review", "approve", "r_x")
	if !errors.Is(err, curation.ErrWrongProject) || !strings.Contains(err.Error(), `"order-management"`) || !strings.Contains(err.Error(), `"sales"`) {
		t.Fatalf("got %v", err)
	}
}

// TestTemplatesLoad: every template's ft.yaml and quality config parse.
func TestTemplatesLoad(t *testing.T) {
	for _, name := range templates.Names() {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), name)
			if err := templates.CopyTo(name, dir); err != nil {
				t.Fatal(err)
			}
			t.Chdir(dir)
			if _, err := loadConfig(); err != nil {
				t.Fatal(err)
			}
			qc, err := loadQualityConfig(defaultQualityConfig)
			if err != nil {
				t.Fatal(err)
			}
			if qc.Sandboxes != "" {
				if _, err := harness.LoadSandboxes(qc.Sandboxes); err != nil {
					t.Fatal(err)
				}
			}
			for _, p := range append(append([]string{}, qc.TaskSets...), qc.HeldOutTasks...) {
				if _, err := harness.LoadTasks(p); err != nil {
					t.Fatal(err)
				}
			}
			for _, p := range qc.EvalSets {
				if _, err := os.Stat(p); err != nil {
					t.Fatal(err)
				}
			}
			runCfgs, _ := filepath.Glob("configs/*.yaml")
			for _, rc := range runCfgs {
				if b, _ := os.ReadFile(rc); !strings.Contains(string(b), "provider:") {
					continue
				}
				c, err := runs.LoadConfig(rc)
				if err != nil {
					t.Fatalf("%s: %v", rc, err)
				}
				if c.Eval.Mode == "extraction" {
					if errs := eval.Validate(c.Eval, c.Gate); len(errs) > 0 {
						t.Fatalf("%s: %v", rc, errs)
					}
					if _, err := os.Stat(c.Eval.SanitySet); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
	if got := strings.Join(templates.Names(), ","); got != "blank,order-management,sales-extractor" {
		t.Fatal(got)
	}
}

// TestDatasetsAndRunsStayInTheirProject builds, trains, evaluates and registers in one
// project, copies the outputs into another, and checks every command refuses them there,
// while outputs written before projects (no project field) are accepted in place.
func TestDatasetsAndRunsStayInTheirProject(t *testing.T) {
	root := newScratchWorkspace(t)
	t.Setenv("FT_REVIEWER", "alice")
	t.Setenv("FT_FAKE_PROVIDER_DIR", filepath.Join(root, "fake-provider"))
	ft(t, "project", "new", "order-management", "--template", "order-management")
	ft(t, "project", "new", "acme-orders", "--template", "order-management")
	om := []string{"--project", "order-management"}
	ft(t, append(om, "source", "import", "data/examples/faq.csv", "--user-field", "question", "--assistant-field", "answer", "--category-field", "topic")...)
	ft(t, append(om, "source", "generate", "seeds", "--seed-file", "data/examples/seeds.jsonl", "--category", "returns", "-n", "20", "--fake", "--yes")...)
	ft(t, append(om, "quality", "run", "--fake", "--yes")...)
	t.Chdir(filepath.Join(root, "projects", "order-management"))
	queue := ids(t, curation.StateNeedsReview)
	t.Chdir(root)
	ft(t, append(append(om, "review", "approve"), queue...)...)
	ft(t, append(om, "data", "build", "--train", "0.6", "--val", "0.1", "--test", "0.3")...)
	ft(t, append(om, "run", "submit", "configs/example-fake.yaml", "--yes")...)
	runID := strings.Fields(ft(t, append(om, "run", "list")...))[0]
	ft(t, append(om, "run", "status", runID, "--watch", "--interval", "1ms")...)
	ft(t, append(om, "eval", "run", runID, "--fake", "--yes")...)

	src, dst := filepath.Join(root, "projects", "order-management"), filepath.Join(root, "projects", "acme-orders")
	ds, _ := datasetsIn(t, src)
	for _, p := range []string{"data/canonical/" + ds, "runs/" + runID, "registry/" + runID + ".json"} {
		if err := copyPath(filepath.Join(src, p), filepath.Join(dst, p)); err != nil {
			t.Fatal(err)
		}
	}
	acme := []string{"--project", "acme-orders"}
	for name, args := range map[string][]string{
		"submit":   {"run", "submit", "configs/example-fake.yaml", "--yes"},
		"export":   {"data", "export", ds, "--format", "openai-chat"},
		"status":   {"run", "status", runID},
		"eval":     {"eval", "run", runID, "--fake", "--yes"},
		"registry": {"registry", "show", runID},
		"lineage":  {"registry", "lineage", runID},
		"register": {"registry", "add", runID},
	} {
		out, err := ftOut(t, append(acme, args...)...)
		if err == nil || !strings.Contains(err.Error(), `made in project "order-management"`) || !strings.Contains(err.Error(), `project "acme-orders"`) {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
	}

	// Older outputs have no project field and belong to the project they sit in.
	for _, p := range []string{"data/canonical/" + ds + "/manifest.json", "runs/" + runID + "/manifest.json"} {
		stripProject(t, filepath.Join(dst, p))
	}
	if out, err := ftOut(t, append(acme, "run", "status", runID)...); err != nil {
		t.Fatalf("old run manifest refused: %v\n%s", err, out)
	}
	if out, err := ftOut(t, append(acme, "data", "validate", ds)...); err != nil {
		t.Fatalf("old dataset manifest refused: %v\n%s", err, out)
	}
}

func datasetsIn(t *testing.T, dir string) (string, error) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, "data", "canonical"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("datasets: %v %v", entries, err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "data", "canonical", entries[0].Name(), "manifest.json"))
	if !strings.Contains(string(b), `"project": "order-management"`) {
		t.Fatalf("dataset manifest has no project:\n%s", b)
	}
	return entries[0].Name(), nil
}

func stripProject(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, l := range strings.Split(string(b), "\n") {
		if !strings.Contains(l, `"project":`) {
			lines = append(lines, l)
		}
	}
	os.Chmod(path, 0o644)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestExplicitMoveRecordsSourceProject: records exported from order-management and
// imported into acme-orders name order-management as their source project.
func TestExplicitMoveRecordsSourceProject(t *testing.T) {
	root := newScratchWorkspace(t)
	t.Setenv("FT_REVIEWER", "alice")
	ft(t, "project", "new", "order-management", "--template", "order-management")
	ft(t, "project", "new", "acme-orders", "--template", "order-management")
	ft(t, "--project", "order-management", "source", "import", "data/examples/sessions/openai-sessions.jsonl", "--format", "openai-tools",
		"--tools", "data/examples/sessions/curation-tools.json", "--harness", "curation-mcp")
	ft(t, "--project", "order-management", "source", "import", "data/examples/faq.csv", "--user-field", "question", "--assistant-field", "answer", "--category-field", "topic")
	out := ft(t, "--project", "order-management", "data", "records", "export", "--state", "draft", "--out", filepath.Join(root, "move.jsonl"))
	if !strings.Contains(out, "records from project order-management written to") {
		t.Fatalf("%s", out)
	}
	out = ft(t, "--project", "acme-orders", "source", "import", filepath.Join(root, "move.jsonl"), "--format", "ft-records")
	if !strings.Contains(out, "records imported, 0 rows skipped") || !strings.Contains(out, "tool sets: ts_") {
		t.Fatalf("%s", out)
	}
	s, err := curation.OpenProject(filepath.Join(root, "projects", "acme-orders", "data", "curation.db"), "acme-orders")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	recs, _ := s.List(context.Background(), curation.Filter{})
	if len(recs) == 0 {
		t.Fatal("nothing imported")
	}
	sessions := 0
	for _, r := range recs {
		if r.Provenance.SourceProject != "order-management" || r.Provenance.SourceRecord == "" || r.State != curation.StateDraft {
			t.Fatalf("provenance %+v state %s", r.Provenance, r.State)
		}
		if r.ToolSet != "" {
			sessions++
		}
	}
	if sessions == 0 {
		t.Fatal("sessions lost their tool sets")
	}
	// Importing a project's own export is refused per line.
	out = ft(t, "--project", "order-management", "source", "import", filepath.Join(root, "move.jsonl"), "--format", "ft-records")
	if !strings.Contains(out, "0 records imported") || !strings.Contains(out, "already in project order-management") {
		t.Fatalf("%s", out)
	}
}

// TestReviewerFromAnotherProjectCLI: bob is listed only in order-management and cannot
// approve in sales; an empty list lets anyone review.
func TestReviewerFromAnotherProjectCLI(t *testing.T) {
	root := newScratchWorkspace(t)
	ft(t, "project", "new", "order-management", "--template", "order-management")
	ft(t, "project", "new", "sales", "--template", "sales-extractor")
	setReviewers := func(p, list string) {
		path := filepath.Join(root, "projects", p, "ft.yaml")
		b, _ := os.ReadFile(path)
		os.WriteFile(path, []byte(strings.Replace(string(b), "reviewers: []", "reviewers: ["+list+"]", 1)), 0o644)
	}
	setReviewers("order-management", "bob, felix")
	setReviewers("sales", "felix")
	queued := func(p string) string {
		t.Helper()
		s, err := curation.OpenProject(filepath.Join(root, "projects", p, "data", "curation.db"), p)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		sys := curation.Author{Name: "importer", Kind: curation.System}
		r, _ := s.CreateRecord(context.Background(), sys, curation.NewRecord{Messages: []curation.Message{{Role: "user", Content: "去年签了吗"}, {Role: "assistant", Content: "签了"}}, Provenance: curation.Provenance{Origin: curation.OriginManual}})
		s.SetState(context.Background(), sys, r.ID, curation.StateNeedsReview, "checked")
		return r.ID
	}
	salesRec, omRec := queued("sales"), queued("order-management")
	t.Setenv("FT_REVIEWER", "bob")
	_, err := ftOut(t, "--project", "sales", "review", "approve", salesRec)
	if !errors.Is(err, curation.ErrNotReviewer) || !strings.Contains(err.Error(), "project sales") || !strings.Contains(err.Error(), "reviewers: felix") {
		t.Fatalf("got %v", err)
	}
	ft(t, "--project", "order-management", "review", "approve", omRec)
	// Reading is allowed.
	ft(t, "--project", "sales", "quality", "report")
	// With no list, anyone reviews.
	b, _ := os.ReadFile(filepath.Join(root, "projects", "sales", "ft.yaml"))
	os.WriteFile(filepath.Join(root, "projects", "sales", "ft.yaml"), []byte(strings.Replace(string(b), "reviewers: [felix]", "reviewers: []", 1)), 0o644)
	ft(t, "--project", "sales", "review", "approve", salesRec)
}

// TestReviewServeProjects: at the workspace root `ft review serve` serves every project with
// a home page; --project serves one.
func TestReviewServeProjects(t *testing.T) {
	newScratchWorkspace(t)
	t.Setenv("FT_REVIEWER", "felix")
	ft(t, "project", "new", "order-management", "--template", "order-management")
	ft(t, "project", "new", "sales", "--template", "sales-extractor")
	var got []string
	old := serveReview
	serveReview = func(ln net.Listener, h http.Handler) error {
		ln.Close()
		h = asLocalPage(h, ln.Addr())
		for _, p := range []string{"/?all=1", "/p/sales/queue", "/p/order-management/queue", "/p/sales/datasets", "/p/order-management/report"} {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
			got = append(got, fmt.Sprintf("%s %d", p, rec.Code))
		}
		return nil
	}
	defer func() { serveReview = old }()
	out := ft(t, "review", "serve", "--addr", "127.0.0.1:0", "--no-agent")
	if !strings.Contains(out, "order-management  http://") || !strings.Contains(out, "sales  http://") {
		t.Fatalf("%s", out)
	}
	if strings.Join(got, ",") != "/?all=1 200,/p/sales/queue 200,/p/order-management/queue 200,/p/sales/datasets 200,/p/order-management/report 200" {
		t.Fatalf("%v", got)
	}
	got = nil
	out = ft(t, "--project", "sales", "review", "serve", "--addr", "127.0.0.1:0", "--no-agent")
	if strings.Contains(out, "order-management") || !strings.Contains(out, "/p/sales/") {
		t.Fatalf("%s", out)
	}
	if got[2] != "/p/order-management/queue 404" || got[1] != "/p/sales/queue 200" {
		t.Fatalf("%v", got)
	}
}

// TestMCPNeedsOneProject: with two projects and none selected the MCP server refuses to
// start, listing the projects.
func TestMCPNeedsOneProject(t *testing.T) {
	newScratchWorkspace(t)
	ft(t, "project", "new", "order-management", "--template", "order-management")
	ft(t, "project", "new", "sales", "--template", "sales-extractor")
	_, err := ftOut(t, "agent", "mcp", "--as", "claude-code")
	if !errors.Is(err, workspace.ErrAmbiguous) || !strings.Contains(err.Error(), "order-management, sales") {
		t.Fatalf("got %v", err)
	}
}

// TestMigrationKeepsLineage populates a single-project layout (import, review, build, train,
// evaluate, register), migrates it to projects/order-management, and checks the lineage is
// the same and a backup exists. Migration refuses while the store is open elsewhere.
func TestMigrationKeepsLineage(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	root := filepath.Join(base, "ws")
	if err := templates.CopyTo("order-management", root); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	t.Setenv("FT_PROJECT", "")
	t.Setenv("FT_REVIEWER", "alice")
	t.Setenv("FT_FAKE_PROVIDER_DIR", filepath.Join(base, "fake-provider"))
	ft(t, "source", "import", "data/examples/faq.csv", "--user-field", "question", "--assistant-field", "answer", "--category-field", "topic")
	ft(t, "source", "generate", "seeds", "--seed-file", "data/examples/seeds.jsonl", "--category", "returns", "-n", "20", "--fake", "--yes")
	ft(t, "quality", "run", "--fake", "--yes")
	ft(t, append([]string{"review", "approve"}, ids(t, curation.StateNeedsReview)...)...)
	ft(t, "data", "build", "--train", "0.6", "--val", "0.1", "--test", "0.3") // 25 records: keep the test split from coming out empty
	ft(t, "run", "submit", "configs/example-fake.yaml", "--yes")
	runID := strings.Fields(ft(t, "run", "list"))[0]
	ft(t, "run", "status", runID, "--watch", "--interval", "1ms")
	ft(t, "eval", "run", runID, "--fake", "--yes")
	before := ft(t, "registry", "lineage", runID, "--full")

	held, err := curation.Open("data/curation.db")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ftOut(t, "project", "migrate", "order-management"); err == nil || !strings.Contains(err.Error(), "open in another process") {
		t.Fatalf("migrated while the store was open: %v", err)
	}
	held.Close()
	if _, err := os.Stat("projects"); err == nil {
		t.Fatal("refused migration left projects/ behind")
	}

	out := ft(t, "project", "migrate", "order-management")
	if !strings.Contains(out, "lineage unchanged") || !strings.Contains(out, "1 dataset versions verified") {
		t.Fatalf("%s", out)
	}
	for _, p := range []string{"data", "configs", "runs", "registry", "ft.yaml"} {
		if _, err := os.Stat(filepath.Join(root, p)); err == nil {
			t.Fatalf("%s still at the root", p)
		}
	}
	backups, _ := filepath.Glob(filepath.Join(root, "backups", "pre-project-*", "data", "curation.db"))
	if len(backups) != 1 {
		t.Fatalf("backup: %v", backups)
	}
	after := ft(t, "--project", "order-management", "registry", "lineage", runID, "--full")
	if before != after {
		t.Fatalf("lineage changed:\nbefore %s\nafter %s", before, after)
	}
	if !strings.Contains(after, `"approved_by": "alice"`) {
		t.Fatalf("%s", after)
	}
	// The store is now marked, and the project works from the root.
	if out := ft(t, "project", "list"); !strings.HasPrefix(out, "order-management") || !strings.Contains(out, "datasets 1 · runs 1") {
		t.Fatalf("%s", out)
	}
	if _, err := ftOut(t, "project", "migrate", "order-management"); err == nil {
		t.Fatal("second migration accepted")
	}
}

// TestDocumentedProjectCommands runs the project commands as docs/projects.md shows them,
// and the README quick start's project steps.
func TestDocumentedProjectCommands(t *testing.T) {
	repo, _ := filepath.Abs("../..")
	block := docBlock(t, filepath.Join(repo, "docs", "projects.md"), "<!-- project-commands -->")
	root := newScratchWorkspace(t)
	var outs []string
	for _, line := range block {
		outs = append(outs, ft(t, line[1:]...))
	}
	if !strings.Contains(outs[0], "created project order-management") || !strings.Contains(outs[1], "created project sales from template sales-extractor") ||
		!strings.Contains(outs[2], "order-management     needs_review 0") || !strings.Contains(outs[3], "project:   sales") {
		t.Fatalf("%s", strings.Join(outs, "\n---\n"))
	}
	// The documented ambiguity error.
	doc, _ := os.ReadFile(filepath.Join(repo, "docs", "projects.md"))
	_, err := ftOut(t, "data", "build")
	if err == nil || !strings.Contains(string(doc), "error: "+err.Error()) {
		t.Fatalf("docs don't show the actual error %q", err)
	}

	// README quick start: create the project, cd into it, run the pipeline's first steps.
	t.Setenv("FT_REVIEWER", "alice")
	os.RemoveAll(filepath.Join(root, "projects", "order-management"))
	for _, line := range docBlock(t, filepath.Join(repo, "README.md"), "<!-- quick-start -->") {
		switch {
		case line[0] == "go" || line[0] == "export":
		case line[0] == "cd":
			t.Chdir(filepath.Join(root, line[1]))
		case strings.Contains(line[0], "bin/ft"):
			if len(line) > 2 && (line[1] == "review" || strings.Contains(strings.Join(line, " "), "<run-id>") || line[1] == "run" || line[1] == "data") {
				continue // serve blocks; the rest is covered by TestEndToEnd
			}
			ft(t, line[1:]...)
		default:
			t.Fatalf("unexpected line %q", line)
		}
	}
	if out := ft(t, "quality", "report"); !strings.Contains(out, "needs_review") {
		t.Fatalf("%s", out)
	}
}

// docBlock returns the commands (as fields, comments dropped) in the sh block after marker.
func docBlock(t *testing.T, path, marker string) [][]string {
	t.Helper()
	doc, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, block, ok := strings.Cut(string(doc), marker+"\n```sh\n")
	if !ok {
		t.Fatalf("%s not found in %s", marker, path)
	}
	block, _, _ = strings.Cut(block, "```")
	var out [][]string
	for _, line := range strings.Split(block, "\n") {
		line, _, _ = strings.Cut(line, "#")
		if f := strings.Fields(line); len(f) > 0 {
			out = append(out, f)
		}
	}
	return out
}

// TestDocumentedReviewAndMCPCommands checks docs/review.md's serve output and that the MCP
// registration in docs/agent.md selects the named project.
func TestDocumentedReviewAndMCPCommands(t *testing.T) {
	repo, _ := filepath.Abs("../..")
	newScratchWorkspace(t)
	t.Setenv("FT_REVIEWER", "alice")
	ft(t, "project", "new", "order-management", "--template", "order-management")
	ft(t, "project", "new", "sales", "--template", "sales-extractor")

	cmdLine := docBlock(t, filepath.Join(repo, "docs", "review.md"), "<!-- review-serve -->")[0]
	doc, _ := os.ReadFile(filepath.Join(repo, "docs", "review.md"))
	old := serveReview
	serveReview = func(ln net.Listener, h http.Handler) error { ln.Close(); return nil }
	oldListen := listenReview
	listenReview = func(network, addr string) (net.Listener, error) {
		ln, err := net.Listen(network, "127.0.0.1:0")
		return addrListener{ln, addr}, err
	}
	defer func() { serveReview, listenReview = old, oldListen }()
	out := ft(t, append(cmdLine[1:], "--addr", "127.0.0.1:8377", "--no-agent")...)
	if !strings.Contains(string(doc), "```\n"+out+"```") {
		t.Fatalf("docs/review.md doesn't show the serve output:\n%s", out)
	}

	line := docBlock(t, filepath.Join(repo, "docs", "agent.md"), "<!-- mcp-register -->")[1]
	i := 0
	for i < len(line) && line[i] != "--" {
		i++
	}
	args := line[i+2:] // after `-- "$PWD/bin/ft"`
	defer keepCwd(t)()
	root := newRootCmd()
	c, rest, err := root.Find(args)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.ParseFlags(rest); err != nil {
		t.Fatal(err)
	}
	if err := selectProject(c); err != nil || project.Name != "order-management" || c.Name() != "mcp" {
		t.Fatalf("%s %+v %v", c.Name(), project, err)
	}
}

// addrListener reports a fixed address (the documented one) while listening elsewhere.
type addrListener struct {
	net.Listener
	addr string
}

func (l addrListener) Addr() net.Addr { return fakeAddr(l.addr) }

type fakeAddr string

func (a fakeAddr) Network() string { return "tcp" }
func (a fakeAddr) String() string  { return string(a) }

// TestReviewServeRunsJobs: `ft review serve` runs a project's queued jobs with the project's
// own settings, as the CLI command would.
func TestReviewServeRunsJobs(t *testing.T) {
	root := newScratchWorkspace(t)
	t.Setenv("FT_REVIEWER", "felix")
	ft(t, "project", "new", "sales", "--template", "sales-extractor")
	ft(t, "--project", "sales", "sales", "world", "--pack", "c74111", "--seed", "1")
	st, err := curation.OpenProject(filepath.Join(root, "projects", "sales", "data", "curation.db"), "sales")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	in := json.RawMessage(`{"world":"train-c74111-1","n":4,"fake":true}`)
	j, err := st.CreateJob(context.Background(), "source.generate.extraction", jobs.LockFor("source.generate.extraction", in), in, map[string]any{}, curation.Author{Name: "felix", Kind: curation.Human})
	if err != nil {
		t.Fatal(err)
	}
	old := serveReview
	serveReview = func(ln net.Listener, h http.Handler) error {
		ln.Close()
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if got, _ := st.Job(context.Background(), j.ID); got.State != curation.JobQueued && got.State != curation.JobRunning {
				return nil
			}
		}
		return errors.New("the job didn't finish")
	}
	defer func() { serveReview = old }()
	ft(t, "review", "serve", "--addr", "127.0.0.1:0", "--no-agent")
	got, _ := st.Job(context.Background(), j.ID)
	if got.State != curation.JobSucceeded || got.Worker == "" || !strings.HasPrefix(got.Worker, "serve:") || !strings.HasPrefix(got.Progress, "4/4") {
		t.Fatalf("job %s by %q, progress %q, error %q, log %q", got.State, got.Worker, got.Progress, got.Error, got.Log)
	}
	drafts, _ := st.List(context.Background(), curation.Filter{States: []curation.State{curation.StateDraft}})
	if len(drafts) != 4 {
		t.Fatalf("%d drafts", len(drafts))
	}
}
