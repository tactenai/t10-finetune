package reviewapp

import (
	"context"
	"errors"

	"t10-finetune/internal/curation"
)

// Extraction shows and re-checks sales extraction records. ft sets it for projects with
// sales packs; nil leaves records as plain sessions.
type Extraction interface {
	// View returns the extraction view of a record, or nil if it isn't an extraction record.
	View(ctx context.Context, r *curation.Record) (*ExtractionView, error)
	// CheckEdit runs the label checks on a proposed revision; an error refuses the edit.
	CheckEdit(ctx context.Context, r *curation.Record, msgs []curation.Message) error
}

// ErrLabelCheck wraps a refused label edit.
var ErrLabelCheck = errors.New("the edited label fails the label checks")

// ExtractionView is the utterance with its evidence highlighted and the proposed mutations
// with names resolved and the tier code would apply.
type ExtractionView struct {
	Utterance  []Segment
	RecordedAt string
	Scope      string
	Mutations  []MutationRow
	Question   *QuestionView
	Labeler    string // "code" or "teacher:<model>"
	World      string
	Pack       string
	Problems   []string // current label-check failures
}

// Segment is part of the utterance; N > 0 marks evidence for mutation N.
type Segment struct {
	Text string
	N    int
}

// MutationRow is one proposed mutation.
type MutationRow struct {
	N        int
	Intent   string
	Tier     string // from the dry run
	Error    string // unknown_entity and the like
	Targets  []string
	Fields   []string
	Due      string
	Evidence string
}

// QuestionView is the clarifying question.
type QuestionView struct {
	Text    string
	Reason  string
	Options []string
}
