package curation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Round is one self-training round: a model run on a task set in sandboxes, its verified
// sessions reviewed by audit before the rest can be approved in bulk.
type Round struct {
	ID             string    `json:"id"`
	Model          string    `json:"model"`
	TaskSet        string    `json:"task_set"` // task-set file and content hash
	Attempts       int       `json:"attempts"`
	SpendUSD       float64   `json:"spend_usd"`
	Status         string    `json:"status"` // running, done, stopped
	Note           string    `json:"note,omitempty"`
	AuditShare     float64   `json:"audit_share"`
	AuditMin       int       `json:"audit_min"`
	MaxAuditReject float64   `json:"max_audit_reject"`
	CreatedBy      string    `json:"created_by"`
	CreatedAt      time.Time `json:"created_at"`
}

// NewRound is the input for CreateRound.
type NewRound struct {
	Model          string
	TaskSet        string
	Attempts       int
	AuditShare     float64 // default 0.2
	AuditMin       int     // default 5
	MaxAuditReject float64 // default 0.2
}

// CreateRound records a new round.
func (s *Store) CreateRound(ctx context.Context, author Author, in NewRound) (*Round, error) {
	if err := validateAuthor(author); err != nil {
		return nil, err
	}
	if in.AuditShare <= 0 {
		in.AuditShare = 0.2
	}
	if in.AuditMin <= 0 {
		in.AuditMin = 5
	}
	if in.MaxAuditReject <= 0 {
		in.MaxAuditReject = 0.2
	}
	id := newID("round_")
	if _, err := s.db.ExecContext(ctx, `INSERT INTO rounds (@scols, id, model, task_set, attempts, spend_usd, status, created_by, created_at, audit_share, audit_min, max_audit_reject)
		VALUES (@svals, ?,?,?,?,0,'running',?,?,?,?,?)`, id, in.Model, in.TaskSet, in.Attempts, author.Name, s.ts(), in.AuditShare, in.AuditMin, in.MaxAuditReject); err != nil {
		return nil, err
	}
	return s.Round(ctx, id)
}

// FinishRound records how a round ended and what it spent.
func (s *Store) FinishRound(ctx context.Context, id, status, note string, spendUSD float64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE rounds SET status = ?, note = ?, spend_usd = ? WHERE @scope AND id = ?`, status, note, spendUSD, id)
	return err
}

const roundCols = `id, model, task_set, attempts, spend_usd, status, note, audit_share, audit_min, max_audit_reject, created_by, created_at`

func scanRound(sc interface{ Scan(...any) error }) (*Round, error) {
	var r Round
	var created string
	if err := sc.Scan(&r.ID, &r.Model, &r.TaskSet, &r.Attempts, &r.SpendUSD, &r.Status, &r.Note, &r.AuditShare, &r.AuditMin, &r.MaxAuditReject, &r.CreatedBy, &created); err != nil {
		return nil, err
	}
	r.CreatedAt = parseTS(created)
	return &r, nil
}

// Round returns a round by id.
func (s *Store) Round(ctx context.Context, id string) (*Round, error) {
	r, err := scanRound(s.db.QueryRowContext(ctx, `SELECT `+roundCols+` FROM rounds WHERE @scope AND id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("round %s: %w", id, ErrNotFound)
	}
	return r, err
}

// Rounds lists rounds, newest first.
func (s *Store) Rounds(ctx context.Context) ([]*Round, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+roundCols+` FROM rounds WHERE @scope ORDER BY created_at DESC, `+s.db.Dialect.insertOrder()+` DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Round
	for rows.Next() {
		r, err := scanRound(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RoundRecords lists the records a round generated.
func (s *Store) RoundRecords(ctx context.Context, id string) ([]*Record, error) {
	all, err := s.List(ctx, Filter{})
	if err != nil {
		return nil, err
	}
	var out []*Record
	for _, r := range all {
		if r.Provenance.Round == id {
			out = append(out, r)
		}
	}
	return out, nil
}

// Round audit errors.
var (
	ErrAuditPending = errors.New("the round's audit sample isn't fully decided")
	ErrAuditFailed  = errors.New("reviewers rejected too much of the round's audit sample")
)

// AuditStatus is a round's audit progress.
type AuditStatus struct {
	Sampled     int      `json:"sampled"`
	Approved    int      `json:"approved"`
	Rejected    int      `json:"rejected"`
	Pending     []string `json:"pending"` // audit sessions not yet approved or rejected
	RejectShare float64  `json:"reject_share"`
	MaxReject   float64  `json:"max_reject"`
}

// Blocked says why bulk approval is refused (nil when allowed).
func (a AuditStatus) Blocked() error {
	if len(a.Pending) > 0 {
		return fmt.Errorf("%w: %d of %d audit sessions are still undecided", ErrAuditPending, len(a.Pending), a.Sampled)
	}
	if a.RejectShare > a.MaxReject+1e-9 {
		return fmt.Errorf("%w: %d of %d rejected (%.0f%%, the limit is %.0f%%)", ErrAuditFailed, a.Rejected, a.Sampled, 100*a.RejectShare, 100*a.MaxReject)
	}
	return nil
}

// RoundAudit reports a round's audit progress.
func (s *Store) RoundAudit(ctx context.Context, id string) (*Round, AuditStatus, error) {
	r, err := s.Round(ctx, id)
	if err != nil {
		return nil, AuditStatus{}, err
	}
	st := AuditStatus{MaxReject: r.MaxAuditReject}
	recs, err := s.RoundRecords(ctx, id)
	if err != nil {
		return nil, st, err
	}
	for _, rec := range recs {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM signals WHERE @scope AND record_id = ? AND kind = ? AND name = 'round'`, rec.ID, SignalAudit).Scan(&n); err != nil {
			return nil, st, err
		}
		if n == 0 {
			continue
		}
		st.Sampled++
		switch rec.State {
		case StateApproved:
			st.Approved++
		case StateRejected:
			st.Rejected++
		default:
			st.Pending = append(st.Pending, rec.ID)
		}
	}
	if st.Sampled > 0 {
		st.RejectShare = float64(st.Rejected) / float64(st.Sampled)
	}
	return r, st, nil
}

// BulkResult reports a bulk approval.
type BulkResult struct {
	Approved int            `json:"approved"`
	Skipped  map[string]int `json:"skipped"` // reason -> count (flagged, not in review...)
}

// ApproveRoundRest approves the round's remaining sessions in the review queue, one by one
// under the normal approval rules, once its audit is decided and passed.
func (s *Store) ApproveRoundRest(ctx context.Context, reviewer Author, id string) (BulkResult, error) {
	res := BulkResult{Skipped: map[string]int{}}
	if reviewer.Kind != Human {
		return res, fmt.Errorf("bulk approval: %w", ErrHumanOnly)
	}
	if err := s.checkReviewer(reviewer); err != nil {
		return res, err
	}
	_, audit, err := s.RoundAudit(ctx, id)
	if err != nil {
		return res, err
	}
	if err := audit.Blocked(); err != nil {
		return res, err
	}
	recs, err := s.RoundRecords(ctx, id)
	if err != nil {
		return res, err
	}
	for _, r := range recs {
		if r.State != StateNeedsReview {
			if r.State != StateApproved && r.State != StateRejected {
				res.Skipped["not in the review queue ("+string(r.State)+")"]++
			}
			continue
		}
		err := s.SetState(ctx, reviewer, r.ID, StateApproved, "bulk approval of "+id+" after its audit")
		switch {
		case err == nil:
			res.Approved++
		case errors.Is(err, ErrFlagged), errors.Is(err, ErrContaminated), errors.Is(err, ErrNotReviewable):
			res.Skipped[err.Error()]++
		default:
			return res, err
		}
	}
	return res, nil
}
