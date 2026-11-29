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
	// A fixed query: every filter is a parameter that is off when empty.
	var projects any // NULL: all projects
	if f.ProjectIDs != nil {
		data, _ := json.Marshal(f.ProjectIDs)
		projects = string(data)
	}
	exact, prefix := f.Action, ""
	if p, ok := strings.CutSuffix(f.Action, "."); ok && p != "" {
		exact, prefix = "", f.Action
	}
	ts := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format(timeLayout)
	}
	limit := min(f.Limit, 1000)
	if f.Limit == 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, ts, actor_kind, actor, action, object, project_id, details, ip FROM audit_log
		WHERE (?1 IS NULL OR project_id IN (SELECT value FROM json_each(?1)))
		  AND (?2 = '' OR actor = ?2)
		  AND (?3 = '' OR action = ?3)
		  AND (?4 = '' OR substr(action, 1, length(?4)) = ?4)
		  AND (?5 = '' OR ts >= ?5)
		  AND (?6 = '' OR ts < ?6)
		  AND (?7 = 0 OR id < ?7)
		ORDER BY id DESC LIMIT ?8`, // LIMIT -1: none (export)
		projects, f.Actor, exact, prefix, ts(f.Since), ts(f.Until), f.Before, limit)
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
