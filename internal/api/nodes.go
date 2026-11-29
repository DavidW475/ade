package api

import (
	"net/http"
	"time"
)

func (s *Server) routesNodes(mux *http.ServeMux) {
	if s.opts.Nodes == nil {
		return
	}
	mux.HandleFunc("GET /api/nodes", s.requireAdmin(s.handleListNodes))
	mux.HandleFunc("POST /api/nodes/tokens", s.requireAdmin(s.handleNodeToken))
	mux.HandleFunc("POST /api/nodes/{id}/drain", s.requireAdmin(s.handleDrainNode))
	mux.HandleFunc("POST /api/nodes/{id}/revoke", s.requireAdmin(s.handleRevokeNode))
}

func (s *Server) handleListNodes(w http.ResponseWriter, r *http.Request) {
	ns, err := s.opts.Nodes.List(r.Context())
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ns)
}

// NodeTokenRequest is the body of POST /api/nodes/tokens.
type NodeTokenRequest struct {
	// Name fixes the node's name ('' = the node chooses with --name).
	Name string `json:"name,omitempty"`
}

// NodeTokenResponse carries an enrollment token (shown once).
type NodeTokenResponse struct {
	Token   string    `json:"token"`
	Expires time.Time `json:"expires"`
	HubURL  string    `json:"hub_url"`
	// Command is what to run on the new node.
	Command string `json:"command"`
}

func (s *Server) handleNodeToken(w http.ResponseWriter, r *http.Request) {
	var req NodeTokenRequest
	if err := decodeBody(r, &req); err != nil {
		s.writeAppError(w, err)
		return
	}
	tok, expires, err := s.opts.Nodes.NewToken(r.Context(), req.Name, PrincipalOf(r).Name())
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	cmd := "ade node enroll " + s.opts.HubURL + " --token " + tok
	if req.Name == "" {
		cmd += " --name <name>"
	}
	auditNote(r, "name", req.Name)
	writeJSON(w, http.StatusCreated, NodeTokenResponse{Token: tok, Expires: expires, HubURL: s.opts.HubURL, Command: cmd})
}

// DrainRequest is the body of POST /api/nodes/{id}/drain.
type DrainRequest struct {
	Draining bool `json:"draining"`
}

func (s *Server) handleDrainNode(w http.ResponseWriter, r *http.Request) {
	var req DrainRequest
	if err := decodeBody(r, &req); err != nil {
		s.writeAppError(w, err)
		return
	}
	v, err := s.opts.Nodes.SetDraining(r.Context(), r.PathValue("id"), req.Draining)
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	auditNote(r, "draining", req.Draining)
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleRevokeNode(w http.ResponseWriter, r *http.Request) {
	v, err := s.opts.Nodes.Revoke(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
