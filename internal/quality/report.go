package quality

import (
	"context"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"

	"t10-finetune/internal/curation"
)

// Report summarizes the curation store for people deciding what to do next.
type Report struct {
	Total       int             `json:"total"`
	ByState     map[string]int  `json:"by_state"`
	ByOrigin    map[string]int  `json:"by_origin"`
	ByFlag      map[string]int  `json:"by_flag"`
	Scores      [5]int          `json:"score_histogram"` // records scored 1..5 (rounded)
	LowQuality  int             `json:"low_quality"`
	Coverage    []CoverageEntry `json:"coverage"`
	Audit       AuditStats      `json:"audit"`
	LLMSpendUSD float64         `json:"llm_spend_usd"`
}

// CoverageEntry compares approved records in a category with its target.
type CoverageEntry struct {
	Category string `json:"category"`
	Approved int    `json:"approved"`
	Total    int    `json:"total"`
	Target   int    `json:"target"`
	Below    bool   `json:"below_target"`
}

// AuditStats is how reviewers judged the random sample of high-scoring records.
// A high rejection rate means the judge or rubric needs fixing.
type AuditStats struct {
	Sampled  int     `json:"sampled"`
	Decided  int     `json:"decided"`
	Rejected int     `json:"rejected"`
	Rate     float64 `json:"rejection_rate"`
}

// BuildReport computes the report. Coverage targets come from cfg.Coverage.
func BuildReport(ctx context.Context, s *curation.Store, cfg Config) (*Report, error) {
	recs, err := s.List(ctx, curation.Filter{})
	if err != nil {
		return nil, err
	}
	rep := &Report{ByState: map[string]int{}, ByOrigin: map[string]int{}, ByFlag: map[string]int{}}
	cov := map[string]*CoverageEntry{}
	for cat, target := range cfg.Coverage {
		cov[cat] = &CoverageEntry{Category: cat, Target: target}
	}
	for _, r := range recs {
		rep.Total++
		rep.ByState[string(r.State)]++
		rep.ByOrigin[string(r.Provenance.Origin)]++
		st, err := Status(ctx, s, r)
		if err != nil {
			return nil, err
		}
		for _, f := range st.Flags {
			rep.ByFlag[f]++
		}
		if st.HasScore {
			i := int(math.Round(st.Score)) - 1
			if i >= 0 && i < 5 {
				rep.Scores[i]++
			}
			if st.Score < cfg.LowScore {
				rep.LowQuality++
			}
		}
		if st.Audit {
			rep.Audit.Sampled++
			if r.State == curation.StateApproved || r.State == curation.StateRejected {
				rep.Audit.Decided++
			}
			if r.State == curation.StateRejected {
				rep.Audit.Rejected++
			}
		}
		cat := r.Category
		if cat == "" {
			cat = "(none)"
		}
		e, ok := cov[cat]
		if !ok {
			e = &CoverageEntry{Category: cat}
			cov[cat] = e
		}
		e.Total++
		if r.State == curation.StateApproved {
			e.Approved++
		}
	}
	if rep.Audit.Decided > 0 {
		rep.Audit.Rate = float64(rep.Audit.Rejected) / float64(rep.Audit.Decided)
	}
	for _, e := range cov {
		e.Below = e.Target > 0 && e.Approved < e.Target
		rep.Coverage = append(rep.Coverage, *e)
	}
	sort.Slice(rep.Coverage, func(i, j int) bool { return rep.Coverage[i].Category < rep.Coverage[j].Category })
	if rep.LLMSpendUSD, err = s.LLMSpend(ctx, ""); err != nil {
		return nil, err
	}
	return rep, nil
}

// Print writes the report as plain text.
func (r *Report) Print(w io.Writer) {
	fmt.Fprintf(w, "Records: %d\n", r.Total)
	fmt.Fprintf(w, "\nBy state:\n%s", table(r.ByState))
	fmt.Fprintf(w, "\nBy origin:\n%s", table(r.ByOrigin))
	if len(r.ByFlag) > 0 {
		fmt.Fprintf(w, "\nOpen flags:\n%s", table(r.ByFlag))
	}
	fmt.Fprintf(w, "\nJudge scores (1-5): ")
	for i, n := range r.Scores {
		fmt.Fprintf(w, "%d:%d ", i+1, n)
	}
	fmt.Fprintf(w, "\nLow quality: %d\n", r.LowQuality)
	fmt.Fprintf(w, "\nCoverage (approved / total, target):\n")
	for _, c := range r.Coverage {
		mark := ""
		if c.Below {
			mark = "  << below target"
		}
		target := "-"
		if c.Target > 0 {
			target = fmt.Sprint(c.Target)
		}
		fmt.Fprintf(w, "  %-20s %4d / %-4d target %s%s\n", c.Category, c.Approved, c.Total, target, mark)
	}
	fmt.Fprintf(w, "\nAudit sample: %d sampled, %d decided, %d rejected (rejection rate %.0f%%)\n",
		r.Audit.Sampled, r.Audit.Decided, r.Audit.Rejected, 100*r.Audit.Rate)
	fmt.Fprintf(w, "Model spend so far: $%.4f\n", r.LLMSpendUSD)
}

func table(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "  %-28s %d\n", k, m[k])
	}
	return b.String()
}
