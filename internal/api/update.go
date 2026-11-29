package api

import (
	"context"
	"net/http"
	"time"

	"github.com/DavidW475/ade/internal/update"
)

// refreshAfter is the minimum age of the last check before ?refresh=1 asks GitHub again.
const refreshAfter = time.Minute

// UpdateStatus is the answer of GET /api/update and POST /api/update.
type UpdateStatus struct {
	update.Status
	// MayUpdate: the principal may start the update (owner and admins).
	MayUpdate bool `json:"may_update"`
	// RunningSessions and RunningRuns become interrupted by the restart.
	RunningSessions int `json:"running_sessions"`
	RunningRuns     int `json:"running_runs"`
}

func (s *Server) routesUpdate(mux *http.ServeMux) {
	if s.opts.Update == nil {
		return
	}
	mux.HandleFunc("GET /api/update", s.requireAuth(s.handleGetUpdate))
	mux.HandleFunc("POST /api/update", s.requireAuth(s.handleStartUpdate))
}

// handleGetUpdate returns the state of the check and of a running update; ?refresh=1 checks
// again if the last check is older than a minute.
func (s *Server) handleGetUpdate(w http.ResponseWriter, r *http.Request) {
	u := s.opts.Update
	if r.URL.Query().Get("refresh") != "" {
		st := u.Status()
		if st.CheckedAt == nil || time.Since(*st.CheckedAt) > refreshAfter {
			ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
			// The error is part of the status (check_error).
			_ = u.Check(ctx)
			cancel()
		}
	}
	s.writeUpdateStatus(w, r, http.StatusOK)
}

func (s *Server) writeUpdateStatus(w http.ResponseWriter, r *http.Request, code int) {
	out := UpdateStatus{Status: s.opts.Update.Status(), MayUpdate: accessFor(r).all}
	if s.opts.Busy != nil {
		var err error
		if out.RunningSessions, out.RunningRuns, err = s.opts.Busy(r.Context()); err != nil {
			s.writeAppError(w, err)
			return
		}
	}
	writeJSON(w, code, out)
}

// handleStartUpdate starts the update to the latest release; the daemon restarts afterwards.
func (s *Server) handleStartUpdate(w http.ResponseWriter, r *http.Request) {
	if err := s.opts.Update.Start(s.opts.Restart); err != nil {
		s.writeAppError(w, err)
		return
	}
	s.opts.Logger.Info("update started", "by", PrincipalOf(r).Name(), "to", s.opts.Update.Status().Target)
	s.writeUpdateStatus(w, r, http.StatusAccepted)
}
