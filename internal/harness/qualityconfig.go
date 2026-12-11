package harness

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"t10-finetune/internal/quality"
)

// LoadQualityConfig reads a project's quality settings (configs/quality.yaml). With dir set,
// every path in them is made absolute against dir, the project's folder, so they can be used
// from anywhere (several projects served at once, or the t10 module's volume). Glob task and
// eval sets are expanded, and a sales project's label checks are attached. A missing file gives
// the defaults.
func LoadQualityConfig(dir, path string) (quality.Config, error) {
	path = InDir(dir, path)
	var c quality.Config
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return c, err
	}
	if err == nil {
		dec := yaml.NewDecoder(strings.NewReader(string(data)))
		dec.KnownFields(true)
		if err := dec.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
			return c, fmt.Errorf("%s: %w", path, err)
		}
	}
	c.Defaults()
	if dir != "" {
		c = AbsQuality(dir, c)
	}
	c.ExpandGlobs()
	AttachSalesChecks(&c)
	return c, nil
}

// InDir joins a relative path to dir; absolute and empty paths stay as they are.
func InDir(dir, p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(dir, p)
}

// AbsQuality makes a quality config's file paths absolute against the project directory.
func AbsQuality(dir string, qc quality.Config) quality.Config {
	abs := func(ps []string) []string {
		out := make([]string, len(ps))
		for i, p := range ps {
			out[i] = InDir(dir, p)
		}
		return out
	}
	qc.EvalSets, qc.HeldOutTasks, qc.TaskSets = abs(qc.EvalSets), abs(qc.HeldOutTasks), abs(qc.TaskSets)
	qc.Sandboxes = InDir(dir, qc.Sandboxes)
	qc.Extraction.Packs, qc.Extraction.Worlds, qc.Extraction.Gold = InDir(dir, qc.Extraction.Packs), InDir(dir, qc.Extraction.Worlds), InDir(dir, qc.Extraction.Gold)
	return qc
}
