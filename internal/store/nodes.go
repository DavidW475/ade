package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/DavidW475/ade/internal/apperr"
)

// Node states (#147).
const (
	NodeActive   = "active"
	NodeDraining = "draining"
	NodeRevoked  = "revoked"
)

// Node is a machine enrolled at the hub.
type Node struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Status       string          `json:"status"`
	CertSerial   string          `json:"cert_serial"`
	CertExpires  time.Time       `json:"cert_expires"`
	Capabilities json.RawMessage `json:"capabilities"`
	CreatedAt    time.Time       `json:"created_at"`
	LastSeen     *time.Time      `json:"last_seen,omitempty"`
}

const nodeCols = `id, name, status, cert_serial, cert_expires, capabilities, created_at, last_seen`

func scanNode(row interface{ Scan(...any) error }) (*Node, error) {
	var n Node
	var caps, expires, created string
	var seen sql.NullString
	if err := row.Scan(&n.ID, &n.Name, &n.Status, &n.CertSerial, &expires, &caps, &created, &seen); err != nil {
		return nil, err
	}
	n.Capabilities, n.CertExpires, n.CreatedAt, n.LastSeen = json.RawMessage(caps), parseTime(expires), parseTime(created), nullTime(seen)
	return &n, nil
}

// CreateNode stores a new node; a taken name is a Conflict.
func (s *Store) CreateNode(ctx context.Context, n *Node) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO nodes (id, name, status, cert_serial, cert_expires) VALUES (?, ?, ?, ?, ?)`,
		n.ID, n.Name, NodeActive, n.CertSerial, n.CertExpires.UTC().Format(timeLayout))
	if isUniqueViolation(err) {
		return apperr.Conflict("a node named %s already exists", n.Name)
	}
	return err
}

// GetNode returns a node by ID or name.
func (s *Store) GetNode(ctx context.Context, ref string) (*Node, error) {
	n, err := scanNode(s.db.QueryRowContext(ctx, `SELECT `+nodeCols+` FROM nodes WHERE id = ? OR name = ?`, ref, ref))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apperr.NotFound("node %s not found", ref)
	}
	return n, err
}

// ListNodes returns all nodes by name.
func (s *Store) ListNodes(ctx context.Context) ([]*Node, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+nodeCols+` FROM nodes ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*Node{}
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// SetNodeStatus sets active, draining or revoked.
func (s *Store) SetNodeStatus(ctx context.Context, id, status string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE nodes SET status = ? WHERE id = ?`, status, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return apperr.NotFound("node %s not found", id)
	}
	return nil
}

// NodeSeen records a hello or heartbeat; caps (if not nil) replaces the capabilities.
func (s *Store) NodeSeen(ctx context.Context, id string, at time.Time, caps json.RawMessage) error {
	var c any
	if caps != nil {
		c = string(caps)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE nodes SET last_seen = ?, capabilities = COALESCE(?, capabilities) WHERE id = ?`,
		at.UTC().Format(timeLayout), c, id)
	return err
}

// CreateNodeToken stores an enrollment token (only its hash).
func (s *Store) CreateNodeToken(ctx context.Context, hash, name, by string, expires time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO node_tokens (token_hash, name, created_by, expires_at) VALUES (?, ?, ?, ?)`,
		hash, name, by, expires.UTC().Format(timeLayout))
	return err
}

// UseNodeToken marks a valid, unused token as used and returns the name it carries. An unknown,
// used or expired token is Invalid (one message for all, no oracle).
func (s *Store) UseNodeToken(ctx context.Context, hash string, now time.Time) (string, error) {
	var name string
	err := s.db.QueryRowContext(ctx, `UPDATE node_tokens SET used_at = ? WHERE token_hash = ? AND used_at IS NULL AND expires_at > ?
		RETURNING name`, now.UTC().Format(timeLayout), hash, now.UTC().Format(timeLayout)).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", apperr.Invalid("enrollment token invalid, used or expired")
	}
	return name, err
}

// DeleteExpiredNodeTokens removes tokens that can no longer be used.
func (s *Store) DeleteExpiredNodeTokens(ctx context.Context, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM node_tokens WHERE expires_at <= ? OR used_at IS NOT NULL`, now.UTC().Format(timeLayout))
	return err
}
