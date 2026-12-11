package sales

import (
	"encoding/json"
	"sort"
	"strings"
)

// ItemScore is how one prediction did on one gold item.
type ItemScore struct {
	Item string `json:"item"`
	Pack string `json:"pack"`

	Expected  int `json:"expected"`  // expected mutations
	Predicted int `json:"predicted"` // predicted mutations
	Correct   int `json:"correct"`   // predicted mutations equal to an expected one (full key)

	// Per intent: true positives (full key), false positives, false negatives.
	ByIntent map[string]*IntentCounts `json:"by_intent"`

	IntentMatched int `json:"intent_matched"` // expected mutations paired with a predicted one of the same intent
	EntityOK      int `json:"entity_ok"`      // … whose deal and person are right
	FieldsOK      int `json:"fields_ok"`      // … whose fields are right (free text excepted)
	DateItems     int `json:"date_items"`     // … where the expected mutation has a date
	DateOK        int `json:"date_ok"`        // … and the date is right

	EvidenceTotal   int     `json:"evidence_total"`   // predicted mutations
	EvidenceValid   int     `json:"evidence_valid"`   // … whose evidence is part of the sentence
	EvidencePairs   int     `json:"evidence_pairs"`   // intent-paired mutations
	EvidenceOverlap float64 `json:"evidence_overlap"` // summed share of expected evidence covered

	Ambiguous        bool `json:"ambiguous"`
	Asked            bool `json:"asked"`
	Guessed          bool `json:"guessed"`
	UnneededQuestion bool `json:"unneeded_question"`

	TierTotal int `json:"tier_total"`
	TierOK    int `json:"tier_ok"`

	NoCall        bool `json:"no_call"`
	SchemaInvalid bool `json:"schema_invalid"`
	UnknownEntity bool `json:"unknown_entity"`
	TierInLabel   bool `json:"tier_in_label"`
	Exact         bool `json:"exact"`
}

// IntentCounts are true positives, false positives and false negatives.
type IntentCounts struct {
	TP int `json:"tp"`
	FP int `json:"fp"`
	FN int `json:"fn"`
}

// Invalid reports whether the call was unusable: no call, malformed, unknown entities or a tier.
func (s ItemScore) Invalid() bool {
	return s.NoCall || s.SchemaInvalid || s.UnknownEntity || s.TierInLabel
}

// ScoreItem compares a predicted propose_mutations call with a gold item's expected label.
// predicted is nil when the model made no call.
func ScoreItem(p *Pack, snap *Snapshot, it GoldItem, predicted json.RawMessage) ItemScore {
	exp := it.Expected
	sc := ItemScore{Item: it.ID, Pack: it.Pack, Expected: len(exp.Mutations), ByIntent: map[string]*IntentCounts{}, Ambiguous: len(it.Ambiguous) > 0}
	count := func(intent string) *IntentCounts {
		c := sc.ByIntent[intent]
		if c == nil {
			c = &IntentCounts{}
			sc.ByIntent[intent] = c
		}
		return c
	}
	expDry, _ := DryRun(p, snap, exp.Args())
	if predicted == nil {
		sc.NoCall = true
		for _, m := range exp.Mutations {
			count(m.Intent).FN++
			sc.TierTotal++
			if m.DueDate != "" {
				sc.DateItems++
			}
		}
		return sc
	}
	if ValidateArgs(p, predicted) != nil {
		sc.SchemaInvalid = true
	}
	var loose struct {
		Mutations []map[string]any `json:"mutations"`
		Tier      any              `json:"tier"`
	}
	json.Unmarshal(predicted, &loose)
	sc.TierInLabel = loose.Tier != nil
	for _, m := range loose.Mutations {
		if _, ok := m["tier"]; ok {
			sc.TierInLabel = true
		}
	}
	var pred Label
	json.Unmarshal(predicted, &pred)
	sc.Predicted = len(pred.Mutations)
	predDry, _ := DryRun(p, snap, predicted)
	if predDry != nil {
		for _, d := range predDry.Mutations {
			if d.Error == FlagUnknownEntity {
				sc.UnknownEntity = true
			}
		}
	}

	// Full-key pairing: the headline precision and recall.
	full := make([]bool, len(pred.Mutations))
	expFull := make([]bool, len(exp.Mutations))
	for i, e := range exp.Mutations {
		k := mutationKey(e)
		for j, m := range pred.Mutations {
			if !full[j] && mutationKey(m) == k {
				full[j], expFull[i] = true, true
				sc.Correct++
				count(e.Intent).TP++
				break
			}
		}
		if !expFull[i] {
			count(e.Intent).FN++
		}
	}
	for j, m := range pred.Mutations {
		if !full[j] {
			count(m.Intent).FP++
		}
	}

	// Intent pairing for the partial measures: full matches first, then same intent.
	paired := make([]int, len(exp.Mutations))
	used := make([]bool, len(pred.Mutations))
	for i := range paired {
		paired[i] = -1
	}
	for pass := 0; pass < 2; pass++ {
		for i, e := range exp.Mutations {
			if paired[i] >= 0 {
				continue
			}
			for j, m := range pred.Mutations {
				if used[j] || m.Intent != e.Intent || pass == 0 && mutationKey(m) != mutationKey(e) {
					continue
				}
				paired[i], used[j] = j, true
				break
			}
		}
	}
	for i, e := range exp.Mutations {
		if e.DueDate != "" {
			sc.DateItems++
		}
		sc.TierTotal++
		j := paired[i]
		if j < 0 {
			continue
		}
		m := pred.Mutations[j]
		sc.IntentMatched++
		if m.DealID == e.DealID && m.StakeholderID == e.StakeholderID {
			sc.EntityOK++
		}
		if fieldsKey(m) == fieldsKey(e) {
			sc.FieldsOK++
		}
		if e.DueDate != "" && m.DueDate == e.DueDate {
			sc.DateOK++
		}
		sc.EvidencePairs++
		sc.EvidenceOverlap += coverage(e.Evidence, m.Evidence)
		if expDry != nil && predDry != nil && i < len(expDry.Mutations) && j < len(predDry.Mutations) &&
			predDry.Mutations[j].Error == "" && predDry.Mutations[j].Tier == expDry.Mutations[i].Tier {
			sc.TierOK++
		}
	}
	for _, m := range pred.Mutations {
		sc.EvidenceTotal++
		if strings.TrimSpace(m.Evidence) != "" && strings.Contains(it.Utterance, m.Evidence) {
			sc.EvidenceValid++
		}
	}

	// Ambiguity: ask one question and name none of the candidates.
	if sc.Ambiguous {
		for _, a := range it.Ambiguous {
			for _, m := range pred.Mutations {
				if contains(a.Candidates, m.StakeholderID) || m.StakeholderID == "" && m.DealID != "" && strings.Contains(m.Evidence, a.Mention) && dealOfCandidate(snap, a.Candidates, m.DealID) {
					sc.Guessed = true
				}
			}
		}
		if pred.Question == nil {
			sc.Guessed = true
		}
		sc.Asked = pred.Question != nil && !sc.Guessed
	} else if pred.Question != nil {
		sc.UnneededQuestion = true
	}
	sc.Exact = !sc.SchemaInvalid && diffLabels(exp, pred) == ""
	return sc
}

// fieldsKey is a mutation's fields without free text.
func fieldsKey(m Mutation) string {
	var f []string
	for _, k := range sortedKeys(m.Fields) {
		if k != "value" && k != "task" {
			f = append(f, k+"="+m.Fields[k])
		}
	}
	return strings.Join(f, " ")
}

// coverage is the share of want's characters covered by the longest run they share with got.
func coverage(want, got string) float64 {
	w, g := []rune(want), []rune(got)
	if len(w) == 0 {
		return 1
	}
	best := 0
	prev := make([]int, len(g)+1)
	for i := 1; i <= len(w); i++ {
		cur := make([]int, len(g)+1)
		for j := 1; j <= len(g); j++ {
			if w[i-1] == g[j-1] {
				cur[j] = prev[j-1] + 1
				best = max(best, cur[j])
			}
		}
		prev = cur
	}
	return float64(best) / float64(len(w))
}

// Metrics summarize item scores.
type Metrics struct {
	Items     int     `json:"items"`
	Expected  int     `json:"expected"`
	Predicted int     `json:"predicted"`
	Correct   int     `json:"correct"`
	Precision float64 `json:"precision"`
	Recall    float64 `json:"recall"`
	F1        float64 `json:"f1"`

	ByIntent map[string]IntentF1 `json:"by_intent"`

	EntityAccuracy float64 `json:"entity_accuracy"`
	FieldAccuracy  float64 `json:"field_accuracy"`
	DateAccuracy   float64 `json:"date_accuracy"`

	EvidenceValid   float64 `json:"evidence_valid"`
	EvidenceOverlap float64 `json:"evidence_overlap"`

	AmbiguousItems   int     `json:"ambiguous_items"`
	AskedRate        float64 `json:"asked_rate"`
	GuessedRate      float64 `json:"guessed_rate"`
	ClearItems       int     `json:"clear_items"`
	UnneededQuestion float64 `json:"unneeded_question_rate"`

	TierAgreement float64 `json:"tier_agreement"`

	NoCallRate        float64 `json:"no_call_rate"`
	SchemaInvalidRate float64 `json:"schema_invalid_rate"`
	UnknownEntityRate float64 `json:"unknown_entity_rate"`
	TierInLabelRate   float64 `json:"tier_in_label_rate"`
	InvalidRate       float64 `json:"invalid_rate"`

	ExactMatch float64 `json:"exact_match"`
}

// IntentF1 is precision, recall and F1 for one intent.
type IntentF1 struct {
	IntentCounts
	Precision float64 `json:"precision"`
	Recall    float64 `json:"recall"`
	F1        float64 `json:"f1"`
}

// ExtractionMetrics are one model's metrics overall and per pack.
type ExtractionMetrics struct {
	Overall Metrics            `json:"overall"`
	ByPack  map[string]Metrics `json:"by_pack"`
}

func ratio(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return float64(a) / float64(b)
}

func prf(tp, fp, fn int) (float64, float64, float64) {
	p, r := ratio(tp, tp+fp), ratio(tp, tp+fn)
	if tp+fp == 0 && tp+fn == 0 {
		p, r = 1, 1 // nothing expected, nothing proposed: right
	}
	if p+r == 0 {
		return p, r, 0
	}
	return p, r, 2 * p * r / (p + r)
}

// Summarize turns item scores into metrics.
func Summarize(scores []ItemScore) Metrics {
	var m Metrics
	intents := map[string]*IntentCounts{}
	var matched, entOK, fieldOK, dateItems, dateOK, evTotal, evValid, evPairs, tierTotal, tierOK int
	var overlap float64
	var asked, guessed, unneeded, noCall, schema, unknown, tier, invalid, exact int
	for _, s := range scores {
		m.Items++
		m.Expected += s.Expected
		m.Predicted += s.Predicted
		m.Correct += s.Correct
		for k, c := range s.ByIntent {
			t := intents[k]
			if t == nil {
				t = &IntentCounts{}
				intents[k] = t
			}
			t.TP, t.FP, t.FN = t.TP+c.TP, t.FP+c.FP, t.FN+c.FN
		}
		matched += s.IntentMatched
		entOK += s.EntityOK
		fieldOK += s.FieldsOK
		dateItems += s.DateItems
		dateOK += s.DateOK
		evTotal += s.EvidenceTotal
		evValid += s.EvidenceValid
		evPairs += s.EvidencePairs
		overlap += s.EvidenceOverlap
		tierTotal += s.TierTotal
		tierOK += s.TierOK
		if s.Ambiguous {
			m.AmbiguousItems++
			if s.Asked {
				asked++
			}
			if s.Guessed {
				guessed++
			}
		} else {
			m.ClearItems++
			if s.UnneededQuestion {
				unneeded++
			}
		}
		for _, x := range []struct {
			b bool
			n *int
		}{{s.NoCall, &noCall}, {s.SchemaInvalid, &schema}, {s.UnknownEntity, &unknown}, {s.TierInLabel, &tier}, {s.Invalid(), &invalid}, {s.Exact, &exact}} {
			if x.b {
				*x.n++
			}
		}
	}
	m.Precision, m.Recall, m.F1 = prf(m.Correct, m.Predicted-m.Correct, m.Expected-m.Correct)
	m.ByIntent = map[string]IntentF1{}
	for k, c := range intents {
		f := IntentF1{IntentCounts: *c}
		f.Precision, f.Recall, f.F1 = prf(c.TP, c.FP, c.FN)
		m.ByIntent[k] = f
	}
	m.EntityAccuracy, m.FieldAccuracy, m.DateAccuracy = ratio(entOK, matched), ratio(fieldOK, matched), ratio(dateOK, dateItems)
	m.EvidenceValid = ratio(evValid, evTotal)
	if evPairs > 0 {
		m.EvidenceOverlap = overlap / float64(evPairs)
	}
	m.AskedRate, m.GuessedRate = ratio(asked, m.AmbiguousItems), ratio(guessed, m.AmbiguousItems)
	m.UnneededQuestion = ratio(unneeded, m.ClearItems)
	m.TierAgreement = ratio(tierOK, tierTotal)
	m.NoCallRate, m.SchemaInvalidRate, m.UnknownEntityRate, m.TierInLabelRate = ratio(noCall, m.Items), ratio(schema, m.Items), ratio(unknown, m.Items), ratio(tier, m.Items)
	m.InvalidRate, m.ExactMatch = ratio(invalid, m.Items), ratio(exact, m.Items)
	return m
}

// Aggregate summarizes scores overall and per pack.
func Aggregate(scores []ItemScore) ExtractionMetrics {
	byPack := map[string][]ItemScore{}
	for _, s := range scores {
		byPack[s.Pack] = append(byPack[s.Pack], s)
	}
	out := ExtractionMetrics{Overall: Summarize(scores), ByPack: map[string]Metrics{}}
	for k, v := range byPack {
		out.ByPack[k] = Summarize(v)
	}
	return out
}

// Pooled summarizes the scores of the given packs together.
func Pooled(scores []ItemScore, packs []string) Metrics {
	var sel []ItemScore
	for _, s := range scores {
		if contains(packs, s.Pack) {
			sel = append(sel, s)
		}
	}
	return Summarize(sel)
}

// PackNames lists the packs in scores, sorted.
func PackNames(scores []ItemScore) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range scores {
		if !seen[s.Pack] {
			seen[s.Pack] = true
			out = append(out, s.Pack)
		}
	}
	sort.Strings(out)
	return out
}
