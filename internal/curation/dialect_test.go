package curation

import "testing"

func TestRebind(t *testing.T) {
	cases := []struct{ in, want string }{
		{`SELECT 1 FROM r WHERE a = ? AND b = ?`, `SELECT 1 FROM r WHERE a = $1 AND b = $2`},
		{`SELECT '?' FROM r WHERE a = ?`, `SELECT '?' FROM r WHERE a = $1`},
		{`SELECT "x?" FROM r WHERE a IN (?,?,?)`, `SELECT "x?" FROM r WHERE a IN ($1,$2,$3)`},
		{`SELECT 1`, `SELECT 1`},
	}
	for _, c := range cases {
		if got := Postgres.rebind(c.in); got != c.want {
			t.Errorf("rebind(%q) = %q, want %q", c.in, got, c.want)
		}
		if got := SQLite.rebind(c.in); got != c.in {
			t.Errorf("sqlite rebind changed %q", c.in)
		}
	}
}

func TestJSONText(t *testing.T) {
	if got := SQLite.jsonText("r.provenance", "origin"); got != "json_extract(r.provenance, '$.origin')" {
		t.Error(got)
	}
	if got := Postgres.jsonText("r.provenance", "origin"); got != "(r.provenance)::jsonb->>'origin'" {
		t.Error(got)
	}
}
