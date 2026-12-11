// Package scan finds likely secrets and personal data in text. It is used as a curation
// rule filter, as the pre-upload check on datasets, and to keep run records secret-free.
package scan

import (
	"regexp"
	"sort"
	"strings"
)

// Finding is one match.
type Finding struct {
	Kind  string `json:"kind"`  // "secret" or "pii"
	Name  string `json:"name"`  // pattern name
	Match string `json:"match"` // masked excerpt, never the full value
}

type pattern struct {
	kind, name string
	re         *regexp.Regexp
	check      func(string) bool
}

var patterns = []pattern{
	{"secret", "openai_key", regexp.MustCompile(`\bsk-(?:proj-|ant-)?[A-Za-z0-9_-]{20,}`), nil},
	{"secret", "aws_access_key", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), nil},
	{"secret", "github_token", regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr|github_pat)_[A-Za-z0-9_]{20,}`), nil},
	{"secret", "slack_token", regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`), nil},
	{"secret", "google_api_key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`), nil},
	{"secret", "private_key", regexp.MustCompile(`-----BEGIN (?:RSA |EC |OPENSSH |DSA )?PRIVATE KEY-----`), nil},
	{"secret", "bearer_token", regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/-]{24,}=*`), nil},
	{"secret", "assigned_secret", regexp.MustCompile(`(?i)\b(?:api[_-]?key|secret|password|passwd|token)\s*[:=]\s*["']?[A-Za-z0-9_\-/+]{12,}`), nil},
	{"pii", "email", regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`), nil},
	{"pii", "phone", regexp.MustCompile(`(?:\+\d{1,3}[\s.-]?)?\(?\d{3}\)?[\s.-]\d{3}[\s.-]\d{4}\b`), nil},
	{"pii", "credit_card", regexp.MustCompile(`\b(?:\d[ -]?){13,19}\b`), luhn},
	{"pii", "us_ssn", regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`), nil},
}

// Text returns findings in s, at most one per pattern name, sorted by kind then name.
func Text(s string) []Finding {
	var out []Finding
	for _, p := range patterns {
		for _, m := range p.re.FindAllString(s, -1) {
			if p.check != nil && !p.check(m) {
				continue
			}
			out = append(out, Finding{Kind: p.kind, Name: p.name, Match: mask(m)})
			break
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind > out[j].Kind // secrets first
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// HasSecret reports whether s contains a likely credential.
func HasSecret(s string) bool {
	for _, f := range Text(s) {
		if f.Kind == "secret" {
			return true
		}
	}
	return false
}

func mask(m string) string {
	m = strings.TrimSpace(m)
	if len(m) <= 8 {
		return strings.Repeat("*", len(m))
	}
	return m[:4] + strings.Repeat("*", min(len(m)-6, 12)) + m[len(m)-2:]
}

func luhn(s string) bool {
	var digits []int
	for _, c := range s {
		if c >= '0' && c <= '9' {
			digits = append(digits, int(c-'0'))
		}
	}
	if len(digits) < 13 || len(digits) > 19 {
		return false
	}
	sum := 0
	for i := len(digits) - 1; i >= 0; i-- {
		d := digits[i]
		if (len(digits)-1-i)%2 == 1 {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
	}
	return sum%10 == 0
}
