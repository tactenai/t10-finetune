package quality

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/scan"
)

// Config controls the quality pass. Load it from configs/quality.yaml.
type Config struct {
	// NearDupThreshold is the estimated similarity at or above which records are duplicates.
	NearDupThreshold float64 `yaml:"near_dup_threshold"`
	Rules            Rules   `yaml:"rules"`
	// EvalSets are JSONL files of evaluation records ({"id","messages"}) that training data
	// must not overlap: external test sets and the sanity set.
	EvalSets []string `yaml:"eval_sets"`
	// HeldOutTasks are rollout task sets (JSONL with a "task" field) kept for evaluation;
	// sessions whose task matches one are contaminated.
	HeldOutTasks []string `yaml:"held_out_tasks"`
	// TaskSets are task files (JSONL) that sessions name in provenance.task_id; their
	// verifiers check the sessions. Sandboxes is the sandbox config they run in.
	TaskSets               []string `yaml:"task_sets"`
	Sandboxes              string   `yaml:"sandboxes"`
	ContaminationThreshold float64  `yaml:"contamination_threshold"`
	// LowScore: judge scores (1–5) below this are flagged low-quality for reviewers.
	LowScore float64 `yaml:"low_score"`
	// Coverage maps category → target number of approved records.
	Coverage map[string]int `yaml:"coverage"`
	// AuditRate is the share of high-scoring records drawn into the review queue as an audit.
	AuditRate float64 `yaml:"audit_rate"`
	// HeldOutPacks are sales packs whose records may only be used for evaluation: a dataset
	// build refuses them.
	HeldOutPacks []string `yaml:"held_out_packs"`
	// StrictBuilds makes a dataset build fail, naming the record, when an approved record
	// would be left out for evaluation overlap, instead of leaving it out silently.
	StrictBuilds bool `yaml:"strict_builds"`
	// Extraction configures sales extraction records (see docs/sales.md).
	Extraction ExtractionConfig `yaml:"extraction"`
}

// ExtractionConfig locates the sales packs and worlds and bounds utterance length.
type ExtractionConfig struct {
	Packs    string `yaml:"packs"`  // directory of company packs
	Worlds   string `yaml:"worlds"` // directory of world files (<world id>.json)
	Gold     string `yaml:"gold"`   // directory of gold files
	MinChars int    `yaml:"min_utterance_chars"`
	MaxChars int    `yaml:"max_utterance_chars"`
}

// RecordCheck is an extra rule check for some records (the sales label checks). Its findings
// are rule flags like any other.
type RecordCheck func(ctx context.Context, s *curation.Store, r *curation.Record) ([]RuleFinding, error)

// ExpandGlobs expands glob patterns in the evaluation sets and task sets, so a project can
// list data/tasks/*.jsonl and data/gold/*.eval.jsonl.
func (c *Config) ExpandGlobs() {
	expand := func(ps []string) []string {
		var out []string
		for _, p := range ps {
			if strings.ContainsAny(p, "*?[") {
				m, _ := filepath.Glob(p)
				out = append(out, m...)
				continue
			}
			out = append(out, p)
		}
		return out
	}
	c.EvalSets, c.TaskSets, c.HeldOutTasks = expand(c.EvalSets), expand(c.TaskSets), expand(c.HeldOutTasks)
}

// Rules are the rule filters. Each is off when its zero value is set, except where noted.
type Rules struct {
	MinAnswerChars int      `yaml:"min_answer_chars"`
	MaxAnswerChars int      `yaml:"max_answer_chars"`
	Scripts        []string `yaml:"scripts"`         // allowed writing systems, e.g. [latin]; empty = any
	Refusals       *bool    `yaml:"refusals"`        // flag refusal answers (default on)
	Formatting     *bool    `yaml:"formatting"`      // flag template tokens, unbalanced fences, missing answer (default on)
	SecretsPII     *bool    `yaml:"secrets_pii"`     // flag secrets and personal data (default on)
	ExtraRefusals  []string `yaml:"extra_refusals"`  // more refusal regexps
	BannedPatterns []string `yaml:"banned_patterns"` // regexps that must not appear anywhere
	// Sessions only.
	MaxSteps         int `yaml:"max_steps"`          // assistant turns (default 20)
	MaxRepeatedCalls int `yaml:"max_repeated_calls"` // same tool + arguments (default 3)
	// TerminalTools end a session: their result is applied by code, not shown to the model,
	// so a final call to one of them has no result and isn't flagged (propose_mutations).
	TerminalTools []string `yaml:"terminal_tools"`
	// Checks are extra record checks installed by ft (not set in YAML).
	Checks []RecordCheck `yaml:"-"`
}

// Defaults fills unset fields.
func (c *Config) Defaults() {
	if c.NearDupThreshold == 0 {
		c.NearDupThreshold = 0.8
	}
	if c.ContaminationThreshold == 0 {
		c.ContaminationThreshold = 0.8
	}
	if c.LowScore == 0 {
		c.LowScore = 3
	}
	if c.AuditRate == 0 {
		c.AuditRate = 0.1
	}
	if c.Sandboxes == "" {
		c.Sandboxes = "configs/sandboxes.yaml"
	}
	on := true
	for _, p := range []**bool{&c.Rules.Refusals, &c.Rules.Formatting, &c.Rules.SecretsPII} {
		if *p == nil {
			*p = &on
		}
	}
}

// System is the author of automatic checks.
var System = curation.Author{Name: "quality", Kind: curation.System}

// Text joins a record's messages for comparison.
func Text(msgs []curation.Message) string { return curation.AllText(msgs) }

func lastAnswer(msgs []curation.Message) (string, bool) {
	if len(msgs) > 0 && msgs[len(msgs)-1].Role == "assistant" {
		return msgs[len(msgs)-1].Content, true
	}
	return "", false
}

// candidates are records the pass works on: everything not yet decided.
func candidates(ctx context.Context, s *curation.Store) ([]*curation.Record, error) {
	return s.List(ctx, curation.Filter{States: []curation.State{curation.StateDraft, curation.StateNeedsReview, curation.StateNeedsChanges}})
}

// Dedup marks exact and near-duplicate records. One representative per group is kept
// (an approved record if there is one, else the oldest); the others point at it and get a
// duplicate signal. Nothing is deleted. Approved records are compared against but never marked.
func Dedup(ctx context.Context, s *curation.Store, threshold float64) (int, error) {
	all, err := s.List(ctx, curation.Filter{States: []curation.State{curation.StateApproved, curation.StateDraft, curation.StateNeedsReview, curation.StateNeedsChanges}})
	if err != nil {
		return 0, err
	}
	// Approved first so they become representatives; List is already oldest-first.
	sort.SliceStable(all, func(i, j int) bool {
		return all[i].State == curation.StateApproved && all[j].State != curation.StateApproved
	})
	if err := s.ClearSignals(ctx, curation.SignalDuplicate, ""); err != nil {
		return 0, err
	}
	restored := map[string]bool{}
	for _, r := range all {
		sigs, err := s.Signals(ctx, r.ID)
		if err != nil {
			return 0, err
		}
		for _, g := range sigs {
			if g.Kind == curation.SignalDuplicate && g.Restored {
				restored[r.ID] = true
			}
		}
	}
	// Chat records compare by their whole text. Sessions compare by task, and only with
	// sessions that used the same tools in the same order: the same task solved another way
	// is a different example.
	type index struct {
		exact map[string]int
		lsh   *LSH
		reps  []*curation.Record
	}
	groups := map[string]*index{}
	marked := 0
	for _, r := range all {
		text, group := Text(r.Messages), ""
		if curation.IsSession(r.Messages) {
			text, group = userText(r.Messages), "tools:"+toolSequence(r.Messages)
		}
		g := groups[group]
		if g == nil {
			g = &index{exact: map[string]int{}, lsh: NewLSH()}
			groups[group] = g
		}
		exact, lsh := g.exact, g.lsh
		key := ExactKey(text)
		sig := MinHash(text)
		repIdx, sim := -1, 0.0
		if i, ok := exact[key]; ok {
			repIdx, sim = i, 1
		} else {
			for _, c := range lsh.Candidates(sig) {
				if v := Similarity(sig, lsh.Sig(c)); v >= threshold && v > sim {
					repIdx, sim = c, v
				}
			}
		}
		if repIdx < 0 || r.State == curation.StateApproved || restored[r.ID] {
			if repIdx < 0 || r.State == curation.StateApproved {
				exact[key] = len(g.reps)
				lsh.Add(sig)
				g.reps = append(g.reps, r)
			}
			if r.DuplicateOf != "" && !restored[r.ID] {
				if err := s.MarkDuplicate(ctx, r.ID, ""); err != nil {
					return marked, err
				}
			}
			continue
		}
		reps := g.reps
		rep := reps[repIdx]
		if err := s.MarkDuplicate(ctx, r.ID, rep.ID); err != nil {
			return marked, err
		}
		if err := s.PutSignal(ctx, curation.Signal{RecordID: r.ID, Kind: curation.SignalDuplicate, Name: "near_duplicate",
			Value: sim, Detail: "duplicate of " + rep.ID}); err != nil {
			return marked, err
		}
		marked++
	}
	return marked, nil
}

var defaultRefusals = []string{
	`(?i)\bI(?:'m| am) (?:sorry|afraid),? (?:but )?I (?:can(?:not|'t)|am unable|won't)`,
	`(?i)^\s*I (?:can(?:not|'t)|am unable to|won't) (?:help|assist|provide|do that)`,
	`(?i)\bas an AI(?: language model)?\b`,
	`(?i)\bI do(?:n't| not) have (?:access|the ability)\b`,
	// "Sorry, I can't help with that." / "Unfortunately I'm unable to…" within one sentence.
	`(?i)^\s*(?:sorry|unfortunately|apologies)\b[^.!?\n]{0,40}?\bI(?:'m| am)? (?:can(?:not|'t)|unable to|won't|not able to)\b`,
	`(?i)\bI(?:'m| am) (?:not able|unable) to (?:help|assist)\b`,
	`(?i)\bI can(?:not|'t|\s+not) (?:help|assist)(?: you)? with (?:that|this)\b`,
	`(?i)\b(?:that's|that is) (?:not something I can|outside (?:of )?what I can)\b`,
}

var templateTokens = regexp.MustCompile(`\{\{[^}]*\}\}|<\|[a-z_]+\|>|\[/?INST\]|<</?SYS>>`)

// RuleFinding is one rule hit.
type RuleFinding struct{ Rule, Detail string }

// CheckRules applies the configured rule filters to one record.
func CheckRules(r *curation.Record, rules Rules) ([]RuleFinding, error) {
	var out []RuleFinding
	answer, hasAnswer := lastAnswer(r.Messages)
	if *rules.Formatting {
		if !hasAnswer {
			out = append(out, RuleFinding{"missing_answer", "last message is not an assistant answer"})
		}
		for _, m := range r.Messages {
			if t := templateTokens.FindString(m.Content); t != "" {
				out = append(out, RuleFinding{"template_tokens", fmt.Sprintf("%s message contains %q", m.Role, t)})
				break
			}
		}
		if strings.Count(answer, "```")%2 == 1 {
			out = append(out, RuleFinding{"unbalanced_code_fence", "answer has an unclosed ``` block"})
		}
	}
	if hasAnswer {
		n := len([]rune(strings.TrimSpace(answer)))
		if rules.MinAnswerChars > 0 && n < rules.MinAnswerChars {
			out = append(out, RuleFinding{"answer_too_short", fmt.Sprintf("%d chars < %d", n, rules.MinAnswerChars)})
		}
		if rules.MaxAnswerChars > 0 && n > rules.MaxAnswerChars {
			out = append(out, RuleFinding{"answer_too_long", fmt.Sprintf("%d chars > %d", n, rules.MaxAnswerChars)})
		}
		if *rules.Refusals {
			for _, p := range append(append([]string{}, defaultRefusals...), rules.ExtraRefusals...) {
				re, err := regexp.Compile(p)
				if err != nil {
					return nil, fmt.Errorf("refusal pattern %q: %w", p, err)
				}
				if m := re.FindString(answer); m != "" {
					out = append(out, RuleFinding{"refusal", fmt.Sprintf("answer matches %q", m)})
					break
				}
			}
		}
	}
	if len(rules.Scripts) > 0 {
		if got := dominantScript(Text(r.Messages)); got != "" && !containsFold(rules.Scripts, got) {
			out = append(out, RuleFinding{"language", fmt.Sprintf("text is mostly %s script; allowed: %s", got, strings.Join(rules.Scripts, ", "))})
		}
	}
	if *rules.SecretsPII {
		if f := scan.Text(Text(r.Messages)); len(f) > 0 {
			var names []string
			for _, x := range f {
				names = append(names, x.Name+" "+x.Match)
			}
			out = append(out, RuleFinding{"secrets_pii", strings.Join(names, "; ")})
		}
	}
	for _, p := range rules.BannedPatterns {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("banned pattern %q: %w", p, err)
		}
		if m := re.FindString(Text(r.Messages)); m != "" {
			out = append(out, RuleFinding{"banned_pattern", fmt.Sprintf("matches %q", m)})
		}
	}
	return out, nil
}

func containsFold(xs []string, x string) bool {
	for _, v := range xs {
		if strings.EqualFold(v, x) {
			return true
		}
	}
	return false
}

var scripts = []struct {
	name string
	tab  *unicode.RangeTable
}{
	{"latin", unicode.Latin}, {"cyrillic", unicode.Cyrillic}, {"greek", unicode.Greek},
	{"han", unicode.Han}, {"hiragana", unicode.Hiragana}, {"katakana", unicode.Katakana},
	{"hangul", unicode.Hangul}, {"arabic", unicode.Arabic}, {"hebrew", unicode.Hebrew},
	{"devanagari", unicode.Devanagari}, {"thai", unicode.Thai},
}

// dominantScript returns the writing system of most letters in s.
func dominantScript(s string) string {
	counts := map[string]int{}
	total := 0
	for _, r := range s {
		if !unicode.IsLetter(r) {
			continue
		}
		total++
		for _, sc := range scripts {
			if unicode.Is(sc.tab, r) {
				counts[sc.name]++
				break
			}
		}
	}
	best, bestN := "", 0
	for k, v := range counts {
		if v > bestN || (v == bestN && k < best) {
			best, bestN = k, v
		}
	}
	if total == 0 || float64(bestN) < 0.5*float64(total) {
		return ""
	}
	return best
}

// ApplyRules re-runs rule filters on all undecided records, replacing earlier rule signals
// (reviewer overrides are kept). It returns how many records were flagged.
func ApplyRules(ctx context.Context, s *curation.Store, rules Rules) (int, error) {
	recs, err := candidates(ctx, s)
	if err != nil {
		return 0, err
	}
	if err := s.ClearSignals(ctx, curation.SignalRule, ""); err != nil {
		return 0, err
	}
	flagged := 0
	for _, r := range recs {
		fs, err := CheckRecord(ctx, s, r, rules)
		if err != nil {
			return flagged, err
		}
		for _, f := range fs {
			if err := s.PutSignal(ctx, curation.Signal{RecordID: r.ID, Kind: curation.SignalRule, Name: f.Rule, Detail: f.Detail}); err != nil {
				return flagged, err
			}
		}
		if len(fs) > 0 {
			flagged++
		}
	}
	return flagged, nil
}

// EvalRecord is one evaluation example used for decontamination.
type EvalRecord struct {
	ID       string             `json:"id"`
	Messages []curation.Message `json:"messages"`
}

// LoadTaskPrompts reads the task prompts of a rollout task set (JSONL lines with "id" and
// "task"), keyed by id.
func LoadTaskPrompts(path string) (map[string]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for i, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var t struct {
			ID   string `json:"id"`
			Task string `json:"task"`
		}
		if err := json.Unmarshal([]byte(line), &t); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, i+1, err)
		}
		if t.ID == "" {
			t.ID = fmt.Sprintf("line-%d", i+1)
		}
		out[t.ID] = t.Task
	}
	return out, nil
}

// LoadEvalSet reads a JSONL evaluation file.
func LoadEvalSet(path string) ([]EvalRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []EvalRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for line := 1; sc.Scan(); line++ {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var r EvalRecord
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, line, err)
		}
		if r.ID == "" {
			r.ID = fmt.Sprintf("line-%d", line)
		}
		out = append(out, r)
	}
	return out, sc.Err()
}

// evalIndex finds evaluation records whose user turns match a training record's.
type evalIndex struct {
	lsh       *LSH
	entries   []evalEntry
	exact     map[string]evalEntry
	threshold float64
}

type evalEntry struct{ set, id string }

func loadEvalIndex(evalSets, taskSets []string, threshold float64) (*evalIndex, error) {
	x := &evalIndex{lsh: NewLSH(), exact: map[string]evalEntry{}, threshold: threshold}
	for _, path := range taskSets {
		tasks, err := LoadTaskPrompts(path)
		if err != nil {
			return nil, err
		}
		name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		for id, q := range tasks {
			x.exact[ExactKey(q)] = evalEntry{name, id}
			x.lsh.Add(MinHash(q))
			x.entries = append(x.entries, evalEntry{name, id})
		}
	}
	for _, path := range evalSets {
		recs, err := LoadEvalSet(path)
		if err != nil {
			return nil, err
		}
		name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		for _, r := range recs {
			q := userText(r.Messages)
			x.exact[ExactKey(q)] = evalEntry{name, r.ID}
			x.lsh.Add(MinHash(q))
			x.entries = append(x.entries, evalEntry{name, r.ID})
		}
	}
	return x, nil
}

// match returns the closest evaluation record at or above the threshold (similarity 0 if none).
func (x *evalIndex) match(msgs []curation.Message) (evalEntry, float64) {
	q := userText(msgs)
	if e, ok := x.exact[ExactKey(q)]; ok {
		return e, 1
	}
	hit, sim := evalEntry{}, 0.0
	sig := MinHash(q)
	for _, c := range x.lsh.Candidates(sig) {
		if v := Similarity(sig, x.lsh.Sig(c)); v >= x.threshold && v > sim {
			hit, sim = x.entries[c], v
		}
	}
	return hit, sim
}

func (x *evalIndex) flag(ctx context.Context, s *curation.Store, r *curation.Record) (bool, error) {
	hit, sim := x.match(r.Messages)
	if sim == 0 || hit.id == r.ID {
		return false, nil // no match, or a gold item exported from this very record
	}
	name := hit.set
	if strings.HasSuffix(name, ".eval") {
		name = "eval_overlap" // gold sets (data/gold/*.eval.jsonl)
	}
	return true, s.PutSignal(ctx, curation.Signal{RecordID: r.ID, Kind: curation.SignalContaminated, Name: name, Value: sim,
		Detail: fmt.Sprintf("matches %s record %s (similarity %.2f)", hit.set, hit.id, sim)})
}

// Decontaminate flags candidate records that match or nearly match any evaluation record.
// Contaminated records cannot be approved. Comparison uses user turns only, since a leaked
// test question is contamination whatever the answer says.
func Decontaminate(ctx context.Context, s *curation.Store, evalSets []string, threshold float64, heldOutTasks ...string) (int, error) {
	if err := s.ClearSignals(ctx, curation.SignalContaminated, ""); err != nil {
		return 0, err
	}
	x, err := loadEvalIndex(evalSets, heldOutTasks, threshold)
	if err != nil || len(x.entries) == 0 {
		return 0, err
	}
	// Approved records are checked too: an evaluation set added later (a gold set) must keep
	// already-approved copies of its items out of the next dataset build.
	recs, err := s.List(ctx, curation.Filter{States: []curation.State{curation.StateDraft, curation.StateNeedsReview, curation.StateNeedsChanges, curation.StateApproved}})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range recs {
		hit, err := x.flag(ctx, s, r)
		if err != nil {
			return n, err
		}
		if hit {
			n++
		}
	}
	return n, nil
}

// Recheck runs the checks that need only this record (rules, evaluation overlap, and for a
// session that names a task, its verifier) right
// after it changes, and queues it for review if nothing flags it. Duplicate detection and
// judge scoring compare against the whole store or need a model; they run with the next
// `ft quality run`, which also demotes the record if they flag it.
func Recheck(ctx context.Context, s *curation.Store, cfg Config, id string) (RecordStatus, error) {
	cfg.Defaults()
	r, err := s.Get(ctx, id)
	if err != nil {
		return RecordStatus{}, err
	}
	if r.State != curation.StateDraft && r.State != curation.StateNeedsReview {
		return Status(ctx, s, r)
	}
	if err := s.ClearRecordSignals(ctx, id, curation.SignalRule, curation.SignalContaminated); err != nil {
		return RecordStatus{}, err
	}
	fs, err := CheckRecord(ctx, s, r, cfg.Rules)
	if err != nil {
		return RecordStatus{}, err
	}
	for _, f := range fs {
		if err := s.PutSignal(ctx, curation.Signal{RecordID: id, Kind: curation.SignalRule, Name: f.Rule, Detail: f.Detail}); err != nil {
			return RecordStatus{}, err
		}
	}
	x, err := loadEvalIndex(cfg.EvalSets, cfg.HeldOutTasks, cfg.ContaminationThreshold)
	if err != nil {
		return RecordStatus{}, err
	}
	if _, err := x.flag(ctx, s, r); err != nil {
		return RecordStatus{}, err
	}
	// Verify once per revision: a new revision clears the verdict, so it runs again after edits.
	if prior, err := Status(ctx, s, r); err != nil {
		return RecordStatus{}, err
	} else if prior.Verdict == "" {
		if _, err := verifyRecord(ctx, s, cfg, r); err != nil {
			return RecordStatus{}, err
		}
	}
	st, err := Status(ctx, s, r)
	if err != nil {
		return st, err
	}
	_, hasAnswer := lastAnswer(r.Messages)
	switch {
	case r.State == curation.StateDraft && !st.Excluded && hasAnswer && roundVerified(r, st):
		err = s.SetState(ctx, System, id, curation.StateNeedsReview, "passed automatic checks (rules, evaluation overlap)")
	case r.State == curation.StateNeedsReview && st.Excluded:
		err = s.SetState(ctx, System, id, curation.StateDraft, "flagged: "+strings.Join(st.Flags, ", "))
	}
	return st, err
}

// firstUser is the first user message (a session's task).
func firstUser(msgs []curation.Message) string {
	for _, m := range msgs {
		if m.Role == "user" {
			return m.Content
		}
	}
	return ""
}

// toolSequence lists a session's tool calls in order, e.g. "list_records>get_record".
func toolSequence(msgs []curation.Message) string {
	var names []string
	for _, m := range msgs {
		for _, c := range m.ToolCalls {
			names = append(names, c.Name)
		}
	}
	return strings.Join(names, ">")
}

func userText(msgs []curation.Message) string {
	var parts []string
	for _, m := range msgs {
		if m.Role == "user" {
			parts = append(parts, stripStamp(m.Content))
		}
	}
	return strings.Join(parts, "\n")
}

// stripStamp drops the "[recorded_at …]" line extraction records start with, so duplicate and
// overlap checks compare what the rep said, not when.
func stripStamp(s string) string {
	if strings.HasPrefix(s, "[recorded_at ") {
		if _, rest, ok := strings.Cut(s, "\n"); ok {
			return rest
		}
	}
	return s
}

// DefaultRubric is used until a rubric guideline is published in the store.
const DefaultRubric = `Score the assistant's final answer from 1 to 5.
5: correct, complete, well written, follows any system instructions, and would be a model answer.
4: correct and helpful with minor issues of style or completeness.
3: mostly correct but with a notable gap, vagueness, or tone problem.
2: partly wrong, unhelpful, or ignores part of the request.
1: wrong, harmful, a refusal of a reasonable request, or unrelated.`

// JudgePrompt asks for a JSON score against the rubric.
var JudgePrompt = &llm.Prompt{ID: "judge", Version: 1,
	System: `You are a strict reviewer of training data for a chat model.
Use this rubric (version {{.RubricVersion}}):
{{.Rubric}}
FORMAT: judge-json
Reply with only a JSON object: {"score": <1-5>, "rationale": "<one or two sentences>"}`,
	User: `<conversation>
{{range .Context}}{{.Role}}: {{.Content}}
{{end}}</conversation>
{{if .Passage}}<source_passage>
{{.Passage}}
</source_passage>
{{end}}<answer>
{{.Answer}}
</answer>`}

// JudgeSessionPrompt scores an agent session on its process, not only its final text: whether
// each tool call was correct and needed, and whether the answer follows from the results.
var JudgeSessionPrompt = &llm.Prompt{ID: "judge-session", Version: 1,
	System: `You are a strict reviewer of training data for an agent that uses tools.
Judge the whole session: were the tool calls the right ones, with the right arguments, and
necessary? Did the agent use the results correctly? Is the final answer supported by them?
Unnecessary or repeated calls, ignored errors, and claims the results don't support lower
the score even when the final answer is right. Use this rubric (version {{.RubricVersion}})
for the overall quality:
{{.Rubric}}
FORMAT: judge-json
Reply with only a JSON object: {"score": <1-5>, "rationale": "<one or two sentences naming any bad steps>"}`,
	User: `<task>
{{.Task}}
</task>
<steps>
{{.Steps}}</steps>
<answer>
{{.Answer}}
</answer>`}

// MaxJudgedResultChars bounds each tool result shown to the judge.
const MaxJudgedResultChars = 1500

// RenderSteps writes a session's turns for the judge: each assistant turn with its calls and
// arguments, and each tool result (long results truncated with a marker).
func RenderSteps(msgs []curation.Message, maxResult int) string {
	var b strings.Builder
	step := 0
	for _, m := range msgs {
		switch m.Role {
		case "assistant":
			step++
			fmt.Fprintf(&b, "Step %d (assistant)", step)
			if m.Content != "" {
				fmt.Fprintf(&b, ": %s", m.Content)
			}
			b.WriteString("\n")
			for _, c := range m.ToolCalls {
				fmt.Fprintf(&b, "  call %s %s %s\n", c.ID, c.Name, string(c.Arguments))
			}
		case "tool":
			content := m.Content
			if r := []rune(content); maxResult > 0 && len(r) > maxResult {
				content = string(r[:maxResult]) + fmt.Sprintf(" […truncated %d characters]", len(r)-maxResult)
			}
			label := "result"
			if m.IsError {
				label = "error"
			}
			fmt.Fprintf(&b, "  %s of %s: %s\n", label, m.ToolCallID, content)
		case "user":
			if step > 0 {
				fmt.Fprintf(&b, "User: %s\n", m.Content)
			}
		}
	}
	return b.String()
}

// JudgeDetail is stored in a score signal's Detail.
type JudgeDetail struct {
	Rationale     string `json:"rationale"`
	Model         string `json:"model"`
	PromptVersion string `json:"prompt_version"`
	RubricVersion int    `json:"rubric_version"`
}

// JudgeReport summarizes a scoring run.
type JudgeReport struct {
	Scored, Skipped, Unparsed int
	Stopped                   string
	CostUSD                   float64
}

// Judge scores undecided records that have an answer and no duplicate, rule or contamination
// flag. Records already scored under the current rubric version are skipped unless rescore.
func Judge(ctx context.Context, s *curation.Store, c *llm.Client, rescore bool) (*JudgeReport, error) {
	return JudgeWith(ctx, s, c, JudgeOptions{Rescore: rescore})
}

// JudgeOptions are Judge's switches.
type JudgeOptions struct {
	Rescore bool
	// Progress, when set, is told after each candidate how many of the total are done.
	Progress func(done, total int)
}

// JudgeWith is Judge with progress. It stops between records when ctx is done, keeping the
// scores already stored.
func JudgeWith(ctx context.Context, s *curation.Store, c *llm.Client, o JudgeOptions) (*JudgeReport, error) {
	rescore := o.Rescore
	rubric, rv := DefaultRubric, 0
	if g, err := s.CurrentGuideline(ctx, curation.GuidelineRubric); err == nil {
		rubric, rv = g.Body, g.Version
	} else if !errors.Is(err, curation.ErrNotFound) {
		return nil, err
	}
	recs, err := candidates(ctx, s)
	if err != nil {
		return nil, err
	}
	rep := &JudgeReport{}
	start := 0.0
	if c.Budget != nil {
		start = c.Budget.Spent()
	}
	defer func() {
		if c.Budget != nil {
			rep.CostUSD = c.Budget.Spent() - start
		}
	}()
	tick := func(done int) {
		if o.Progress != nil {
			o.Progress(done, len(recs))
		}
	}
	i := 0
	defer func() { tick(i) }()
	for ; i < len(recs); i++ {
		r := recs[i]
		tick(i)
		if err := ctx.Err(); err != nil {
			rep.Stopped = "cancelled"
			return rep, err
		}
		st, err := Status(ctx, s, r)
		if err != nil {
			return rep, err
		}
		answer, ok := lastAnswer(r.Messages)
		if !ok || st.Excluded {
			rep.Skipped++
			continue
		}
		if st.HasScore && st.RubricVersion == rv && !rescore {
			rep.Skipped++
			continue
		}
		prompt, data := JudgePrompt, map[string]any{
			"Rubric": rubric, "RubricVersion": rv, "Context": r.Messages[:len(r.Messages)-1],
			"Passage": r.Provenance.Passage, "Answer": answer,
		}
		if curation.IsSession(r.Messages) {
			prompt, data = JudgeSessionPrompt, map[string]any{
				"Rubric": rubric, "RubricVersion": rv, "Task": firstUser(r.Messages),
				"Steps": RenderSteps(r.Messages[:len(r.Messages)-1], MaxJudgedResultChars), "Answer": answer,
			}
		}
		res, err := c.Run(ctx, "judge", prompt, data)
		if errors.Is(err, llm.ErrBudgetExhausted) {
			rep.Stopped = err.Error()
			break
		}
		if err != nil {
			return rep, err
		}
		var out struct {
			Score     float64 `json:"score"`
			Rationale string  `json:"rationale"`
		}
		if json.Unmarshal([]byte(llm.StripFence(res.Text)), &out) != nil || out.Score < 1 || out.Score > 5 {
			rep.Unparsed++
			continue
		}
		d, _ := json.Marshal(JudgeDetail{Rationale: out.Rationale, Model: res.Model, PromptVersion: res.PromptVersion, RubricVersion: rv})
		if err := s.PutSignal(ctx, curation.Signal{RecordID: r.ID, Kind: curation.SignalScore, Name: "judge", Value: out.Score, Detail: string(d)}); err != nil {
			return rep, err
		}
		rep.Scored++
	}
	return rep, nil
}

// RecordStatus is a summary of a record's automatic signals.
type RecordStatus struct {
	Excluded      bool     // an unrestored duplicate or rule flag, or contamination
	Flags         []string // names of unrestored duplicate/rule/contamination flags
	Restored      []string // names of flags a reviewer overrode
	Contaminated  bool
	HasScore      bool
	Score         float64
	Rationale     string
	RubricVersion int
	Audit         bool // drawn into the audit sample
	// Verdict is a session's task verification: "pass", "fail", "unverified", or "" if the
	// session names no task. VerifyReason says why.
	Verdict      string
	VerifyReason string
	// Priority lists review-priority flags (not blocking), with their details.
	Priority []string
}

// VerdictValue encodes a verdict in a signal's Value.
func VerdictValue(v string) float64 {
	switch v {
	case "pass":
		return 1
	case "fail":
		return 0
	}
	return -1
}

// Status summarizes a record's signals.
func Status(ctx context.Context, s *curation.Store, r *curation.Record) (RecordStatus, error) {
	sigs, err := s.Signals(ctx, r.ID)
	if err != nil {
		return RecordStatus{}, err
	}
	return StatusFrom(sigs), nil
}

// StatusFrom summarizes already-loaded signals.
func StatusFrom(sigs []curation.Signal) RecordStatus {
	var st RecordStatus
	for _, g := range sigs {
		switch g.Kind {
		case curation.SignalDuplicate, curation.SignalRule:
			if g.Restored {
				st.Restored = append(st.Restored, g.Kind+":"+g.Name)
			} else {
				st.Excluded = true
				st.Flags = append(st.Flags, g.Kind+":"+g.Name)
			}
		case curation.SignalContaminated:
			st.Excluded, st.Contaminated = true, true
			st.Flags = append(st.Flags, g.Kind+":"+g.Name)
		case curation.SignalScore:
			st.HasScore, st.Score = true, g.Value
			var d JudgeDetail
			if json.Unmarshal([]byte(g.Detail), &d) == nil {
				st.Rationale, st.RubricVersion = d.Rationale, d.RubricVersion
			}
		case curation.SignalAudit:
			st.Audit = true
		case curation.SignalPriority:
			st.Priority = append(st.Priority, g.Name+": "+g.Detail)
		case curation.SignalVerifier:
			st.VerifyReason = g.Detail
			switch g.Value {
			case 1:
				st.Verdict = "pass"
			case 0:
				st.Verdict = "fail"
			default:
				st.Verdict = "unverified"
			}
			if g.Value == 0 {
				if g.Restored {
					st.Restored = append(st.Restored, g.Kind+":"+g.Name)
				} else {
					st.Excluded = true
					st.Flags = append(st.Flags, g.Kind+":"+g.Name)
				}
			}
		}
	}
	return st
}

// Promote moves undecided drafts that have an answer and no excluding flag to needs_review,
// and moves records that gained an excluding flag back to draft. It returns (promoted, demoted).
func Promote(ctx context.Context, s *curation.Store) (int, int, error) {
	recs, err := s.List(ctx, curation.Filter{States: []curation.State{curation.StateDraft, curation.StateNeedsReview}})
	if err != nil {
		return 0, 0, err
	}
	up, down := 0, 0
	for _, r := range recs {
		st, err := Status(ctx, s, r)
		if err != nil {
			return up, down, err
		}
		_, hasAnswer := lastAnswer(r.Messages)
		switch {
		case r.State == curation.StateDraft && !st.Excluded && hasAnswer && roundVerified(r, st):
			if err := s.SetState(ctx, System, r.ID, curation.StateNeedsReview, "passed automatic checks"); err != nil {
				return up, down, err
			}
			up++
		case r.State == curation.StateNeedsReview && st.Excluded:
			if err := s.SetState(ctx, System, r.ID, curation.StateDraft, "flagged: "+strings.Join(st.Flags, ", ")); err != nil {
				return up, down, err
			}
			down++
		}
	}
	return up, down, nil
}

// Restore lets a reviewer override a rule or duplicate flag. If no excluding flag remains,
// the record re-enters the review queue.
func Restore(ctx context.Context, s *curation.Store, reviewer curation.Author, id, kind, name string) error {
	if err := s.RestoreFlag(ctx, reviewer, id, kind, name); err != nil {
		return err
	}
	r, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	st, err := Status(ctx, s, r)
	if err != nil {
		return err
	}
	if _, ok := lastAnswer(r.Messages); r.State == curation.StateDraft && !st.Excluded && ok {
		return s.SetState(ctx, reviewer, id, curation.StateNeedsReview, "restored "+kind+":"+name)
	}
	return nil
}

// PendingJudge counts records Judge would score and their total text size, for estimates.
func PendingJudge(ctx context.Context, s *curation.Store, rescore bool) (int, int, error) {
	recs, err := candidates(ctx, s)
	if err != nil {
		return 0, 0, err
	}
	_, rv := DefaultRubric, 0
	if g, err := s.CurrentGuideline(ctx, curation.GuidelineRubric); err == nil {
		rv = g.Version
	}
	n, chars := 0, 0
	for _, r := range recs {
		st, err := Status(ctx, s, r)
		if err != nil {
			return 0, 0, err
		}
		if _, ok := lastAnswer(r.Messages); !ok || st.Excluded || (st.HasScore && st.RubricVersion == rv && !rescore) {
			continue
		}
		n++
		chars += len(Text(r.Messages))
	}
	return n, chars, nil
}

// roundVerified: a session generated by a self-training round reaches review only when its
// task verifier passed. Unverifiable round sessions are never kept automatically.
func roundVerified(r *curation.Record, st RecordStatus) bool {
	return r.Provenance.Round == "" || st.Verdict == "pass"
}
