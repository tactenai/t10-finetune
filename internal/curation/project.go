package curation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// OpenProject opens the store for project name. A store marked with another project is
// refused (it was copied or moved from elsewhere); an unmarked store is marked with name.
// An empty name opens the store without checking (the single-project root layout).
func OpenProject(path, name string) (*Store, error) {
	s, err := Open(path)
	if err != nil {
		return nil, err
	}
	if name == "" {
		return s, nil
	}
	got, err := s.Project(context.Background())
	if err == nil && got == "" {
		err = s.SetProject(context.Background(), name)
		got = name
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	if got != name {
		s.Close()
		return nil, fmt.Errorf("%s: %w: it is marked for project %q, but this is project %q; move records between projects with `ft data records export` and `ft source import --format ft-records`", path, ErrWrongProject, got, name)
	}
	s.project = name
	return s, nil
}

// Project returns the project the store is marked with ("" if unmarked).
// A Postgres handle's project is its scope's.
func (s *Store) Project(ctx context.Context) (string, error) {
	if s.db.Dialect != SQLite {
		return s.db.Scope.Project, nil
	}
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'project'`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetProject marks the store as belonging to project name.
// Rows written before the store was marked (project_id "") are given the project too.
func (s *Store) SetProject(ctx context.Context, name string) error {
	if s.db.Dialect != SQLite {
		return fmt.Errorf("a %s store's project is its scope; use Store.For", s.db.Dialect)
	}
	err := s.inTx(ctx, func(tx *Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES ('project', ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, name); err != nil {
			return err
		}
		for _, t := range scopedTables {
			// Raw: this is the one write that changes rows' scope.
			if _, err := tx.Tx.ExecContext(ctx, `UPDATE `+t+` SET project_id = ? WHERE tenant_id = ? AND project_id = ''`, name, s.db.Scope.Tenant); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		s.project = name
		s.db.Scope.Project = name
	}
	return err
}

// SetReviewers limits human review changes (approve, reject, edit, audit, decide proposals,
// publish guidelines, approve rounds) to the named reviewers. Locally, empty allows any
// reviewer; in the module (Postgres) the lists hold user IDs, and empty allows no one.
func (s *Store) SetReviewers(names []string) { s.reviewers = slices.Clone(names) }

// SetOperators limits operator actions in the review app (building datasets, starting jobs)
// to the named people. Empty allows no one, locally too; the CLI doesn't check operators.
func (s *Store) SetOperators(names []string) { s.operators = slices.Clone(names) }

// Reviewers returns the configured reviewer list.
func (s *Store) Reviewers() []string { return slices.Clone(s.reviewers) }

// Operators returns the configured operator list.
func (s *Store) Operators() []string { return slices.Clone(s.operators) }

// openWhenEmpty reports whether an empty reviewer list lets anyone review: true for a local
// store, false in the module, where membership must be explicit.
func (s *Store) openWhenEmpty() bool { return s.db.Dialect == SQLite }

// CanReview reports whether a person may make review changes here.
func (s *Store) CanReview(a Author) bool {
	if a.Kind != Human {
		return false
	}
	return (len(s.reviewers) == 0 && s.openWhenEmpty()) || slices.Contains(s.reviewers, a.Name)
}

// CanOperate reports whether a person may build datasets and start jobs here.
func (s *Store) CanOperate(a Author) bool {
	return a.Kind == Human && slices.Contains(s.operators, a.Name)
}

// checkReviewer refuses a human who is not on the project's reviewer list. Agents and
// system tools are not affected: their writes are drafts and proposals a human decides on.
func (s *Store) checkReviewer(a Author) error {
	if a.Kind != Human || s.CanReview(a) {
		return nil
	}
	where := "this project"
	if s.project != "" {
		where = "project " + s.project
	}
	reviewers := strings.Join(s.reviewers, ", ")
	if reviewers == "" {
		reviewers = "none yet"
	}
	return fmt.Errorf("%w: %s is not a reviewer in %s (reviewers: %s); they can read it but not change it",
		ErrNotReviewer, a.Label(), where, reviewers)
}

// LastActivity returns the time of the latest record change or decision ("" if none).
func (s *Store) LastActivity(ctx context.Context) (string, error) {
	var v sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT MAX(t) FROM (
		SELECT MAX(updated_at) AS t FROM records WHERE @scope UNION ALL SELECT MAX(created_at) FROM state_changes WHERE @scope) AS a`).Scan(&v)
	return v.String, err
}

// ErrPackChanged is returned when a pack's content changed but its version did not.
var ErrPackChanged = errors.New("pack content changed without a new version")

// PinPackVersion records the content hash of a pack version the first time records use it,
// and refuses a different hash under the same version later.
func (s *Store) PinPackVersion(ctx context.Context, pack string, version int, hash string) error {
	var got string
	err := s.db.QueryRowContext(ctx, `SELECT hash FROM pack_versions WHERE @scope AND pack = ? AND version = ?`, pack, version).Scan(&got)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		_, err = s.db.ExecContext(ctx, `INSERT INTO pack_versions (@scols, pack, version, hash, created_at) VALUES (@svals, ?, ?, ?, ?)`, pack, version, hash, s.ts())
		return err
	case err != nil:
		return err
	case got != hash:
		return fmt.Errorf("pack %s version %d: %w: its content hash is %s, but records were made under version %d with hash %s; give the edited pack a new version", pack, version, ErrPackChanged, hash, version, got)
	}
	return nil
}

// PackHash returns the recorded hash of a pack version ("" if none).
func (s *Store) PackHash(ctx context.Context, pack string, version int) (string, error) {
	var got string
	err := s.db.QueryRowContext(ctx, `SELECT hash FROM pack_versions WHERE @scope AND pack = ? AND version = ?`, pack, version).Scan(&got)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return got, err
}
