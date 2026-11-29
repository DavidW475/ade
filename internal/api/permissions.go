package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"

	"github.com/DavidW475/ade/internal/apperr"
	"github.com/DavidW475/ade/internal/store"
)

// Permissions (M15, #141, ADR-036): every authenticated route has an entry in routePerms. The
// machine's owner and admins may do everything; other users only act in projects they are
// members of, with the project role's permissions (viewer < developer < maintainer). A user
// with the global role viewer is limited to reading everywhere.

// perm is what a route needs.
type perm int

const (
	// permLogin: any logged-in principal, no project involved (own account, catalog data).
	permLogin perm = iota
	// permRead: see a project and its workspaces, sessions, runs, diffs.
	permRead
	// permWork: work in a project: workspaces, agents, terminals, IDE, runs, tool approvals.
	permWork
	// permMaintain: deliver (merge, PR, discard), approve gates, triggers, project members.
	permMaintain
	// permAdmin: daemon-wide: users, projects, sandbox GC, auto-merge pause.
	permAdmin
)

// scope finds the project a request is about ("" = none, e.g. lists filtered in the handler).
type scope func(s *Server, r *http.Request) (string, error)

func noScope(*Server, *http.Request) (string, error) { return "", nil }

func projectScope(_ *Server, r *http.Request) (string, error) { return r.PathValue("id"), nil }

func workspaceScope(s *Server, r *http.Request) (string, error) {
	return s.projectOfWorkspace(r.Context(), r.PathValue("id"))
}

func sessionScope(s *Server, r *http.Request) (string, error) {
	v, err := s.opts.Agents.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		return "", err
	}
	return v.ProjectID, nil
}

func runScope(s *Server, r *http.Request) (string, error) {
	v, err := s.opts.Runs.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		return "", err
	}
	return v.ProjectID, nil
}

func approvalScope(s *Server, r *http.Request) (string, error) {
	a, err := s.opts.Approvals.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		return "", err
	}
	return a.ProjectID, nil
}

func grantScope(s *Server, r *http.Request) (string, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return "", apperr.Invalid("invalid ID")
	}
	g, err := s.opts.Approvals.Grant(r.Context(), id)
	if err != nil {
		return "", err
	}
	return g.ProjectID, nil
}

// queryProjectScope reads ?project_id= (optional: without it the handler filters).
func queryProjectScope(_ *Server, r *http.Request) (string, error) {
	return r.URL.Query().Get("project_id"), nil
}

func (s *Server) projectOfWorkspace(ctx context.Context, id string) (string, error) {
	if s.opts.Workspaces == nil {
		return "", apperr.NotFound("workspace %s not found", id)
	}
	w, err := s.opts.Workspaces.Get(ctx, id)
	if err != nil {
		return "", err
	}
	return w.ProjectID, nil
}

type routePerm struct {
	perm  perm
	scope scope
}

// routePerms is the permission of every route behind requireAuth (key: the mux pattern).
// TestEveryRouteHasAPermission checks that the table is complete; a route without an entry
// answers 500 (fail closed).
var routePerms = map[string]routePerm{
	"POST /api/auth/logout":             {permLogin, noScope},
	"GET /api/me":                       {permLogin, noScope},
	"POST /api/me/invitation":           {permLogin, noScope},
	"DELETE /api/me/passkeys/{id}":      {permLogin, noScope},
	"DELETE /api/me/sessions":           {permLogin, noScope},
	"DELETE /api/me/sessions/{id}":      {permLogin, noScope},
	"GET /api/adapters":                 {permLogin, noScope},
	"GET /api/me/tokens":                {permLogin, noScope},
	"GET /api/me/usage":                 {permLogin, noScope},
	"POST /api/me/tokens":               {permLogin, noScope},
	"DELETE /api/me/tokens/{id}":        {permLogin, noScope},
	"GET /api/cli-login/{code}":         {permLogin, noScope},
	"POST /api/cli-login/{code}":        {permLogin, noScope},
	"GET /api/sandbox":                  {permLogin, noScope},
	"GET /api/me/credentials":           {permLogin, noScope},
	"PUT /api/me/credentials/{name}":    {permLogin, noScope},
	"DELETE /api/me/credentials/{name}": {permLogin, noScope},

	"GET /api/users":                   {permAdmin, noScope},
	"POST /api/users":                  {permAdmin, noScope},
	"PATCH /api/users/{id}":            {permAdmin, noScope},
	"POST /api/users/{id}/invitation":  {permAdmin, noScope},
	"POST /api/projects":               {permAdmin, noScope},
	"DELETE /api/projects/{id}":        {permAdmin, noScope},
	"POST /api/sandbox/gc":             {permAdmin, noScope},
	"POST /api/credentials/rotate-key": {permAdmin, noScope},
	"POST /api/auto-merge":             {permAdmin, noScope},
	"GET /api/auto-merge":              {permLogin, noScope},
	"GET /api/update":                  {permLogin, noScope},
	"POST /api/update":                 {permAdmin, noScope},
	"GET /api/nodes":                   {permAdmin, noScope},
	"POST /api/nodes/tokens":           {permAdmin, noScope},
	"POST /api/nodes/{id}/drain":       {permAdmin, noScope},
	"POST /api/nodes/{id}/revoke":      {permAdmin, noScope},

	// Lists: filtered to the principal's projects in the handler.
	"GET /api/projects":    {permLogin, noScope},
	"GET /api/sessions":    {permRead, queryProjectScope},
	"GET /api/runs":        {permRead, queryProjectScope},
	"GET /api/approvals":   {permLogin, noScope},
	"GET /api/usage":       {permRead, queryProjectScope},
	"GET /api/audit":       {permLogin, noScope},
	"GET /api/auto-merges": {permRead, queryProjectScope},
	"GET /api/factories":   {permRead, queryProjectScope},

	"GET /api/projects/{id}":                                     {permRead, projectScope},
	"GET /api/projects/{id}/workspaces":                          {permRead, projectScope},
	"POST /api/projects/{id}/workspaces":                         {permWork, projectScope},
	"GET /api/projects/{id}/triggers":                            {permRead, projectScope},
	"POST /api/projects/{id}/triggers/{name}/pause":              {permMaintain, projectScope},
	"POST /api/projects/{id}/triggers/{name}/resume":             {permMaintain, projectScope},
	"POST /api/projects/{id}/triggers/{name}/issues/{issue}/run": {permWork, projectScope},
	"GET /api/projects/{id}/members":                             {permRead, projectScope},
	"PUT /api/projects/{id}/members/{user}":                      {permMaintain, projectScope},
	"DELETE /api/projects/{id}/members/{user}":                   {permMaintain, projectScope},
	"GET /api/projects/{id}/credentials":                         {permRead, projectScope},
	"PUT /api/projects/{id}/credentials/{name}":                  {permMaintain, projectScope},
	"DELETE /api/projects/{id}/credentials/{name}":               {permMaintain, projectScope},

	"GET /api/workspaces/{id}":                    {permRead, workspaceScope},
	"GET /api/workspaces/{id}/diff":               {permRead, workspaceScope},
	"GET /api/workspaces/{id}/risk":               {permRead, workspaceScope},
	"GET /api/workspaces/{id}/file":               {permRead, workspaceScope},
	"GET /api/workspaces/{id}/sandbox":            {permRead, workspaceScope},
	"GET /api/workspaces/{id}/egress":             {permRead, workspaceScope},
	"GET /api/workspaces/{id}/pull-request":       {permRead, workspaceScope},
	"GET /api/workspaces/{id}/ide":                {permRead, workspaceScope},
	"POST /api/workspaces/{id}/ide":               {permWork, workspaceScope},
	"DELETE /api/workspaces/{id}/ide":             {permWork, workspaceScope},
	"POST /api/workspaces/{id}/ide/ticket":        {permWork, workspaceScope},
	"POST /api/workspaces/{id}/feedback":          {permWork, workspaceScope},
	"POST /api/workspaces/{id}/collect":           {permWork, workspaceScope},
	"POST /api/workspaces/{id}/pr/refresh":        {permRead, workspaceScope},
	"POST /api/workspaces/{id}/merge":             {permMaintain, workspaceScope},
	"POST /api/workspaces/{id}/pull-request":      {permMaintain, workspaceScope},
	"POST /api/workspaces/{id}/resolve-conflicts": {permMaintain, workspaceScope},
	"DELETE /api/workspaces/{id}":                 {permMaintain, workspaceScope},
	"POST /api/workspaces/{id}/egress/grants":     {permMaintain, workspaceScope},
	"DELETE /api/egress-grants/{id}":              {permMaintain, grantScope},

	// The workspace of a new agent is in the body: checked in the handler.
	"POST /api/agents":              {permLogin, noScope},
	"GET /api/sessions/{id}":        {permRead, sessionScope},
	"GET /api/sessions/{id}/events": {permRead, sessionScope},
	"GET /ws/sessions/{id}/events":  {permRead, sessionScope},
	"GET /ws/sessions/{id}/pty":     {permWork, sessionScope},
	"POST /api/sessions/{id}/input": {permWork, sessionScope},
	"POST /api/sessions/{id}/stop":  {permWork, sessionScope},

	// The project of a new run is in the body: checked in the handler.
	"POST /api/runs":                      {permLogin, noScope},
	"GET /api/runs/{id}":                  {permRead, runScope},
	"GET /api/runs/{id}/artifacts/{name}": {permRead, runScope},
	"POST /api/runs/{id}/cancel":          {permWork, runScope},
	"POST /api/runs/{id}/retry":           {permWork, runScope},

	"GET /api/approvals/{id}": {permRead, approvalScope},
	// Gates need maintain, other approvals work: checked in the handler.
	"POST /api/approvals/{id}": {permWork, approvalScope},
}

// access is what a principal may do in a project.
type access struct {
	all   bool              // owner or admin
	cap   perm              // global cap (viewer users: permRead)
	roles map[string]string // project ID → project role
}

func roleRank(role string) perm {
	switch role {
	case store.ProjectMaintainer:
		return permMaintain
	case store.ProjectDeveloper:
		return permWork
	case store.ProjectViewer:
		return permRead
	}
	return permLogin
}

func (s *Server) accessOf(ctx context.Context, p Principal) (*access, error) {
	if p.Admin() {
		return &access{all: true, cap: permAdmin}, nil
	}
	a := &access{cap: permMaintain}
	if p.User.Role == store.RoleViewer {
		a.cap = permRead
	}
	if s.opts.Members == nil {
		a.roles = map[string]string{}
		return a, nil
	}
	roles, err := s.opts.Members.MemberRoles(ctx, p.User.ID)
	if err != nil {
		return nil, err
	}
	a.roles = roles
	return a, nil
}

// may reports whether the access allows perm in the project ("" = no project).
func (a *access) may(need perm, projectID string) bool {
	if a.all {
		return true
	}
	if need == permAdmin {
		return false
	}
	if need == permLogin {
		return true
	}
	if projectID == "" {
		return need == permRead // lists, filtered in the handler
	}
	return min(roleRank(a.roles[projectID]), a.cap) >= need
}

// canSee reports whether the project is visible.
func (a *access) canSee(projectID string) bool { return a.may(permRead, projectID) }

type accessKey struct{}

// accessFor returns the access of the request (computed by requireAuth).
func accessFor(r *http.Request) *access {
	if a, ok := r.Context().Value(accessKey{}).(*access); ok {
		return a
	}
	return &access{} // nothing
}

// authorize checks the route's permission; ok false means an answer was written.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request, p Principal) (*http.Request, bool) {
	rp, found := routePerms[r.Pattern]
	if !found {
		s.opts.Logger.Error("route without permission", "pattern", r.Pattern)
		writeError(w, http.StatusInternalServerError, "route without a permission – this is a bug")
		return r, false
	}
	// Read tokens only read.
	if p.Scope == store.ScopeRead && (rp.perm > permRead || (r.Method != http.MethodGet && r.Method != http.MethodHead)) {
		writeError(w, http.StatusForbidden, "this API token may only read")
		return r, false
	}
	a, err := s.accessOf(r.Context(), p)
	if err != nil {
		s.writeAppError(w, err)
		return r, false
	}
	r = r.WithContext(context.WithValue(r.Context(), accessKey{}, a))
	if a.all {
		return r, true
	}
	projectID, err := rp.scope(s, r)
	if err != nil {
		if errors.Is(err, apperr.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not found")
			return r, false
		}
		s.writeAppError(w, err)
		return r, false
	}
	if !a.may(rp.perm, projectID) {
		// Projects a user can't see don't exist for them.
		if projectID != "" && !a.canSee(projectID) {
			writeError(w, http.StatusNotFound, "not found")
			return r, false
		}
		writeError(w, http.StatusForbidden, "your role doesn't allow this")
		return r, false
	}
	return r, true
}

// requireProject checks a permission in a handler (project from the request body).
func (s *Server) requireProject(w http.ResponseWriter, r *http.Request, need perm, projectID string) bool {
	a := accessFor(r)
	if a.may(need, projectID) {
		return true
	}
	if !a.canSee(projectID) {
		writeError(w, http.StatusNotFound, "not found")
	} else {
		writeError(w, http.StatusForbidden, "your role doesn't allow this")
	}
	return false
}

// visible filters a list to the projects the request may see.
func visible[T any](r *http.Request, items []T, project func(T) string) []T {
	a := accessFor(r)
	if a.all {
		return items
	}
	return slices.DeleteFunc(items, func(t T) bool { return !a.canSee(project(t)) })
}

// MemberStore is the part of the database for project memberships.
type MemberStore interface {
	MemberRoles(ctx context.Context, userID string) (map[string]string, error)
	ListMembers(ctx context.Context, projectID string) ([]*store.Member, error)
	SetMember(ctx context.Context, projectID, userID, role string) error
	RemoveMember(ctx context.Context, projectID, userID string) error
	SetCreatedBy(ctx context.Context, table, id, user string) error
}

func (s *Server) routesMembers(mux *http.ServeMux) {
	if s.opts.Members == nil || s.opts.Projects == nil {
		return
	}
	mux.HandleFunc("GET /api/projects/{id}/members", s.requireAuth(s.handleListMembers))
	mux.HandleFunc("PUT /api/projects/{id}/members/{user}", s.requireAuth(s.handleSetMember))
	mux.HandleFunc("DELETE /api/projects/{id}/members/{user}", s.requireAuth(s.handleRemoveMember))
}

func (s *Server) handleListMembers(w http.ResponseWriter, r *http.Request) {
	ms, err := s.opts.Members.ListMembers(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ms)
}

// SetMemberRequest is the body of PUT /api/projects/{id}/members/{user}.
type SetMemberRequest struct {
	Role string `json:"role"`
}

func (s *Server) handleSetMember(w http.ResponseWriter, r *http.Request) {
	var in SetMemberRequest
	if err := decodeBody(r, &in); err != nil {
		s.writeAppError(w, err)
		return
	}
	if !slices.Contains(store.ProjectRoles, in.Role) {
		writeError(w, http.StatusBadRequest, "role: maintainer, developer or viewer")
		return
	}
	auditNote(r, "role", in.Role)
	if s.opts.Users == nil {
		writeError(w, http.StatusNotFound, "no user accounts")
		return
	}
	u, err := s.opts.Users.FindUser(r.Context(), r.PathValue("user"))
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	if err := s.opts.Members.SetMember(r.Context(), r.PathValue("id"), u.ID, in.Role); err != nil {
		s.writeAppError(w, err)
		return
	}
	s.opts.Logger.Info("project member set", "project", r.PathValue("id"), "user", u.Name, "role", in.Role, "by", PrincipalOf(r).Name())
	s.handleListMembers(w, r)
}

func (s *Server) handleRemoveMember(w http.ResponseWriter, r *http.Request) {
	if s.opts.Users == nil {
		writeError(w, http.StatusNotFound, "no user accounts")
		return
	}
	u, err := s.opts.Users.FindUser(r.Context(), r.PathValue("user"))
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	if err := s.opts.Members.RemoveMember(r.Context(), r.PathValue("id"), u.ID); err != nil {
		s.writeAppError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// createdBy records the principal as creator of a workspace, session or run.
func (s *Server) createdBy(r *http.Request, table, id string) {
	p := PrincipalOf(r)
	if p.User == nil || s.opts.Members == nil {
		return
	}
	if err := s.opts.Members.SetCreatedBy(r.Context(), table, id, p.User.Name); err != nil {
		s.opts.Logger.Warn("record creator", "table", table, "id", id, "err", err)
	}
}

// decider is the decided_by value of a human decision (” = the machine's owner).
func (p Principal) decider() string {
	if p.User == nil {
		return ""
	}
	return "user:" + p.User.Name
}
