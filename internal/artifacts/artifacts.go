// Package artifacts says where a project's files live: dataset versions, exports, runs, the
// registry, evaluation output, backups and uploaded sources. A local project keeps them in
// its folder, as it always has; the t10 module keeps every tenant's projects under one
// root on its volume, as <root>/<tenant>/<project>/, in the same layout.
package artifacts

import (
	"fmt"
	"path/filepath"
	"regexp"
)

// Kind is one kind of project file, named by its folder in a project.
type Kind string

const (
	Datasets     Kind = "data/canonical"     // frozen dataset versions
	Exports      Kind = "data/exports"       // exported splits
	Backups      Kind = "data/backups"       // store backups
	Sources      Kind = "data/sources"       // uploaded source files
	Tasks        Kind = "data/tasks"         // generated task sets
	FakeProvider Kind = "data/fake-provider" // the fake provider's jobs
	RiverJobs    Kind = "data/river-jobs"    // the River worker's files
	Runs         Kind = "runs"               // run manifests, downloads and eval output
	Registry     Kind = "registry"           // registered models
)

// Kinds are every kind, for listing and checks.
var Kinds = []Kind{Datasets, Exports, Backups, Sources, Tasks, FakeProvider, RiverJobs, Runs, Registry}

// Rel is the kind's path relative to a project folder.
func (k Kind) Rel() string { return filepath.FromSlash(string(k)) }

// Store is where a project's files are.
type Store interface {
	// Dir is the folder for one kind of file in a project.
	Dir(tenant, project string, k Kind) (string, error)
}

// Local is a local workspace: Root is the project's folder (or "." for the folder the
// command runs in), and tenant and project are ignored.
type Local struct{ Root string }

// Dir joins the kind's folder to the project folder.
func (l Local) Dir(_, _ string, k Kind) (string, error) {
	if l.Root == "" || l.Root == "." {
		return k.Rel(), nil
	}
	return filepath.Join(l.Root, k.Rel()), nil
}

// Volume is the module's store: every tenant's projects under Root.
type Volume struct{ Root string }

var safeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// Dir is <root>/<tenant>/<project>/<kind>. Tenant and project must be plain names, so no
// scope can reach outside its own folder.
func (v Volume) Dir(tenant, project string, k Kind) (string, error) {
	if v.Root == "" {
		return "", fmt.Errorf("artifact root not set")
	}
	for _, n := range []string{tenant, project} {
		if !safeName.MatchString(n) || n == "." || n == ".." {
			return "", fmt.Errorf("artifact path: %q isn't a plain name", n)
		}
	}
	return filepath.Join(v.Root, tenant, project, k.Rel()), nil
}

// ProjectDir is the folder holding all of a project's files on the volume.
func (v Volume) ProjectDir(tenant, project string) (string, error) {
	d, err := v.Dir(tenant, project, Runs)
	if err != nil {
		return "", err
	}
	return filepath.Dir(d), nil
}
