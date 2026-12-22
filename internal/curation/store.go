package curation

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// migrations are applied in order; PRAGMA user_version records how many have run.
// Never edit an applied migration: append a new one.
var migrations = []string{
	`CREATE TABLE records (
		id           TEXT PRIMARY KEY,
		state        TEXT NOT NULL,
		category     TEXT NOT NULL DEFAULT '',
		provenance   TEXT NOT NULL,
		current_rev  INTEGER NOT NULL DEFAULT 0,
		duplicate_of TEXT NOT NULL DEFAULT '',
		created_at   TEXT NOT NULL,
		updated_at   TEXT NOT NULL
	);
	CREATE INDEX records_state ON records(state);
	CREATE TABLE revisions (
		id          INTEGER PRIMARY KEY AUTOINCREMENT,
		record_id   TEXT NOT NULL REFERENCES records(id),
		parent_id   INTEGER NOT NULL DEFAULT 0,
		messages    TEXT NOT NULL,
		author      TEXT NOT NULL,
		author_kind TEXT NOT NULL,
		accepted_by TEXT NOT NULL DEFAULT '',
		reason      TEXT NOT NULL DEFAULT '',
		created_at  TEXT NOT NULL
	);
	CREATE INDEX revisions_record ON revisions(record_id);
	CREATE TABLE state_changes (
		id                INTEGER PRIMARY KEY AUTOINCREMENT,
		record_id         TEXT NOT NULL REFERENCES records(id),
		from_state        TEXT NOT NULL,
		to_state          TEXT NOT NULL,
		author            TEXT NOT NULL,
		author_kind       TEXT NOT NULL,
		reason            TEXT NOT NULL DEFAULT '',
		guideline_version INTEGER NOT NULL DEFAULT 0,
		created_at        TEXT NOT NULL
	);
	CREATE INDEX state_changes_record ON state_changes(record_id);
	CREATE TABLE proposals (
		id          INTEGER PRIMARY KEY AUTOINCREMENT,
		record_id   TEXT NOT NULL REFERENCES records(id),
		base_rev    INTEGER NOT NULL,
		messages    TEXT NOT NULL,
		explanation TEXT NOT NULL DEFAULT '',
		author      TEXT NOT NULL,
		author_kind TEXT NOT NULL,
		batch_id    TEXT NOT NULL DEFAULT '',
		model       TEXT NOT NULL DEFAULT '',
		cost_usd    REAL NOT NULL DEFAULT 0,
		status      TEXT NOT NULL,
		decided_by  TEXT NOT NULL DEFAULT '',
		created_at  TEXT NOT NULL
	);
	CREATE INDEX proposals_record ON proposals(record_id);
	CREATE INDEX proposals_batch ON proposals(batch_id);
	CREATE TABLE signals (
		record_id  TEXT NOT NULL REFERENCES records(id),
		kind       TEXT NOT NULL,
		name       TEXT NOT NULL,
		value      REAL NOT NULL DEFAULT 0,
		detail     TEXT NOT NULL DEFAULT '',
		restored   INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL,
		PRIMARY KEY (record_id, kind, name)
	);
	CREATE TABLE guidelines (
		kind        TEXT NOT NULL,
		version     INTEGER NOT NULL,
		body        TEXT NOT NULL,
		author      TEXT NOT NULL,
		author_kind TEXT NOT NULL,
		created_at  TEXT NOT NULL,
		PRIMARY KEY (kind, version)
	);
	CREATE TABLE llm_calls (
		id             INTEGER PRIMARY KEY AUTOINCREMENT,
		purpose        TEXT NOT NULL,
		model          TEXT NOT NULL,
		prompt_version TEXT NOT NULL DEFAULT '',
		cost_usd       REAL NOT NULL DEFAULT 0,
		created_at     TEXT NOT NULL
	);`,
	`CREATE TABLE batches (
		id          TEXT PRIMARY KEY,
		instruction TEXT NOT NULL,
		record_ids  TEXT NOT NULL,
		model       TEXT NOT NULL DEFAULT '',
		done_ids    TEXT NOT NULL DEFAULT '[]',
		created_by  TEXT NOT NULL,
		created_at  TEXT NOT NULL
	);
	CREATE TABLE guideline_suggestions (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		kind       TEXT NOT NULL,
		addition   TEXT NOT NULL,
		evidence   TEXT NOT NULL DEFAULT '',
		author     TEXT NOT NULL,
		status     TEXT NOT NULL,
		decided_by TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL
	);`,
	// Approval now requires no active quality flag. Records approved under the old rules
	// while flagged go back to draft so a reviewer fixes the record or overrides the flag.
	`CREATE TEMP TABLE flagged_approved AS
		SELECT r.id FROM records r WHERE r.state = 'approved' AND EXISTS (
			SELECT 1 FROM signals s WHERE s.record_id = r.id AND s.restored = 0
			AND s.kind IN ('rule', 'duplicate', 'contaminated'));
	INSERT INTO state_changes (record_id, from_state, to_state, author, author_kind, reason, guideline_version, created_at)
		SELECT id, 'approved', 'draft', 'curation', 'system',
			'approved with an active quality flag: fix the record or override the flag, then review again',
			COALESCE((SELECT MAX(version) FROM guidelines WHERE kind = 'review'), 0),
			strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
		FROM flagged_approved;
	UPDATE records SET state = 'draft' WHERE id IN (SELECT id FROM flagged_approved);
	DROP TABLE flagged_approved;`,
	// Agent sessions: tool-definition sets (pinned by content hash) and self-training rounds.
	`CREATE TABLE tool_sets (
		hash        TEXT PRIMARY KEY,
		harness     TEXT NOT NULL DEFAULT '',
		label       TEXT NOT NULL DEFAULT '',
		definitions TEXT NOT NULL,
		created_by  TEXT NOT NULL,
		created_at  TEXT NOT NULL
	);
	CREATE INDEX tool_sets_harness ON tool_sets(harness);
	ALTER TABLE records ADD COLUMN tool_set TEXT NOT NULL DEFAULT '';
	CREATE TABLE rounds (
		id         TEXT PRIMARY KEY,
		model      TEXT NOT NULL,
		task_set   TEXT NOT NULL,
		attempts   INTEGER NOT NULL,
		spend_usd  REAL NOT NULL DEFAULT 0,
		status     TEXT NOT NULL,
		created_by TEXT NOT NULL,
		created_at TEXT NOT NULL
	);`,
	// Self-training rounds: how much of each round reviewers audit before bulk approval.
	`ALTER TABLE rounds ADD COLUMN audit_share REAL NOT NULL DEFAULT 0.2;
	ALTER TABLE rounds ADD COLUMN audit_min INTEGER NOT NULL DEFAULT 5;
	ALTER TABLE rounds ADD COLUMN max_audit_reject REAL NOT NULL DEFAULT 0.2;
	ALTER TABLE rounds ADD COLUMN note TEXT NOT NULL DEFAULT '';`,
	// Projects: the store remembers which project it belongs to (key "project").
	`CREATE TABLE meta (
		key   TEXT PRIMARY KEY,
		value TEXT NOT NULL
	);`,
	// Sales packs: the content hash of each pack version records were made under.
	`CREATE TABLE pack_versions (
		pack       TEXT NOT NULL,
		version    INTEGER NOT NULL,
		hash       TEXT NOT NULL,
		created_at TEXT NOT NULL,
		PRIMARY KEY (pack, version)
	);`,
	// Tenants and projects: every row says whose it is, as in the t10 module's Postgres store.
	`ALTER TABLE records ADD COLUMN tenant_id TEXT NOT NULL DEFAULT 'local';
	ALTER TABLE records ADD COLUMN project_id TEXT NOT NULL DEFAULT '';
	UPDATE records SET project_id = COALESCE((SELECT value FROM meta WHERE key = 'project'), '');
	ALTER TABLE revisions ADD COLUMN tenant_id TEXT NOT NULL DEFAULT 'local';
	ALTER TABLE revisions ADD COLUMN project_id TEXT NOT NULL DEFAULT '';
	UPDATE revisions SET project_id = COALESCE((SELECT value FROM meta WHERE key = 'project'), '');
	ALTER TABLE state_changes ADD COLUMN tenant_id TEXT NOT NULL DEFAULT 'local';
	ALTER TABLE state_changes ADD COLUMN project_id TEXT NOT NULL DEFAULT '';
	UPDATE state_changes SET project_id = COALESCE((SELECT value FROM meta WHERE key = 'project'), '');
	ALTER TABLE proposals ADD COLUMN tenant_id TEXT NOT NULL DEFAULT 'local';
	ALTER TABLE proposals ADD COLUMN project_id TEXT NOT NULL DEFAULT '';
	UPDATE proposals SET project_id = COALESCE((SELECT value FROM meta WHERE key = 'project'), '');
	CREATE TABLE signals_scoped (
		tenant_id  TEXT NOT NULL DEFAULT 'local',
		project_id TEXT NOT NULL DEFAULT '',
		record_id  TEXT NOT NULL REFERENCES records(id),
		kind       TEXT NOT NULL,
		name       TEXT NOT NULL,
		value      REAL NOT NULL DEFAULT 0,
		detail     TEXT NOT NULL DEFAULT '',
		restored   INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL,
		PRIMARY KEY (tenant_id, project_id, record_id, kind, name)
	);
	INSERT INTO signals_scoped (tenant_id, project_id, record_id, kind, name, value, detail, restored, created_at) SELECT 'local', COALESCE((SELECT value FROM meta WHERE key = 'project'), ''), record_id, kind, name, value, detail, restored, created_at FROM signals;
	DROP TABLE signals;
	ALTER TABLE signals_scoped RENAME TO signals;
	CREATE TABLE guidelines_scoped (
		tenant_id  TEXT NOT NULL DEFAULT 'local',
		project_id TEXT NOT NULL DEFAULT '',
		kind        TEXT NOT NULL,
		version     INTEGER NOT NULL,
		body        TEXT NOT NULL,
		author      TEXT NOT NULL,
		author_kind TEXT NOT NULL,
		created_at  TEXT NOT NULL,
		PRIMARY KEY (tenant_id, project_id, kind, version)
	);
	INSERT INTO guidelines_scoped (tenant_id, project_id, kind, version, body, author, author_kind, created_at) SELECT 'local', COALESCE((SELECT value FROM meta WHERE key = 'project'), ''), kind, version, body, author, author_kind, created_at FROM guidelines;
	DROP TABLE guidelines;
	ALTER TABLE guidelines_scoped RENAME TO guidelines;
	ALTER TABLE llm_calls ADD COLUMN tenant_id TEXT NOT NULL DEFAULT 'local';
	ALTER TABLE llm_calls ADD COLUMN project_id TEXT NOT NULL DEFAULT '';
	UPDATE llm_calls SET project_id = COALESCE((SELECT value FROM meta WHERE key = 'project'), '');
	ALTER TABLE batches ADD COLUMN tenant_id TEXT NOT NULL DEFAULT 'local';
	ALTER TABLE batches ADD COLUMN project_id TEXT NOT NULL DEFAULT '';
	UPDATE batches SET project_id = COALESCE((SELECT value FROM meta WHERE key = 'project'), '');
	ALTER TABLE guideline_suggestions ADD COLUMN tenant_id TEXT NOT NULL DEFAULT 'local';
	ALTER TABLE guideline_suggestions ADD COLUMN project_id TEXT NOT NULL DEFAULT '';
	UPDATE guideline_suggestions SET project_id = COALESCE((SELECT value FROM meta WHERE key = 'project'), '');
	CREATE TABLE tool_sets_scoped (
		tenant_id  TEXT NOT NULL DEFAULT 'local',
		project_id TEXT NOT NULL DEFAULT '',
		hash        TEXT NOT NULL,
		harness     TEXT NOT NULL DEFAULT '',
		label       TEXT NOT NULL DEFAULT '',
		definitions TEXT NOT NULL,
		created_by  TEXT NOT NULL,
		created_at  TEXT NOT NULL,
		PRIMARY KEY (tenant_id, project_id, hash)
	);
	INSERT INTO tool_sets_scoped (tenant_id, project_id, hash, harness, label, definitions, created_by, created_at) SELECT 'local', COALESCE((SELECT value FROM meta WHERE key = 'project'), ''), hash, harness, label, definitions, created_by, created_at FROM tool_sets;
	DROP TABLE tool_sets;
	ALTER TABLE tool_sets_scoped RENAME TO tool_sets;
	ALTER TABLE rounds ADD COLUMN tenant_id TEXT NOT NULL DEFAULT 'local';
	ALTER TABLE rounds ADD COLUMN project_id TEXT NOT NULL DEFAULT '';
	UPDATE rounds SET project_id = COALESCE((SELECT value FROM meta WHERE key = 'project'), '');
	CREATE TABLE pack_versions_scoped (
		tenant_id  TEXT NOT NULL DEFAULT 'local',
		project_id TEXT NOT NULL DEFAULT '',
		pack       TEXT NOT NULL,
		version    INTEGER NOT NULL,
		hash       TEXT NOT NULL,
		created_at TEXT NOT NULL,
		PRIMARY KEY (tenant_id, project_id, pack, version)
	);
	INSERT INTO pack_versions_scoped (tenant_id, project_id, pack, version, hash, created_at) SELECT 'local', COALESCE((SELECT value FROM meta WHERE key = 'project'), ''), pack, version, hash, created_at FROM pack_versions;
	DROP TABLE pack_versions;
	ALTER TABLE pack_versions_scoped RENAME TO pack_versions;
	CREATE INDEX records_scope ON records(tenant_id, project_id, state);
	CREATE INDEX tool_sets_harness ON tool_sets(tenant_id, project_id, harness);`,
	// The index of the project's files (datasets, runs, evaluations, models), as in Postgres.
	`CREATE TABLE artifact_index (
		tenant_id  TEXT NOT NULL,
		project_id TEXT NOT NULL,
		kind       TEXT NOT NULL,
		key        TEXT NOT NULL,
		created_at TEXT NOT NULL,
		summary    TEXT NOT NULL DEFAULT '{}',
		PRIMARY KEY (tenant_id, project_id, kind, key)
	);`,
	// Authors in the module: the agent a person acted through, and the person's display name.
	`ALTER TABLE revisions ADD COLUMN author_via TEXT NOT NULL DEFAULT '';
	ALTER TABLE revisions ADD COLUMN author_display TEXT NOT NULL DEFAULT '';
	ALTER TABLE state_changes ADD COLUMN author_via TEXT NOT NULL DEFAULT '';
	ALTER TABLE state_changes ADD COLUMN author_display TEXT NOT NULL DEFAULT '';
	ALTER TABLE proposals ADD COLUMN author_via TEXT NOT NULL DEFAULT '';
	ALTER TABLE proposals ADD COLUMN author_display TEXT NOT NULL DEFAULT '';`,
	// Jobs, as in Postgres: the CLI records its long runs here too (web-operations).
	`CREATE TABLE jobs (
		tenant_id        TEXT NOT NULL,
		project_id       TEXT NOT NULL,
		id               TEXT PRIMARY KEY,
		kind             TEXT NOT NULL,
		lock_key         TEXT NOT NULL,
		inputs           TEXT NOT NULL DEFAULT '{}',
		estimate         TEXT NOT NULL DEFAULT '{}',
		started_by       TEXT NOT NULL,
		state            TEXT NOT NULL,
		progress         TEXT NOT NULL DEFAULT '',
		cost_usd         REAL NOT NULL DEFAULT 0,
		log              TEXT NOT NULL DEFAULT '',
		result           TEXT NOT NULL DEFAULT '{}',
		error            TEXT NOT NULL DEFAULT '',
		cancel_requested INTEGER NOT NULL DEFAULT 0,
		worker           TEXT NOT NULL DEFAULT '',
		heartbeat_at     TEXT NOT NULL DEFAULT '',
		created_at       TEXT NOT NULL,
		started_at       TEXT NOT NULL DEFAULT '',
		finished_at      TEXT NOT NULL DEFAULT '',
		notified         INTEGER NOT NULL DEFAULT 0
	);
	CREATE UNIQUE INDEX jobs_one_active ON jobs (tenant_id, project_id, lock_key) WHERE state IN ('queued', 'running');
	CREATE INDEX jobs_queue ON jobs (state, created_at);`,
	// The job a follow-up was queued after, as in Postgres.
	`ALTER TABLE jobs ADD COLUMN after_job TEXT NOT NULL DEFAULT '';`,
}

// scopedTables are the tables whose rows carry tenant_id and project_id (all but meta).
var scopedTables = []string{"artifact_index", "jobs", "records", "revisions", "state_changes", "proposals", "signals", "guidelines", "llm_calls", "batches", "guideline_suggestions", "tool_sets", "rounds", "pack_versions"}

// Store is the curation store: one SQLite file holding records and their full history.
type Store struct {
	db     *DB
	pool   *pgxpool.Pool // Postgres only: the pool under db, and its schema
	schema string
	// scoped handles (from For) share their root's database; closing one does nothing.
	scoped bool
	path   string
	now    func() time.Time
	// project is the project this store was opened for; reviewers, when non-empty, are the
	// only humans allowed to make review changes in it.
	project   string
	reviewers []string
	operators []string
}

// Open opens (creating if needed) the store at path and applies pending migrations.
func Open(path string) (*Store, error) {
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	dsn := "file:" + path + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	raw, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	raw.SetMaxOpenConns(1) // SQLite serializes writes; one connection avoids SQLITE_BUSY in-process
	db := &DB{DB: raw, Dialect: SQLite, Scope: Scope{Tenant: LocalTenant}}
	s := &Store{db: db, path: path, now: func() time.Time { return time.Now().UTC() }}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate %s: %w", path, err)
	}
	// A local store's rows belong to the project it is marked with ("" until marked).
	if p, err := s.Project(context.Background()); err == nil {
		s.db.Scope.Project = p
	}
	return s, nil
}

// For returns a handle on the same database for another tenant and project. Its reviewer
// list starts empty; the caller sets it from the project's settings.
func (s *Store) For(sc Scope) *Store {
	db := *s.db
	db.Scope = sc
	return &Store{db: &db, path: s.path, pool: s.pool, schema: s.schema, now: s.now, project: sc.Project, scoped: true}
}

// Pool is a Postgres store's connection pool (nil for SQLite), for stores that live beside
// the curation tables in the module's schema, such as the ontology's drafts and undo entries.
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

// Schema is a Postgres store's schema ("" for SQLite).
func (s *Store) Schema() string { return s.schema }

// Scope is whose rows this handle reads and writes.
func (s *Store) Scope() Scope { return s.db.Scope }

// Close closes the database.
func (s *Store) Close() error {
	if s.scoped {
		return nil
	}
	err := s.db.Close()
	if s.pool != nil {
		s.pool.Close()
	}
	return err
}

// Path returns the store's file path.
func (s *Store) Path() string { return s.path }

// SetClock overrides the time source (tests).
func (s *Store) SetClock(now func() time.Time) { s.now = now }

func (s *Store) migrate(ctx context.Context) error {
	var version int
	if err := s.db.DB.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > 0 && version < len(migrations) {
		// Upgrading a store with data: keep a copy of it as it was first.
		dst := fmt.Sprintf("%s.pre-v%d-%s.db", s.path, len(migrations), s.now().Format("20060102T150405Z"))
		if _, err := s.db.DB.ExecContext(ctx, `VACUUM INTO '`+strings.ReplaceAll(dst, "'", "''")+`'`); err != nil {
			return fmt.Errorf("backup before migrating: %w", err)
		}
	}
	for i := version; i < len(migrations); i++ {
		tx, err := s.db.DB.BeginTx(ctx, nil) // raw: migrations aren't scoped
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) ts() string { return s.now().Format(time.RFC3339Nano) }

func parseTS(v string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, v)
	return t
}

func newID(prefix string) string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return prefix + hex.EncodeToString(b)
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func (s *Store) inTx(ctx context.Context, fn func(*Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// DB exposes the handle for read-only reporting queries in sibling packages. Its queries take
// `?` placeholders on either dialect.
func (s *Store) DB() *DB { return s.db }

// Dialect is the database the store runs on.
func (s *Store) Dialect() Dialect { return s.db.Dialect }
