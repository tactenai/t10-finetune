// Package salesreview shows sales extraction records in the review app and re-checks label
// edits (reviewapp.Extraction), for the CLI's app and the t10 module alike.
package salesreview

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/quality"
	"t10-finetune/internal/reviewapp"
	"t10-finetune/internal/sales"
)

// salesReview implements reviewapp.Extraction for a sales project.
type salesReview struct{ env *harness.SalesEnv }

// For is the extraction review for a project with these quality settings, or nil when the
// project has no sales packs.
func For(qc quality.Config) reviewapp.Extraction {
	if qc.Extraction.Packs == "" {
		return nil
	}
	return salesReview{env: harness.NewSalesEnv(qc)}
}

func (v salesReview) View(ctx context.Context, r *curation.Record) (*reviewapp.ExtractionView, error) {
	if r.Provenance.Pack == "" {
		return nil, nil
	}
	p, snap, err := v.env.Snapshot(r)
	if err != nil {
		return &reviewapp.ExtractionView{Problems: []string{err.Error()}}, nil
	}
	var user string
	var args json.RawMessage
	for _, m := range r.Messages {
		if m.Role == "user" && user == "" {
			user = m.Content
		}
		for _, c := range m.ToolCalls {
			if c.Name == sales.ToolName {
				args = c.Arguments
			}
		}
	}
	at, utt, err := sales.ParseUserMessage(user)
	if err != nil {
		return &reviewapp.ExtractionView{Problems: []string{err.Error()}}, nil
	}
	view := &reviewapp.ExtractionView{RecordedAt: at.In(sales.CST).Format("2006-01-02 15:04 ") + sales.WeekdayName(at), Labeler: r.Provenance.Labeler,
		World: r.Provenance.World, Pack: fmt.Sprintf("%s@%d", r.Provenance.Pack, r.Provenance.PackVersion), Scope: "spoken from the home thread"}
	if r.Provenance.TaskID != "" {
		if t, ok, _ := v.env.Task(r.Provenance.TaskID); ok {
			var ea harness.ExtractionArgs
			if json.Unmarshal(t.VerifierArgs, &ea) == nil {
				switch ea.Scope.Kind {
				case "deal":
					view.Scope = "spoken with deal " + dealName(snap, ea.Scope.DealID) + " open"
				case "meeting":
					view.Scope = "spoken from the meeting card: " + personName(snap, ea.Scope.StakeholderID) + ", " + dealName(snap, ea.Scope.DealID)
				}
			}
		}
	}
	var l sales.Label
	json.Unmarshal(args, &l)
	dry, _ := sales.DryRun(p, snap, args)
	var evidence []string
	for i, m := range l.Mutations {
		row := reviewapp.MutationRow{N: i + 1, Intent: m.Intent, Due: m.DueDate, Evidence: m.Evidence}
		if dry != nil && i < len(dry.Mutations) {
			row.Tier, row.Error = string(dry.Mutations[i].Tier), dry.Mutations[i].Error
		}
		if m.DealID != "" {
			row.Targets = append(row.Targets, dealName(snap, m.DealID))
		}
		if m.StakeholderID != "" {
			row.Targets = append(row.Targets, personName(snap, m.StakeholderID))
		}
		for _, k := range sortedFieldKeys(m.Fields) {
			val := m.Fields[k]
			switch k {
			case "dimension":
				if d, ok := p.Dimension(val); ok {
					val += " " + d.Label
				}
			case "stage":
				val += " " + p.StageLabel(val)
			case "corrects_stakeholder_id":
				val = personName(snap, val)
			}
			row.Fields = append(row.Fields, k+": "+val)
		}
		view.Mutations = append(view.Mutations, row)
		evidence = append(evidence, m.Evidence)
	}
	if l.Question != nil {
		view.Question = &reviewapp.QuestionView{Text: l.Question.Text, Reason: l.Question.Reason, Options: l.Question.Options}
	}
	view.Utterance = highlight(utt, evidence)
	probs, err := v.env.Problems(ctx, r, r.Messages, true) // equality with the generated label shows as a quality flag
	if err == nil {
		for _, pr := range probs {
			view.Problems = append(view.Problems, pr.String())
		}
	}
	return view, nil
}

func (v salesReview) CheckEdit(ctx context.Context, r *curation.Record, msgs []curation.Message) error {
	if r.Provenance.Pack == "" {
		return nil
	}
	probs, err := v.env.Problems(ctx, r, msgs, true)
	if err != nil {
		return err
	}
	if len(probs) == 0 {
		return nil
	}
	var parts []string
	for _, p := range probs {
		parts = append(parts, p.String())
	}
	return fmt.Errorf("%w: %s", reviewapp.ErrLabelCheck, strings.Join(parts, "; "))
}

func dealName(s *sales.Snapshot, id string) string {
	if d, ok := s.Deal(id); ok {
		return d.Account + " · " + d.Product + " · " + id
	}
	return id + " (not in the roster)"
}

func personName(s *sales.Snapshot, id string) string {
	if p, ok := s.Person(id); ok {
		return p.Name + "（" + p.CallName + "）· " + id
	}
	return id + " (not in the roster)"
}

func sortedFieldKeys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// highlight splits the utterance into plain text and evidence spans (first occurrence each).
func highlight(u string, evidence []string) []reviewapp.Segment {
	rs := []rune(u)
	mark := make([]int, len(rs))
	for i, e := range evidence {
		if e == "" {
			continue
		}
		if k := strings.Index(u, e); k >= 0 {
			start := len([]rune(u[:k]))
			for j := start; j < start+len([]rune(e)) && j < len(rs); j++ {
				if mark[j] == 0 {
					mark[j] = i + 1
				}
			}
		}
	}
	var out []reviewapp.Segment
	for i := 0; i < len(rs); {
		j := i
		for j < len(rs) && mark[j] == mark[i] {
			j++
		}
		out = append(out, reviewapp.Segment{Text: string(rs[i:j]), N: mark[i]})
		i = j
	}
	return out
}
