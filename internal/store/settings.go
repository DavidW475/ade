package store

import (
	"context"
	"database/sql"
	"errors"
)

// Setting keys.
const (
	// SettingAutoMergePaused is "true" while auto-merge is paused in the dashboard.
	SettingAutoMergePaused = "auto_merge_paused"
)

// GetSetting returns a daemon-wide setting ("" if unset).
func (s *Store) GetSetting(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetSetting stores a daemon-wide setting.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')`, key, value)
	return err
}
