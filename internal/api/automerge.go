package api

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/DavidW475/ade/internal/factory"
)

// AutoMergeSettings controls auto-merge daemon-wide (M14).
type AutoMergeSettings interface {
	// AutoMergeState returns whether config.yaml allows auto-merge and whether it is paused.
	AutoMergeState(ctx context.Context) (allowed, paused bool, err error)
	// SetAutoMergePaused pauses or resumes auto-merge.
	SetAutoMergePaused(ctx context.Context, paused bool) error
}

// AutoMergeState is the answer of GET /api/auto-merge and the body of POST /api/auto-merge.
type AutoMergeState struct {
	// Allowed is false if config.yaml switches auto-merge off (auto_merge: false).
	Allowed bool `json:"allowed"`
	Paused  bool `json:"paused"`
}

func (s *Server) routesAutoMerge(mux *http.ServeMux) {
	if s.opts.AutoMerge == nil {
		return
	}
	mux.HandleFunc("GET /api/auto-merge", s.requireAuth(s.handleGetAutoMerge))
	mux.HandleFunc("POST /api/auto-merge", s.requireAuth(s.handleSetAutoMerge))
	if s.opts.Runs != nil {
		mux.HandleFunc("GET /api/auto-merges", s.requireAuth(s.handleListAutoMerges))
	}
}

// AutoMergeList is the answer of GET /api/auto-merges.
type AutoMergeList struct {
	Entries []factory.AutoMergeEntry `json:"entries"`
	Summary factory.AutoMergeSummary `json:"summary"`
}

// handleListAutoMerges lists the gates approved by auto_merge policies of the last days
// (?days=7, at most 90; ?project_id= optional).
func (s *Server) handleListAutoMerges(w http.ResponseWriter, r *http.Request) {
	days := 7
	if v := r.URL.Query().Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 90 {
			writeError(w, http.StatusBadRequest, "days: 1 to 90")
			return
		}
		days = n
	}
	since := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
	entries, sum, err := s.opts.Runs.AutoMerges(r.Context(), r.URL.Query().Get("project_id"), since)
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	if !accessFor(r).all {
		entries = visible(r, entries, func(e factory.AutoMergeEntry) string { return e.ProjectID })
	}
	writeJSON(w, http.StatusOK, AutoMergeList{Entries: entries, Summary: sum})
}

func (s *Server) handleGetAutoMerge(w http.ResponseWriter, r *http.Request) {
	allowed, paused, err := s.opts.AutoMerge.AutoMergeState(r.Context())
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, AutoMergeState{Allowed: allowed, Paused: paused})
}

func (s *Server) handleSetAutoMerge(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Paused *bool `json:"paused"`
	}
	if err := decodeBody(r, &in); err != nil {
		s.writeAppError(w, err)
		return
	}
	if in.Paused == nil {
		writeError(w, http.StatusBadRequest, "paused missing")
		return
	}
	if err := s.opts.AutoMerge.SetAutoMergePaused(r.Context(), *in.Paused); err != nil {
		s.writeAppError(w, err)
		return
	}
	auditNote(r, "paused", *in.Paused)
	s.handleGetAutoMerge(w, r)
}
