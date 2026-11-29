package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Actor kinds of the audit log.
const (
	ActorUser   = "user"   // a user in the browser
	ActorToken  = "token"  // a user's API token
	ActorOwner  = "owner"  // the machine's owner (daemon secret, local login)
	ActorPolicy = "policy" // the project's auto_merge policy
	ActorSystem = "system" // the daemon itself (expiry, triggers, …)
)

// AuditEntry is one entry of the audit log (#144).
type AuditEntry struct {
	ID        int64           `json:"id"`
	TS        time.Time       `json:"ts"`
	ActorKind string          `json:"actor_kind"`
	Actor     string          `json:"actor,omitempty"`
	Action    string          `json:"action"`
	Object    string          `json:"object,omitempty"`
	ProjectID string          `json:"project_id,omitempty"`
	Details   json.RawMessage `json:"details,omitempty"`
	IP        string          `json:"ip,omitempty"`
}

// AuditActor is who acts in a context.
type AuditActor struct {
	Kind string
	Name string
	IP   string
}

type auditActorKey struct{}

// WithAuditActor records who acts in ctx; audit entries written with that context name them.
func WithAuditActor(ctx context.Context, a AuditActor) context.Context {
	return context.WithValue(ctx, auditActorKey{}, a)
}

// AuditActorOf returns the actor of ctx (the system if none is set).
func AuditActorOf(ctx context.Context) AuditActor {
	if a, ok := ctx.Value(auditActorKey{}).(AuditActor); ok {
		return a
	}
	return AuditActor{Kind: ActorSystem}
}

// Audit writes an entry for the actor of ctx. details is marshalled to JSON (nil: none) and must
// never contain secret values.
func (s *Store) Audit(ctx context.Context, action, object, projectID string, details any) error {
	a := AuditActorOf(ctx)
	e := &AuditEntry{ActorKind: a.Kind, Actor: a.Name, IP: a.IP, Action: action, Object: object, ProjectID: projectID}
	if details != nil {
		data, err := json.Marshal(details)
		if err != nil {
			return fmt.Errorf("audit details: %w", err)
		}
		e.Details = data
	}
	return s.AddAudit(ctx, e)
}

// AddAudit stores an entry; TS defaults to now.
func (s *Store) AddAudit(ctx context.Context, e *AuditEntry) error {
	if e.TS.IsZero() {
		e.TS = time.Now()
	}
	details := string(e.Details)
	if details == "" || details == "null" {
		details = "{}"
	}
	// Not the request's context: an entry must be written even if the client went away.
	res, err := s.db.ExecContext(context.WithoutCancel(ctx), `INSERT INTO audit_log (ts, actor_kind, actor, action, object, project_id, details, ip)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		e.TS.UTC().Format(timeLayout), e.ActorKind, e.Actor, e.Action, e.Object, e.ProjectID, details, e.IP)
	if err != nil {
		return fmt.Errorf("write audit log: %w", err)
	}
	e.ID, _ = res.LastInsertId()
	return nil
}

// AuditFilter selects entries; empty fields do not filter.
type AuditFilter struct {
	// ProjectIDs restricts to these projects (nil: all, also entries without a project).
	ProjectIDs []string
	Actor      string
	// Action matches exactly or, ending in ".", as a prefix (e.g. "workspace.").
	Action string
	Since  time.Time
	Until  time.Time
	// Before returns entries with a smaller ID (paging, newest first).
	Before int64
	// Limit is at most 1000 (default 100); -1 means no limit (export).
	Limit int
}

// ListAudit returns entries, newest first.
func (s *Store) ListAudit(ctx context.Context, f AuditFilter) ([]*AuditEntry, error) {
	var where []string
	var args []any
	if f.ProjectIDs != nil {
		if len(f.ProjectIDs) == 0 {
			return []*AuditEntry{}, nil
		}
		where = append(where, "project_id IN (?"+strings.Repeat(", ?", len(f.ProjectIDs)-1)+")")
		for _, id := range f.ProjectIDs {
			args = append(args, id)
		}
	}
	if f.Actor != "" {
		where, args = append(where, "actor = ?"), append(args, f.Actor)
	}
	if prefix, ok := strings.CutSuffix(f.Action, "."); ok && prefix != "" {
		where, args = append(where, "substr(action, 1, ?) = ?"), append(args, len(f.Action), f.Action)
	} else if f.Action != "" {
		where, args = append(where, "action = ?"), append(args, f.Action)
	}
	if !f.Since.IsZero() {
		where, args = append(where, "ts >= ?"), append(args, f.Since.UTC().Format(timeLayout))
	}
	if !f.Until.IsZero() {
		where, args = append(where, "ts < ?"), append(args, f.Until.UTC().Format(timeLayout))
	}
	if f.Before > 0 {
		where, args = append(where, "id < ?"), append(args, f.Before)
	}
	q := `SELECT id, ts, actor_kind, actor, action, object, project_id, details, ip FROM audit_log`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY id DESC"
	limit := min(f.Limit, 1000)
	if f.Limit == 0 {
		limit = 100
	}
	q += " LIMIT ?" // -1: no limit (SQLite)
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...) //nolint:gosec // G202: fixed conditions, values as parameters
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		var ts, details string
		if err := rows.Scan(&e.ID, &ts, &e.ActorKind, &e.Actor, &e.Action, &e.Object, &e.ProjectID, &details, &e.IP); err != nil {
			return nil, err
		}
		e.TS, e.Details = parseTime(ts), json.RawMessage(details)
		out = append(out, &e)
	}
	return out, rows.Err()
}

// DeleteAuditBefore removes entries older than t (retention) and returns their number.
func (s *Store) DeleteAuditBefore(ctx context.Context, t time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM audit_log WHERE ts < ?`, t.UTC().Format(timeLayout))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
