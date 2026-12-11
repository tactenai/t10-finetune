// Package templates holds the files `ft project new` copies into a new project.
package templates

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

//go:embed all:blank all:order-management all:sales-extractor
var files embed.FS

// Names lists the bundled templates.
func Names() []string {
	entries, _ := fs.ReadDir(files, ".")
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// FS returns one template's files.
func FS(name string) (fs.FS, error) {
	if _, err := fs.Stat(files, name+"/ft.yaml"); err != nil {
		return nil, fmt.Errorf("unknown template %q (templates: %v)", name, Names())
	}
	return fs.Sub(files, name)
}

// CopyTo writes template name into dir, which must not exist yet.
func CopyTo(name, dir string) error {
	src, err := FS(name)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("%s already exists", dir)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return fs.WalkDir(src, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := filepath.Join(dir, filepath.FromSlash(p))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := fs.ReadFile(src, p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
}
