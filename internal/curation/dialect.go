package curation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Dialect is the SQL database a store runs on. The store's queries are written once, with `?`
// placeholders and portable SQL; the dialect rebinds the placeholders and supplies the few
// expressions that differ.
type Dialect string

const (
	// SQLite is the CLI's local store: one file per project.
	SQLite Dialect = "sqlite"
	// Postgres is the t10 module's store: one schema, every row keyed by tenant and project.
	Postgres Dialect = "postgres"
)

// rebind turns `?` placeholders into `$1`, `$2`, ... for Postgres. A `?` inside a quoted
// string or identifier is left alone.
func (d Dialect) rebind(q string) string {
	if d != Postgres || !strings.Contains(q, "?") {
		return q
	}
	var b strings.Builder
	b.Grow(len(q) + 8)
	n := 0
	var quote byte
	for i := 0; i < len(q); i++ {
		c := q[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '?':
			n++
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(n))
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// jsonText is the expression for a top-level text field of a JSON column.
func (d Dialect) jsonText(col, field string) string {
	if d == Postgres {
		return "(" + col + ")::jsonb->>'" + field + "'"
	}
	return "json_extract(" + col + ", '$." + field + "')"
}

// Scope is whose rows a store handle reads and writes: a tenant and a fine-tune project.
// The CLI's local store is tenant "local".
type Scope struct {
	Tenant  string
	Project string
}

// LocalTenant is the tenant of every local (CLI) store.
const LocalTenant = "local"

// ErrNoScope is returned for a query run on a handle that has no tenant.
var ErrNoScope = errors.New("store handle has no tenant scope; use Store.For")

// Scope tokens in queries. Every reference to a scoped table needs one, so a query can't
// forget whose rows it means:
//
//	@scope(r)  r.tenant_id = ? AND r.project_id = ?   (in a WHERE or ON)
//	@scope     tenant_id = ? AND project_id = ?
//	@scols     tenant_id, project_id                  (an INSERT's columns)
//	@svals     ?, ?                                   (its values)
//	@tenant    tenant_id = ?                          (tables keyed by tenant only: projects)
//	@tval      ?                                      (the tenant, as an INSERT value)
var (
	scopeToken = regexp.MustCompile(`@scope\((\w+)\)|@scope\b|@scols\b|@svals\b|@tenant\b|@tval\b`)
	tableRef   = regexp.MustCompile(`(?i)\b(?:FROM|JOIN|INTO|UPDATE)\s+(\w+)`)
)

// expand replaces the scope tokens and splices the scope's values into args at their
// placeholders' positions. It refuses a query that refers to more scoped tables than it has
// scope tokens, and any scoped query on a handle with no tenant.
func (sc Scope) expand(q string, args []any) (string, []any, error) {
	refs := 0
	for _, m := range tableRef.FindAllStringSubmatch(q, -1) {
		if t := strings.ToLower(m[1]); scoped[t] || tenantScoped[t] {
			refs++
		}
	}
	toks := scopeToken.FindAllStringIndex(q, -1)
	n := 0
	for _, t := range toks {
		if q[t[0]:t[1]] != "@scols" {
			n++
		}
	}
	if n < refs {
		return "", nil, fmt.Errorf("query refers to %d scoped tables but has %d scope tokens: %s", refs, n, strings.Join(strings.Fields(q), " "))
	}
	if len(toks) == 0 {
		return q, args, nil
	}
	if sc.Tenant == "" {
		return "", nil, ErrNoScope
	}
	var b strings.Builder
	out := make([]any, 0, len(args)+2*len(toks))
	last, used := 0, 0
	for _, t := range toks {
		before := q[last:t[0]]
		k := strings.Count(before, "?")
		out = append(out, args[used:used+k]...)
		used += k
		b.WriteString(before)
		tok := q[t[0]:t[1]]
		switch {
		case tok == "@scols":
			b.WriteString("tenant_id, project_id")
		case tok == "@svals":
			b.WriteString("?, ?")
			out = append(out, sc.Tenant, sc.Project)
		case tok == "@tenant":
			b.WriteString("tenant_id = ?")
			out = append(out, sc.Tenant)
		case tok == "@tval":
			b.WriteString("?")
			out = append(out, sc.Tenant)
		case tok == "@scope":
			b.WriteString("tenant_id = ? AND project_id = ?")
			out = append(out, sc.Tenant, sc.Project)
		default:
			a := tok[len("@scope(") : len(tok)-1]
			b.WriteString(a + ".tenant_id = ? AND " + a + ".project_id = ?")
			out = append(out, sc.Tenant, sc.Project)
		}
		last = t[1]
	}
	b.WriteString(q[last:])
	out = append(out, args[used:]...)
	return b.String(), out, nil
}

var scoped = map[string]bool{}

// tenantScoped are tables keyed by tenant alone.
var tenantScoped = map[string]bool{"projects": true, "notification_reads": true}

func init() {
	for _, t := range scopedTables {
		scoped[t] = true
	}
}

// insertOrder is the column that orders a table's rows by when they were inserted.
func (d Dialect) insertOrder() string {
	if d == Postgres {
		return "seq"
	}
	return "rowid"
}

// DB is a store's database handle: database/sql with the handle's scope expanded and the
// dialect's placeholders applied to every query, so callers write `?` placeholders and scope
// tokens on either database. The embedded *sql.DB is the raw handle (migrations, tests).
type DB struct {
	*sql.DB
	Dialect Dialect
	Scope   Scope
}

func (d *DB) prep(q string, args []any) (string, []any, error) {
	q, args, err := d.Scope.expand(q, args)
	return d.Dialect.rebind(q), args, err
}

// ExecContext runs a statement.
func (d *DB) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	q, args, err := d.prep(q, args)
	if err != nil {
		return nil, err
	}
	return d.DB.ExecContext(ctx, q, args...)
}

// QueryContext runs a query.
func (d *DB) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	q, args, err := d.prep(q, args)
	if err != nil {
		return nil, err
	}
	return d.DB.QueryContext(ctx, q, args...)
}

// QueryRowContext runs a query that returns at most one row. A refused query's error comes
// back from the row's Scan.
func (d *DB) QueryRowContext(ctx context.Context, q string, args ...any) *Row {
	q, args, err := d.prep(q, args)
	if err != nil {
		return &Row{err: err}
	}
	return &Row{row: d.DB.QueryRowContext(ctx, q, args...)}
}

// BeginTx starts a transaction with the same scope and dialect.
func (d *DB) BeginTx(ctx context.Context, opts *sql.TxOptions) (*Tx, error) {
	tx, err := d.DB.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &Tx{Tx: tx, db: d}, nil
}

// Row is one row's result, or the error that kept the query from running.
type Row struct {
	row *sql.Row
	err error
}

// Scan copies the row's columns into dest.
func (r *Row) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return r.row.Scan(dest...)
}

// Tx is a transaction on a DB.
type Tx struct {
	*sql.Tx
	db *DB
}

// ExecContext runs a statement in the transaction.
func (t *Tx) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	q, args, err := t.db.prep(q, args)
	if err != nil {
		return nil, err
	}
	return t.Tx.ExecContext(ctx, q, args...)
}

// QueryContext runs a query in the transaction.
func (t *Tx) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	q, args, err := t.db.prep(q, args)
	if err != nil {
		return nil, err
	}
	return t.Tx.QueryContext(ctx, q, args...)
}

// QueryRowContext runs a one-row query in the transaction.
func (t *Tx) QueryRowContext(ctx context.Context, q string, args ...any) *Row {
	q, args, err := t.db.prep(q, args)
	if err != nil {
		return &Row{err: err}
	}
	return &Row{row: t.Tx.QueryRowContext(ctx, q, args...)}
}

// querier is what both DB and Tx offer.
type querier interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *Row
}

// insertID runs an INSERT and returns the new row's integer `id`. It uses RETURNING, which
// both SQLite and Postgres support, instead of LastInsertId, which pgx doesn't.
func insertID(ctx context.Context, q querier, query string, args ...any) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, query+" RETURNING id", args...).Scan(&id)
	return id, err
}
