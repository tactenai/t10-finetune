package tunemodule

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"t10-finetune/internal/providers"
)

// TestScreenshots draws the operator pages docs/t10-module.md shows, from a fake run, with
// headless Chrome. It runs only when SCREENSHOTS names the folder to write them to (and
// TEST_DATABASE_URL is set):
//
//	SCREENSHOTS=$PWD/docs/images go test ./internal/tunemodule -run TestScreenshots -count=1
func TestScreenshots(t *testing.T) {
	out := os.Getenv("SCREENSHOTS")
	if out == "" {
		t.Skip("SCREENSHOTS not set")
	}
	chrome := os.Getenv("CHROME")
	if chrome == "" {
		chrome = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
	}
	f := newWorkerFixture(t, nil)
	run := f.evaluatedRun()
	f.putRun(run, "run-failed1", providers.StatusFailed, "training data rejected: 3 examples exceed the model's context")
	as := func(token string) http.Handler {
		h := f.handler()
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set("Authorization", "Bearer "+token)
			h.ServeHTTP(w, r)
		})
	}
	srv := httptest.NewServer(as(asOperator))
	defer srv.Close()
	shots := map[string]string{
		"module-jobs.png":        salesPages + "/jobs",
		"module-fine-tune.png":   salesPages + "/start/run.submit",
		"module-run.png":         salesPages + "/runs/" + run,
		"module-run-failed.png":  salesPages + "/runs/run-failed1",
		"module-evaluation.png":  salesPages + "/evaluations/" + run,
		"module-examples.png":    salesPages + "/evaluations/" + run + "/examples",
		"module-model.png":       salesPages + "/models/" + run,
		"module-evaluations.png": "/t/ten_acme/evaluations",
	}
	profile := t.TempDir()
	for name, path := range shots {
		cmd := exec.Command(chrome, "--headless=new", "--disable-gpu", "--hide-scrollbars", "--user-data-dir="+profile,
			"--window-size=1280,1100", "--screenshot="+filepath.Join(out, name), srv.URL+path)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, b)
		}
	}
}
