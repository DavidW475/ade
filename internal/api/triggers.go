package api

import (
	"net/http"
	"strconv"
)

func (s *Server) routesTriggers(mux *http.ServeMux) {
	if s.opts.Triggers == nil {
		return
	}
	mux.HandleFunc("GET /api/projects/{id}/triggers", s.requireAuth(s.handleListTriggers))
	mux.HandleFunc("POST /api/projects/{id}/triggers/{name}/pause", s.requireAuth(s.handlePauseTrigger(true)))
	mux.HandleFunc("POST /api/projects/{id}/triggers/{name}/resume", s.requireAuth(s.handlePauseTrigger(false)))
	mux.HandleFunc("POST /api/projects/{id}/triggers/{name}/issues/{issue}/run", s.requireAuth(s.handleRunIssueAgain))
}

// handleRunIssueAgain starts a new run for an issue whose triggered run ended (#131).
func (s *Server) handleRunIssueAgain(w http.ResponseWriter, r *http.Request) {
	issue, err := strconv.Atoi(r.PathValue("issue"))
	if err != nil || issue <= 0 {
		writeError(w, http.StatusBadRequest, "issue: number expected")
		return
	}
	// The trigger's sandbox setting decides where the run works.
	if !s.mayRunOnHost(r) {
		ts, err := s.opts.Triggers.List(r.Context(), r.PathValue("id"))
		if err != nil {
			s.writeAppError(w, err)
			return
		}
		for _, t := range ts {
			if t.Name == r.PathValue("name") && !s.requireSandbox(w, r, t.SandboxOn()) {
				return
			}
		}
	}
	by := ""
	if u := PrincipalOf(r).User; u != nil {
		by = u.Name
	}
	v, err := s.opts.Triggers.RunAgain(r.Context(), r.PathValue("id"), r.PathValue("name"), issue, by)
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	auditNote(r, "object", "run:"+v.ID)
	auditNote(r, "issue", issue)
	writeJSON(w, http.StatusCreated, v)
}

func (s *Server) handleListTriggers(w http.ResponseWriter, r *http.Request) {
	list, err := s.opts.Triggers.List(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handlePauseTrigger(paused bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := s.opts.Triggers.SetPaused(r.Context(), r.PathValue("id"), r.PathValue("name"), paused)
		if err != nil {
			s.writeAppError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, v)
	}
}
