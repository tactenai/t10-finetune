package llm

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// DryRunResponder answers the pipeline's prompts offline with deterministic, well-formed
// replies. Prompts declare their reply shape with a "FORMAT: <name>" line in the system
// message; the responder builds a plausible reply of that shape from the request text.
// It powers `--fake` CLI runs, docs examples and end-to-end tests.
func DryRunResponder(req Request) (string, error) {
	sys, user := "", LastUser(req.Messages)
	if len(req.Messages) > 0 && req.Messages[0].Role == "system" {
		sys = req.Messages[0].Content
	}
	switch formatOf(sys) {
	case "messages-json":
		seed := firstSeedUser(user)
		n := numberAfter(user, "Write one new example (")
		return mustJSON(map[string]any{"messages": []map[string]string{
			{"role": "user", "content": fmt.Sprintf("%s (variation %s)", seed, n)},
			{"role": "assistant", "content": fmt.Sprintf("Here is a careful answer to variation %s of: %s", n, seed)},
		}}), nil
	case "qa-list-json":
		passage := between(user, `"""`+"\n", "\n"+`"""`)
		k := atoiDefault(numberAfter(user, "Write "), 3)
		var pairs []map[string]string
		for i, s := range sentences(passage) {
			if i >= k {
				break
			}
			pairs = append(pairs, map[string]string{"question": fmt.Sprintf("What does the document say in point %d?", i+1), "answer": s})
		}
		return mustJSON(pairs), nil
	case "judge-json":
		// Score by answer length as a stand-in for quality: short answers score low.
		ans := between(user, "<answer>\n", "\n</answer>")
		score := 1 + len(strings.Fields(ans))/4
		if score > 5 {
			score = 5
		}
		return mustJSON(map[string]any{"score": score, "rationale": fmt.Sprintf("dry-run score from answer length (%d words)", len(strings.Fields(ans)))}), nil
	case "edit-json":
		// Apply the instruction trivially: append a note to the last assistant turn.
		rec := between(user, "<record>\n", "\n</record>")
		var msgs []Message
		if err := json.Unmarshal([]byte(rec), &msgs); err != nil {
			return "", err
		}
		instr := strings.TrimSpace(between(user, "<instruction>\n", "\n</instruction>"))
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Role == "assistant" {
				msgs[i].Content = strings.TrimSpace(msgs[i].Content) + " [edited: " + instr + "]"
				break
			}
		}
		return mustJSON(map[string]any{"messages": msgs, "explanation": "dry-run edit applying: " + instr}), nil
	case "variants-json":
		rec := between(user, "<record>\n", "\n</record>")
		var msgs []Message
		if err := json.Unmarshal([]byte(rec), &msgs); err != nil {
			return "", err
		}
		k := atoiDefault(numberAfter(user, "Write "), 3)
		var out []map[string]any
		for i := 1; i <= k; i++ {
			v := make([]Message, len(msgs))
			copy(v, msgs)
			for j := range v {
				if v[j].Role == "user" {
					v[j].Content = fmt.Sprintf("%s (rephrased %d)", v[j].Content, i)
				}
			}
			out = append(out, map[string]any{"messages": v})
		}
		return mustJSON(out), nil
	case "guideline-json":
		return mustJSON(map[string]string{"addition": "Keep answers consistent with the corrections reviewers made most often.", "evidence": "dry-run summary of repeated corrections"}), nil
	}
	return "Dry-run answer: " + strings.TrimSpace(user), nil
}

var formatRe = regexp.MustCompile(`(?m)^FORMAT: ([a-z-]+)`)

func formatOf(sys string) string {
	if m := formatRe.FindStringSubmatch(sys); m != nil {
		return m[1]
	}
	return ""
}

func firstSeedUser(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, "user: ") {
			return strings.TrimPrefix(line, "user: ")
		}
	}
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, "Topic: ") {
			return "A question about " + strings.TrimPrefix(line, "Topic: ")
		}
	}
	return "a new question"
}

func between(s, a, b string) string {
	i := strings.Index(s, a)
	if i < 0 {
		return ""
	}
	s = s[i+len(a):]
	if j := strings.Index(s, b); j >= 0 {
		return s[:j]
	}
	return s
}

func numberAfter(s, prefix string) string {
	i := strings.Index(s, prefix)
	if i < 0 {
		return "1"
	}
	s = s[i+len(prefix):]
	j := 0
	for j < len(s) && s[j] >= '0' && s[j] <= '9' {
		j++
	}
	if j == 0 {
		return "1"
	}
	return s[:j]
}

func atoiDefault(s string, d int) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	if n == 0 {
		return d
	}
	return n
}

func sentences(s string) []string {
	var out []string
	for _, part := range regexp.MustCompile(`[.!?]\s+`).Split(strings.TrimSpace(s), -1) {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, strings.TrimRight(part, ".!?")+".")
		}
	}
	return out
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}
