package fake

import (
	"os"
	"path/filepath"
	"testing"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/providers"
	"t10-finetune/internal/providers/providertest"
)

func TestContract(t *testing.T) {
	providertest.Run(t, func(t *testing.T) providers.Provider { return New(t.TempDir()) }, providertest.Options{})
}

func TestRegisteredAndNoNetworkNeeded(t *testing.T) {
	t.Setenv("FT_FAKE_PROVIDER_DIR", t.TempDir())
	p, err := providers.New(Name)
	if err != nil || p.Name() != "fake" {
		t.Fatalf("%v %v", p, err)
	}
}

// In the module the fake provider keeps its jobs in the project's folder on the artifact
// volume, and writes nowhere else (the working directory and HOME stay empty).
func TestWritesOnlyUnderArtifactRoot(t *testing.T) {
	root, cwd, home := t.TempDir(), t.TempDir(), t.TempDir()
	t.Chdir(cwd)
	t.Setenv("HOME", home)
	t.Setenv("FT_FAKE_PROVIDER_DIR", "")
	vol := artifacts.Volume{Root: root}
	providertest.Run(t, func(t *testing.T) providers.Provider {
		p, err := providers.NewWith(Name, providers.Options{Dir: func(k artifacts.Kind) (string, error) { return vol.Dir("ten_a", "sales", k) }})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}, providertest.Options{})
	for _, d := range []string{cwd, home} {
		if es, _ := os.ReadDir(d); len(es) != 0 {
			t.Fatalf("wrote outside the artifact root, in %s: %v", d, es[0].Name())
		}
	}
	if es, _ := os.ReadDir(filepath.Join(root, "ten_a", "sales", "data", "fake-provider")); len(es) == 0 {
		t.Fatal("no jobs under the project's folder")
	}
}
