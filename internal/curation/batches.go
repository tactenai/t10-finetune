package curation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Batch is a bulk agent instruction over a fixed set of records. Its proposals share BatchID.
type Batch struct {
	ID          string    `json:"id"`
	Instruction string    `json:"instruction"`
	RecordIDs   []string  `json:"record_ids"`
	DoneIDs     []string  `json:"done_ids"` // records already processed (with or without a proposal)
	Model       string    `json:"model"`
	CreatedBy   string    `json:"created_by"`
	CreatedAt   time.Time `json:"created_at"`
}

// CreateBatch records a bulk instruction and the records it covers.
func (s *Store) CreateBatch(ctx context.Context, by Author, instruction, model string, ids []string) (*Batch, error) {
	if err := validateAuthor(by); err != nil {
		return nil, err
	}
	b := &Batch{ID: newID("b_"), Instruction: instruction, RecordIDs: ids, Model: model, CreatedBy: by.Name}
	now := s.ts()
	b.CreatedAt = parseTS(now)
	_, err := s.db.ExecContext(ctx, `INSERT INTO batches (@scols, id, instruction, record_ids, model, created_by, created_at) VALUES (@svals, ?,?,?,?,?,?)`,
		b.ID, instruction, mustJSON(ids), model, by.Name, now)
	return b, err
}

// GetBatch returns a batch.
func (s *Store) GetBatch(ctx context.Context, id string) (*Batch, error) {
	var b Batch
	var ids, done, created string
	err := s.db.QueryRowContext(ctx, `SELECT id, instruction, record_ids, done_ids, model, created_by, created_at FROM batches WHERE @scope AND id = ?`, id).
		Scan(&b.ID, &b.Instruction, &ids, &done, &b.Model, &b.CreatedBy, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("batch %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	b.CreatedAt = parseTS(created)
	if err := json.Unmarshal([]byte(done), &b.DoneIDs); err != nil {
		return nil, err
	}
	return &b, json.Unmarshal([]byte(ids), &b.RecordIDs)
}

// MarkBatchDone records that a batch has processed a record, so it is not run again.
func (s *Store) MarkBatchDone(ctx context.Context, batchID, recordID string) error {
	return s.inTx(ctx, func(tx *Tx) error {
		var done string
		if err := tx.QueryRowContext(ctx, `SELECT done_ids FROM batches WHERE @scope AND id = ?`, batchID).Scan(&done); err != nil {
			return err
		}
		var ids []string
		if err := json.Unmarshal([]byte(done), &ids); err != nil {
			return err
		}
		ids = append(ids, recordID)
		_, err := tx.ExecContext(ctx, `UPDATE batches SET done_ids = ? WHERE @scope AND id = ?`, mustJSON(ids), batchID)
		return err
	})
}

// Suggestion statuses.
const (
	SuggestionPending  = "pending"
	SuggestionAccepted = "accepted"
	SuggestionRejected = "rejected"
)

// GuidelineSuggestion is an agent-proposed addition to the guidelines. It takes effect only
// when a person accepts it.
type GuidelineSuggestion struct {
	ID        int64     `json:"id"`
	Kind      string    `json:"kind"`
	Addition  string    `json:"addition"`
	Evidence  string    `json:"evidence"`
	Author    string    `json:"author"`
	Status    string    `json:"status"`
	DecidedBy string    `json:"decided_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// SuggestGuideline stores a pending suggestion.
func (s *Store) SuggestGuideline(ctx context.Context, by Author, kind, addition, evidence string) (*GuidelineSuggestion, error) {
	if strings.TrimSpace(addition) == "" {
		return nil, errors.New("empty suggestion")
	}
	id, err := insertID(ctx, s.db, `INSERT INTO guideline_suggestions (@scols, kind, addition, evidence, author, status, created_at) VALUES (@svals, ?,?,?,?,?,?)`,
		kind, addition, evidence, by.Name, SuggestionPending, s.ts())
	if err != nil {
		return nil, err
	}
	return s.getSuggestion(ctx, id)
}

func (s *Store) getSuggestion(ctx context.Context, id int64) (*GuidelineSuggestion, error) {
	var g GuidelineSuggestion
	var created string
	err := s.db.QueryRowContext(ctx, `SELECT id, kind, addition, evidence, author, status, decided_by, created_at FROM guideline_suggestions WHERE @scope AND id = ?`, id).
		Scan(&g.ID, &g.Kind, &g.Addition, &g.Evidence, &g.Author, &g.Status, &g.DecidedBy, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("suggestion %d: %w", id, ErrNotFound)
	}
	g.CreatedAt = parseTS(created)
	return &g, err
}

// GuidelineSuggestions lists suggestions with the given status ("" = all), newest first.
func (s *Store) GuidelineSuggestions(ctx context.Context, status string) ([]GuidelineSuggestion, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, kind, addition, evidence, author, status, decided_by, created_at FROM guideline_suggestions WHERE @scope AND (? = '' OR status = ?) ORDER BY id DESC`, status, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GuidelineSuggestion
	for rows.Next() {
		var g GuidelineSuggestion
		var created string
		if err := rows.Scan(&g.ID, &g.Kind, &g.Addition, &g.Evidence, &g.Author, &g.Status, &g.DecidedBy, &created); err != nil {
			return nil, err
		}
		g.CreatedAt = parseTS(created)
		out = append(out, g)
	}
	return out, rows.Err()
}

// DecideGuidelineSuggestion accepts (publishing a new guideline version with the addition
// appended) or rejects a pending suggestion. Only a person can decide.
func (s *Store) DecideGuidelineSuggestion(ctx context.Context, reviewer Author, id int64, accept bool) (*Guideline, error) {
	if reviewer.Kind != Human {
		return nil, fmt.Errorf("deciding a guideline suggestion: %w", ErrHumanOnly)
	}
	if err := s.checkReviewer(reviewer); err != nil {
		return nil, err
	}
	g, err := s.getSuggestion(ctx, id)
	if err != nil {
		return nil, err
	}
	if g.Status != SuggestionPending {
		return nil, ErrNotPending
	}
	status := SuggestionRejected
	var out *Guideline
	if accept {
		body := ""
		if cur, err := s.CurrentGuideline(ctx, g.Kind); err == nil {
			body = strings.TrimRight(cur.Body, "\n") + "\n"
		} else if !errors.Is(err, ErrNotFound) {
			return nil, err
		}
		if out, err = s.AddGuideline(ctx, reviewer, g.Kind, body+"- "+g.Addition); err != nil {
			return nil, err
		}
		status = SuggestionAccepted
	}
	_, err = s.db.ExecContext(ctx, `UPDATE guideline_suggestions SET status = ?, decided_by = ? WHERE @scope AND id = ?`, status, reviewer.Name, id)
	return out, err
}

// HumanCorrections returns recent revisions made by people after a record's first revision,
// with the revision before each, newest first. These are the corrections the agent learns from.
func (s *Store) HumanCorrections(ctx context.Context, category string, limit int) ([][2]Revision, error) {
	q := `SELECT v.id FROM revisions v JOIN records r ON @scope(r) AND r.id = v.record_id
		WHERE @scope(v) AND v.author_kind = 'human' AND v.parent_id <> 0`
	args := []any{}
	if category != "" {
		q += ` AND r.category = ?`
		args = append(args, category)
	}
	q += fmt.Sprintf(` ORDER BY v.id DESC LIMIT %d`, max(limit, 1))
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	var out [][2]Revision
	for _, id := range ids {
		after, err := s.revision(ctx, id)
		if err != nil {
			return nil, err
		}
		before, err := s.revision(ctx, after.ParentID)
		if err != nil {
			return nil, err
		}
		out = append(out, [2]Revision{*before, *after})
	}
	return out, nil
}

func (s *Store) revision(ctx context.Context, id int64) (*Revision, error) {
	var r Revision
	var msgs, created string
	err := s.db.QueryRowContext(ctx, `SELECT id, record_id, parent_id, messages, author, author_kind, author_via, author_display, accepted_by, reason, created_at FROM revisions WHERE @scope AND id = ?`, id).
		Scan(&r.ID, &r.RecordID, &r.ParentID, &msgs, &r.Author.Name, &r.Author.Kind, &r.Author.Via, &r.Author.Display, &r.AcceptedBy, &r.Reason, &created)
	if err != nil {
		return nil, err
	}
	r.CreatedAt = parseTS(created)
	return &r, json.Unmarshal([]byte(msgs), &r.Messages)
}

// SuggestionWithdrawn is a suggestion its author took back before anyone decided on it.
const SuggestionWithdrawn = "withdrawn"

// WithdrawSuggestion takes back a pending suggestion; a decided one answers ErrDependedOn.
func (s *Store) WithdrawSuggestion(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE guideline_suggestions SET status = ? WHERE @scope AND id = ? AND status = ?`, SuggestionWithdrawn, id, SuggestionPending)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if _, err := s.getSuggestion(ctx, id); err != nil {
			return err
		}
		return fmt.Errorf("suggestion %d: %w", id, ErrDependedOn)
	}
	return nil
}
