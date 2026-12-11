package main

import (
	"strings"
	"testing"
)

// Standalone mode is for running the module alone; beside an auth-server it must refuse to
// start, before it touches a database.
func TestStandaloneRefusedBesideAuthIssuer(t *testing.T) {
	t.Setenv("T10_STANDALONE", "1")
	t.Setenv("AUTH_ISSUER", "http://auth.example")
	t.Setenv("DATABASE_URL", "")
	err := run(t.Context(), nil)
	if err == nil || !strings.Contains(err.Error(), "T10_STANDALONE") || !strings.Contains(err.Error(), "AUTH_ISSUER") {
		t.Fatalf("got %v", err)
	}
}
