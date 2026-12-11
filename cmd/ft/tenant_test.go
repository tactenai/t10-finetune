package main

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/tunemodule"
)

// A local project, with records, review history, an accepted agent edit and a dataset
// version, moves into an empty project of a running module, which then has the same.
func TestTenantImport(t *testing.T) {
	work := scratchProject(t, "order-management")
	t.Setenv("FT_REVIEWER", "alice")
	ft(t, "source", "import", "data/examples/faq.csv", "--user-field", "question", "--assistant-field", "answer", "--category-field", "topic")
	ft(t, "quality", "run", "--fake", "--yes")
	queue := ids(t, curation.StateNeedsReview)
	ft(t, "agent", "propose", queue[0], "add a short polite closing", "--fake")
	ft(t, append([]string{"review", "approve"}, queue[1:]...)...)
	ft(t, "data", "build", "--train", "1", "--val", "0", "--test", "0")

	root, _ := curation.OpenTestPostgres(t)
	if err := tunemodule.Migrate(t.Context(), root); err != nil {
		t.Fatal(err)
	}
	admin := module.Caller{TenantID: "ten_acme", UserID: "usr_admin", TenantAdmin: true, Permissions: []string{}}
	vol := artifacts.Volume{Root: filepath.Join(work, "volume")}
	srv := httptest.NewServer(tunemodule.New(root, vol, module.Fake{Caller: admin}, "").Handler())
	defer srv.Close()
	if _, err := root.For(curation.Scope{Tenant: "ten_acme"}).CreateProject(t.Context(), curation.Author{Name: "usr_admin", Kind: curation.Human}, curation.ProjectRow{Name: "support"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FT_TUNE_TOKEN", "person")
	out := ft(t, "tenant", "import", "--url", srv.URL, "--into", "support")
	if !strings.Contains(out, "imported into support") || !strings.Contains(out, "alice") {
		t.Fatalf("import output:\n%s", out)
	}

	local, _ := curation.Open("data/curation.db")
	defer local.Close()
	dst := root.For(curation.Scope{Tenant: "ten_acme", Project: "support"})
	want, _ := local.Counts(context.Background())
	got, _ := dst.Counts(context.Background())
	if want != got {
		t.Fatalf("counts: local %+v, module %+v", want, got)
	}
	lr, _ := local.Revisions(context.Background(), queue[1])
	mr, _ := dst.Revisions(context.Background(), queue[1])
	if len(lr) != len(mr) || lr[len(lr)-1].Messages[1].Content != mr[len(mr)-1].Messages[1].Content {
		t.Fatalf("revisions differ: %d vs %d", len(lr), len(mr))
	}
	chs, _ := dst.StateChanges(context.Background(), queue[1])
	if a := chs[len(chs)-1].Author; a.Name != "alice" || a.Display != "alice (imported)" {
		t.Fatalf("imported author %+v", a)
	}
	ds, _ := dst.Artifacts(context.Background(), curation.ArtifactDataset)
	if len(ds) != 1 {
		t.Fatalf("dataset index: %d", len(ds))
	}
	dir, _ := vol.Dir("ten_acme", "support", artifacts.Datasets)
	mb, err := os.ReadFile(filepath.Join(dir, ds[0].Key, "manifest.json"))
	if err != nil || !strings.Contains(string(mb), `"project": "support"`) {
		t.Fatalf("dataset manifest: %v %s", err, mb)
	}
	// A second import is refused: the project has records now.
	cmd := newRootCmd()
	cmd.SetArgs([]string{"tenant", "import", "--url", srv.URL, "--into", "support"})
	var sink strings.Builder
	cmd.SetOut(&sink)
	cmd.SetErr(&sink)
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "not_empty") {
		t.Fatalf("second import: %v", err)
	}
}
