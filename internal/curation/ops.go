package curation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

var validRoles = map[string]bool{"system": true, "user": true, "assistant": true, "tool": true}

// ValidateMessages checks the shape every stored revision must have. Messages are numbered
// from 1 in errors. Stricter training rules (a user turn followed by an assistant turn)
// apply at dataset build; whether every call got a result is a quality check, not a shape
// rule, so drafts with unanswered calls can still be stored and reviewed.
func ValidateMessages(msgs []Message) error {
	if len(msgs) == 0 {
		return fmt.Errorf("%w: no messages", ErrInvalidMessages)
	}
	bad := func(i int, format string, a ...any) error {
		return fmt.Errorf("%w: message %d: %s", ErrInvalidMessages, i+1, fmt.Sprintf(format, a...))
	}
	calls := map[string]bool{} // call id -> answered
	for i, m := range msgs {
		if !validRoles[m.Role] {
			return bad(i, "unknown role %q", m.Role)
		}
		if len(m.ToolCalls) > 0 && m.Role != "assistant" {
			return bad(i, "only assistant messages can make tool calls")
		}
		if m.ToolCallID != "" && m.Role != "tool" {
			return bad(i, "only tool messages answer a tool call")
		}
		if m.IsError && m.Role != "tool" {
			return bad(i, "only tool results can be marked as errors")
		}
		if m.Train != nil && m.Role != "assistant" {
			return bad(i, "the train flag applies only to assistant messages")
		}
		switch {
		case m.Role == "tool":
			if m.ToolCallID == "" {
				return bad(i, "tool result has no tool_call_id")
			}
			answered, ok := calls[m.ToolCallID]
			if !ok {
				return bad(i, "tool result for call %q, which no earlier assistant message made", m.ToolCallID)
			}
			if answered {
				return bad(i, "second tool result for call %q", m.ToolCallID)
			}
			calls[m.ToolCallID] = true
		case m.Role == "assistant" && len(m.ToolCalls) > 0:
			// Content is optional next to tool calls.
		case strings.TrimSpace(m.Content) == "":
			return bad(i, "empty content")
		}
		for j, c := range m.ToolCalls {
			if strings.TrimSpace(c.Name) == "" {
				return bad(i, "tool call %d has no name", j+1)
			}
			if c.ID == "" {
				return bad(i, "tool call %d (%s) has no id", j+1, c.Name)
			}
			if _, dup := calls[c.ID]; dup {
				return bad(i, "tool call id %q is used twice", c.ID)
			}
			var obj map[string]any
			if err := json.Unmarshal(c.Arguments, &obj); err != nil || obj == nil {
				return bad(i, "tool call %d (%s): arguments must be a JSON object", j+1, c.Name)
			}
			calls[c.ID] = false
		}
	}
	return nil
}

// AllText joins everything a record says, including tool-call names and arguments and tool
// results, for checks that must see all of it (secrets and personal data, banned patterns).
// For chat records it is the message contents joined by newlines.
func AllText(msgs []Message) string {
	var parts []string
	for _, m := range msgs {
		parts = append(parts, m.Content)
		for _, c := range m.ToolCalls {
			parts = append(parts, c.Name+" "+string(c.Arguments))
		}
	}
	return strings.Join(parts, "\n")
}

// IsSession reports whether messages contain tool calls or tool results.
func IsSession(msgs []Message) bool {
	for _, m := range msgs {
		if len(m.ToolCalls) > 0 || m.Role == "tool" {
			return true
		}
	}
	return false
}

func validateAuthor(a Author) error {
	if strings.TrimSpace(a.Name) == "" {
		return errors.New("author name is required")
	}
	switch a.Kind {
	case Human, Agent, System:
		return nil
	}
	return fmt.Errorf("unknown author kind %q", a.Kind)
}

// NewRecord is the input for CreateRecord.
type NewRecord struct {
	Messages   []Message
	Category   string
	Provenance Provenance
	ToolSet    string // hash of a stored tool set, for sessions
	// ID fixes the record id (fixtures that must be reproducible); empty means a new random id.
	ID string
}

// CreateRecord adds a draft record with its first revision. Agents may create drafts
// (variants); they may not edit or decide on existing records.
func (s *Store) CreateRecord(ctx context.Context, author Author, in NewRecord) (*Record, error) {
	if err := validateAuthor(author); err != nil {
		return nil, err
	}
	if err := s.checkReviewer(author); err != nil {
		return nil, err
	}
	if err := ValidateMessages(in.Messages); err != nil {
		return nil, err
	}
	if in.Provenance.Origin == "" {
		return nil, errors.New("provenance origin is required")
	}
	if in.ToolSet != "" {
		if _, err := s.ToolSet(ctx, in.ToolSet); err != nil {
			return nil, fmt.Errorf("tool set: %w", err)
		}
	}
	id := newID("r_")
	if in.ID != "" {
		if !strings.HasPrefix(in.ID, "r_") {
			return nil, fmt.Errorf("record id %q must start with r_", in.ID)
		}
		id = in.ID
	}
	now := s.ts()
	if in.Provenance.CreatedAt.IsZero() {
		in.Provenance.CreatedAt = parseTS(now)
	}
	err := s.inTx(ctx, func(tx *Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO records (@scols, id, state, category, provenance, tool_set, created_at, updated_at) VALUES (@svals, ?,?,?,?,?,?,?)`,
			id, StateDraft, in.Category, mustJSON(in.Provenance), in.ToolSet, now, now); err != nil {
			return err
		}
		rev, err := insertRevision(ctx, tx, id, 0, in.Messages, author, "", "created", now)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE records SET current_rev = ? WHERE @scope AND id = ?`, rev, id); err != nil {
			return err
		}
		return insertStateChange(ctx, tx, id, "", StateDraft, author, "created", 0, now)
	})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

func insertRevision(ctx context.Context, tx *Tx, recordID string, parent int64, msgs []Message, author Author, acceptedBy, reason, now string) (int64, error) {
	return insertID(ctx, tx,
		`INSERT INTO revisions (@scols, record_id, parent_id, messages, author, author_kind, author_via, author_display, accepted_by, reason, created_at) VALUES (@svals, ?,?,?,?,?,?,?,?,?,?)`,
		recordID, parent, mustJSON(msgs), author.Name, author.Kind, author.Via, author.Display, acceptedBy, reason, now)
}

func insertStateChange(ctx context.Context, tx *Tx, recordID string, from, to State, author Author, reason string, gv int, now string) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO state_changes (@scols, record_id, from_state, to_state, author, author_kind, author_via, author_display, reason, guideline_version, created_at) VALUES (@svals, ?,?,?,?,?,?,?,?,?,?)`,
		recordID, from, to, author.Name, author.Kind, author.Via, author.Display, reason, gv, now)
	return err
}

const recordCols = `r.id, r.state, r.category, r.provenance, r.current_rev, r.duplicate_of, r.tool_set, r.updated_at, v.messages`

func scanRecord(sc interface{ Scan(...any) error }) (*Record, error) {
	var r Record
	var prov, updated, msgs string
	if err := sc.Scan(&r.ID, &r.State, &r.Category, &prov, &r.RevisionID, &r.DuplicateOf, &r.ToolSet, &updated, &msgs); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(prov), &r.Provenance); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(msgs), &r.Messages); err != nil {
		return nil, err
	}
	r.UpdatedAt = parseTS(updated)
	return &r, nil
}

// Get returns a record with its current revision.
func (s *Store) Get(ctx context.Context, id string) (*Record, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+recordCols+` FROM records r JOIN revisions v ON @scope(v) AND v.id = r.current_rev WHERE @scope(r) AND r.id = ?`, id)
	r, err := scanRecord(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("record %s: %w", id, ErrNotFound)
	}
	return r, err
}

// Filter selects records for listing.
type Filter struct {
	States   []State
	Origin   Origin
	Category string
	IDs      []string
	Limit    int
}

// List returns records matching f, oldest first.
func (s *Store) List(ctx context.Context, f Filter) ([]*Record, error) {
	q := `SELECT ` + recordCols + ` FROM records r JOIN revisions v ON @scope(v) AND v.id = r.current_rev WHERE @scope(r)`
	var args []any
	if len(f.States) > 0 {
		q += ` AND r.state IN (` + placeholders(len(f.States)) + `)`
		for _, st := range f.States {
			args = append(args, st)
		}
	}
	if len(f.IDs) > 0 {
		q += ` AND r.id IN (` + placeholders(len(f.IDs)) + `)`
		for _, id := range f.IDs {
			args = append(args, id)
		}
	}
	if f.Origin != "" {
		q += ` AND ` + s.db.Dialect.jsonText("r.provenance", "origin") + ` = ?`
		args = append(args, f.Origin)
	}
	if f.Category != "" {
		q += ` AND r.category = ?`
		args = append(args, f.Category)
	}
	q += ` ORDER BY r.created_at, r.id`
	if f.Limit > 0 {
		q += fmt.Sprintf(` LIMIT %d`, f.Limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Record
	for rows.Next() {
		r, err := scanRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// AddRevision saves an edit as a new revision, keeping all earlier ones.
// Agents cannot edit directly: their changes go through proposals.
func (s *Store) AddRevision(ctx context.Context, author Author, id string, msgs []Message, reason string) (*Record, error) {
	if err := validateAuthor(author); err != nil {
		return nil, err
	}
	if author.Kind == Agent {
		return nil, fmt.Errorf("agents must submit proposals: %w", ErrHumanOnly)
	}
	if err := s.checkReviewer(author); err != nil {
		return nil, err
	}
	if err := ValidateMessages(msgs); err != nil {
		return nil, err
	}
	err := s.inTx(ctx, func(tx *Tx) error {
		var cur int64
		if err := tx.QueryRowContext(ctx, `SELECT current_rev FROM records WHERE @scope AND id = ?`, id).Scan(&cur); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("record %s: %w", id, ErrNotFound)
			}
			return err
		}
		return s.setCurrentRevision(ctx, tx, id, cur, msgs, author, "", reason)
	})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// setCurrentRevision writes a revision, points the record at it, and marks pending
// proposals against the old revision stale.
func (s *Store) setCurrentRevision(ctx context.Context, tx *Tx, id string, parent int64, msgs []Message, author Author, acceptedBy, reason string) error {
	now := s.ts()
	rev, err := insertRevision(ctx, tx, id, parent, msgs, author, acceptedBy, reason, now)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE records SET current_rev = ?, duplicate_of = '', updated_at = ? WHERE @scope AND id = ?`, rev, now, id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx,
		`UPDATE proposals SET status = ? WHERE @scope AND record_id = ? AND status = ? AND base_rev <> ?`,
		ProposalStale, id, ProposalPending, rev); err != nil {
		return err
	}
	// Check results and decisions describe the old text. Drop them all (including reviewer
	// overrides) and send the record back through the automatic checks and review.
	if _, err := tx.ExecContext(ctx, `DELETE FROM signals WHERE @scope AND record_id = ?`, id); err != nil {
		return err
	}
	var from State
	if err := tx.QueryRowContext(ctx, `SELECT state FROM records WHERE @scope AND id = ?`, id).Scan(&from); err != nil {
		return err
	}
	if from == StateDraft {
		return nil
	}
	gv, err := currentGuidelineVersion(ctx, tx, GuidelineReview)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE records SET state = ? WHERE @scope AND id = ?`, StateDraft, id); err != nil {
		return err
	}
	return insertStateChange(ctx, tx, id, from, StateDraft, RecheckAuthor, "new revision: automatic checks and review must run again", gv, now)
}

// RecheckAuthor is recorded when a new revision sends a record back to draft.
var RecheckAuthor = Author{Name: "curation", Kind: System}

// SetState moves a record to a new review state and records who, why, and under which
// guidelines version. Only humans can approve, reject, or request changes; agents cannot
// change state at all; rejecting requires a reason; contaminated records cannot be approved.
func (s *Store) SetState(ctx context.Context, author Author, id string, to State, reason string) error {
	if err := validateAuthor(author); err != nil {
		return err
	}
	if !to.Valid() {
		return fmt.Errorf("%w: %q", ErrInvalidState, to)
	}
	if author.Kind == Agent {
		return fmt.Errorf("agents cannot change review state: %w", ErrHumanOnly)
	}
	if err := s.checkReviewer(author); err != nil {
		return err
	}
	if (to == StateApproved || to == StateRejected || to == StateNeedsChanges) && author.Kind != Human {
		return fmt.Errorf("setting %s: %w", to, ErrHumanOnly)
	}
	if to == StateRejected && strings.TrimSpace(reason) == "" {
		return ErrReasonRequired
	}
	return s.inTx(ctx, func(tx *Tx) error {
		var from State
		if err := tx.QueryRowContext(ctx, `SELECT state FROM records WHERE @scope AND id = ?`, id).Scan(&from); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("record %s: %w", id, ErrNotFound)
			}
			return err
		}
		if to == StateApproved {
			var n int
			if err := tx.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM signals WHERE @scope AND record_id = ? AND kind = ?`, id, SignalContaminated).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return ErrContaminated
			}
			// Only records that passed the automatic checks (or had their flags overridden)
			// reach needs_review; approving from anywhere else would skip them.
			if from != StateNeedsReview {
				return fmt.Errorf("record %s is %s: %w", id, from, ErrNotReviewable)
			}
			if err := tx.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM signals WHERE @scope AND record_id = ? AND restored = 0 AND (kind IN (?, ?) OR (kind = ? AND value = 0))`,
				id, SignalRule, SignalDuplicate, SignalVerifier).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return ErrFlagged
			}
		}
		gv, err := currentGuidelineVersion(ctx, tx, GuidelineReview)
		if err != nil {
			return err
		}
		now := s.ts()
		if _, err := tx.ExecContext(ctx, `UPDATE records SET state = ?, updated_at = ? WHERE @scope AND id = ?`, to, now, id); err != nil {
			return err
		}
		return insertStateChange(ctx, tx, id, from, to, author, reason, gv, now)
	})
}

// ProposalInput is the input for CreateProposal.
type ProposalInput struct {
	RecordID    string
	BaseRev     int64
	Messages    []Message
	Explanation string
	BatchID     string
	Model       string
	CostUSD     float64
}

// CreateProposal stores a suggested edit. It does not change the record.
func (s *Store) CreateProposal(ctx context.Context, author Author, in ProposalInput) (*Proposal, error) {
	if err := validateAuthor(author); err != nil {
		return nil, err
	}
	if err := ValidateMessages(in.Messages); err != nil {
		return nil, err
	}
	rec, err := s.Get(ctx, in.RecordID)
	if err != nil {
		return nil, err
	}
	if in.BaseRev == 0 {
		in.BaseRev = rec.RevisionID
	}
	status := ProposalPending
	if in.BaseRev != rec.RevisionID {
		status = ProposalStale
	}
	pid, err := insertID(ctx, s.db,
		`INSERT INTO proposals (@scols, record_id, base_rev, messages, explanation, author, author_kind, author_via, author_display, batch_id, model, cost_usd, status, created_at) VALUES (@svals, ?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		in.RecordID, in.BaseRev, mustJSON(in.Messages), in.Explanation, author.Name, author.Kind, author.Via, author.Display, in.BatchID, in.Model, in.CostUSD, status, s.ts())
	if err != nil {
		return nil, err
	}
	return s.GetProposal(ctx, pid)
}

// AcceptProposal turns a pending proposal into a revision authored by the proposer and
// accepted by the reviewer. A proposal made against an older revision cannot be accepted.
func (s *Store) AcceptProposal(ctx context.Context, reviewer Author, pid int64) (*Record, error) {
	if err := validateAuthor(reviewer); err != nil {
		return nil, err
	}
	if reviewer.Kind != Human {
		return nil, fmt.Errorf("accepting a proposal: %w", ErrHumanOnly)
	}
	if err := s.checkReviewer(reviewer); err != nil {
		return nil, err
	}
	p, err := s.GetProposal(ctx, pid)
	if err != nil {
		return nil, err
	}
	err = s.inTx(ctx, func(tx *Tx) error {
		var status ProposalStatus
		var cur int64
		if err := tx.QueryRowContext(ctx, `SELECT p.status, r.current_rev FROM proposals p JOIN records r ON @scope(r) AND r.id = p.record_id WHERE @scope(p) AND p.id = ?`, pid).Scan(&status, &cur); err != nil {
			return err
		}
		if status == ProposalStale {
			return ErrStaleProposal
		}
		if status != ProposalPending {
			return ErrNotPending
		}
		if cur != p.BaseRev {
			if _, err := tx.ExecContext(ctx, `UPDATE proposals SET status = ? WHERE @scope AND id = ?`, ProposalStale, pid); err != nil {
				return err
			}
			return ErrStaleProposal
		}
		if _, err := tx.ExecContext(ctx, `UPDATE proposals SET status = ?, decided_by = ? WHERE @scope AND id = ?`, ProposalAccepted, reviewer.Name, pid); err != nil {
			return err
		}
		reason := "accepted proposal"
		if p.Explanation != "" {
			reason += ": " + p.Explanation
		}
		return s.setCurrentRevision(ctx, tx, p.RecordID, cur, p.Messages, p.Author, reviewer.Name, reason)
	})
	if errors.Is(err, ErrStaleProposal) {
		// The stale mark must persist even though the accept failed; the tx above
		// rolled back, so write it again outside it.
		s.db.ExecContext(ctx, `UPDATE proposals SET status = ? WHERE @scope AND id = ? AND status = ?`, ProposalStale, pid, ProposalPending)
	}
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, p.RecordID)
}

// RejectProposal discards a pending proposal.
func (s *Store) RejectProposal(ctx context.Context, reviewer Author, pid int64) error {
	if reviewer.Kind != Human {
		return fmt.Errorf("rejecting a proposal: %w", ErrHumanOnly)
	}
	if err := s.checkReviewer(reviewer); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE proposals SET status = ?, decided_by = ? WHERE @scope AND id = ? AND status = ?`,
		ProposalRejected, reviewer.Name, pid, ProposalPending)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotPending
	}
	return nil
}

const proposalCols = `id, record_id, base_rev, messages, explanation, author, author_kind, author_via, author_display, batch_id, model, cost_usd, status, decided_by, created_at`

func scanProposal(sc interface{ Scan(...any) error }) (*Proposal, error) {
	var p Proposal
	var msgs, created string
	if err := sc.Scan(&p.ID, &p.RecordID, &p.BaseRev, &msgs, &p.Explanation, &p.Author.Name, &p.Author.Kind, &p.Author.Via, &p.Author.Display,
		&p.BatchID, &p.Model, &p.CostUSD, &p.Status, &p.DecidedBy, &created); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(msgs), &p.Messages); err != nil {
		return nil, err
	}
	p.CreatedAt = parseTS(created)
	return &p, nil
}

// GetProposal returns one proposal.
func (s *Store) GetProposal(ctx context.Context, pid int64) (*Proposal, error) {
	p, err := scanProposal(s.db.QueryRowContext(ctx, `SELECT `+proposalCols+` FROM proposals WHERE @scope AND id = ?`, pid))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("proposal %d: %w", pid, ErrNotFound)
	}
	return p, err
}

// ProposalFilter selects proposals.
type ProposalFilter struct {
	RecordID string
	BatchID  string
	Status   ProposalStatus
}

// Proposals lists proposals matching f, oldest first.
func (s *Store) Proposals(ctx context.Context, f ProposalFilter) ([]*Proposal, error) {
	q := `SELECT ` + proposalCols + ` FROM proposals WHERE @scope`
	var args []any
	if f.RecordID != "" {
		q += ` AND record_id = ?`
		args = append(args, f.RecordID)
	}
	if f.BatchID != "" {
		q += ` AND batch_id = ?`
		args = append(args, f.BatchID)
	}
	if f.Status != "" {
		q += ` AND status = ?`
		args = append(args, f.Status)
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Proposal
	for rows.Next() {
		p, err := scanProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Revisions returns a record's revisions, oldest first.
func (s *Store) Revisions(ctx context.Context, id string) ([]Revision, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, record_id, parent_id, messages, author, author_kind, author_via, author_display, accepted_by, reason, created_at FROM revisions WHERE @scope AND record_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Revision
	for rows.Next() {
		var r Revision
		var msgs, created string
		if err := rows.Scan(&r.ID, &r.RecordID, &r.ParentID, &msgs, &r.Author.Name, &r.Author.Kind, &r.Author.Via, &r.Author.Display, &r.AcceptedBy, &r.Reason, &created); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(msgs), &r.Messages); err != nil {
			return nil, err
		}
		r.CreatedAt = parseTS(created)
		out = append(out, r)
	}
	return out, rows.Err()
}

// StateChanges returns a record's review history, oldest first.
func (s *Store) StateChanges(ctx context.Context, id string) ([]StateChange, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, record_id, from_state, to_state, author, author_kind, author_via, author_display, reason, guideline_version, created_at FROM state_changes WHERE @scope AND record_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StateChange
	for rows.Next() {
		var c StateChange
		var created string
		if err := rows.Scan(&c.ID, &c.RecordID, &c.From, &c.To, &c.Author.Name, &c.Author.Kind, &c.Author.Via, &c.Author.Display, &c.Reason, &c.GuidelineVersion, &created); err != nil {
			return nil, err
		}
		c.CreatedAt = parseTS(created)
		out = append(out, c)
	}
	return out, rows.Err()
}

// ErrDependedOn is returned for undoing something a later change depends on.
var ErrDependedOn = errors.New("a later change depends on it")

// DeleteUntouchedDraft removes a record exactly as it was created: still a draft, with its
// first revision only, no proposals and no review history beyond its creation. It undoes an
// agent's new draft; once anyone has worked on the record it answers ErrDependedOn and keeps it.
func (s *Store) DeleteUntouchedDraft(ctx context.Context, id string) error {
	return s.inTx(ctx, func(tx *Tx) error {
		var state State
		if err := tx.QueryRowContext(ctx, `SELECT state FROM records WHERE @scope AND id = ?`, id).Scan(&state); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("record %s: %w", id, ErrNotFound)
			}
			return err
		}
		var revs, changes, props int
		if err := tx.QueryRowContext(ctx, `SELECT
			(SELECT COUNT(*) FROM revisions WHERE @scope AND record_id = ?),
			(SELECT COUNT(*) FROM state_changes WHERE @scope AND record_id = ?),
			(SELECT COUNT(*) FROM proposals WHERE @scope AND record_id = ?)`, id, id, id).Scan(&revs, &changes, &props); err != nil {
			return err
		}
		if state != StateDraft || revs != 1 || changes != 1 || props != 0 {
			return fmt.Errorf("record %s: %w", id, ErrDependedOn)
		}
		for _, q := range []string{
			`DELETE FROM signals WHERE @scope AND record_id = ?`,
			`DELETE FROM state_changes WHERE @scope AND record_id = ?`,
			`UPDATE records SET current_rev = 0 WHERE @scope AND id = ?`,
			`DELETE FROM revisions WHERE @scope AND record_id = ?`,
			`DELETE FROM records WHERE @scope AND id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, q, id); err != nil {
				return err
			}
		}
		return nil
	})
}
