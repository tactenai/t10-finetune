package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mkProject(t *testing.T, root, name string) string {
	t.Helper()
	dir := filepath.Join(root, ProjectsDir, name)
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ft.yaml"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func newWorkspace(t *testing.T, projects ...string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, Marker), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range projects {
		mkProject(t, root, p)
	}
	return root
}

func TestResolveRules(t *testing.T) {
	root := newWorkspace(t, "order-management", "sales")
	cases := []struct {
		name, cwd, flag, env, want string
	}{
		{"flag wins", root, "sales", "order-management", "sales"},
		{"env", root, "", "sales", "sales"},
		{"enclosing project", filepath.Join(root, "projects", "order-management", "data"), "", "", "order-management"},
		{"flag beats enclosing", filepath.Join(root, "projects", "order-management"), "sales", "", "sales"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, err := Resolve(c.cwd, c.flag, c.env)
			if err != nil {
				t.Fatal(err)
			}
			if p.Name != c.want || p.Dir != filepath.Join(root, "projects", c.want) || p.Root != root {
				t.Fatalf("%+v", p)
			}
		})
	}
}

func TestResolveSingleProject(t *testing.T) {
	root := newWorkspace(t, "sales")
	p, err := Resolve(root, "", "")
	if err != nil || p.Name != "sales" {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestResolveAmbiguous(t *testing.T) {
	root := newWorkspace(t, "order-management", "sales")
	_, err := Resolve(root, "", "")
	if !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("got %v", err)
	}
	for _, want := range []string{"order-management", "sales", "--project", "FT_PROJECT"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q lacks %q", err, want)
		}
	}
}

func TestResolveUnknownAndInvalid(t *testing.T) {
	root := newWorkspace(t, "sales")
	if _, err := Resolve(root, "nope", ""); !errors.Is(err, ErrNoProject) || !strings.Contains(err.Error(), "sales") {
		t.Fatalf("got %v", err)
	}
	for _, bad := range []string{"Sales", "sales_x", "-a", "a-", "a b", ""} {
		if ValidName(bad) == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	for _, good := range []string{"sales", "order-management", "acme-orders2"} {
		if err := ValidName(good); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRootLayout(t *testing.T) {
	dir := t.TempDir()
	p, err := Resolve(dir, "", "")
	if err != nil || !p.Legacy() || p.Dir != dir {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := Resolve(dir, "sales", ""); err == nil {
		t.Fatal("named project outside a workspace accepted")
	}
	// A workspace with no projects but root-level data is still the root layout.
	os.WriteFile(filepath.Join(dir, Marker), nil, 0o644)
	os.WriteFile(filepath.Join(dir, "ft.yaml"), nil, 0o644)
	if p, err := Resolve(dir, "", ""); err != nil || !p.Legacy() {
		t.Fatalf("%+v %v", p, err)
	}
}
