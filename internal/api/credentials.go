package api

import (
	"net/http"

	"github.com/DavidW475/ade/internal/credential"
)

// Credentials of users and projects (M15, #142, ADR-038). Write-only: the API returns names,
// dates and the last four characters, never a value.

// CredentialList is the answer of the credential lists.
type CredentialList struct {
	// Names are the credentials that can be set.
	Names       []string          `json:"names"`
	Credentials []credential.Info `json:"credentials"`
}

// SetCredentialRequest is the body of PUT …/credentials/{name}.
type SetCredentialRequest struct {
	Value string `json:"value"`
}

func (s *Server) routesCredentials(mux *http.ServeMux) {
	if s.opts.Credentials == nil {
		return
	}
	mux.HandleFunc("GET /api/me/credentials", s.requireAuth(s.handleListMyCredentials))
	mux.HandleFunc("PUT /api/me/credentials/{name}", s.requireAuth(s.handleSetMyCredential))
	mux.HandleFunc("DELETE /api/me/credentials/{name}", s.requireAuth(s.handleDeleteMyCredential))
	mux.HandleFunc("POST /api/credentials/rotate-key", s.requireAuth(s.handleRotateCredentialKey))
	if s.opts.Projects == nil {
		return
	}
	mux.HandleFunc("GET /api/projects/{id}/credentials", s.requireAuth(s.handleListProjectCredentials))
	mux.HandleFunc("PUT /api/projects/{id}/credentials/{name}", s.requireAuth(s.handleSetProjectCredential))
	mux.HandleFunc("DELETE /api/projects/{id}/credentials/{name}", s.requireAuth(s.handleDeleteProjectCredential))
}

// myCredentialOwner is the principal's user; the machine's owner has the host's credentials
// in config.yaml instead.
func myCredentialOwner(w http.ResponseWriter, r *http.Request) (credential.Owner, bool) {
	p := PrincipalOf(r)
	if p.User == nil {
		writeError(w, http.StatusBadRequest, "the machine's owner uses the credentials in config.yaml (providers) – personal credentials are for user accounts")
		return credential.Owner{}, false
	}
	return credential.User(p.User.ID), true
}

func (s *Server) writeCredentials(w http.ResponseWriter, r *http.Request, o credential.Owner) {
	infos, err := s.opts.Credentials.List(r.Context(), o)
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, CredentialList{Names: credential.Names, Credentials: infos})
}

func (s *Server) setCredential(w http.ResponseWriter, r *http.Request, o credential.Owner) {
	var in SetCredentialRequest
	if err := decodeBody(r, &in); err != nil {
		s.writeAppError(w, err)
		return
	}
	name := r.PathValue("name")
	if err := s.opts.Credentials.Set(r.Context(), o, name, in.Value, PrincipalOf(r).Name()); err != nil {
		s.writeAppError(w, err)
		return
	}
	// Name only – never the value.
	s.opts.Logger.Info("credential set", "owner", o.Kind, "id", o.ID, "name", name, "by", PrincipalOf(r).Name())
	s.writeCredentials(w, r, o)
}

func (s *Server) deleteCredential(w http.ResponseWriter, r *http.Request, o credential.Owner) {
	name := r.PathValue("name")
	if err := s.opts.Credentials.Delete(r.Context(), o, name); err != nil {
		s.writeAppError(w, err)
		return
	}
	s.opts.Logger.Info("credential removed", "owner", o.Kind, "id", o.ID, "name", name, "by", PrincipalOf(r).Name())
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListMyCredentials(w http.ResponseWriter, r *http.Request) {
	p := PrincipalOf(r)
	if p.User == nil {
		writeJSON(w, http.StatusOK, CredentialList{Names: credential.Names, Credentials: []credential.Info{}})
		return
	}
	s.writeCredentials(w, r, credential.User(p.User.ID))
}

func (s *Server) handleSetMyCredential(w http.ResponseWriter, r *http.Request) {
	if o, ok := myCredentialOwner(w, r); ok {
		s.setCredential(w, r, o)
	}
}

func (s *Server) handleDeleteMyCredential(w http.ResponseWriter, r *http.Request) {
	if o, ok := myCredentialOwner(w, r); ok {
		s.deleteCredential(w, r, o)
	}
}

func (s *Server) handleListProjectCredentials(w http.ResponseWriter, r *http.Request) {
	if _, err := s.opts.Projects.Get(r.Context(), r.PathValue("id")); err != nil {
		s.writeAppError(w, err)
		return
	}
	s.writeCredentials(w, r, credential.Project(r.PathValue("id")))
}

func (s *Server) handleSetProjectCredential(w http.ResponseWriter, r *http.Request) {
	if _, err := s.opts.Projects.Get(r.Context(), r.PathValue("id")); err != nil {
		s.writeAppError(w, err)
		return
	}
	s.setCredential(w, r, credential.Project(r.PathValue("id")))
}

func (s *Server) handleDeleteProjectCredential(w http.ResponseWriter, r *http.Request) {
	s.deleteCredential(w, r, credential.Project(r.PathValue("id")))
}

// RotateKeyResponse is the answer of POST /api/credentials/rotate-key.
type RotateKeyResponse struct {
	Reencrypted int `json:"reencrypted"`
}

func (s *Server) handleRotateCredentialKey(w http.ResponseWriter, r *http.Request) {
	n, err := s.opts.Credentials.RotateKey(r.Context())
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	s.opts.Logger.Info("credential key rotated", "reencrypted", n, "by", PrincipalOf(r).Name())
	writeJSON(w, http.StatusOK, RotateKeyResponse{Reencrypted: n})
}
