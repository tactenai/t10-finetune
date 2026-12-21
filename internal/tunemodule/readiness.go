package tunemodule

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"t10-finetune/internal/providers"
)

// Which training providers can be used is known only to the worker: the keys are in its
// environment, not the service's. It records, for each provider, the names of the settings that
// aren't set, never a value, in a file at the artifact volume's root. (A tenant's folder can't
// have this name: they don't start with a dot.)
const readinessFile = ".providers.json"

func writeReadiness(root string) error {
	m := map[string][]string{}
	for _, n := range providers.Names() {
		m[n] = append([]string{}, providers.Missing(n)...)
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(root, readinessFile+".tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(root, readinessFile))
}

// providerMissing are the settings a provider lacks, as the worker last recorded; known is
// false when no worker has.
func (sc jobScope) providerMissing(name string) (missing []string, known bool) {
	root := filepath.Dir(filepath.Dir(sc.Dir)) // <root>/<tenant>/<project>
	b, err := os.ReadFile(filepath.Join(root, readinessFile))
	if err != nil {
		return nil, false
	}
	var m map[string][]string
	if json.Unmarshal(b, &m) != nil {
		return nil, false
	}
	missing, known = m[name]
	return missing, known
}

// providerReady refuses a run on a provider that can't be used. When that isn't known, the
// worker finds out.
func (sc jobScope) providerReady(name string) error {
	if missing, _ := sc.providerMissing(name); len(missing) > 0 {
		return fmt.Errorf("%w: %s can't be used yet: the worker has no %s; whoever runs this deployment sets it", errInvalidInputs, name, strings.Join(missing, " or "))
	}
	return nil
}
