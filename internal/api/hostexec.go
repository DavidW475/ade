package api

import (
	"net/http"

	"github.com/DavidW475/ade/internal/store"
)

// Users who aren't admins only execute in sandbox workspaces (#182): without a sandbox,
// agents, terminals, the IDE and workspace setup run as the daemon user, who can read data_dir
// (credentials.key, ade.db) – every user's credentials and admin rights.

const hostExecutionRefused = "your account may only work in sandbox workspaces: without a sandbox this runs as ADE's own user " +
	"on the host (an admin can allow it with remote.users_without_sandbox)"

// mayRunOnHost reports whether the principal may run something on the host: the machine's
// owner, admins, and users when remote.users_without_sandbox is set.
func (s *Server) mayRunOnHost(r *http.Request) bool {
	p := PrincipalOf(r)
	return p.Admin() || s.opts.UsersWithoutSandbox
}

// requireSandbox refuses host execution for users who may not (ok false: answer written).
func (s *Server) requireSandbox(w http.ResponseWriter, r *http.Request, sandboxed bool) bool {
	if sandboxed || s.mayRunOnHost(r) {
		return true
	}
	writeError(w, http.StatusForbidden, hostExecutionRefused)
	return false
}

// sandboxFor sets the sandbox of a new workspace for users who may not run on the host: on
// unless they asked for none (refused). ok false: answer written.
func (s *Server) sandboxFor(w http.ResponseWriter, r *http.Request, sandbox **bool) bool {
	if s.mayRunOnHost(r) {
		return true
	}
	if *sandbox != nil && !**sandbox {
		writeError(w, http.StatusForbidden, hostExecutionRefused)
		return false
	}
	*sandbox = store.Ptr(true)
	return true
}

// requireSandboxWorkspace is requireSandbox for an existing workspace.
func (s *Server) requireSandboxWorkspace(w http.ResponseWriter, r *http.Request, workspaceID string) bool {
	if s.mayRunOnHost(r) {
		return true
	}
	ws, err := s.opts.Workspaces.Get(r.Context(), workspaceID)
	if err != nil {
		s.writeAppError(w, err)
		return false
	}
	return s.requireSandbox(w, r, ws.Sandbox)
}

// requireSandboxSession is requireSandbox for the workspace of a session.
func (s *Server) requireSandboxSession(w http.ResponseWriter, r *http.Request, sessionID string) bool {
	if s.mayRunOnHost(r) {
		return true
	}
	v, err := s.opts.Agents.Get(r.Context(), sessionID)
	if err != nil {
		s.writeAppError(w, err)
		return false
	}
	return s.requireSandboxWorkspace(w, r, v.WorkspaceID)
}
