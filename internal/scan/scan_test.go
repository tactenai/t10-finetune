package scan

import (
	"strings"
	"testing"
)

func TestFindsSecretsAndPII(t *testing.T) {
	cases := map[string]string{
		"openai_key":     "use sk-proj-abcdefghijklmnopqrstuvwxyz123456 here",
		"aws_access_key": "AKIAIOSFODNN7EXAMPLE",
		"github_token":   "ghp_abcdefghijklmnopqrstuvwxyz0123456789",
		"private_key":    "-----BEGIN RSA PRIVATE KEY-----",
		"email":          "write to jane.doe@example.com",
		"credit_card":    "card 4111 1111 1111 1111 please",
		"phone":          "call (555) 123-4567",
	}
	for name, text := range cases {
		found := false
		for _, f := range Text(text) {
			if f.Name == name {
				found = true
				if strings.Contains(text, f.Match) && len(f.Match) > 8 {
					t.Errorf("%s: match not masked: %q", name, f.Match)
				}
			}
		}
		if !found {
			t.Errorf("%s not found in %q: %+v", name, text, Text(text))
		}
	}
}

func TestNoFalsePositivesOnPlainText(t *testing.T) {
	for _, s := range []string{
		"Refunds are issued within 14 days.",
		"Order 1234567890123 shipped", // 13 digits, fails Luhn
		"The secret to good bread is time.",
	} {
		if f := Text(s); len(f) > 0 {
			t.Errorf("%q: unexpected %+v", s, f)
		}
	}
}

func TestHasSecret(t *testing.T) {
	if !HasSecret("token: abcdefghijklmnop1234") || HasSecret("email me at a@b.co") {
		t.Fatal("HasSecret wrong")
	}
}
