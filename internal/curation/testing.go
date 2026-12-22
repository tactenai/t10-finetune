package curation

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"os"
	"strconv"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib" // the "pgx" driver, to drop test schemas
)

// DowngradeForTest undoes migrations above version v on an open store, so tests can build
// a store "as an older binary left it" and check the upgrade. Test use only.
func DowngradeForTest(t interface {
	Helper()
	Fatalf(string, ...any)
}, s *Store, v int) {
	t.Helper()
	undo := map[int]string{
		12: `ALTER TABLE jobs DROP COLUMN after_job;`,
		11: `DROP TABLE jobs;`,
		10: `ALTER TABLE revisions DROP COLUMN author_via; ALTER TABLE revisions DROP COLUMN author_display; ALTER TABLE state_changes DROP COLUMN author_via; ALTER TABLE state_changes DROP COLUMN author_display; ALTER TABLE proposals DROP COLUMN author_via; ALTER TABLE proposals DROP COLUMN author_display;`,
		9:  `DROP TABLE artifact_index;`,
		8:  `DROP INDEX records_scope; DROP INDEX tool_sets_harness; ALTER TABLE records DROP COLUMN tenant_id; ALTER TABLE records DROP COLUMN project_id; ALTER TABLE revisions DROP COLUMN tenant_id; ALTER TABLE revisions DROP COLUMN project_id; ALTER TABLE state_changes DROP COLUMN tenant_id; ALTER TABLE state_changes DROP COLUMN project_id; ALTER TABLE proposals DROP COLUMN tenant_id; ALTER TABLE proposals DROP COLUMN project_id; CREATE TABLE signals_old (record_id TEXT NOT NULL REFERENCES records(id), kind TEXT NOT NULL, name TEXT NOT NULL, value REAL NOT NULL DEFAULT 0, detail TEXT NOT NULL DEFAULT '', restored INTEGER NOT NULL DEFAULT 0, created_at TEXT NOT NULL, PRIMARY KEY (record_id, kind, name)); INSERT INTO signals_old (record_id, kind, name, value, detail, restored, created_at) SELECT record_id, kind, name, value, detail, restored, created_at FROM signals; DROP TABLE signals; ALTER TABLE signals_old RENAME TO signals; CREATE TABLE guidelines_old (kind TEXT NOT NULL, version INTEGER NOT NULL, body TEXT NOT NULL, author TEXT NOT NULL, author_kind TEXT NOT NULL, created_at TEXT NOT NULL, PRIMARY KEY (kind, version)); INSERT INTO guidelines_old (kind, version, body, author, author_kind, created_at) SELECT kind, version, body, author, author_kind, created_at FROM guidelines; DROP TABLE guidelines; ALTER TABLE guidelines_old RENAME TO guidelines; ALTER TABLE llm_calls DROP COLUMN tenant_id; ALTER TABLE llm_calls DROP COLUMN project_id; ALTER TABLE batches DROP COLUMN tenant_id; ALTER TABLE batches DROP COLUMN project_id; ALTER TABLE guideline_suggestions DROP COLUMN tenant_id; ALTER TABLE guideline_suggestions DROP COLUMN project_id; CREATE TABLE tool_sets_old (hash TEXT PRIMARY KEY, harness TEXT NOT NULL DEFAULT '', label TEXT NOT NULL DEFAULT '', definitions TEXT NOT NULL, created_by TEXT NOT NULL, created_at TEXT NOT NULL); INSERT INTO tool_sets_old (hash, harness, label, definitions, created_by, created_at) SELECT hash, harness, label, definitions, created_by, created_at FROM tool_sets; DROP TABLE tool_sets; ALTER TABLE tool_sets_old RENAME TO tool_sets; ALTER TABLE rounds DROP COLUMN tenant_id; ALTER TABLE rounds DROP COLUMN project_id; CREATE TABLE pack_versions_old (pack TEXT NOT NULL, version INTEGER NOT NULL, hash TEXT NOT NULL, created_at TEXT NOT NULL, PRIMARY KEY (pack, version)); INSERT INTO pack_versions_old (pack, version, hash, created_at) SELECT pack, version, hash, created_at FROM pack_versions; DROP TABLE pack_versions; ALTER TABLE pack_versions_old RENAME TO pack_versions; CREATE INDEX tool_sets_harness ON tool_sets(harness);`,
		7:  `DROP TABLE pack_versions;`,
		6:  `DROP TABLE meta;`,
		5:  `ALTER TABLE rounds DROP COLUMN audit_share; ALTER TABLE rounds DROP COLUMN audit_min; ALTER TABLE rounds DROP COLUMN max_audit_reject; ALTER TABLE rounds DROP COLUMN note;`,
		4:  `DROP TABLE tool_sets; DROP TABLE rounds; ALTER TABLE records DROP COLUMN tool_set;`,
		3:  ``, // data-only migration
	}
	var cur int
	s.db.QueryRow("PRAGMA user_version").Scan(&cur)
	for i := cur; i > v; i-- {
		if sql, ok := undo[i]; !ok {
			t.Fatalf("no downgrade for migration %d", i)
		} else if sql != "" {
			if _, err := s.db.Exec(sql); err != nil {
				t.Fatalf("downgrade %d: %v", i, err)
			}
		}
	}
	if _, err := s.db.Exec("PRAGMA user_version = " + strconv.Itoa(v)); err != nil {
		t.Fatalf("%v", err)
	}
}

// OpenTestPostgres opens a store in a fresh schema of TEST_DATABASE_URL, skipping the test
// when it isn't set, and drops the schema when the test ends. It returns the schema's name.
func OpenTestPostgres(t testing.TB) (*Store, string) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	b := make([]byte, 6)
	rand.Read(b)
	schema := "tune_test_" + hex.EncodeToString(b)
	s, err := OpenPostgresSchema(context.Background(), url, schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s.Close()
		if db, err := sql.Open("pgx", url); err == nil {
			db.Exec(`DROP SCHEMA ` + schema + ` CASCADE`)
			db.Close()
		}
	})
	return s, schema
}
