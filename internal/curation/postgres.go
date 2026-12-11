package curation

import (
	"context"
	"embed"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/xiant10/t10-modkit/pgdb"
)

// PostgresSchema is the schema the module's tables live in.
const PostgresSchema = "tune"

// postgresLock is the advisory lock key that serializes replicas' migrations (t10-modkit's
// docs/api.md lists every service's).
const postgresLock = 7410_0120

//go:embed migrations/*.sql
var postgresMigrations embed.FS

// OpenPostgres opens the store in Postgres at url, in schema tune, applying pending
// migrations under an advisory lock so replicas take turns. The handle it returns has no
// scope: every read and write goes through Store.For.
func OpenPostgres(ctx context.Context, url string) (*Store, error) {
	return OpenPostgresSchema(ctx, url, PostgresSchema)
}

// OpenPostgresSchema is OpenPostgres in another schema, so tests sharing a database each
// get their own.
func OpenPostgresSchema(ctx context.Context, url, schema string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if err := pgdb.Migrate(ctx, pool, pgdb.Migrations{FS: postgresMigrations, Schema: schema, Lock: postgresLock}); err != nil {
		pool.Close()
		return nil, err
	}
	raw := stdlib.OpenDBFromPool(pool)
	db := &DB{DB: raw, Dialect: Postgres}
	return &Store{db: db, pool: pool, schema: schema, now: func() time.Time { return time.Now().UTC() }}, nil
}

// OpenPostgresRetry opens the store, trying again every 2 seconds for up to a minute while
// the database is starting.
func OpenPostgresRetry(ctx context.Context, url string, logf func(string, ...any)) (*Store, error) {
	deadline := time.Now().Add(time.Minute)
	for {
		s, err := OpenPostgres(ctx, url)
		if err == nil || time.Now().After(deadline) || ctx.Err() != nil {
			return s, err
		}
		if logf != nil {
			logf("open store: %v; trying again", err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// Ping checks the database answers.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }
