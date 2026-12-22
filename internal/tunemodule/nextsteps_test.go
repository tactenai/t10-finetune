package tunemodule

import (
	"html"
	"strings"
	"testing"
)

func TestEmptyListsSayWhatToDoNext(t *testing.T) {
	f := newWorkerFixture(t, nil)
	get := func(path, token string) string {
		t.Helper()
		_, body := call(t, f.handler(), "GET", path, token, "")
		return body
	}
	// sales has 12 approved records and no dataset: every list suggests adding data, and still
	// offers the build.
	for _, list := range []string{"/t/ten_acme/datasets", "/t/ten_acme/runs", "/t/ten_acme/evaluations", "/t/ten_acme/models"} {
		if p := html.UnescapeString(get(list, asOperator)); !strings.Contains(p, "12 approved records would give about 1 test examples") || !strings.Contains(p, `href="`+salesPages+`/uploads"`) || !strings.Contains(p, `href="`+salesPages+`/start/dataset.build">Build anyway`) {
			t.Errorf("%s doesn't point at the build", list)
		}
		if strings.Contains(get(list, asReviewer), "/start/dataset.build") {
			t.Errorf("%s offers a reviewer the build", list)
		}
	}
	// With a dataset, Datasets lists it, and the others point at fine-tuning on it.
	f.start("dataset.build", map[string]any{"seed": 1})
	f.runOne()
	if p := get("/t/ten_acme/datasets", asOperator); strings.Contains(p, "Next steps") {
		t.Error("Datasets has a dataset and still shows next steps")
	}
	if p := get("/t/ten_acme/models", asOperator); !strings.Contains(p, "is ready to fine-tune on.") || !strings.Contains(p, salesPages+"/start/run.submit?dataset=") {
		t.Error("Models doesn't point at fine-tuning")
	}
	// With a finished run, Evaluations points at evaluating it, and Models lists its model.
	run := f.finishedRun()
	if p := get("/t/ten_acme/evaluations", asOperator); !strings.Contains(p, salesPages+"/start/evaluation.run?run_id="+run) {
		t.Error("Evaluations doesn't point at evaluating the run")
	}
	if p := get("/t/ten_acme/models", asOperator); strings.Contains(p, "Next steps") || !strings.Contains(p, run) {
		t.Error("Models doesn't list the run's model")
	}
}

func TestPagesUseTheFullWidth(t *testing.T) {
	f := newWorkerFixture(t, nil)
	for _, path := range []string{"/t/ten_acme/projects", "/t/ten_acme/datasets", salesPages + "/jobs"} {
		if _, body := call(t, f.handler(), "GET", path, asOperator, ""); !strings.Contains(body, "main.page > * { max-width: none; }") {
			t.Errorf("%s keeps the narrow column", path)
		}
	}
}
