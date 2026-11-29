package api

import (
	"errors"
	"net/http"

	"github.com/DavidW475/ade/internal/agent"
	"github.com/DavidW475/ade/internal/workspace"
)

// Review and delivery (M4): collect the state, file contents for the diff editor, merge,
// pull request and feedback.
func (s *Server) routesReview(mux *http.ServeMux) {
	if s.opts.Workspaces == nil {
		return
	}
	mux.HandleFunc("GET /api/workspaces/{id}/file", s.requireAuth(s.handleWorkspaceFile))
	mux.HandleFunc("POST /api/workspaces/{id}/collect", s.requireAuth(s.handleCollect))
	mux.HandleFunc("POST /api/workspaces/{id}/merge", s.requireAuth(s.handleMerge))
	mux.HandleFunc("GET /api/workspaces/{id}/pull-request", s.requireAuth(s.handlePRDraft))
	mux.HandleFunc("POST /api/workspaces/{id}/pull-request", s.requireAuth(s.handlePullRequest))
	mux.HandleFunc("POST /api/workspaces/{id}/pr/refresh", s.requireAuth(s.handleRefreshPR))
	if s.opts.Agents != nil {
		mux.HandleFunc("POST /api/workspaces/{id}/feedback", s.requireAuth(s.handleFeedback))
		mux.HandleFunc("POST /api/workspaces/{id}/resolve-conflicts", s.requireAuth(s.handleResolveConflicts))
	}
}

// handleResolveConflicts merges the current base branch into the workspace; conflicts are
// resolved by an agent, then the branch is collected and its pull request pushed again (#128).
func (s *Server) handleResolveConflicts(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.requireSandboxWorkspace(w, r, id) {
		return
	}
	user := ""
	if u := PrincipalOf(r).User; u != nil {
		user = u.Name
	}
	res, err := s.opts.Agents.ResolveConflicts(r.Context(), id, user)
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	auditNote(r, "base", res.Base)
	auditNote(r, "conflicts", len(res.Conflicts))
	code := http.StatusOK
	if res.Session != nil {
		code = http.StatusCreated
	}
	writeJSON(w, code, res)
}

func (s *Server) handleWorkspaceFile(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	fc, err := s.opts.Workspaces.File(r.Context(), r.PathValue("id"), q.Get("path"), q.Get("old_path"))
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, fc)
}

func (s *Server) handleCollect(w http.ResponseWriter, r *http.Request) {
	ws, err := s.opts.Workspaces.Collect(r.Context(), r.PathValue("id"), "")
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ws)
}

// MergeConflictResponse is the answer of POST /api/workspaces/{id}/merge on conflicts.
type MergeConflictResponse struct {
	Error     string   `json:"error"`
	Conflicts []string `json:"conflicts"`
}

func (s *Server) handleMerge(w http.ResponseWriter, r *http.Request) {
	ws, err := s.opts.Workspaces.Merge(r.Context(), r.PathValue("id"))
	var mc *workspace.MergeConflictError
	if errors.As(err, &mc) {
		writeJSON(w, http.StatusConflict, MergeConflictResponse{Error: mc.Error(), Conflicts: mc.Files})
		return
	}
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ws)
}

func (s *Server) handlePRDraft(w http.ResponseWriter, r *http.Request) {
	d, err := s.opts.Workspaces.PullRequestDraft(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) handlePullRequest(w http.ResponseWriter, r *http.Request) {
	var req workspace.PRRequest
	if err := decodeBody(r, &req); err != nil {
		s.writeAppError(w, err)
		return
	}
	if u := PrincipalOf(r).User; u != nil {
		req.User = u.Name
	}
	ws, err := s.opts.Workspaces.PullRequest(r.Context(), r.PathValue("id"), req)
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	auditNote(r, "pr", ws.PRURL)
	writeJSON(w, http.StatusOK, ws)
}

func (s *Server) handleFeedback(w http.ResponseWriter, r *http.Request) {
	var req agent.FeedbackRequest
	if err := decodeBody(r, &req); err != nil {
		s.writeAppError(w, err)
		return
	}
	if !s.requireSandboxWorkspace(w, r, r.PathValue("id")) {
		return
	}
	sess, err := s.opts.Agents.Feedback(r.Context(), r.PathValue("id"), req)
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	v, err := s.opts.Agents.Get(r.Context(), sess.ID)
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

func (s *Server) handleRefreshPR(w http.ResponseWriter, r *http.Request) {
	ws, err := s.opts.Workspaces.RefreshPR(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ws)
}
