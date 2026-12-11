package tunemodule

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/ops"
	"t10-finetune/internal/sourcing"
	"t10-finetune/internal/uploads"
)

// uploads is the project's folder of uploaded files.
func (sc jobScope) uploads() uploads.Dir {
	return uploads.Dir(filepath.Join(sc.Dir, artifacts.Sources.Rel()))
}

func (sc jobScope) upload(id string) (*uploads.Upload, error) {
	u, err := sc.uploads().Get(id)
	if errors.Is(err, uploads.ErrNotFound) {
		return nil, notFound("upload", id)
	}
	return u, err
}

// isDocument reports whether a file's name says it is a document to generate from.
func isDocument(name string) bool {
	return slices.Contains([]string{".md", ".markdown", ".txt"}, strings.ToLower(filepath.Ext(name)))
}

// importFormats are the formats the app imports. Records exported from another project
// (ft-records) stay CLI-only.
var importFormats = []string{"csv", "jsonl", "transcript", "openai-tools", "anthropic"}

func sessionFormat(f string) bool { return f == "openai-tools" || f == "anthropic" }

// mapping is how the inputs say to read the upload u.
func (sc jobScope) mapping(u *uploads.Upload, x importInputs) (sourcing.Mapping, error) {
	m := sourcing.Mapping{Format: x.Format, SystemField: x.SystemField, UserField: x.UserField, AssistantField: x.AssistantField,
		CategoryField: x.CategoryField, Category: x.Category, Harness: x.Harness, HarnessVersion: x.HarnessVersion,
		RequireAnswer: x.AssistantField != ""}
	if m.Format == "" {
		m.Format = sourcing.FormatOf(u.Name)
	}
	if !slices.Contains(importFormats, m.Format) {
		return m, fmt.Errorf("%w: choose the file's format (%s)", errInvalidInputs, strings.Join(importFormats, ", "))
	}
	if m.Format == "csv" && m.UserField == "" {
		return m, fmt.Errorf("%w: choose the column with the user's turn", errInvalidInputs)
	}
	if !sessionFormat(m.Format) {
		return m, nil
	}
	if x.ToolsUpload == "" {
		return m, fmt.Errorf("%w: agent sessions need the file of tool definitions they were made with: upload it and choose it", errInvalidInputs)
	}
	if _, err := sc.upload(x.ToolsUpload); err != nil {
		return m, err
	}
	_, f, err := sc.uploads().Open(x.ToolsUpload)
	if err != nil {
		return m, err
	}
	defer f.Close()
	m.Tools, err = io.ReadAll(f)
	return m, err
}

// preview is how an import would read the upload's first n rows. It adds nothing.
func (sc jobScope) preview(u *uploads.Upload, x importInputs, n int) ([]sourcing.PreviewRow, error) {
	m, err := sc.mapping(u, x)
	if err != nil {
		return nil, err
	}
	_, f, err := sc.uploads().Open(u.ID)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rows, err := sourcing.Preview(f, u.Name, m, n)
	if err != nil {
		return rows, fmt.Errorf("%w: %v", errInvalidInputs, err)
	}
	return rows, nil
}

func checkImport(_ context.Context, sc jobScope, x importInputs) error {
	if x.Upload == "" {
		return fmt.Errorf("%w: give upload, the file to import", errInvalidInputs)
	}
	u, err := sc.upload(x.Upload)
	if err != nil {
		return err
	}
	if _, err := sc.preview(u, x, 1); err != nil { // such as a column the file doesn't have
		return err
	}
	if last := u.LastImport(); last != nil && !x.Again {
		what := fmt.Sprintf("added %d records", last.Added)
		if !last.Done {
			what = "didn't finish, and may have added some records"
		}
		return fmt.Errorf("%w: %s was already imported on %s, which %s; importing it again adds them again (again)", errInvalidInputs, u.Name, last.At.Format("2006-01-02 15:04"), what)
	}
	return sc.limit(x.JobInputs, "llm")
}

// maxSkipped is how many unusable lines an import's result and log list; it counts them all.
const maxSkipped = 1000

func runImport(ctx context.Context, sc jobScope, e *ops.Env, x importInputs) (any, error) {
	u, f, err := sc.uploads().Open(x.Upload)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	m, err := sc.mapping(u, x)
	if err != nil {
		return nil, err
	}
	var by curation.Author
	if by, err = e.Reviewer(); err != nil {
		return nil, err
	}
	finish, err := sc.uploads().StartImport(u.ID, by.Name)
	if err != nil {
		return nil, err
	}
	rep, err := sourcing.Import(ctx, e.Store, f, u.Name, m)
	if rep == nil {
		rep = &sourcing.ImportReport{}
	}
	err = errors.Join(err, finish(len(rep.Created), len(rep.Errors)))
	fmt.Fprintf(e.Out, "%s: %d records imported, %d rows skipped\n", u.Name, len(rep.Created), len(rep.Errors))
	listed := rep.Errors[:min(len(rep.Errors), maxSkipped)]
	var lines strings.Builder
	for _, r := range listed {
		fmt.Fprintf(&lines, "  line %d: %s\n", r.Line, r.Reason)
	}
	if n := len(rep.Errors) - len(listed); n > 0 {
		fmt.Fprintf(&lines, "  and %d more\n", n)
	}
	io.WriteString(e.Out, lines.String())
	return map[string]any{"upload": u.ID, "added": len(rep.Created), "skipped": len(rep.Errors), "skipped_lines": listed}, err
}
