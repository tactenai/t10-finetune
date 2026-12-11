package curation

import (
	"os"
	"testing"
)

// The Postgres backend is tested when TEST_DATABASE_URL names a database the tests may
// create schemas in (`make test MODULE=tune` in a t10 project gives one). Each test gets a
// schema of its own, dropped afterwards, so packages can share the database.
func init() {
	if os.Getenv("TEST_DATABASE_URL") == "" {
		return
	}
	openers = append(openers, opener{name: "postgres", sameIDs: true, open: openPostgresTest})
}

func openPostgresTest(t *testing.T) *Store {
	t.Helper()
	s, _ := OpenTestPostgres(t)
	return s
}

func TestPostgresMigrationsApplyTwice(t *testing.T) {
	s, schema := OpenTestPostgres(t)
	again, err := OpenPostgresSchema(t.Context(), os.Getenv("TEST_DATABASE_URL"), schema)
	if err != nil {
		t.Fatalf("second open: %v", err)
	}
	defer again.Close()
	files, _ := postgresMigrations.ReadDir("migrations")
	var n int
	if err := again.db.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations`).Scan(&n); err != nil || n != len(files) {
		t.Fatalf("schema_migrations: %d %v", n, err)
	}
	for _, tbl := range scopedTables {
		var exists bool
		if err := s.db.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = $1 AND table_name = $2)`, schema, tbl).Scan(&exists); err != nil || !exists {
			t.Fatalf("table %s missing (%v)", tbl, err)
		}
	}
}
