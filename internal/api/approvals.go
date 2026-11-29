package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"

	"github.com/DavidW475/ade/internal/agent"
	"github.com/DavidW475/ade/internal/approval"
	"github.com/DavidW475/ade/internal/proxy"
	"github.com/DavidW475/ade/internal/store"
)

func (s *Server) routesApprovals(mux *http.ServeMux) {
	if s.opts.Approvals == nil {
		return
	}
	mux.HandleFunc("GET /api/approvals", s.requireAuth(s.handleListApprovals))
	mux.HandleFunc("GET /api/approvals/{id}", s.requireAuth(s.handleGetApproval))
	mux.HandleFunc("POST /api/approvals/{id}", s.requireAuth(s.handleDecideApproval))
	// The hook of local agents authenticates with the token of its session (not with the
	// browser session or the daemon secret); it only applies to questions of this session.
	mux.HandleFunc("POST /api/hook/pretooluse", s.handleHook)
	if s.opts.Workspaces != nil {
		mux.HandleFunc("POST /api/workspaces/{id}/egress/grants", s.requireAuth(s.handleAddGrant))
		mux.HandleFunc("DELETE /api/egress-grants/{id}", s.requireAuth(s.handleDeleteGrant))
	}
}

func (s *Server) handleListApprovals(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	as, err := s.opts.Approvals.List(r.Context(), store.ApprovalFilter{
		Status: q.Get("status"), SessionID: q.Get("session_id"), WorkspaceID: q.Get("workspace_id"), Limit: limit,
	})
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, visible(r, as, func(a *store.Approval) string { return a.ProjectID }))
}

func (s *Server) handleGetApproval(w http.ResponseWriter, r *http.Request) {
	a, err := s.opts.Approvals.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

// DecideRequest is the body of POST /api/approvals/{id}.
type DecideRequest struct {
	// Decision: allow | deny, for egress also allow_workspace | allow_project.
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
	// Override: an admin approves a gate of their own run despite the project's four-eyes rule
	// (approvals.require_other_user, #169). It is logged.
	Override bool `json:"override,omitempty"`
}

func (s *Server) handleDecideApproval(w http.ResponseWriter, r *http.Request) {
	var req DecideRequest
	if err := decodeBody(r, &req); err != nil {
		s.writeAppError(w, err)
		return
	}
	// Gates (factory approvals before deliveries) need maintain; tool, egress and budget
	// approvals of agents work. A user's own budget (#142) only an admin may raise, else
	// every user could approve their own overspending.
	if cur, err := s.opts.Approvals.Get(r.Context(), r.PathValue("id")); err == nil {
		if cur.Kind == store.ApprovalGate && !s.requireProject(w, r, permMaintain, cur.ProjectID) {
			return
		}
		if cur.Kind == store.ApprovalGate && req.Decision == store.DecisionAllow && !s.fourEyesOK(w, r, cur, req.Override) {
			return
		}
		// A tool call outside the sandbox runs on the host (#182).
		if cur.Kind == store.ApprovalTool && req.Decision != store.DecisionDeny && !s.requireSandbox(w, r, cur.Sandbox) {
			return
		}
		// A lasting network exception needs the same role as adding one directly (#145).
		if (req.Decision == store.DecisionAllowWorkspace || req.Decision == store.DecisionAllowProject) &&
			!s.requireProject(w, r, permMaintain, cur.ProjectID) {
			return
		}
		if cur.Kind == store.ApprovalBudget && userBudget(cur) && !PrincipalOf(r).Admin() {
			writeError(w, http.StatusForbidden, "only admins may raise a user's budget")
			return
		}
	}
	a, err := s.opts.Approvals.DecideBy(r.Context(), r.PathValue("id"), req.Decision, req.Reason, PrincipalOf(r).decider())
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func (s *Server) handleHook(w http.ResponseWriter, r *http.Request) {
	session, ok := s.opts.Approvals.TokenSession(bearer(r))
	if !ok {
		writeJSON(w, http.StatusUnauthorized, proxy.Answer{Decision: proxy.AnswerDeny, Reason: "ADE: hook token invalid"})
		return
	}
	var call proxy.HookCall
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&call); err != nil || len(call.Input) == 0 {
		writeJSON(w, http.StatusBadRequest, proxy.Answer{Decision: proxy.AnswerDeny, Reason: "ADE: invalid hook request"})
		return
	}
	writeJSON(w, http.StatusOK, s.opts.Approvals.PreToolUse(r.Context(), approval.HookRequest{Call: call, TokenSession: session}))
}

// GrantRequest is the body of POST /api/workspaces/{id}/egress/grants.
type GrantRequest struct {
	// Rule is an entry in the allowlist format without wildcards (host or host:port).
	Rule string `json:"rule"`
	// Scope: workspace (only this workspace) or project (all workspaces of the project).
	Scope string `json:"scope"`
}

func (s *Server) handleAddGrant(w http.ResponseWriter, r *http.Request) {
	var req GrantRequest
	if err := decodeBody(r, &req); err != nil {
		s.writeAppError(w, err)
		return
	}
	ws, err := s.opts.Workspaces.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	wsID := ws.ID
	switch req.Scope {
	case "project":
		wsID = ""
	case "workspace", "":
	default:
		writeError(w, http.StatusBadRequest, "scope: workspace or project")
		return
	}
	g, err := s.opts.Approvals.AddGrant(r.Context(), ws.ProjectID, wsID, req.Rule, "")
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	auditNote(r, "rule", req.Rule)
	auditNote(r, "scope", req.Scope)
	writeJSON(w, http.StatusCreated, g)
}

func (s *Server) handleDeleteGrant(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid ID")
		return
	}
	if err := s.opts.Approvals.DeleteGrant(r.Context(), id); err != nil {
		s.writeAppError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// userBudget reports whether a budget approval is about a user's budget.
func userBudget(a *store.Approval) bool {
	var d agent.BudgetDetail
	return json.Unmarshal(a.Detail, &d) == nil && agent.UserScoped(d.Scope)
}

// fourEyesOK enforces the project's four-eyes rule on approving a gate (#169): the user who
// started the run can't approve it; an admin can with override (logged). The rule is read from
// the current project.yaml, so it also applies to gates opened before it was switched on.
// ok false means an answer was written.
func (s *Server) fourEyesOK(w http.ResponseWriter, r *http.Request, a *store.Approval, override bool) bool {
	p := PrincipalOf(r)
	if p.User == nil || s.opts.Projects == nil {
		return true // the machine's owner never starts a run under a user name
	}
	var d struct {
		RunID     string `json:"run_id"`
		StartedBy string `json:"started_by"`
	}
	if json.Unmarshal(a.Detail, &d) != nil || d.StartedBy != p.User.Name {
		return true
	}
	proj, err := s.opts.Projects.Get(r.Context(), a.ProjectID)
	if err != nil || proj.Config == nil || !proj.Config.Approvals.FourEyes() {
		return true
	}
	if override && p.Admin() {
		s.opts.Logger.Warn("four-eyes rule overridden: gate approved by the user who started the run",
			"approval", a.ID, "run", d.RunID, "user", p.User.Name)
		return true
	}
	msg := "this project requires someone other than the user who started the run to approve its gates (approvals.require_other_user)"
	if p.Admin() {
		msg += " – as an admin you can approve anyway with override"
	}
	writeError(w, http.StatusForbidden, msg)
	return false
}
