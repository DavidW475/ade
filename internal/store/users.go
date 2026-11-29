package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/DavidW475/ade/internal/apperr"
)

// Roles of users (M15). Permissions per project follow in #141.
const (
	RoleAdmin  = "admin"
	RoleMember = "member"
	RoleViewer = "viewer"
)

// User is an account for the remote listener.
type User struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	DisplayName string     `json:"display_name,omitempty"`
	Role        string     `json:"role"`
	CreatedAt   time.Time  `json:"created_at"`
	DisabledAt  *time.Time `json:"disabled_at,omitempty"`
	// DailyBudgetUSD and MonthlyBudgetUSD limit the costs of all sessions the user starts
	// (UTC day and month; 0: none, #142).
	DailyBudgetUSD   float64 `json:"daily_budget_usd,omitempty"`
	MonthlyBudgetUSD float64 `json:"monthly_budget_usd,omitempty"`
	// OIDCEmail links the account at its first OIDC login with this verified address (#165);
	// OIDCSubject is the linked identity ("<issuer>|<sub>", not shown by the API).
	OIDCEmail   string `json:"oidc_email,omitempty"`
	OIDCSubject string `json:"-"`
	// OIDCLinked reports whether an OIDC identity is linked.
	OIDCLinked bool `json:"oidc_linked,omitempty"`
}

const userCols = `id, name, display_name, role, created_at, disabled_at, daily_budget_usd, monthly_budget_usd, oidc_email, oidc_subject`

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	var created string
	var disabled sql.NullString
	if err := row.Scan(&u.ID, &u.Name, &u.DisplayName, &u.Role, &created, &disabled, &u.DailyBudgetUSD, &u.MonthlyBudgetUSD,
		&u.OIDCEmail, &u.OIDCSubject); err != nil {
		return nil, err
	}
	u.CreatedAt, u.DisabledAt = parseTime(created), nullTime(disabled)
	u.OIDCLinked = u.OIDCSubject != ""
	return &u, nil
}

// CreateUser stores a user; a taken name is a Conflict.
func (s *Store) CreateUser(ctx context.Context, u *User) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO users (id, name, display_name, role, oidc_email, oidc_subject) VALUES (?, ?, ?, ?, ?, ?)`,
		u.ID, u.Name, u.DisplayName, u.Role, strings.ToLower(u.OIDCEmail), u.OIDCSubject)
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return apperr.Conflict("user %s already exists", u.Name)
	}
	if err != nil {
		return err
	}
	got, err := s.GetUser(ctx, u.ID)
	if err == nil {
		*u = *got
	}
	return err
}

// GetUser returns a user by ID.
func (s *Store) GetUser(ctx context.Context, id string) (*User, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apperr.NotFound("user %s not found", id)
	}
	return u, err
}

// FindUser returns a user by ID or name.
func (s *Store) FindUser(ctx context.Context, ref string) (*User, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ? OR name = ?`, ref, ref))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apperr.NotFound("user %s not found", ref)
	}
	return u, err
}

// FindUserByOIDC returns the user linked to an OIDC identity.
func (s *Store) FindUserByOIDC(ctx context.Context, subject string) (*User, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE oidc_subject = ? AND oidc_subject != ''`, subject))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apperr.NotFound("no user for this identity")
	}
	return u, err
}

// LinkOIDC links the OIDC identity subject to the not yet linked user with the e-mail address
// email and returns the user (NotFound: none).
func (s *Store) LinkOIDC(ctx context.Context, email, subject string) (*User, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE users SET oidc_subject = ? WHERE oidc_email = ? AND oidc_email != '' AND oidc_subject = ''`,
		subject, strings.ToLower(email))
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, apperr.NotFound("no user for %s", email)
	}
	return s.FindUserByOIDC(ctx, subject)
}

// ListUsers returns all users by name.
func (s *Store) ListUsers(ctx context.Context) ([]*User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userCols+` FROM users ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// CountUsers returns the number of users.
func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

// UserUpdate are changeable fields; nil means unchanged.
type UserUpdate struct {
	DisplayName *string
	Role        *string
	// Disabled sets (true) or clears (false) disabled_at.
	Disabled *bool
	// DailyBudgetUSD and MonthlyBudgetUSD set the user's budgets (0: none).
	DailyBudgetUSD   *float64
	MonthlyBudgetUSD *float64
	// OIDCEmail sets the address for OIDC linking; a change also removes the linked identity.
	OIDCEmail *string
}

// UpdateUser changes a user. Disabling also ends all its sessions.
func (s *Store) UpdateUser(ctx context.Context, id string, u UserUpdate) error {
	var dis any
	if u.Disabled != nil {
		dis = *u.Disabled
	}
	res, err := s.db.ExecContext(ctx, `UPDATE users SET
		display_name = COALESCE(?1, display_name),
		role         = COALESCE(?2, role),
		disabled_at  = CASE WHEN ?3 IS NULL THEN disabled_at WHEN ?3 THEN COALESCE(disabled_at, strftime('%Y-%m-%dT%H:%M:%SZ', 'now')) ELSE NULL END,
		daily_budget_usd   = COALESCE(?5, daily_budget_usd),
		monthly_budget_usd = COALESCE(?6, monthly_budget_usd),
		oidc_subject = CASE WHEN ?7 IS NULL OR ?7 = oidc_email THEN oidc_subject ELSE '' END,
		oidc_email   = COALESCE(?7, oidc_email)
		WHERE id = ?4`, u.DisplayName, u.Role, dis, id, u.DailyBudgetUSD, u.MonthlyBudgetUSD, lowerPtr(u.OIDCEmail))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return apperr.NotFound("user %s not found", id)
	}
	if u.Disabled != nil && *u.Disabled {
		_, err = s.db.ExecContext(ctx, `DELETE FROM user_sessions WHERE user_id = ?`, id)
	}
	return err
}

// Credential is a stored passkey.
type Credential struct {
	ID         string     `json:"id"`
	UserID     string     `json:"user_id"`
	Name       string     `json:"name,omitempty"`
	Data       string     `json:"-"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

// AddCredential stores a passkey.
func (s *Store) AddCredential(ctx context.Context, c *Credential) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO webauthn_credentials (id, user_id, name, data) VALUES (?, ?, ?, ?)`,
		c.ID, c.UserID, c.Name, c.Data)
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return apperr.Conflict("passkey already registered")
	}
	return err
}

// ListCredentials returns the passkeys of a user.
func (s *Store) ListCredentials(ctx context.Context, userID string) ([]*Credential, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, user_id, name, data, created_at, last_used_at
		FROM webauthn_credentials WHERE user_id = ? ORDER BY created_at, id`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*Credential{}
	for rows.Next() {
		var c Credential
		var created string
		var used sql.NullString
		if err := rows.Scan(&c.ID, &c.UserID, &c.Name, &c.Data, &created, &used); err != nil {
			return nil, err
		}
		c.CreatedAt, c.LastUsedAt = parseTime(created), nullTime(used)
		out = append(out, &c)
	}
	return out, rows.Err()
}

// UserOfCredential returns the user ID of a passkey.
func (s *Store) UserOfCredential(ctx context.Context, id string) (string, error) {
	var uid string
	err := s.db.QueryRowContext(ctx, `SELECT user_id FROM webauthn_credentials WHERE id = ?`, id).Scan(&uid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", apperr.NotFound("passkey not found")
	}
	return uid, err
}

// UpdateCredential stores the new data (sign counter) and the time of use.
func (s *Store) UpdateCredential(ctx context.Context, id, data string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE webauthn_credentials SET data = ?, last_used_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE id = ?`, data, id)
	return err
}

// DeleteCredential removes a passkey of a user.
func (s *Store) DeleteCredential(ctx context.Context, userID, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM webauthn_credentials WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return apperr.NotFound("passkey not found")
	}
	return nil
}

// UserSession is a browser session of a user.
type UserSession struct {
	// Hash is the SHA-256 of the token (hex), the ID for the API.
	Hash       string    `json:"id"`
	UserID     string    `json:"user_id"`
	CreatedAt  time.Time `json:"created_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
	UserAgent  string    `json:"user_agent,omitempty"`
	IP         string    `json:"ip,omitempty"`
}

// CreateUserSession stores a session.
func (s *Store) CreateUserSession(ctx context.Context, us *UserSession) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO user_sessions (token_hash, user_id, expires_at, user_agent, ip) VALUES (?, ?, ?, ?, ?)`,
		us.Hash, us.UserID, us.ExpiresAt.UTC().Format(time.RFC3339), us.UserAgent, us.IP)
	return err
}

// TouchUserSession returns the user of a valid session (not expired, user not disabled) and
// updates last_seen_at at most once a minute.
func (s *Store) TouchUserSession(ctx context.Context, hash string, now time.Time) (*User, error) {
	row := s.db.QueryRowContext(ctx, `SELECT u.id, u.name, u.display_name, u.role, u.created_at, u.disabled_at, us.last_seen_at
		FROM user_sessions us JOIN users u ON u.id = us.user_id
		WHERE us.token_hash = ? AND us.expires_at > ? AND u.disabled_at IS NULL`, hash, now.UTC().Format(time.RFC3339))
	var u User
	var created, seen string
	var disabled sql.NullString
	if err := row.Scan(&u.ID, &u.Name, &u.DisplayName, &u.Role, &created, &disabled, &seen); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, apperr.NotFound("session not found")
		}
		return nil, err
	}
	u.CreatedAt = parseTime(created)
	if now.Sub(parseTime(seen)) > time.Minute {
		_, _ = s.db.ExecContext(ctx, `UPDATE user_sessions SET last_seen_at = ? WHERE token_hash = ?`, now.UTC().Format(time.RFC3339), hash)
	}
	return &u, nil
}

// ListUserSessions returns the valid sessions of a user, newest first.
func (s *Store) ListUserSessions(ctx context.Context, userID string, now time.Time) ([]*UserSession, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT token_hash, user_id, created_at, expires_at, last_seen_at, user_agent, ip
		FROM user_sessions WHERE user_id = ? AND expires_at > ? ORDER BY last_seen_at DESC`, userID, now.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*UserSession{}
	for rows.Next() {
		var us UserSession
		var c, e, l string
		if err := rows.Scan(&us.Hash, &us.UserID, &c, &e, &l, &us.UserAgent, &us.IP); err != nil {
			return nil, err
		}
		us.CreatedAt, us.ExpiresAt, us.LastSeenAt = parseTime(c), parseTime(e), parseTime(l)
		out = append(out, &us)
	}
	return out, rows.Err()
}

// DeleteUserSessions ends sessions: one (hash set) or all of the user (hash empty).
func (s *Store) DeleteUserSessions(ctx context.Context, userID, hash string) error {
	if hash != "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM user_sessions WHERE user_id = ? AND token_hash = ?`, userID, hash)
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM user_sessions WHERE user_id = ?`, userID)
	return err
}

// CreateInvitation stores an invitation.
func (s *Store) CreateInvitation(ctx context.Context, hash, userID string, expires time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO invitations (token_hash, user_id, expires_at) VALUES (?, ?, ?)`,
		hash, userID, expires.UTC().Format(time.RFC3339))
	return err
}

// InvitationUser returns the user of an unused, valid invitation.
func (s *Store) InvitationUser(ctx context.Context, hash string, now time.Time) (*User, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT u.id, u.name, u.display_name, u.role, u.created_at, u.disabled_at, u.daily_budget_usd, u.monthly_budget_usd,
		u.oidc_email, u.oidc_subject
		FROM invitations i JOIN users u ON u.id = i.user_id
		WHERE i.token_hash = ? AND i.used_at IS NULL AND i.expires_at > ? AND u.disabled_at IS NULL`, hash, now.UTC().Format(time.RFC3339)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apperr.NotFound("invitation invalid, used or expired")
	}
	return u, err
}

// UseInvitation marks an invitation as used; if it was already used it returns a Conflict.
func (s *Store) UseInvitation(ctx context.Context, hash string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE invitations SET used_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE token_hash = ? AND used_at IS NULL`, hash)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return apperr.Conflict("invitation already used")
	}
	return nil
}

// DeleteExpiredUserData removes expired sessions and invitations.
func (s *Store) DeleteExpiredUserData(ctx context.Context, now time.Time) error {
	t := now.UTC().Format(time.RFC3339)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM user_sessions WHERE expires_at <= ?`, t); err != nil {
		return fmt.Errorf("expired sessions: %w", err)
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM invitations WHERE expires_at <= ? OR used_at IS NOT NULL`, t)
	return err
}

func lowerPtr(s *string) *string {
	if s == nil {
		return nil
	}
	v := strings.ToLower(strings.TrimSpace(*s))
	return &v
}
