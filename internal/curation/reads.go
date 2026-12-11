package curation

import (
	"context"
	"time"
)

// NotificationReads are when a person read each of these notifications (the module only).
func (s *Store) NotificationReads(ctx context.Context, user string) (map[string]time.Time, error) {
	if err := s.projectsHere(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, read_at FROM notification_reads WHERE @tenant AND user_id = ?`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var id, at string
		if err := rows.Scan(&id, &at); err != nil {
			return nil, err
		}
		out[id] = parseTS(at)
	}
	return out, rows.Err()
}

// MarkNotificationsRead records that a person read these notifications.
func (s *Store) MarkNotificationsRead(ctx context.Context, user string, ids []string) error {
	if err := s.projectsHere(); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO notification_reads (tenant_id, user_id, id, read_at) VALUES (@tval, ?, ?, ?)
			ON CONFLICT (tenant_id, user_id, id) DO NOTHING`, user, id, s.ts()); err != nil {
			return err
		}
	}
	return nil
}
