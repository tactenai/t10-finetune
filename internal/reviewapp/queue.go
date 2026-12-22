package reviewapp

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"hash/fnv"
	"sort"
	"strings"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/quality"
)

// QueueOptions filters and tunes the review queue.
type QueueOptions struct {
	State     curation.State // default needs_review
	Origin    curation.Origin
	Category  string
	Flag      string  // match a flag or restored flag name, e.g. "refusal"
	LowScore  float64 // scores below this are "low"; default 3
	HighScore float64 // scores at or above this are "high" and eligible for audit; default 4
	AuditRate float64 // share of high-scoring records sampled for audit; 0 = none
}

// Item is one queue entry with why it is where it is.
type Item struct {
	Record *curation.Record
	Status quality.RecordStatus
	Reason string
	rank   float64
}

// Queue returns records awaiting review, most in need of human judgment first:
// signal disagreement (a reviewer restored a flag the judge also likes, or vice versa),
// then low judge scores, then unscored, then the audit sample of high scorers, then the rest.
// High-scoring records are sampled for audit at AuditRate; the sample is recorded so it is
// stable across calls and visible in the quality report.
func Queue(ctx context.Context, s *curation.Store, o QueueOptions) ([]Item, error) {
	if o.State == "" {
		o.State = curation.StateNeedsReview
	}
	if o.LowScore == 0 {
		o.LowScore = 3
	}
	if o.HighScore == 0 {
		o.HighScore = 4
	}
	recs, err := s.List(ctx, curation.Filter{States: []curation.State{o.State}, Origin: o.Origin, Category: o.Category})
	if err != nil {
		return nil, err
	}
	var out []Item
	for _, r := range recs {
		sigs, err := s.Signals(ctx, r.ID)
		if err != nil {
			return nil, err
		}
		st := quality.StatusFrom(sigs)
		if o.Flag != "" && !hasFlag(st, o.Flag) {
			continue
		}
		high := st.HasScore && st.Score >= o.HighScore
		if high && !st.Audit && o.AuditRate > 0 && sampled(r.ID, o.AuditRate) {
			if err := s.PutSignal(ctx, curation.Signal{RecordID: r.ID, Kind: curation.SignalAudit, Name: "sample", Value: st.Score}); err != nil {
				return nil, err
			}
			st.Audit = true
		}
		it := Item{Record: r, Status: st}
		switch {
		case len(st.Priority) > 0:
			it.rank, it.Reason = -1, strings.Join(st.Priority, "; ")
		case len(st.Restored) > 0 && (high || !st.HasScore):
			it.rank, it.Reason = 0, "signals disagree: flag overridden ("+strings.Join(st.Restored, ", ")+")"
		case len(st.Restored) > 0:
			it.rank, it.Reason = 0.5, "flag overridden and low score"
		case st.HasScore && st.Score < o.LowScore:
			it.rank, it.Reason = 1+st.Score/10, "low judge score"
		case !st.HasScore:
			it.rank, it.Reason = 2, "not scored"
		case st.Audit:
			it.rank, it.Reason = 3, "audit sample of a high score"
		default:
			it.rank, it.Reason = 4+st.Score/10, "scored"
		}
		out = append(out, it)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].rank < out[j].rank })
	return out, nil
}

func hasFlag(st quality.RecordStatus, name string) bool {
	for _, f := range append(append([]string{}, st.Flags...), st.Restored...) {
		if f == name || strings.HasSuffix(f, ":"+name) {
			return true
		}
	}
	return false
}

// sampled deterministically picks about rate of ids.
func sampled(id string, rate float64) bool {
	h := fnv.New32a()
	h.Write([]byte("audit:" + id))
	return float64(h.Sum32())/float64(^uint32(0)) < rate
}

// Assignee is which of reviewers a waiting record is shared out to: the same one every time,
// and when the list changes only the records of the reviewer added or removed move
// (rendezvous hashing). With no reviewers it is "".
func Assignee(id string, reviewers []string) string {
	best, top := "", uint64(0)
	for _, r := range reviewers {
		sum := sha256.Sum256([]byte("assign:" + r + "\x00" + id))
		if v := binary.BigEndian.Uint64(sum[:8]); best == "" || v > top {
			best, top = r, v
		}
	}
	return best
}

// ShareOf keeps the items shared out to reviewer among reviewers.
func ShareOf(items []Item, reviewer string, reviewers []string) []Item {
	var out []Item
	for _, it := range items {
		if Assignee(it.Record.ID, reviewers) == reviewer {
			out = append(out, it)
		}
	}
	return out
}
