package tunemodule

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/xiant10/t10-modkit/httpjson"
	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/catalog"
	"t10-finetune/internal/curation"
)

// maxImport bounds an import's body: the store's bundle and the dataset versions' files.
const maxImport = 2 << 30

// importProject is POST /v1/projects/{project}/import (tune:admin), multipart with "bundle", a
// curation.Bundle of a local project's store, and optionally "datasets", a gzipped tar of its
// data/canonical folder. The project must have no records yet. People's names that aren't
// members of the tenant stay as the authors, marked imported, and are listed in the answer.
func (s *Server) importProject(w http.ResponseWriter, r *http.Request) {
	q, ok := s.project(w, r, NeedAdmin)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxImport)
	if err := r.ParseMultipartForm(64 << 20); err != nil {
		httpjson.Error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	defer r.MultipartForm.RemoveAll()
	var b curation.Bundle
	if err := json.Unmarshal([]byte(r.FormValue("bundle")), &b); err != nil || b.Tables == nil {
		httpjson.Error(w, http.StatusBadRequest, "invalid_request", "bundle: a curation bundle (ft tenant import makes one)")
		return
	}
	unmatched, err := s.markImportedAuthors(r, q.Caller, &b)
	if err != nil {
		httpjson.Error(w, http.StatusServiceUnavailable, "members_unavailable", err.Error())
		return
	}
	// The project's reviewer list holds user IDs; imported decisions keep their names.
	st := s.Root.For(curation.Scope{Tenant: q.Caller.TenantID, Project: q.Project.Name})
	counts, err := st.Import(r.Context(), &b)
	if errors.Is(err, curation.ErrNotEmpty) {
		httpjson.Error(w, http.StatusConflict, "not_empty", err.Error())
		return
	}
	if err != nil {
		storeError(w, err)
		return
	}
	if f, _, err := r.FormFile("datasets"); err == nil {
		defer f.Close()
		n, err := s.untarDatasets(q.Caller.TenantID, q.Project.Name, f)
		if err != nil {
			httpjson.Error(w, http.StatusBadRequest, "invalid_request", "datasets: "+err.Error())
			return
		}
		counts["dataset_files"] = n
		if _, err := (catalog.Index{Store: st, Files: s.Files}).Reindex(r.Context()); err != nil {
			httpjson.Error(w, http.StatusInternalServerError, "internal", "index: "+err.Error())
			return
		}
	}
	module.Reply(w, 200, map[string]any{"project": q.Project.Name, "counts": counts, "unmatched_authors": unmatched})
}

// markImportedAuthors marks the people's names in a bundle that aren't the tenant's members'
// user IDs: they stay the authors, shown as imported. It returns those names.
func (s *Server) markImportedAuthors(r *http.Request, c module.Caller, b *curation.Bundle) ([]string, error) {
	people, err := s.people(r.Context(), c.TenantID)
	if err != nil {
		return nil, err
	}
	member := map[string]bool{}
	for _, m := range people {
		member[m.UserID] = true
	}
	seen := map[string]bool{}
	for _, t := range []string{"revisions", "state_changes", "proposals"} {
		for _, row := range b.Tables[t] {
			name, _ := row["author"].(string)
			if kind, _ := row["author_kind"].(string); kind != string(curation.Human) || name == "" || member[name] {
				continue
			}
			if d, _ := row["author_display"].(string); d == "" {
				row["author_display"] = name + " (imported)"
			}
			seen[name] = true
		}
	}
	var out []string
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return out, nil
}

// untarDatasets unpacks a local project's dataset versions into the project's folder on the
// volume. Only regular files under version folders are taken; nothing can land outside it.
func (s *Server) untarDatasets(tenant, project string, r io.Reader) (int, error) {
	v, ok := s.Files.(artifacts.Volume)
	if !ok {
		return 0, errors.New("no artifact volume")
	}
	root, err := v.Dir(tenant, project, artifacts.Datasets)
	if err != nil {
		return 0, err
	}
	gz, err := gzip.NewReader(r)
	if err != nil {
		return 0, err
	}
	tr := tar.NewReader(gz)
	n := 0
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return n, nil
		}
		if err != nil {
			return n, err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		name := filepath.Clean(filepath.FromSlash(h.Name))
		if filepath.IsAbs(name) || name == "." || strings.HasPrefix(name, "..") || strings.Count(name, string(filepath.Separator)) != 1 {
			return n, fmt.Errorf("%s: not <version>/<file>", h.Name)
		}
		dst := filepath.Join(root, name)
		if _, err := os.Stat(dst); err == nil {
			return n, fmt.Errorf("%s: already there; dataset versions never change", h.Name)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return n, err
		}
		f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o444)
		if err != nil {
			return n, err
		}
		if filepath.Base(name) == "manifest.json" {
			// The version now belongs to this project. The project isn't part of the version's
			// content hash, so the version stays the same.
			var m map[string]any
			b, rerr := io.ReadAll(io.LimitReader(tr, 64<<20))
			if rerr == nil && json.Unmarshal(b, &m) == nil {
				m["project"] = project
				b, _ = json.MarshalIndent(m, "", "  ")
			}
			_, err = f.Write(b)
		} else {
			_, err = io.Copy(f, io.LimitReader(tr, maxImport))
		}
		f.Close()
		if err != nil {
			return n, err
		}
		n++
	}
}
