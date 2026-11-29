package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/DavidW475/ade/internal/apperr"
)

// Owners of credentials.
const (
	OwnerUser    = "user"
	OwnerProject = "project"
)

// Secret is a stored, encrypted credential of a user or project (internal/credential encrypts and decrypts).
type Secret struct {
	OwnerKind  string
	OwnerID    string
	Name       string
	KeyID      string
	Ciphertext []byte
	UpdatedAt  time.Time
	UpdatedBy  string
}

// PutSecret creates or replaces a credential.
func (s *Store) PutSecret(ctx context.Context, c *Secret) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO credentials (owner_kind, owner_id, name, key_id, ciphertext, updated_by)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (owner_kind, owner_id, name) DO UPDATE SET key_id = excluded.key_id, ciphertext = excluded.ciphertext,
		updated_by = excluded.updated_by, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')`,
		c.OwnerKind, c.OwnerID, c.Name, c.KeyID, c.Ciphertext, c.UpdatedBy)
	if err != nil {
		return fmt.Errorf("store credential: %w", err)
	}
	return nil
}

// GetSecret returns one credential (NotFound if there is none).
func (s *Store) GetSecret(ctx context.Context, kind, id, name string) (*Secret, error) {
	row := s.db.QueryRowContext(ctx, `SELECT owner_kind, owner_id, name, key_id, ciphertext, updated_at, updated_by
		FROM credentials WHERE owner_kind = ? AND owner_id = ? AND name = ?`, kind, id, name)
	c, err := scanSecret(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apperr.NotFound("credential %s not found", name)
	}
	return c, err
}

// ListSecrets returns the credentials of an owner (kind and id empty: all of them).
func (s *Store) ListSecrets(ctx context.Context, kind, id string) ([]*Secret, error) {
	q := `SELECT owner_kind, owner_id, name, key_id, ciphertext, updated_at, updated_by FROM credentials`
	var args []any
	if kind != "" {
		q += ` WHERE owner_kind = ? AND owner_id = ?`
		args = append(args, kind, id)
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY owner_kind, owner_id, name`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*Secret{}
	for rows.Next() {
		c, err := scanSecret(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeleteSecret removes a credential.
func (s *Store) DeleteSecret(ctx context.Context, kind, id, name string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM credentials WHERE owner_kind = ? AND owner_id = ? AND name = ?`, kind, id, name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return apperr.NotFound("credential %s not found", name)
	}
	return nil
}

// ReplaceSecretCiphertexts writes new ciphertexts (key rotation) in one transaction;
// updated_at and updated_by stay.
func (s *Store) ReplaceSecretCiphertexts(ctx context.Context, cs []*Secret) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, c := range cs {
		if _, err := tx.ExecContext(ctx, `UPDATE credentials SET key_id = ?, ciphertext = ? WHERE owner_kind = ? AND owner_id = ? AND name = ?`,
			c.KeyID, c.Ciphertext, c.OwnerKind, c.OwnerID, c.Name); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func scanSecret(row interface{ Scan(...any) error }) (*Secret, error) {
	var c Secret
	var updated string
	if err := row.Scan(&c.OwnerKind, &c.OwnerID, &c.Name, &c.KeyID, &c.Ciphertext, &updated, &c.UpdatedBy); err != nil {
		return nil, err
	}
	c.UpdatedAt = parseTime(updated)
	return &c, nil
}

// CredentialUser returns whose credentials a workspace's egress proxy uses: the user who
// started its active agent (not a terminal, like the usage attribution), else its latest
// session, else the workspace (” = the machine's owner, the daemon or a trigger).
func (s *Store) CredentialUser(ctx context.Context, workspaceID string) (string, error) {
	var by string
	err := s.db.QueryRowContext(ctx, `SELECT created_by FROM sessions WHERE workspace_id = ?
		ORDER BY (status IN (?, ?, ?) AND adapter != 'pty') DESC, created_at DESC, rowid DESC LIMIT 1`,
		workspaceID, SessionStarting, SessionRunning, SessionIdle).Scan(&by)
	if err == nil {
		return by, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	err = s.db.QueryRowContext(ctx, `SELECT created_by FROM workspaces WHERE id = ?`, workspaceID).Scan(&by)
	if errors.Is(err, sql.ErrNoRows) {
		return "", apperr.NotFound("workspace %s not found", workspaceID)
	}
	return by, err
}
