package curation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"t10-finetune/internal/projectcfg"
)

// ProjectRow is a fine-tune project in the module: a row in a tenant. Locally a project is
// a folder with an ft.yaml instead.
type ProjectRow struct {
	Name      string
	Template  string
	Settings  projectcfg.Settings // Reviewers and Operators are user IDs
	CreatedBy string
	CreatedAt time.Time
	Archived  bool
}

// ErrProjectExists is returned for a project name already used in the tenant.
var ErrProjectExists = errors.New("project already exists")

// ErrLocalProjects is returned for project-row calls on a local store, whose projects are
// folders.
var ErrLocalProjects = errors.New("a local store's projects are folders (ft project new)")

var projectName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func (s *Store) projectsHere() error {
	if s.db.Dialect == SQLite {
		return ErrLocalProjects
	}
	return nil
}

// CreateProject adds a project to the handle's tenant. Names are kebab-case and unique in
// the tenant.
func (s *Store) CreateProject(ctx context.Context, by Author, p ProjectRow) (*ProjectRow, error) {
	if err := s.projectsHere(); err != nil {
		return nil, err
	}
	if !projectName.MatchString(p.Name) {
		return nil, fmt.Errorf("project name %q must be lower-case kebab-case", p.Name)
	}
	settings, err := projectcfg.Marshal(&p.Settings)
	if err != nil {
		return nil, err
	}
	now := s.ts()
	res, err := s.db.ExecContext(ctx, `INSERT INTO projects (tenant_id, name, template, settings, reviewers, operators, created_by, created_at)
		VALUES (@tval, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (tenant_id, name) DO NOTHING`,
		p.Name, p.Template, string(settings), mustJSON(nonNil(p.Settings.Reviewers)), mustJSON(nonNil(p.Settings.Operators)), by.Name, now)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, fmt.Errorf("%w: %s is already a project in this tenant", ErrProjectExists, p.Name)
	}
	return s.ProjectRow(ctx, p.Name)
}

func nonNil(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

const projectCols = `name, template, settings, reviewers, operators, created_by, created_at, archived_at`

func scanProject(sc interface{ Scan(...any) error }) (*ProjectRow, error) {
	var p ProjectRow
	var settings, reviewers, operators, created, archived string
	if err := sc.Scan(&p.Name, &p.Template, &settings, &reviewers, &operators, &p.CreatedBy, &created, &archived); err != nil {
		return nil, err
	}
	if err := projectcfg.Decode([]byte(settings), &p.Settings, nil); err != nil {
		return nil, fmt.Errorf("project %s settings: %w", p.Name, err)
	}
	if err := jsonInto(reviewers, &p.Settings.Reviewers); err != nil {
		return nil, err
	}
	if err := jsonInto(operators, &p.Settings.Operators); err != nil {
		return nil, err
	}
	p.CreatedAt, p.Archived = parseTS(created), archived != ""
	return &p, nil
}

// ProjectRow returns one project of the handle's tenant, archived or not.
func (s *Store) ProjectRow(ctx context.Context, name string) (*ProjectRow, error) {
	if err := s.projectsHere(); err != nil {
		return nil, err
	}
	p, err := scanProject(s.db.QueryRowContext(ctx, `SELECT `+projectCols+` FROM projects WHERE @tenant AND name = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("project %s: %w", name, ErrNotFound)
	}
	return p, err
}

// ProjectRows lists the tenant's projects by name, leaving out archived ones unless asked.
func (s *Store) ProjectRows(ctx context.Context, archived bool) ([]*ProjectRow, error) {
	if err := s.projectsHere(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+projectCols+` FROM projects WHERE @tenant AND (? OR archived_at = '') ORDER BY name`, archived)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*ProjectRow
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SetProjectMembers replaces a project's reviewer and operator lists (user IDs).
func (s *Store) SetProjectMembers(ctx context.Context, name string, reviewers, operators []string) error {
	return s.updateProject(ctx, name, `reviewers = ?, operators = ?`, mustJSON(nonNil(reviewers)), mustJSON(nonNil(operators)))
}

// SetProjectSettings replaces a project's settings, keeping its member lists.
func (s *Store) SetProjectSettings(ctx context.Context, name string, settings projectcfg.Settings) error {
	b, err := projectcfg.Marshal(&settings)
	if err != nil {
		return err
	}
	return s.updateProject(ctx, name, `settings = ?`, string(b))
}

// ArchiveProject hides a project from lists; its data stays.
func (s *Store) ArchiveProject(ctx context.Context, name string) error {
	return s.updateProject(ctx, name, `archived_at = ?`, s.ts())
}

func (s *Store) updateProject(ctx context.Context, name, set string, args ...any) error {
	if err := s.projectsHere(); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE projects SET `+set+` WHERE @tenant AND name = ?`, append(args, name)...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("project %s: %w", name, ErrNotFound)
	}
	return nil
}

// RowSettings is a projectcfg.Source over a project row, for the module.
type RowSettings struct {
	Store *Store // a handle in the project's tenant
	Name  string
}

// Settings reads the row.
func (r RowSettings) Settings(ctx context.Context) (*projectcfg.Settings, error) {
	p, err := r.Store.ProjectRow(ctx, r.Name)
	if err != nil {
		return nil, err
	}
	return &p.Settings, nil
}

func jsonInto(s string, v any) error { return json.Unmarshal([]byte(s), v) }

// TenantProject names one open project of any tenant.
type TenantProject struct{ Tenant, Name string }

// AllOpenProjects lists every tenant's open projects. It is for the worker, which serves all
// tenants, so it reads past the handle's scope on purpose.
func (s *Store) AllOpenProjects(ctx context.Context) ([]TenantProject, error) {
	if err := s.projectsHere(); err != nil {
		return nil, err
	}
	rows, err := s.db.DB.QueryContext(ctx, `SELECT tenant_id, name FROM projects WHERE archived_at = '' ORDER BY tenant_id, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TenantProject
	for rows.Next() {
		var p TenantProject
		if err := rows.Scan(&p.Tenant, &p.Name); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
