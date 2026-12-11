package curation

import (
	"context"
	"encoding/json"
	"time"
)

// Artifact kinds in the index.
const (
	ArtifactDataset    = "dataset"
	ArtifactRun        = "run"
	ArtifactEvaluation = "evaluation"
	ArtifactModel      = "model"
)

// ArtifactEntry is one indexed file set: a dataset version, run, evaluation or model.
type ArtifactEntry struct {
	Kind      string
	Key       string
	CreatedAt time.Time
	Summary   json.RawMessage // what search and the ontology show without reading the files
}

// PutArtifact adds or replaces an index entry.
func (s *Store) PutArtifact(ctx context.Context, e ArtifactEntry) error {
	summary := string(e.Summary)
	if summary == "" {
		summary = "{}"
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO artifact_index (@scols, kind, key, created_at, summary) VALUES (@svals, ?, ?, ?, ?)
		ON CONFLICT (@scols, kind, key) DO UPDATE SET created_at = excluded.created_at, summary = excluded.summary`,
		e.Kind, e.Key, e.CreatedAt.UTC().Format(time.RFC3339Nano), summary)
	return err
}

// DeleteArtifact removes an index entry.
func (s *Store) DeleteArtifact(ctx context.Context, kind, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM artifact_index WHERE @scope AND kind = ? AND key = ?`, kind, key)
	return err
}

// Artifacts lists the index entries of a kind ("" for all), newest first.
func (s *Store) Artifacts(ctx context.Context, kind string) ([]ArtifactEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT kind, key, created_at, summary FROM artifact_index
		WHERE @scope AND (? = '' OR kind = ?) ORDER BY created_at DESC, key`, kind, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ArtifactEntry
	for rows.Next() {
		var e ArtifactEntry
		var created, summary string
		if err := rows.Scan(&e.Kind, &e.Key, &created, &summary); err != nil {
			return nil, err
		}
		e.CreatedAt, e.Summary = parseTS(created), json.RawMessage(summary)
		out = append(out, e)
	}
	return out, rows.Err()
}
