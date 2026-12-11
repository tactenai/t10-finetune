package curation

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// ToolSet is the exact set of tools a harness offered, stored once and identified by a hash
// of its content. Sessions reference it, so a changed tool description yields a new set
// and older sessions keep the definitions they were made with.
type ToolSet struct {
	Hash      string    `json:"hash"`
	Harness   string    `json:"harness,omitempty"` // which harness offered these tools
	Label     string    `json:"label,omitempty"`   // e.g. the harness version
	Tools     []ToolDef `json:"tools"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// Tool returns the definition of a tool by name.
func (t *ToolSet) Tool(name string) (ToolDef, bool) {
	for _, d := range t.Tools {
		if d.Name == name {
			return d, true
		}
	}
	return ToolDef{}, false
}

// CanonicalTools sorts definitions by name and normalizes each schema's JSON (key order,
// whitespace), so equal tool sets hash equally however they were listed.
func CanonicalTools(defs []ToolDef) ([]ToolDef, error) {
	out := make([]ToolDef, len(defs))
	seen := map[string]bool{}
	for i, d := range defs {
		if strings.TrimSpace(d.Name) == "" {
			return nil, fmt.Errorf("tool %d has no name", i+1)
		}
		if seen[d.Name] {
			return nil, fmt.Errorf("tool %q is listed twice", d.Name)
		}
		seen[d.Name] = true
		schema := d.InputSchema
		if len(schema) == 0 {
			schema = json.RawMessage(`{"type":"object"}`)
		}
		var v any
		if err := json.Unmarshal(schema, &v); err != nil {
			return nil, fmt.Errorf("tool %q: input schema is not JSON: %w", d.Name, err)
		}
		if _, ok := v.(map[string]any); !ok {
			return nil, fmt.Errorf("tool %q: input schema must be a JSON object", d.Name)
		}
		canon, _ := json.Marshal(v) // map keys marshal sorted
		out[i] = ToolDef{Name: d.Name, Description: d.Description, InputSchema: canon}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// HashTools returns the content hash of a tool set.
func HashTools(defs []ToolDef) (string, error) {
	canon, err := CanonicalTools(defs)
	if err != nil {
		return "", err
	}
	b, _ := json.Marshal(canon)
	sum := sha256.Sum256(b)
	return "ts_" + hex.EncodeToString(sum[:])[:16], nil
}

// PutToolSet stores a tool set and returns it. Storing identical definitions again returns
// the existing set unchanged (same hash, original harness and label).
func (s *Store) PutToolSet(ctx context.Context, author Author, harness, label string, defs []ToolDef) (*ToolSet, error) {
	if err := validateAuthor(author); err != nil {
		return nil, err
	}
	if len(defs) == 0 {
		return nil, errors.New("a tool set needs at least one tool")
	}
	canon, err := CanonicalTools(defs)
	if err != nil {
		return nil, err
	}
	hash, _ := HashTools(canon)
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO tool_sets (@scols, hash, harness, label, definitions, created_by, created_at) VALUES (@svals, ?,?,?,?,?,?)
		 ON CONFLICT(@scols, hash) DO NOTHING`, hash, harness, label, mustJSON(canon), author.Name, s.ts()); err != nil {
		return nil, err
	}
	return s.ToolSet(ctx, hash)
}

const toolSetCols = `hash, harness, label, definitions, created_by, created_at`

func scanToolSet(sc interface{ Scan(...any) error }) (*ToolSet, error) {
	var t ToolSet
	var defs, created string
	if err := sc.Scan(&t.Hash, &t.Harness, &t.Label, &defs, &t.CreatedBy, &created); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(defs), &t.Tools); err != nil {
		return nil, err
	}
	t.CreatedAt = parseTS(created)
	return &t, nil
}

// ToolSet returns a stored tool set by hash.
func (s *Store) ToolSet(ctx context.Context, hash string) (*ToolSet, error) {
	t, err := scanToolSet(s.db.QueryRowContext(ctx, `SELECT `+toolSetCols+` FROM tool_sets WHERE @scope AND hash = ?`, hash))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("tool set %s: %w", hash, ErrNotFound)
	}
	return t, err
}

// ToolSetsForHarness lists a harness's tool sets, newest first.
func (s *Store) ToolSetsForHarness(ctx context.Context, harness string) ([]*ToolSet, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+toolSetCols+` FROM tool_sets WHERE @scope AND harness = ? ORDER BY created_at DESC, `+s.db.Dialect.insertOrder()+` DESC`, harness)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*ToolSet
	for rows.Next() {
		t, err := scanToolSet(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// OutdatedSession is an approved session made with a harness's older tool set.
type OutdatedSession struct {
	RecordID string `json:"record_id"`
	Harness  string `json:"harness"`
	ToolSet  string `json:"tool_set"`
	Label    string `json:"label,omitempty"`
	Latest   string `json:"latest"`
}

// ApprovedWithOlderToolSets lists approved sessions whose tool set is not the newest one
// stored for its harness: after a harness changes its tools, these need re-review.
func (s *Store) ApprovedWithOlderToolSets(ctx context.Context) ([]OutdatedSession, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.id, t.harness, t.hash, t.label,
		       (SELECT l.hash FROM tool_sets l WHERE @scope(l) AND l.harness = t.harness ORDER BY l.created_at DESC, l.`+s.db.Dialect.insertOrder()+` DESC LIMIT 1)
		FROM records r JOIN tool_sets t ON @scope(t) AND t.hash = r.tool_set
		WHERE @scope(r) AND r.state = ? AND t.harness <> ''
		ORDER BY t.harness, r.id`, StateApproved)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OutdatedSession
	for rows.Next() {
		var o OutdatedSession
		if err := rows.Scan(&o.RecordID, &o.Harness, &o.ToolSet, &o.Label, &o.Latest); err != nil {
			return nil, err
		}
		if o.ToolSet != o.Latest {
			out = append(out, o)
		}
	}
	return out, rows.Err()
}
