package sales

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Label-check flag names. Each blocks review like any quality flag.
const (
	FlagSchema          = "schema_invalid"
	FlagHasTier         = "label_has_tier"
	FlagUnknownIntent   = "unknown_intent"
	FlagPackID          = "invalid_pack_id"
	FlagUnknownEntity   = "unknown_entity"
	FlagEvidence        = "evidence_not_in_utterance"
	FlagWrongDate       = "wrong_date"
	FlagQuestions       = "too_many_questions"
	FlagGuessed         = "guessed_ambiguous"
	FlagExcluded        = "excluded_criterion"
	FlagMissingField    = "missing_field"
	FlagMismatch        = "label_mismatch"
	FlagUtteranceLength = "utterance_length"
	FlagRefusal         = "refusal"
	FlagCrossCheck      = "cross_check_disagrees" // review priority, not blocking
	FlagEvalOverlap     = "eval_overlap"
)

// Problem is one failed label check. Mutation is the 0-based mutation index, or -1.
type Problem struct {
	Flag     string `json:"flag"`
	Mutation int    `json:"mutation"`
	Detail   string `json:"detail"`
}

func (p Problem) String() string {
	if p.Mutation >= 0 {
		return fmt.Sprintf("%s (mutation %d): %s", p.Flag, p.Mutation+1, p.Detail)
	}
	return fmt.Sprintf("%s: %s", p.Flag, p.Detail)
}

// Expected is what code decided a scenario's label must be.
type Expected struct {
	Label Label `json:"label"`
	// Ambiguous lists the mentions the scenario made ambiguous on purpose (张主任 with two
	// people of that name and no scope to tell them apart): they must be asked about.
	Ambiguous []AmbiguousMention `json:"ambiguous,omitempty"`
	// Dates maps each date phrase the utterance must contain to the date it resolves to.
	Dates map[string]string `json:"dates,omitempty"`
}

// AmbiguousMention is a name that resolves to several people.
type AmbiguousMention struct {
	Mention    string   `json:"mention"`
	Candidates []string `json:"candidates"` // stakeholder ids
}

// CheckInput is everything a label check needs.
type CheckInput struct {
	Pack       *Pack
	Snapshot   *Snapshot
	Utterance  string
	RecordedAt time.Time
	Args       json.RawMessage // the propose_mutations arguments as stored
	// Expected is set for scenario-first records; nil for teacher-labelled ones (structure
	// checks only).
	Expected *Expected
	// SkipEquality skips comparing with Expected (a reviewer edited the label: their
	// judgment wins over the generated label, while every structural check still runs).
	SkipEquality bool
	// Length bounds for the utterance in characters (0: unchecked) and refusal patterns.
	MinChars, MaxChars int
	Refusals           []*regexp.Regexp
}

// CheckLabel runs the label checks and returns every problem found.
func CheckLabel(in CheckInput) []Problem {
	var out []Problem
	add := func(flag string, i int, format string, a ...any) {
		out = append(out, Problem{flag, i, fmt.Sprintf(format, a...)})
	}
	n := len([]rune(in.Utterance))
	if in.MinChars > 0 && n < in.MinChars || in.MaxChars > 0 && n > in.MaxChars {
		add(FlagUtteranceLength, -1, "utterance is %d characters (allowed %d–%d)", n, in.MinChars, in.MaxChars)
	}
	for _, re := range in.Refusals {
		if re.MatchString(in.Utterance) {
			add(FlagRefusal, -1, "utterance matches refusal pattern %q", re.String())
			break
		}
	}
	// Tiers are applied by code: a label never carries one.
	var loose struct {
		Mutations []map[string]any `json:"mutations"`
		Tier      any              `json:"tier"`
	}
	if err := json.Unmarshal(in.Args, &loose); err != nil {
		add(FlagSchema, -1, "arguments are not a JSON object: %v", err)
		return out
	}
	if loose.Tier != nil {
		add(FlagHasTier, -1, "the call sets a tier")
	}
	for i, m := range loose.Mutations {
		if _, ok := m["tier"]; ok {
			add(FlagHasTier, i, "mutation sets tier %v; tiers are applied by code", m["tier"])
		}
	}
	if err := ValidateArgs(in.Pack, in.Args); err != nil {
		add(FlagSchema, -1, "%v", err)
	}
	var l Label
	if err := json.Unmarshal(in.Args, &l); err != nil {
		add(FlagSchema, -1, "%v", err)
		return out
	}
	if in.Snapshot == nil {
		return out
	}
	s := in.Snapshot
	for i, m := range l.Mutations {
		intent, ok := IntentByName(m.Intent)
		if !ok {
			add(FlagUnknownIntent, i, "%q is not one of the 12 intents", m.Intent)
			continue
		}
		for _, need := range intent.Needs {
			if !hasField(m, need) {
				add(FlagMissingField, i, "%s needs %s", m.Intent, need)
			}
		}
		if m.Intent == "CloseTask" && m.Fields["task_status"] == "rescheduled" && m.DueDate == "" {
			add(FlagMissingField, i, "a rescheduled task needs due_date")
		}
		if m.DealID != "" {
			if _, ok := s.Deal(m.DealID); !ok {
				add(FlagUnknownEntity, i, "deal %s is not in the roster as of %s", m.DealID, s.AsOf.Format("2006-01-02 15:04"))
			}
		}
		for _, id := range []string{m.StakeholderID, m.Fields["corrects_stakeholder_id"]} {
			if id == "" {
				continue
			}
			if _, ok := s.Person(id); !ok {
				add(FlagUnknownEntity, i, "stakeholder %s is not in the roster as of %s", id, s.AsOf.Format("2006-01-02 15:04"))
			}
		}
		for _, p := range packIDProblems(in.Pack, m) {
			add(FlagPackID, i, "%s", p)
		}
		if c := m.Fields["criterion"]; c != "" {
			if cr, ok := in.Pack.Criterion(c); ok && cr.ExcludeFromTraining {
				add(FlagExcluded, i, "criterion %s %s is held out of training data", cr.ID, cr.Label)
			}
		}
		if f := m.Fields["person_field"]; f != "" {
			if pf, ok := in.Pack.PersonField(f); ok && pf.ExcludeFromTraining {
				add(FlagExcluded, i, "person field %s %s is held out of training data", pf.ID, pf.Label)
			}
		}
		if strings.TrimSpace(m.Evidence) == "" || !strings.Contains(in.Utterance, m.Evidence) {
			add(FlagEvidence, i, "evidence %q is not an exact part of the utterance", m.Evidence)
		}
		for _, d := range []string{m.DueDate, m.OccurredAt} {
			if d == "" {
				continue
			}
			if _, err := time.Parse("2006-01-02", d[:min(10, len(d))]); err != nil {
				add(FlagWrongDate, i, "%q is not a date", d)
			}
		}
	}
	if l.Question != nil && strings.TrimSpace(l.Question.Text) == "" {
		add(FlagQuestions, -1, "the question is empty")
	}
	if strings.Count(string(in.Args), `"question"`) > 1 {
		add(FlagQuestions, -1, "more than one clarifying question")
	}
	if in.Expected == nil {
		return out
	}
	// Dates resolve against recorded_at.
	for phrase, want := range in.Expected.Dates {
		for i, m := range l.Mutations {
			if m.DueDate != "" && strings.Contains(m.Evidence, phrase) && m.DueDate != want {
				add(FlagWrongDate, i, "%q from %s is %s, not %s", phrase, Day(in.RecordedAt), want, m.DueDate)
			}
		}
	}
	// An ambiguous mention must be asked about, not guessed.
	for _, a := range in.Expected.Ambiguous {
		for i, m := range l.Mutations {
			if strings.Contains(m.Evidence, a.Mention) && (contains(a.Candidates, m.StakeholderID) || m.StakeholderID == "" && m.DealID != "" && dealOfCandidate(s, a.Candidates, m.DealID)) {
				add(FlagGuessed, i, "%s could be %s; ask instead of picking %s", a.Mention, strings.Join(a.Candidates, " or "), firstNonEmpty(m.StakeholderID, m.DealID))
			}
		}
		if l.Question == nil {
			add(FlagGuessed, -1, "%s is ambiguous and the label asks no question", a.Mention)
		}
	}
	if !in.SkipEquality {
		if d := diffLabels(in.Expected.Label, l); d != "" {
			add(FlagMismatch, -1, "%s", d)
		}
	}
	return out
}

func dealOfCandidate(s *Snapshot, candidates []string, deal string) bool {
	d, ok := s.Deal(deal)
	if !ok {
		return false
	}
	n := 0
	for _, c := range candidates {
		if _, ok := d.Roles[c]; ok {
			n++
		}
	}
	return n == 1
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

func hasField(m Mutation, need string) bool {
	switch need {
	case "deal_id":
		return m.DealID != ""
	case "stakeholder_id":
		return m.StakeholderID != ""
	case "due_date":
		return m.DueDate != ""
	}
	if f, ok := strings.CutPrefix(need, "fields."); ok {
		return strings.TrimSpace(m.Fields[f]) != ""
	}
	return true
}

func packIDProblems(p *Pack, m Mutation) []string {
	var out []string
	check := func(field string, ok bool) {
		if v := m.Fields[field]; v != "" && !ok {
			out = append(out, fmt.Sprintf("%s %q is not in pack %s", field, v, p.Ref()))
		}
	}
	_, ok := p.Dimension(m.Fields["dimension"])
	check("dimension", ok)
	_, ok = p.Criterion(m.Fields["criterion"])
	check("criterion", ok)
	_, ok = p.PersonField(m.Fields["person_field"])
	check("person_field", ok)
	check("action_type", contains(p.ActionTypes, m.Fields["action_type"]))
	rok := false
	for _, r := range p.Roles {
		rok = rok || r.ID == m.Fields["role"]
	}
	check("role", rok)
	sok := false
	for _, st := range p.Stages {
		sok = sok || st.ID == m.Fields["stage"]
	}
	check("stage", sok)
	return out
}

// mutationKey is a mutation without its evidence text, for comparing labels.
func mutationKey(m Mutation) string {
	var f []string
	for _, k := range sortedKeys(m.Fields) {
		if k == "value" || k == "task" {
			continue // free text: wording may differ
		}
		f = append(f, k+"="+m.Fields[k])
	}
	return fmt.Sprintf("%s deal=%s person=%s due=%s {%s}", m.Intent, m.DealID, m.StakeholderID, m.DueDate, strings.Join(f, " "))
}

// diffLabels compares two labels up to mutation order and evidence wording.
func diffLabels(want, got Label) string {
	keys := func(l Label) []string {
		var out []string
		for _, m := range l.Mutations {
			out = append(out, mutationKey(m))
		}
		sort.Strings(out)
		return out
	}
	w, g := keys(want), keys(got)
	var miss, extra []string
	used := make([]bool, len(g))
	for _, k := range w {
		found := false
		for j, x := range g {
			if !used[j] && x == k {
				used[j], found = true, true
				break
			}
		}
		if !found {
			miss = append(miss, k)
		}
	}
	for j, x := range g {
		if !used[j] {
			extra = append(extra, x)
		}
	}
	var parts []string
	if len(miss) > 0 {
		parts = append(parts, "expected but missing: "+strings.Join(miss, "; "))
	}
	if len(extra) > 0 {
		parts = append(parts, "not expected: "+strings.Join(extra, "; "))
	}
	if (want.Question == nil) != (got.Question == nil) {
		parts = append(parts, map[bool]string{true: "expected a clarifying question", false: "asks a question the scenario doesn't need"}[want.Question != nil])
	}
	return strings.Join(parts, "; ")
}

// Flags returns the distinct flag names of problems.
func Flags(ps []Problem) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range ps {
		if !seen[p.Flag] {
			seen[p.Flag] = true
			out = append(out, p.Flag)
		}
	}
	return out
}
