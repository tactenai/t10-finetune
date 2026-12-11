package curation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// PutSignal records (or replaces) an automatic quality finding on a record.
func (s *Store) PutSignal(ctx context.Context, sig Signal) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO signals (@scols, record_id, kind, name, value, detail, restored, created_at) VALUES (@svals, ?,?,?,?,?,0,?)
		 ON CONFLICT(@scols, record_id, kind, name) DO UPDATE SET value = excluded.value, detail = excluded.detail, created_at = excluded.created_at`,
		sig.RecordID, sig.Kind, sig.Name, sig.Value, sig.Detail, s.ts())
	return err
}

// ClearSignals removes signals of one kind (and optionally one name) so a check can be re-run.
// Restored flags are kept so a reviewer's override survives re-runs.
func (s *Store) ClearSignals(ctx context.Context, kind, name string) error {
	q := `DELETE FROM signals WHERE @scope AND kind = ? AND restored = 0`
	args := []any{kind}
	if name != "" {
		q += ` AND name = ?`
		args = append(args, name)
	}
	_, err := s.db.ExecContext(ctx, q, args...)
	return err
}

// ClearRecordSignals removes one record's signals of the given kinds, keeping reviewer overrides.
func (s *Store) ClearRecordSignals(ctx context.Context, id string, kinds ...string) error {
	for _, k := range kinds {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM signals WHERE @scope AND record_id = ? AND kind = ? AND restored = 0`, id, k); err != nil {
			return err
		}
	}
	return nil
}

// Signals returns all signals on a record.
func (s *Store) Signals(ctx context.Context, id string) ([]Signal, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT record_id, kind, name, value, detail, restored, created_at FROM signals WHERE @scope AND record_id = ? ORDER BY kind, name`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Signal
	for rows.Next() {
		var g Signal
		var created string
		if err := rows.Scan(&g.RecordID, &g.Kind, &g.Name, &g.Value, &g.Detail, &g.Restored, &created); err != nil {
			return nil, err
		}
		g.CreatedAt = parseTS(created)
		out = append(out, g)
	}
	return out, rows.Err()
}

// RestoreFlag lets a reviewer override an excluding rule or duplicate flag so the record
// re-enters the review queue. Contamination cannot be overridden.
func (s *Store) RestoreFlag(ctx context.Context, reviewer Author, id, kind, name string) error {
	if reviewer.Kind != Human {
		return fmt.Errorf("restoring a flag: %w", ErrHumanOnly)
	}
	if err := s.checkReviewer(reviewer); err != nil {
		return err
	}
	if kind == SignalContaminated {
		return ErrContaminated
	}
	res, err := s.db.ExecContext(ctx, `UPDATE signals SET restored = 1 WHERE @scope AND record_id = ? AND kind = ? AND name = ?`, id, kind, name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("signal %s/%s on %s: %w", kind, name, id, ErrNotFound)
	}
	if kind == SignalDuplicate {
		_, err = s.db.ExecContext(ctx, `UPDATE records SET duplicate_of = '' WHERE @scope AND id = ?`, id)
	}
	return err
}

// MarkDuplicate points a record at the representative it duplicates ("" clears it).
func (s *Store) MarkDuplicate(ctx context.Context, id, of string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE records SET duplicate_of = ? WHERE @scope AND id = ?`, of, id)
	return err
}

// AddGuideline stores a new version of the review guidelines or judge rubric.
// Only humans publish guidelines; agent suggestions become guidelines when a human adds them.
func (s *Store) AddGuideline(ctx context.Context, author Author, kind, body string) (*Guideline, error) {
	if author.Kind != Human {
		return nil, fmt.Errorf("publishing guidelines: %w", ErrHumanOnly)
	}
	if err := s.checkReviewer(author); err != nil {
		return nil, err
	}
	if kind != GuidelineReview && kind != GuidelineRubric {
		return nil, fmt.Errorf("unknown guideline kind %q", kind)
	}
	var g *Guideline
	err := s.inTx(ctx, func(tx *Tx) error {
		v, err := currentGuidelineVersion(ctx, tx, kind)
		if err != nil {
			return err
		}
		now := s.ts()
		if _, err := tx.ExecContext(ctx, `INSERT INTO guidelines (@scols, kind, version, body, author, author_kind, created_at) VALUES (@svals, ?,?,?,?,?,?)`,
			kind, v+1, body, author.Name, author.Kind, now); err != nil {
			return err
		}
		g = &Guideline{Kind: kind, Version: v + 1, Body: body, Author: author, CreatedAt: parseTS(now)}
		return nil
	})
	return g, err
}

// CurrentGuideline returns the latest version of a guideline kind, or ErrNotFound.
func (s *Store) CurrentGuideline(ctx context.Context, kind string) (*Guideline, error) {
	var g Guideline
	var created string
	err := s.db.QueryRowContext(ctx,
		`SELECT kind, version, body, author, author_kind, created_at FROM guidelines WHERE @scope AND kind = ? ORDER BY version DESC LIMIT 1`, kind).
		Scan(&g.Kind, &g.Version, &g.Body, &g.Author.Name, &g.Author.Kind, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%s guideline: %w", kind, ErrNotFound)
	}
	g.CreatedAt = parseTS(created)
	return &g, err
}

// ApprovedUnderOlderGuidelines lists approved records whose approval was recorded under a
// review-guideline version older than the current one, for re-review.
func (s *Store) ApprovedUnderOlderGuidelines(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.id FROM records r
		JOIN state_changes c ON @scope(c) AND c.id = (SELECT MAX(id) FROM state_changes WHERE @scope AND record_id = r.id AND to_state = 'approved')
		WHERE @scope(r) AND r.state = 'approved'
		  AND c.guideline_version < (SELECT COALESCE(MAX(version), 0) FROM guidelines WHERE @scope AND kind = 'review')
		ORDER BY r.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func currentGuidelineVersion(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *Row
}, kind string) (int, error) {
	var v int
	err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM guidelines WHERE @scope AND kind = ?`, kind).Scan(&v)
	return v, err
}

// RecordLLMCall logs a model call's purpose, model, prompt version and cost.
func (s *Store) RecordLLMCall(ctx context.Context, purpose, model, promptVersion string, costUSD float64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO llm_calls (@scols, purpose, model, prompt_version, cost_usd, created_at) VALUES (@svals, ?,?,?,?,?)`,
		purpose, model, promptVersion, costUSD, s.ts())
	return err
}

// LLMSpend returns total recorded model spend in USD, optionally for one purpose.
func (s *Store) LLMSpend(ctx context.Context, purpose string) (float64, error) {
	var v float64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(cost_usd), 0) FROM llm_calls WHERE @scope AND (? = '' OR purpose = ?)`, purpose, purpose).Scan(&v)
	return v, err
}
