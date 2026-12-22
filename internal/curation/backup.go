package curation

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Backup writes a consistent copy of the store to dir as curation-<UTC timestamp>.db and
// returns its path. It is safe to run while the store is in use.
func (s *Store) Backup(ctx context.Context, dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	name := "curation-" + s.now().Format("20060102T150405Z") + ".db"
	dst := filepath.Join(dir, name)
	if _, err := os.Stat(dst); err == nil {
		return "", fmt.Errorf("backup %s already exists", dst)
	}
	if s.db.Dialect != SQLite {
		return "", fmt.Errorf("backup: a %s store is backed up with its database, not by ft", s.db.Dialect)
	}
	if _, err := s.db.DB.ExecContext(ctx, `VACUUM INTO '`+strings.ReplaceAll(dst, "'", "''")+`'`); err != nil {
		return "", fmt.Errorf("backup: %w", err)
	}
	return dst, nil
}

// Restore copies a backup file to dst, refusing to overwrite an existing store.
func Restore(backup, dst string) error {
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("restore target %s already exists; move it aside first", dst)
	}
	in, err := os.Open(backup)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// Counts summarizes table sizes; used to check that a restore is complete.
type Counts struct {
	Records, Revisions, StateChanges, Proposals, Signals int
}

// Counts returns the number of rows in each history table.
func (s *Store) Counts(ctx context.Context) (Counts, error) {
	var c Counts
	for _, t := range []struct {
		table string
		dst   *int
	}{
		{"records", &c.Records}, {"revisions", &c.Revisions}, {"state_changes", &c.StateChanges},
		{"proposals", &c.Proposals}, {"signals", &c.Signals},
	} {
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+t.table+` WHERE @scope`).Scan(t.dst); err != nil {
			return c, err
		}
	}
	return c, nil
}

// StateCounts returns how many records are in each state.
func (s *Store) StateCounts(ctx context.Context) (map[State]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT state, COUNT(*) FROM records WHERE @scope GROUP BY state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[State]int{}
	for rows.Next() {
		var st State
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		out[st] = n
	}
	return out, rows.Err()
}

// WaitingForReview returns how many records wait for review and when the newest of them last
// changed (zero with none).
func (s *Store) WaitingForReview(ctx context.Context) (int, time.Time, error) {
	var n int
	var newest sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*), MAX(updated_at) FROM records WHERE @scope AND state = ?`, StateNeedsReview).Scan(&n, &newest); err != nil {
		return 0, time.Time{}, err
	}
	var at time.Time
	if newest.Valid {
		at, _ = time.Parse(time.RFC3339Nano, newest.String)
	}
	return n, at, nil
}

// IDsIn are the IDs of the records in state.
func (s *Store) IDsIn(ctx context.Context, state State) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM records WHERE @scope AND state = ? ORDER BY id`, state)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Categories are the categories the project's records use, sorted.
func (s *Store) Categories(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT category FROM records WHERE @scope AND category <> '' ORDER BY category`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ApprovedRevisions returns each approved record's current revision, by record ID.
func (s *Store) ApprovedRevisions(ctx context.Context) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, current_rev FROM records WHERE @scope AND state = ?`, StateApproved)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var rev int64
		if err := rows.Scan(&id, &rev); err != nil {
			return nil, err
		}
		out[id] = rev
	}
	return out, rows.Err()
}

// CopyStore writes a consistent copy of the store at src to dst (which must not exist),
// without migrating or otherwise changing src.
func CopyStore(ctx context.Context, src, dst string) error {
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("copy target %s already exists", dst)
	}
	db, err := sql.Open("sqlite", "file:"+src+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.ExecContext(ctx, `VACUUM INTO '`+strings.ReplaceAll(dst, "'", "''")+`'`)
	return err
}
