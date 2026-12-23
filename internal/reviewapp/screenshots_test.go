package reviewapp

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"t10-finetune/internal/eval"
	"t10-finetune/internal/registry"
	"t10-finetune/internal/sales"
)

// TestScreenshots draws the project pages docs/review.md shows, from fake data, with headless
// Chrome. It runs only when SCREENSHOTS names the folder to write them to:
//
//	SCREENSHOTS=$PWD/docs/images go test ./internal/reviewapp -run TestScreenshots -count=1
func TestScreenshots(t *testing.T) {
	out := os.Getenv("SCREENSHOTS")
	if out == "" {
		t.Skip("SCREENSHOTS not set")
	}
	chrome := os.Getenv("CHROME")
	if chrome == "" {
		chrome = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
	}
	f, dir := local(t)
	m := rejectedExtractor(t, dir)
	registered(t, f, dir, m, false)
	// The registry record keeps the extraction summary and the gate's reasons.
	res, _ := eval.LoadResults(filepath.Join(dir, "runs", m.RunID, "eval"))
	rec, _ := registry.FromRun(filepath.Join(dir, "runs"), m.RunID)
	rec.Extraction = registry.SummarizeExtraction(res.Extraction)
	registry.Save(filepath.Join(dir, "registry"), rec)
	w := salesProject(t, f, dir)
	asOf := w.Start.In(sales.CST).AddDate(0, 0, 21).Format("2006-01-02")
	shots := map[string]string{
		"review-run.png":     "/runs/" + m.RunID,
		"review-lineage.png": "/registry/" + m.RunID,
		"review-world.png":   "/sales/worlds/" + w.ID + "?as_of=" + asOf,
		"review-sales.png":   "/sales",
	}
	profile := t.TempDir()
	for name, path := range shots {
		cmd := exec.Command(chrome, "--headless=new", "--disable-gpu", "--hide-scrollbars", "--user-data-dir="+profile,
			"--window-size=1280,1100", "--virtual-time-budget=2000", "--screenshot="+filepath.Join(out, name), f.ts.URL+path)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, b)
		}
	}
	_ = time.Second
}
