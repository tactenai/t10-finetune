package datasets

import (
	"context"
	"encoding/json"
	"io"
	"sort"

	"t10-finetune/internal/curation"
)

// PreferencePair is one reviewer judgement between two agent proposals for the same record
// and base revision: the accepted one is preferred over the rejected one. Prompt is what
// both share; Chosen and Rejected are where they differ.
type PreferencePair struct {
	Prompt   []curation.Message `json:"prompt"`
	Chosen   []curation.Message `json:"chosen"`
	Rejected []curation.Message `json:"rejected"`
	Meta     PairMeta           `json:"meta"`
}

// PairMeta ties a pair to its decisions.
type PairMeta struct {
	RecordID            string `json:"record_id"`
	BaseRevision        int64  `json:"base_revision"`
	ChosenProposal      int64  `json:"chosen_proposal"`
	RejectedProposal    int64  `json:"rejected_proposal"`
	AcceptedBy          string `json:"accepted_by"`
	RejectedBy          string `json:"rejected_by"`
	ChosenExplanation   string `json:"chosen_explanation,omitempty"`
	RejectedExplanation string `json:"rejected_explanation,omitempty"`
	ToolSet             string `json:"tool_set,omitempty"`
}

// PreferencePairs pairs every accepted proposal with every rejected proposal made against the
// same record and base revision, for records that are currently approved. Stale and pending
// proposals are never used, and proposals against different revisions are never paired.
func PreferencePairs(ctx context.Context, s *curation.Store) ([]PreferencePair, error) {
	props, err := s.Proposals(ctx, curation.ProposalFilter{})
	if err != nil {
		return nil, err
	}
	type key struct {
		rec string
		rev int64
	}
	accepted, rejected := map[key][]*curation.Proposal{}, map[key][]*curation.Proposal{}
	for _, p := range props {
		k := key{p.RecordID, p.BaseRev}
		switch p.Status {
		case curation.ProposalAccepted:
			accepted[k] = append(accepted[k], p)
		case curation.ProposalRejected:
			rejected[k] = append(rejected[k], p)
		}
	}
	var keys []key
	for k := range accepted {
		if len(rejected[k]) > 0 {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].rec != keys[j].rec {
			return keys[i].rec < keys[j].rec
		}
		return keys[i].rev < keys[j].rev
	})
	var out []PreferencePair
	for _, k := range keys {
		rec, err := s.Get(ctx, k.rec)
		if err != nil || rec.State != curation.StateApproved {
			continue
		}
		for _, a := range accepted[k] {
			for _, r := range rejected[k] {
				n := commonPrefix(a.Messages, r.Messages)
				out = append(out, PreferencePair{
					Prompt: a.Messages[:n], Chosen: a.Messages[n:], Rejected: r.Messages[n:],
					Meta: PairMeta{RecordID: k.rec, BaseRevision: k.rev, ChosenProposal: a.ID, RejectedProposal: r.ID,
						AcceptedBy: a.DecidedBy, RejectedBy: r.DecidedBy, ChosenExplanation: a.Explanation, RejectedExplanation: r.Explanation, ToolSet: rec.ToolSet},
				})
			}
		}
	}
	return out, nil
}

func commonPrefix(a, b []curation.Message) int {
	n := 0
	for n < len(a) && n < len(b) {
		ja, _ := json.Marshal(a[n])
		jb, _ := json.Marshal(b[n])
		if string(ja) != string(jb) {
			break
		}
		n++
	}
	return n
}

// WritePreferencePairs writes pairs as JSONL.
func WritePreferencePairs(w io.Writer, pairs []PreferencePair) error {
	enc := json.NewEncoder(w)
	for _, p := range pairs {
		if err := enc.Encode(p); err != nil {
			return err
		}
	}
	return nil
}
