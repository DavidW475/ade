package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/DavidW475/ade/internal/apperr"
)

// Token scopes.
const (
	ScopeRead  = "read"
	ScopeWrite = "write"
)

// APIToken is a personal API token (without the token itself).
type APIToken struct {
	ID         string     `json:"id"`
	UserID     string     `json:"user_id"`
	Name       string     `json:"name"`
	Scope      string     `json:"scope"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

// CreateAPIToken stores a token by its hash.
func (s *Store) CreateAPIToken(ctx context.Context, t *APIToken, hash string) error {
	var exp any
	if t.ExpiresAt != nil {
		exp = t.ExpiresAt.UTC().Format(time.RFC3339)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO api_tokens (id, user_id, name, token_hash, scope, expires_at) VALUES (?, ?, ?, ?, ?, ?)`,
		t.ID, t.UserID, t.Name, hash, t.Scope, exp)
	return err
}

// ListAPITokens returns the tokens of a user.
func (s *Store) ListAPITokens(ctx context.Context, userID string) ([]*APIToken, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, user_id, name, scope, created_at, expires_at, last_used_at
		FROM api_tokens WHERE user_id = ? ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*APIToken{}
	for rows.Next() {
		var t APIToken
		var created string
		var exp, used sql.NullString
		if err := rows.Scan(&t.ID, &t.UserID, &t.Name, &t.Scope, &created, &exp, &used); err != nil {
			return nil, err
		}
		t.CreatedAt, t.ExpiresAt, t.LastUsedAt = parseTime(created), nullTime(exp), nullTime(used)
		out = append(out, &t)
	}
	return out, rows.Err()
}

// DeleteAPIToken revokes a token of a user.
func (s *Store) DeleteAPIToken(ctx context.Context, userID, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM api_tokens WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return apperr.NotFound("token not found")
	}
	return nil
}

// APITokenUser returns the user and scope of a valid token (not expired, user not disabled)
// and records the use at most once a minute.
func (s *Store) APITokenUser(ctx context.Context, hash string, now time.Time) (*User, string, error) {
	row := s.db.QueryRowContext(ctx, `SELECT u.id, u.name, u.display_name, u.role, u.created_at, u.disabled_at, t.scope, t.id, t.last_used_at
		FROM api_tokens t JOIN users u ON u.id = t.user_id
		WHERE t.token_hash = ? AND (t.expires_at IS NULL OR t.expires_at > ?) AND u.disabled_at IS NULL`, hash, now.UTC().Format(time.RFC3339))
	var u User
	var created string
	var disabled, used sql.NullString
	var scope, id string
	if err := row.Scan(&u.ID, &u.Name, &u.DisplayName, &u.Role, &created, &disabled, &scope, &id, &used); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", apperr.NotFound("token invalid")
		}
		return nil, "", err
	}
	u.CreatedAt = parseTime(created)
	if !used.Valid || now.Sub(parseTime(used.String)) > time.Minute {
		_, _ = s.db.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ? WHERE id = ?`, now.UTC().Format(time.RFC3339), id)
	}
	return &u, scope, nil
}
