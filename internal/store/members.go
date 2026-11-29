package store

import (
	"context"
	"fmt"
	"time"

	"github.com/DavidW475/ade/internal/apperr"
)

// Project roles (M15, #141).
const (
	ProjectMaintainer = "maintainer"
	ProjectDeveloper  = "developer"
	ProjectViewer     = "viewer"
)

// ProjectRoles in ascending order of permissions.
var ProjectRoles = []string{ProjectViewer, ProjectDeveloper, ProjectMaintainer}

// Member is a user's membership in a project.
type Member struct {
	ProjectID string    `json:"project_id"`
	UserID    string    `json:"user_id"`
	UserName  string    `json:"user_name"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
}

// SetMember adds a user to a project or changes the role.
func (s *Store) SetMember(ctx context.Context, projectID, userID, role string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO project_members (project_id, user_id, role) VALUES (?, ?, ?)
		ON CONFLICT(project_id, user_id) DO UPDATE SET role = excluded.role`, projectID, userID, role)
	if isForeignKeyViolation(err) {
		return apperr.NotFound("project or user not found")
	}
	return err
}

// RemoveMember removes a user from a project.
func (s *Store) RemoveMember(ctx context.Context, projectID, userID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM project_members WHERE project_id = ? AND user_id = ?`, projectID, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return apperr.NotFound("not a member")
	}
	return nil
}

// ListMembers returns the members of a project.
func (s *Store) ListMembers(ctx context.Context, projectID string) ([]*Member, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT m.project_id, m.user_id, u.name, m.role, m.created_at
		FROM project_members m JOIN users u ON u.id = m.user_id WHERE m.project_id = ? ORDER BY u.name`, projectID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*Member{}
	for rows.Next() {
		var m Member
		var created string
		if err := rows.Scan(&m.ProjectID, &m.UserID, &m.UserName, &m.Role, &created); err != nil {
			return nil, err
		}
		m.CreatedAt = parseTime(created)
		out = append(out, &m)
	}
	return out, rows.Err()
}

// MemberRoles returns the project roles of a user (project ID → role).
func (s *Store) MemberRoles(ctx context.Context, userID string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT project_id, role FROM project_members WHERE user_id = ?`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var p, r string
		if err := rows.Scan(&p, &r); err != nil {
			return nil, err
		}
		out[p] = r
	}
	return out, rows.Err()
}

// SetCreatedBy records who created a workspace, session or run.
func (s *Store) SetCreatedBy(ctx context.Context, table, id, user string) error {
	switch table {
	case "workspaces", "sessions", "runs":
	default:
		return fmt.Errorf("created_by: unknown table %q", table)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE `+table+` SET created_by = ? WHERE id = ?`, user, id) //nolint:gosec // G202: table from the fixed list above
	return err
}
