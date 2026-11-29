package api

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/DavidW475/ade/internal/gateway"
	"github.com/DavidW475/ade/internal/ide"
)

func (s *Server) routesIDE(mux *http.ServeMux) {
	if s.opts.IDE == nil || s.opts.Workspaces == nil {
		return
	}
	mux.HandleFunc("GET /api/workspaces/{id}/ide", s.requireAuth(s.handleIDEStatus))
	mux.HandleFunc("POST /api/workspaces/{id}/ide", s.requireAuth(s.handleIDEStart))
	mux.HandleFunc("DELETE /api/workspaces/{id}/ide", s.requireAuth(s.handleIDEStop))
	mux.HandleFunc("POST /api/workspaces/{id}/ide/ticket", s.requireAuth(s.handleIDETicket))
}

// IDEStatus is the answer of the IDE routes.
type IDEStatus struct {
	ide.Status
	// URL is the address of the IDE (without login; POST …/ide/ticket provides that).
	URL string `json:"url"`
}

func (s *Server) ideStatus(r *http.Request, id string) IDEStatus {
	return IDEStatus{Status: s.opts.IDE.Status(id), URL: s.ideBase(r, id) + "/"}
}

// ideBase is the address of a workspace's IDE on the listener of the request.
func (s *Server) ideBase(r *http.Request, id string) string {
	st := siteOf(r)
	return st.scheme + "://" + gateway.Host(id, st.public, st.port)
}

func (s *Server) handleIDEStatus(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.opts.Workspaces.Get(r.Context(), id); err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.ideStatus(r, id))
}

func (s *Server) handleIDEStart(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.requireSandboxWorkspace(w, r, id) {
		return
	}
	if _, err := s.opts.IDE.Start(r.Context(), id); err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, s.ideStatus(r, id))
}

func (s *Server) handleIDEStop(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.opts.Workspaces.Get(r.Context(), id); err != nil {
		s.writeAppError(w, err)
		return
	}
	s.opts.IDE.Stop(id)
	w.WriteHeader(http.StatusNoContent)
}

// IDETicketResponse is the answer of POST /api/workspaces/{id}/ide/ticket.
type IDETicketResponse struct {
	// URL logs the browser in at the IDE subdomain and redirects to the IDE.
	URL string `json:"url"`
}

func (s *Server) handleIDETicket(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ws, err := s.opts.Workspaces.Get(r.Context(), id)
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	if !s.requireSandbox(w, r, ws.Sandbox) {
		return
	}
	// The IDE session depends on the dashboard session: logout ends it as well.
	parent := ""
	if c, err := r.Cookie(SessionCookie); err == nil && s.opts.Auth.ValidSession(c.Value) {
		parent = c.Value
	}
	var check func() bool
	if u := PrincipalOf(r).User; u != nil {
		check = s.recheck(r, u.ID, permWork, ws.ProjectID)
	}
	t := s.opts.Auth.NewUserIDETicket(id, parent, check)
	writeJSON(w, http.StatusCreated, IDETicketResponse{
		URL: s.ideBase(r, id) + gateway.LoginPath + "?ticket=" + url.QueryEscape(t),
	})
}

// recheck returns a re-check of a user's lasting access (IDE session, WebSocket, #145): the
// session cookie or API token of the request must still be valid (not logged out, expired,
// revoked; user not disabled) and the user must still have perm in the project (” = no
// project, e.g. a route without project scope).
func (s *Server) recheck(r *http.Request, userID string, need perm, projectID string) func() bool {
	cookie := ""
	if c, err := r.Cookie(SessionCookie); err == nil {
		cookie = c.Value
	}
	token := bearer(r)
	return func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var p Principal
		switch {
		case s.opts.Accounts == nil:
			return false
		case cookie != "":
			u, err := s.opts.Accounts.SessionUser(ctx, cookie)
			if err != nil {
				return false
			}
			p = Principal{User: u}
		default:
			u, scope, err := s.opts.Accounts.TokenUser(ctx, token)
			if err != nil {
				return false
			}
			p = Principal{User: u, Scope: scope}
		}
		if p.User.ID != userID {
			return false
		}
		a, err := s.accessOf(ctx, p)
		return err == nil && a.may(need, projectID)
	}
}

// wsRecheck is how often watchAccess checks (tests shorten it).
var wsRecheck = ideRecheck

// watchAccess ends a user's WebSocket (ctx) once recheck fails, so an open terminal or event
// stream doesn't outlive a logout, a disabled account or a lost project role.
func (s *Server) watchAccess(ctx context.Context, cancel context.CancelFunc, check func() bool) {
	t := time.NewTicker(wsRecheck)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if !check() {
				s.opts.Logger.Info("closing a connection: the user's login or permission ended")
				cancel()
				return
			}
		}
	}
}
