// Package workspace finds the fine-tune projects in a t10 workspace and selects the one a
// command works on.
//
// A workspace is a directory holding ft-workspace.yaml and projects/<name>/, each project a
// directory with its own ft.yaml, configs, data, datasets, runs and registry. A directory
// with no workspace above it is the older single-project ("root") layout.
package workspace

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Marker is the file that marks a workspace root.
const Marker = "ft-workspace.yaml"

// ProjectsDir is the directory under the workspace root that holds projects.
const ProjectsDir = "projects"

// Project is the selected project. Name is empty for the root layout.
type Project struct {
	Name string
	Dir  string // absolute project directory (the root layout's directory for unnamed)
	Root string // absolute workspace root; empty for the root layout
}

// Legacy reports whether this is the older single-project layout.
func (p Project) Legacy() bool { return p.Name == "" }

// Label is the project's name for messages.
func (p Project) Label() string {
	if p.Name == "" {
		return "(root layout)"
	}
	return p.Name
}

var nameRE = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

// ValidName reports whether name is lower-case kebab-case.
func ValidName(name string) error {
	if !nameRE.MatchString(name) || len(name) > 64 {
		return fmt.Errorf("project name %q must be lower-case kebab-case (for example sales or order-management)", name)
	}
	return nil
}

// FindRoot walks up from dir to the nearest directory holding ft-workspace.yaml. It returns
// "" when there is none.
func FindRoot(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, Marker)); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", nil
		}
		dir = parent
	}
}

// List returns the project names in a workspace, sorted.
func List(root string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, ProjectsDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() || ValidName(e.Name()) != nil {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, ProjectsDir, e.Name(), "ft.yaml")); err == nil {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// ErrAmbiguous is returned when a workspace has several projects and none was chosen.
var ErrAmbiguous = errors.New("several projects and none selected")

// ErrNoProject is returned when the named project does not exist.
var ErrNoProject = errors.New("no such project")

// Resolve picks the project for a command run in cwd: flag, else env (FT_PROJECT), else the
// project directory containing cwd, else the only project. Outside any workspace it returns
// the root layout (unnamed project at cwd).
func Resolve(cwd, flag, env string) (Project, error) {
	cwd, err := filepath.Abs(cwd)
	if err != nil {
		return Project{}, err
	}
	root, err := FindRoot(cwd)
	if err != nil {
		return Project{}, err
	}
	name := flag
	if name == "" {
		name = env
	}
	if root == "" {
		if name != "" {
			return Project{}, fmt.Errorf("project %q: no workspace here (no %s in %s or above); create one with `ft project new %s`", name, Marker, cwd, name)
		}
		return Project{Dir: cwd}, nil
	}
	names, err := List(root)
	if err != nil {
		return Project{}, err
	}
	if name == "" {
		if rel, err := filepath.Rel(filepath.Join(root, ProjectsDir), cwd); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			name = strings.Split(rel, string(filepath.Separator))[0]
		}
	}
	if name == "" {
		switch len(names) {
		case 0:
			if hasRootLayout(root) {
				return Project{Dir: root, Root: root}, nil
			}
			return Project{}, fmt.Errorf("%w: the workspace at %s has no projects yet; create one with `ft project new NAME --template blank|order-management|sales-extractor`", ErrNoProject, root)
		case 1:
			name = names[0]
		default:
			return Project{}, &AmbiguousError{Root: root, Names: names}
		}
	}
	for _, n := range names {
		if n == name {
			return Project{Name: n, Dir: filepath.Join(root, ProjectsDir, n), Root: root}, nil
		}
	}
	return Project{}, fmt.Errorf("%w %q in %s (projects: %s)", ErrNoProject, name, root, strings.Join(orNone(names), ", "))
}

// AmbiguousError lists the projects to choose from.
type AmbiguousError struct {
	Root  string
	Names []string
}

func (e *AmbiguousError) Error() string {
	return fmt.Sprintf("%s: this workspace has projects %s; choose one with --project NAME, FT_PROJECT=NAME, or run from inside projects/NAME",
		ErrAmbiguous, strings.Join(e.Names, ", "))
}

func (e *AmbiguousError) Unwrap() error { return ErrAmbiguous }

func orNone(s []string) []string {
	if len(s) == 0 {
		return []string{"none"}
	}
	return s
}

// hasRootLayout reports whether dir holds single-project files not yet migrated.
func hasRootLayout(dir string) bool {
	for _, p := range []string{"ft.yaml", filepath.Join("data", "curation.db")} {
		if _, err := os.Stat(filepath.Join(dir, p)); err == nil {
			return true
		}
	}
	return false
}

// HasRootLayout reports whether dir holds a root-level store or ft.yaml that is not in a
// project (a workspace waiting for `ft project migrate`).
func HasRootLayout(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "data", "curation.db"))
	return err == nil
}

// Rel returns path relative to the workspace root for messages, or path unchanged.
func (p Project) Rel(path string) string {
	base := p.Root
	if base == "" {
		base = p.Dir
	}
	abs := path
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(p.Dir, path)
	}
	if r, err := filepath.Rel(base, abs); err == nil && !strings.HasPrefix(r, "..") {
		return r
	}
	return path
}

// ErrOtherProject is returned when a dataset, run or registry entry belongs to another project.
var ErrOtherProject = errors.New("belongs to another project")

// CheckProject refuses an item (a dataset version, run or registry entry) recorded under
// another project. Items without a project (made before projects existed) belong to the
// project they sit in, and the root layout checks nothing.
func CheckProject(what, id, got, want string) error {
	if got == "" || want == "" || got == want {
		return nil
	}
	return fmt.Errorf("%s %s %w: it was made in project %q, and this is project %q", what, id, ErrOtherProject, got, want)
}
