package river

import (
	"os/exec"
	"path/filepath"
	"runtime"
)

// MockedForTest returns a provider whose worker uses the mocked river_client in testdata,
// for tests in other packages. It skips the test when python3 is not available.
func MockedForTest(t interface {
	Helper()
	Skip(...any)
	TempDir() string
}, extraEnv ...string) *Provider {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	_, file, _, _ := runtime.Caller(0)
	mock := filepath.Join(filepath.Dir(file), "testdata", "mock")
	env := append([]string{"PYTHONPATH=" + mock, "RIVER_API_KEY=rv_test", "MOCK_RIVER_LOG=" + filepath.Join(t.TempDir(), "calls.jsonl")}, extraEnv...)
	return &Provider{Dir: t.TempDir(), Python: []string{"python3"}, Env: env}
}
