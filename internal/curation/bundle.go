package curation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// A Bundle is everything a project's store holds, table by table, for moving a local project
// into a tenant (ft tenant import). Record IDs are kept; integer IDs (revisions, proposals, ...)
// are given again by the target and every reference to a revision is remapped.
type Bundle struct {
	Project string                      `json:"project"`
	Tables  map[string][]map[string]any `json:"tables"`
}

// bundleColumns are the columns a bundle carries per table, in insert order. id columns that
// the database numbers are listed but not inserted (see bundleIdentity).
var bundleColumns = map[string][]string{
	"records":               {"id", "state", "category", "provenance", "current_rev", "duplicate_of", "tool_set", "created_at", "updated_at"},
	"revisions":             {"id", "record_id", "parent_id", "messages", "author", "author_kind", "author_via", "author_display", "accepted_by", "reason", "created_at"},
	"state_changes":         {"record_id", "from_state", "to_state", "author", "author_kind", "author_via", "author_display", "reason", "guideline_version", "created_at"},
	"proposals":             {"record_id", "base_rev", "messages", "explanation", "author", "author_kind", "author_via", "author_display", "batch_id", "model", "cost_usd", "status", "decided_by", "created_at"},
	"signals":               {"record_id", "kind", "name", "value", "detail", "restored", "created_at"},
	"guidelines":            {"kind", "version", "body", "author", "author_kind", "created_at"},
	"llm_calls":             {"purpose", "model", "prompt_version", "cost_usd", "created_at"},
	"batches":               {"id", "instruction", "record_ids", "model", "done_ids", "created_by", "created_at"},
	"guideline_suggestions": {"kind", "addition", "evidence", "author", "status", "decided_by", "created_at"},
	"tool_sets":             {"hash", "harness", "label", "definitions", "created_by", "created_at"},
	"rounds":                {"id", "model", "task_set", "attempts", "spend_usd", "status", "created_by", "created_at", "audit_share", "audit_min", "max_audit_reject", "note"},
	"pack_versions":         {"pack", "version", "hash", "created_at"},
	"artifact_index":        {"kind", "key", "created_at", "summary"},
}

// bundleOrder inserts parents before children.
var bundleOrder = []string{"tool_sets", "pack_versions", "guidelines", "guideline_suggestions", "batches", "rounds", "llm_calls",
	"records", "revisions", "state_changes", "proposals", "signals", "artifact_index"}

// Export reads the handle's project into a bundle.
func (s *Store) Export(ctx context.Context) (*Bundle, error) {
	b := &Bundle{Project: s.db.Scope.Project, Tables: map[string][]map[string]any{}}
	for _, t := range bundleOrder {
		cols := bundleColumns[t]
		order := "1"
		if t == "revisions" {
			order = "id"
		}
		rows, err := s.db.QueryContext(ctx, `SELECT `+strings.Join(cols, ", ")+` FROM `+t+` WHERE @scope ORDER BY `+order)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", t, err)
		}
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				return nil, err
			}
			row := map[string]any{}
			for i, c := range cols {
				if bs, ok := vals[i].([]byte); ok {
					vals[i] = string(bs)
				}
				row[c] = vals[i]
			}
			b.Tables[t] = append(b.Tables[t], row)
		}
		rows.Close()
	}
	return b, nil
}

// ErrNotEmpty is returned for importing into a project that already has records.
var ErrNotEmpty = errors.New("project already has records")

// ImportCounts are how many rows an import added, per table.
type ImportCounts map[string]int

// Import writes a bundle into the handle's project, which must have no records, in one
// transaction. Authors are kept as they were (a person's name stays their name); revision IDs
// are given again and the records' current revision, revisions' parents and proposals' base
// revisions are remapped.
func (s *Store) Import(ctx context.Context, b *Bundle) (ImportCounts, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM records WHERE @scope`).Scan(&n); err != nil {
		return nil, err
	}
	if n > 0 {
		return nil, fmt.Errorf("%w: %s has %d", ErrNotEmpty, s.db.Scope.Project, n)
	}
	counts := ImportCounts{}
	err := s.inTx(ctx, func(tx *Tx) error {
		revID := map[int64]int64{} // bundle revision ID -> new
		for _, t := range bundleOrder {
			for _, row := range b.Tables[t] {
				cols := bundleColumns[t]
				switch t {
				case "records":
					row["_current_rev"] = row["current_rev"]
					row["current_rev"] = int64(0) // set once its revisions exist
				case "revisions":
					cols = cols[1:] // the database numbers revisions
					row["parent_id"] = revID[toInt(row["parent_id"])]
				case "proposals":
					row["base_rev"] = revID[toInt(row["base_rev"])]
				}
				args := make([]any, len(cols))
				for i, c := range cols {
					args[i] = row[c]
				}
				q := `INSERT INTO ` + t + ` (@scols, ` + strings.Join(cols, ", ") + `) VALUES (@svals, ` + placeholders(len(cols)) + `)`
				if t == "revisions" {
					id, err := insertID(ctx, tx, q, args...)
					if err != nil {
						return fmt.Errorf("revisions: %w", err)
					}
					revID[toInt(row["id"])] = id
				} else if _, err := tx.ExecContext(ctx, q, args...); err != nil {
					return fmt.Errorf("%s: %w", t, err)
				}
				counts[t]++
			}
		}
		for _, row := range b.Tables["records"] {
			cur := revID[toInt(origCurrent(b, row))]
			if _, err := tx.ExecContext(ctx, `UPDATE records SET current_rev = ? WHERE @scope AND id = ?`, cur, row["id"]); err != nil {
				return err
			}
		}
		return nil
	})
	return counts, err
}

// origCurrent is a record's current revision as the bundle had it (Import zeroes the row's).
func origCurrent(b *Bundle, row map[string]any) any {
	if v, ok := row["_current_rev"]; ok {
		return v
	}
	return row["current_rev"]
}

func toInt(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	case int32:
		return int64(n)
	case sql.NullInt64:
		return n.Int64
	}
	return 0
}
