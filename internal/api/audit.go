package api

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/DavidW475/ade/internal/store"
)

// AuditStore is the audit log (#144).
type AuditStore interface {
	AddAudit(ctx context.Context, e *store.AuditEntry) error
	ListAudit(ctx context.Context, f store.AuditFilter) ([]*store.AuditEntry, error)
}

// auditRoutes are the routes the audit log records, with their action. A request is recorded
// once its handler answered with 2xx. Approval decisions are recorded by the approval service
// (also those of the policy), not here.
var auditRoutes = []struct{ route, action string }{
	{"POST /api/auth/logout", "auth.logout"},
	{"DELETE /api/me/passkeys/{id}", "passkey.remove"},
	{"DELETE /api/me/sessions", "session.end_all"},
	{"DELETE /api/me/sessions/{id}", "session.end"},
	{"POST /api/me/invitation", "invitation.create"},
	{"POST /api/me/tokens", "token.create"},
	{"DELETE /api/me/tokens/{id}", "token.revoke"},
	{"POST /api/cli-login/{code}", "token.cli_login"},
	{"PUT /api/me/credentials/{name}", "credential.set"},
	{"DELETE /api/me/credentials/{name}", "credential.remove"},
	{"POST /api/users", "user.create"},
	{"PATCH /api/users/{id}", "user.update"},
	{"POST /api/users/{id}/invitation", "invitation.create"},
	{"POST /api/projects", "project.add"},
	{"DELETE /api/projects/{id}", "project.remove"},
	{"POST /api/credentials/rotate-key", "credential.rotate_key"},
	{"POST /api/auto-merge", "automerge.switch"},
	{"POST /api/update", "daemon.update"},
	{"POST /api/nodes/tokens", "node.token"},
	{"POST /api/nodes/{id}/drain", "node.drain"},
	{"POST /api/nodes/{id}/revoke", "node.revoke"},
	{"POST /api/projects/{id}/triggers/{name}/pause", "trigger.pause"},
	{"POST /api/projects/{id}/triggers/{name}/resume", "trigger.resume"},
	{"PUT /api/projects/{id}/members/{user}", "member.set"},
	{"DELETE /api/projects/{id}/members/{user}", "member.remove"},
	{"PUT /api/projects/{id}/credentials/{name}", "credential.set"},
	{"DELETE /api/projects/{id}/credentials/{name}", "credential.remove"},
	{"POST /api/workspaces/{id}/merge", "workspace.merge"},
	{"POST /api/workspaces/{id}/pull-request", "workspace.pull_request"},
	{"POST /api/workspaces/{id}/resolve-conflicts", "workspace.resolve_conflicts"},
	{"DELETE /api/workspaces/{id}", "workspace.discard"},
	{"POST /api/workspaces/{id}/egress/grants", "egress.grant"},
	{"DELETE /api/egress-grants/{id}", "egress.revoke"},
	{"POST /api/projects/{id}/workspaces", "workspace.create"},
	{"POST /api/workspaces/{id}/ide/ticket", "ide.open"},
	{"POST /api/agents", "agent.start"},
	{"POST /api/sessions/{id}/stop", "agent.stop"},
	{"POST /api/runs", "run.start"},
	{"POST /api/runs/{id}/cancel", "run.cancel"},
	{"POST /api/runs/{id}/retry", "run.retry"},
	{"POST /api/projects/{id}/triggers/{name}/issues/{issue}/run", "run.start_for_issue"},
}

// auditActions maps each audited route to its action.
var auditActions = func() map[string]string {
	m := make(map[string]string, len(auditRoutes))
	for _, r := range auditRoutes {
		m[r.route] = r.action
	}
	return m
}()

// auditObjects names the object of a route by its first path wildcard.
var auditObjects = map[string]string{
	"/api/me/passkeys/": "passkey", "/api/me/sessions/": "session", "/api/me/tokens/": "token",
	"/api/me/credentials/": "credential", "/api/users/": "user", "/api/projects/": "project",
	"/api/workspaces/": "workspace", "/api/egress-grants/": "egress_grant", "/api/runs/": "run",
	"/api/cli-login/": "cli_login", "/api/sessions/": "session", "/api/nodes/": "node",
}

var wildcardRE = regexp.MustCompile(`\{([a-z]+)\}`)

// auditNotes collects details a handler adds to its request's audit entry.
type auditNotes struct {
	mu sync.Mutex
	m  map[string]any
}

type auditNotesKey struct{}

// auditNote adds a detail to the request's audit entry (never a secret value).
func auditNote(r *http.Request, key string, value any) {
	if n, ok := r.Context().Value(auditNotesKey{}).(*auditNotes); ok {
		n.mu.Lock()
		n.m[key] = value
		n.mu.Unlock()
	}
}

// auditActor is the audit actor of a principal.
func auditActor(p Principal, r *http.Request) store.AuditActor {
	a := store.AuditActor{Kind: store.ActorOwner, IP: clientIP(r)}
	if p.User != nil {
		a.Kind, a.Name = store.ActorUser, p.User.Name
		if p.Scope != "" {
			a.Kind = store.ActorToken
		}
	}
	return a
}

// statusRecorder remembers the status of an answer.
type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (w *statusRecorder) WriteHeader(code int) {
	if w.code == 0 {
		w.code = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusRecorder) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// audited runs h and records the request in the audit log if the route is audited and h
// succeeded.
func (s *Server) audited(w http.ResponseWriter, r *http.Request, h http.HandlerFunc) {
	action, ok := auditActions[r.Pattern]
	if !ok || s.opts.Audit == nil {
		h(w, r)
		return
	}
	// The project before the handler: after a discard the workspace is gone.
	projectID := ""
	if rp, found := routePerms[r.Pattern]; found {
		projectID, _ = rp.scope(s, r)
	}
	notes := &auditNotes{m: map[string]any{}}
	r = r.WithContext(context.WithValue(r.Context(), auditNotesKey{}, notes))
	rec := &statusRecorder{ResponseWriter: w}
	h(rec, r)
	if rec.code < 200 || rec.code > 299 {
		return
	}
	object := ""
	for _, m := range wildcardRE.FindAllStringSubmatch(r.Pattern, -1) {
		v := r.PathValue(m[1])
		if object == "" {
			kind := m[1]
			for prefix, k := range auditObjects {
				if len(r.URL.Path) > len(prefix) && r.URL.Path[:len(prefix)] == prefix {
					kind = k
				}
			}
			object = kind + ":" + v
		} else {
			notes.m[m[1]] = v
		}
	}
	if projectID == "" {
		if id, ok := notes.m["project_id"].(string); ok {
			projectID = id
		}
	}
	if o, ok := notes.m["object"].(string); ok {
		object = o
	}
	delete(notes.m, "project_id")
	delete(notes.m, "object")
	e := &store.AuditEntry{Action: action, Object: object, ProjectID: projectID}
	a := store.AuditActorOf(r.Context())
	e.ActorKind, e.Actor, e.IP = a.Kind, a.Name, a.IP
	if len(notes.m) > 0 {
		e.Details, _ = json.Marshal(notes.m)
	}
	if err := s.opts.Audit.AddAudit(r.Context(), e); err != nil {
		s.opts.Logger.Error("write audit log", "action", action, "err", err)
	}
}

// auditLogin records a login or a failed one (actor: the user, else the owner for login links).
func (s *Server) auditLogin(r *http.Request, user string, failed bool, details map[string]any) {
	if s.opts.Audit == nil {
		return
	}
	e := &store.AuditEntry{ActorKind: store.ActorOwner, Action: "auth.login", IP: clientIP(r)}
	if user != "" {
		e.ActorKind, e.Actor, e.Object = store.ActorUser, user, "user:"+user
	}
	if failed {
		e.Action = "auth.login_failed"
		if user == "" {
			e.ActorKind = store.ActorSystem // unknown who tried
		}
	}
	if len(details) > 0 {
		e.Details, _ = json.Marshal(details)
	}
	if err := s.opts.Audit.AddAudit(r.Context(), e); err != nil {
		s.opts.Logger.Error("write audit log", "action", e.Action, "err", err)
	}
}

// --- GET /api/audit -----------------------------------------------------------------------

func (s *Server) routesAudit(mux *http.ServeMux) {
	if s.opts.Audit == nil {
		return
	}
	mux.HandleFunc("GET /api/audit", s.requireAuth(s.handleAudit))
}

// handleAudit lists the audit log: admins everything, maintainers their projects (project_id
// required). format=jsonl exports all matching entries as JSON lines.
func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.AuditFilter{Actor: q.Get("actor"), Action: q.Get("action")}
	if pid := q.Get("project_id"); pid != "" {
		if !s.requireProject(w, r, permMaintain, pid) {
			return
		}
		f.ProjectIDs = []string{pid}
	} else if !PrincipalOf(r).Admin() {
		writeError(w, http.StatusForbidden, "only admins see the whole audit log – choose a project you maintain (project_id)")
		return
	}
	for name, dst := range map[string]*time.Time{"since": &f.Since, "until": &f.Until} {
		if v := q.Get(name); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				writeError(w, http.StatusBadRequest, name+": RFC 3339 time expected")
				return
			}
			*dst = t
		}
	}
	if v := q.Get("before"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "before: entry ID expected")
			return
		}
		f.Before = n
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "limit: positive number expected")
			return
		}
		f.Limit = n
	}
	if q.Get("format") == "jsonl" {
		f.Limit = -1
	}
	es, err := s.opts.Audit.ListAudit(r.Context(), f)
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	if q.Get("format") != "jsonl" {
		writeJSON(w, http.StatusOK, es)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Disposition", `attachment; filename="ade-audit.jsonl"`)
	enc := json.NewEncoder(w)
	for _, e := range es {
		_ = enc.Encode(e)
	}
}
