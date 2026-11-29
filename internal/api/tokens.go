package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/DavidW475/ade/internal/store"
)

// Personal API tokens and `ade login` (M15, #143).

// requireBrowserUser: the request comes from a user's browser session (not a token, not the
// owner) – for creating tokens and approving CLI logins.
func requireBrowserUser(w http.ResponseWriter, r *http.Request) (*store.User, bool) {
	p := PrincipalOf(r)
	switch {
	case p.User == nil:
		writeError(w, http.StatusBadRequest, "only user accounts have API tokens – the owner uses the daemon secret locally")
		return nil, false
	case p.Scope != "":
		writeError(w, http.StatusForbidden, "API tokens can't create tokens – use the dashboard")
		return nil, false
	}
	return p.User, true
}

func (s *Server) handleListTokens(w http.ResponseWriter, r *http.Request) {
	p := PrincipalOf(r)
	if p.User == nil {
		writeJSON(w, http.StatusOK, []*store.APIToken{})
		return
	}
	ts, err := s.opts.Accounts.Tokens(r.Context(), p.User.ID)
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ts)
}

// CreateTokenRequest is the body of POST /api/me/tokens.
type CreateTokenRequest struct {
	Name  string `json:"name"`
	Scope string `json:"scope"`
	// Days until expiry (0: never).
	Days int `json:"days,omitempty"`
}

// CreateTokenResponse carries the token – the only time it is shown.
type CreateTokenResponse struct {
	Token string          `json:"token"`
	Info  *store.APIToken `json:"info"`
}

func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	u, ok := requireBrowserUser(w, r)
	if !ok {
		return
	}
	var in CreateTokenRequest
	if err := decodeBody(r, &in); err != nil {
		s.writeAppError(w, err)
		return
	}
	token, info, err := s.opts.Accounts.CreateToken(r.Context(), u.ID, in.Name, in.Scope, time.Duration(in.Days)*24*time.Hour)
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	auditNote(r, "object", "token:"+info.ID)
	auditNote(r, "name", in.Name)
	auditNote(r, "scope", info.Scope)
	writeJSON(w, http.StatusCreated, CreateTokenResponse{Token: token, Info: info})
}

func (s *Server) handleRevokeToken(w http.ResponseWriter, r *http.Request) {
	p := PrincipalOf(r)
	if p.User == nil {
		writeError(w, http.StatusNotFound, "token not found")
		return
	}
	if err := s.opts.Accounts.RevokeToken(r.Context(), p.User.ID, r.PathValue("id")); err != nil {
		s.writeAppError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// CLIBeginResponse starts `ade login`: the CLI shows UserCode and VerifyURL and polls with
// DeviceCode.
type CLIBeginResponse struct {
	DeviceCode string `json:"device_code"`
	UserCode   string `json:"user_code"`
	VerifyURL  string `json:"verify_url"`
	// Interval is the polling interval in seconds.
	Interval int `json:"interval"`
}

func (s *Server) handleCLIBegin(w http.ResponseWriter, r *http.Request) {
	if !s.logins.allow(clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "too many failed logins – try again in a minute")
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if err := decodeBody(r, &in); err != nil {
		s.writeAppError(w, err)
		return
	}
	dev, code, err := s.opts.Accounts.BeginCLILogin(in.Name)
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	verify := strings.TrimSuffix(s.opts.Remote.URL, "/") + "/cli-login?code=" + code
	writeJSON(w, http.StatusOK, CLIBeginResponse{DeviceCode: dev, UserCode: code, VerifyURL: verify, Interval: 2})
}

func (s *Server) handleCLIPoll(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DeviceCode string `json:"device_code"`
	}
	if err := decodeBody(r, &in); err != nil {
		s.writeAppError(w, err)
		return
	}
	token, err := s.opts.Accounts.PollCLILogin(in.DeviceCode)
	if err != nil {
		s.logins.fail(clientIP(r))
		s.writeAppError(w, err)
		return
	}
	if token == "" {
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "pending"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"token": token})
}

func (s *Server) handleCLILoginInfo(w http.ResponseWriter, r *http.Request) {
	name, err := s.opts.Accounts.CLILoginName(r.PathValue("code"))
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"name": name})
}

func (s *Server) handleCLILoginApprove(w http.ResponseWriter, r *http.Request) {
	u, ok := requireBrowserUser(w, r)
	if !ok {
		return
	}
	if err := s.opts.Accounts.ApproveCLILogin(r.Context(), u.ID, r.PathValue("code")); err != nil {
		s.writeAppError(w, err)
		return
	}
	s.opts.Logger.Info("CLI login approved", "user", u.Name)
	w.WriteHeader(http.StatusNoContent)
}
