package sourcing

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"t10-finetune/internal/curation"
)

// FormatRecords is the format `ft data records export` writes and `ft source import
// --format ft-records` reads: whole records with provenance, moved between projects.
const FormatRecords = "ft-records"

// ExportedRecord is one line of an ft-records file.
type ExportedRecord struct {
	Project    string              `json:"project"`
	ID         string              `json:"id"`
	State      curation.State      `json:"state"`
	Category   string              `json:"category,omitempty"`
	Provenance curation.Provenance `json:"provenance"`
	Messages   []curation.Message  `json:"messages"`
	ToolSet    *curation.ToolSet   `json:"tool_set,omitempty"`
}

// ExportRecords writes the records in the given states (all when empty) as ft-records lines.
func ExportRecords(ctx context.Context, s *curation.Store, project string, states []curation.State, w io.Writer) (int, error) {
	recs, err := s.List(ctx, curation.Filter{States: states})
	if err != nil {
		return 0, err
	}
	enc := json.NewEncoder(w)
	for _, r := range recs {
		e := ExportedRecord{Project: project, ID: r.ID, State: r.State, Category: r.Category, Provenance: r.Provenance, Messages: r.Messages}
		if r.ToolSet != "" {
			if e.ToolSet, err = s.ToolSet(ctx, r.ToolSet); err != nil {
				return 0, err
			}
		}
		if err := enc.Encode(e); err != nil {
			return 0, err
		}
	}
	return len(recs), nil
}

// importRecords adds ft-records lines as drafts in this project. Provenance is kept, with
// the source project and record id added, so lineage shows where each record came from.
// Review history stays behind: the records are reviewed again in their new project.
func importRecords(ctx context.Context, s *curation.Store, f *os.File, path, project string) (*ImportReport, error) {
	rep := &ImportReport{File: path}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	seen := map[string]bool{}
	for line := 1; sc.Scan(); line++ {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var e ExportedRecord
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			rep.Errors = append(rep.Errors, RowError{Line: line, Reason: err.Error()})
			continue
		}
		if e.Project == "" {
			rep.Errors = append(rep.Errors, RowError{Line: line, Reason: "no source project: export records with `ft data records export`"})
			continue
		}
		if project != "" && e.Project == project {
			rep.Errors = append(rep.Errors, RowError{Line: line, Reason: fmt.Sprintf("record %s is already in project %s", e.ID, project)})
			continue
		}
		toolSet := ""
		if e.ToolSet != nil {
			ts, err := s.PutToolSet(ctx, Importer, e.ToolSet.Harness, e.ToolSet.Label, e.ToolSet.Tools)
			if err != nil {
				return rep, err
			}
			toolSet = ts.Hash
			if !seen[ts.Hash] {
				seen[ts.Hash] = true
				rep.ToolSets = append(rep.ToolSets, ts.Hash)
			}
		}
		p := e.Provenance
		p.SourceProject, p.SourceRecord = e.Project, e.ID
		if p.SourceRef == "" {
			p.SourceRef = fmt.Sprintf("%s:%d", filepath.Base(path), line)
		}
		rec, err := s.CreateRecord(ctx, Importer, curation.NewRecord{Messages: e.Messages, Category: e.Category, ToolSet: toolSet, Provenance: p})
		if err != nil {
			if errors.Is(err, curation.ErrInvalidMessages) {
				rep.Errors = append(rep.Errors, RowError{Line: line, Reason: err.Error()})
				continue
			}
			return rep, err
		}
		rep.Created = append(rep.Created, rec.ID)
	}
	return rep, sc.Err()
}
