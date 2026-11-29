package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/DavidW475/ade/internal/account"
	"github.com/DavidW475/ade/internal/apperr"
	"github.com/DavidW475/ade/internal/project"
	"github.com/DavidW475/ade/internal/store"
)

// Accounts (M15, #140, ADR-035): on the remote listener users log in with passkeys. Locally the
// daemon secret and `ade start` tickets keep logging in the machine's owner.

// Principal is who sends a request: the machine's owner (local listener, or the remote
// listener before any user exists) or a user.
type Principal struct {
	// User is nil for the owner.
	User *store.User
	// Scope is set for API tokens: read limits the request to reading; write (or a browser
	// session) means the user's permissions.
	Scope string
}

// Admin reports whether the principal may manage users and global settings.
func (p Principal) Admin() bool { return p.User == nil || p.User.Role == store.RoleAdmin }

// Name is the display name for logs and the dashboard.
func (p Principal) Name() string {
	if p.User == nil {
		return "owner"
	}
	return p.User.Name
}

type principalKey struct{}

func withPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalOf returns the principal of an authenticated request.
func PrincipalOf(r *http.Request) Principal {
	p, _ := r.Context().Value(principalKey{}).(Principal)
	return p
}

// accountsActive reports whether users exist: then the remote listener only accepts their
// passkey sessions.
func (s *Server) accountsActive(ctx context.Context) bool {
	if s.opts.Accounts == nil || s.opts.Users == nil {
		return false
	}
	n, err := s.opts.Users.CountUsers(ctx)
	return err != nil || n > 0 // on an error: the stricter side
}

// authenticate returns the principal of a request (ok false: not logged in).
func (s *Server) authenticate(r *http.Request) (Principal, bool) {
	remote := siteOf(r).remote()
	c, err := r.Cookie(SessionCookie)
	if err == nil && s.opts.Auth.ValidSession(c.Value) {
		// Ticket sessions (`ade start`, `ade start --remote`): the owner. On the remote listener
		// only as long as no user exists.
		if !remote || !s.accountsActive(r.Context()) {
			return Principal{}, true
		}
	}
	if err == nil && remote && s.opts.Accounts != nil {
		if u, err := s.opts.Accounts.SessionUser(r.Context(), c.Value); err == nil {
			return Principal{User: u}, true
		}
	}
	if t := bearer(r); s.opts.Accounts != nil && strings.HasPrefix(t, account.TokenPrefix) {
		if u, scope, err := s.opts.Accounts.TokenUser(r.Context(), t); err == nil {
			return Principal{User: u, Scope: scope}, true
		}
		return Principal{}, false
	}
	if s.secretOK(r) {
		return Principal{}, true
	}
	return Principal{}, false
}

// requireAdmin is requireAuth for the owner and admins.
func (s *Server) requireAdmin(h http.HandlerFunc) http.HandlerFunc {
	return s.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !PrincipalOf(r).Admin() {
			writeError(w, http.StatusForbidden, "only admins may do this")
			return
		}
		h(w, r)
	})
}

// UserStore is the part of the database the API needs for accounts.
type UserStore interface {
	CountUsers(ctx context.Context) (int, error)
	FindUser(ctx context.Context, ref string) (*store.User, error)
}

func (s *Server) routesAccounts(mux *http.ServeMux) {
	// Also without accounts: the owner's view (Accounts false).
	mux.HandleFunc("GET /api/me", s.requireAuth(s.handleMe))
	if s.opts.Accounts == nil {
		return
	}
	mux.HandleFunc("POST /auth/passkey/login/begin", s.remoteOnly(s.handlePasskeyLoginBegin))
	mux.HandleFunc("POST /auth/passkey/login/finish", s.remoteOnly(s.handlePasskeyLoginFinish))
	mux.HandleFunc("GET /api/invitations/{token}", s.remoteOnly(s.handleGetInvitation))
	mux.HandleFunc("POST /auth/passkey/register/begin", s.remoteOnly(s.handlePasskeyRegisterBegin))
	mux.HandleFunc("POST /auth/passkey/register/finish", s.remoteOnly(s.handlePasskeyRegisterFinish))

	mux.HandleFunc("DELETE /api/me/sessions", s.requireAuth(s.handleEndMySessions))
	mux.HandleFunc("DELETE /api/me/sessions/{id}", s.requireAuth(s.handleEndMySessions))
	mux.HandleFunc("DELETE /api/me/passkeys/{id}", s.requireAuth(s.handleRemoveMyPasskey))
	mux.HandleFunc("POST /api/me/invitation", s.requireAuth(s.handleInviteMe))

	mux.HandleFunc("GET /api/me/tokens", s.requireAuth(s.handleListTokens))
	mux.HandleFunc("POST /api/me/tokens", s.requireAuth(s.handleCreateToken))
	mux.HandleFunc("DELETE /api/me/tokens/{id}", s.requireAuth(s.handleRevokeToken))
	mux.HandleFunc("POST /auth/cli/begin", s.remoteOnly(s.handleCLIBegin))
	mux.HandleFunc("POST /auth/cli/poll", s.remoteOnly(s.handleCLIPoll))
	mux.HandleFunc("GET /api/cli-login/{code}", s.requireAuth(s.handleCLILoginInfo))
	mux.HandleFunc("POST /api/cli-login/{code}", s.requireAuth(s.handleCLILoginApprove))

	mux.HandleFunc("GET /api/users", s.requireAdmin(s.handleListUsers))
	mux.HandleFunc("POST /api/users", s.requireAdmin(s.handleCreateUser))
	mux.HandleFunc("PATCH /api/users/{id}", s.requireAdmin(s.handleUpdateUser))
	mux.HandleFunc("POST /api/users/{id}/invitation", s.requireAdmin(s.handleInviteUser))
}

// remoteOnly limits passkey routes to the remote listener: passkeys are bound to its host.
func (s *Server) remoteOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !siteOf(r).remote() {
			writeError(w, http.StatusNotFound, "passkeys only work on the remote listener (remote.public_url)")
			return
		}
		h(w, r)
	}
}

// CeremonyResponse starts a passkey ceremony: the browser passes Options to
// navigator.credentials and sends the answer with the ceremony ID.
type CeremonyResponse struct {
	Ceremony string `json:"ceremony"`
	Options  any    `json:"options"`
}

func (s *Server) handlePasskeyLoginBegin(w http.ResponseWriter, r *http.Request) {
	if !s.logins.allow(clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "too many failed logins – try again in a minute")
		return
	}
	id, opts, err := s.opts.Accounts.BeginLogin()
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, CeremonyResponse{Ceremony: id, Options: opts})
}

// maxCeremonyBody limits the answer of an authenticator.
const maxCeremonyBody = 64 << 10

func readBody(r *http.Request) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r.Body, maxCeremonyBody+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxCeremonyBody {
		return nil, apperr.Invalid("answer too large")
	}
	return data, nil
}

func meta(r *http.Request) account.SessionMeta {
	return account.SessionMeta{UserAgent: r.UserAgent(), IP: clientIP(r)}
}

func (s *Server) handlePasskeyLoginFinish(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !s.logins.allow(ip) {
		writeError(w, http.StatusTooManyRequests, "too many failed logins – try again in a minute")
		return
	}
	body, err := readBody(r)
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	token, u, err := s.opts.Accounts.FinishLogin(r.Context(), r.URL.Query().Get("ceremony"), body, meta(r))
	if err != nil {
		s.logins.fail(ip)
		s.opts.Logger.Warn("passkey login failed", "remote", r.RemoteAddr, "err", err)
		s.auditLogin(r, "", true, map[string]any{"method": "passkey"})
		s.writeAppError(w, err)
		return
	}
	s.auditLogin(r, u.Name, false, map[string]any{"method": "passkey"})
	s.setUserCookie(w, r, token)
	writeJSON(w, http.StatusOK, u)
}

func (s *Server) setUserCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure over TLS; passkey routes only exist on the TLS listener
		Name:     SessionCookie,
		Value:    token,
		Path:     "/",
		MaxAge:   int(account.SessionTTL / time.Second),
		HttpOnly: true,
		Secure:   r.TLS != nil,
		SameSite: http.SameSiteStrictMode,
	})
}

// InvitationView is the answer of GET /api/invitations/{token}.
type InvitationView struct {
	User        string `json:"user"`
	DisplayName string `json:"display_name,omitempty"`
}

func (s *Server) handleGetInvitation(w http.ResponseWriter, r *http.Request) {
	u, err := s.opts.Accounts.InvitationUser(r.Context(), r.PathValue("token"))
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, InvitationView{User: u.Name, DisplayName: u.DisplayName})
}

func (s *Server) handlePasskeyRegisterBegin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if err := decodeBody(r, &in); err != nil {
		s.writeAppError(w, err)
		return
	}
	id, opts, err := s.opts.Accounts.BeginRegistration(r.Context(), in.Token)
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, CeremonyResponse{Ceremony: id, Options: opts})
}

func (s *Server) handlePasskeyRegisterFinish(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r)
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	token, u, err := s.opts.Accounts.FinishRegistration(r.Context(), r.URL.Query().Get("ceremony"), r.URL.Query().Get("name"), body, meta(r))
	if err != nil {
		s.opts.Logger.Warn("passkey registration failed", "remote", r.RemoteAddr, "err", err)
		s.writeAppError(w, err)
		return
	}
	s.auditLogin(r, u.Name, false, map[string]any{"method": "passkey registration"})
	s.setUserCookie(w, r, token)
	writeJSON(w, http.StatusOK, u)
}

// MeView is the answer of GET /api/me.
type MeView struct {
	// User is null for the machine's owner (local login without an account).
	User     *store.User          `json:"user"`
	Admin    bool                 `json:"admin"`
	Sessions []*store.UserSession `json:"sessions,omitempty"`
	Passkeys []*store.Credential  `json:"passkeys,omitempty"`
	// Current is the ID of this session.
	Current string `json:"current,omitempty"`
	// Accounts: user accounts are possible (remote listener configured).
	Accounts bool `json:"accounts"`
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	p := PrincipalOf(r)
	v := MeView{User: p.User, Admin: p.Admin(), Accounts: s.opts.Accounts != nil}
	if p.User != nil {
		var err error
		if v.Sessions, err = s.opts.Accounts.Sessions(r.Context(), p.User.ID); err != nil {
			s.writeAppError(w, err)
			return
		}
		if v.Passkeys, err = s.opts.Accounts.Passkeys(r.Context(), p.User.ID); err != nil {
			s.writeAppError(w, err)
			return
		}
		if c, err := r.Cookie(SessionCookie); err == nil {
			v.Current = account.SessionID(c.Value)
		}
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleEndMySessions(w http.ResponseWriter, r *http.Request) {
	p := PrincipalOf(r)
	if p.User == nil {
		writeError(w, http.StatusBadRequest, "the owner has no account sessions")
		return
	}
	if err := s.opts.Accounts.EndSessions(r.Context(), p.User.ID, r.PathValue("id")); err != nil {
		s.writeAppError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRemoveMyPasskey(w http.ResponseWriter, r *http.Request) {
	p := PrincipalOf(r)
	if p.User == nil {
		writeError(w, http.StatusBadRequest, "the owner has no passkeys")
		return
	}
	keys, err := s.opts.Accounts.Passkeys(r.Context(), p.User.ID)
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	if len(keys) <= 1 {
		writeError(w, http.StatusConflict, "this is your last passkey – add another one first")
		return
	}
	if err := s.opts.Accounts.RemovePasskey(r.Context(), p.User.ID, r.PathValue("id")); err != nil {
		s.writeAppError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// InvitationResponse carries a registration link (valid once, for 7 days).
type InvitationResponse struct {
	User *store.User `json:"user"`
	// Token is the invitation; URL the page to open (on the remote listener).
	Token string `json:"token"`
	URL   string `json:"url"`
}

func (s *Server) invitation(w http.ResponseWriter, r *http.Request, u *store.User, code int) {
	token, err := s.opts.Accounts.Invite(r.Context(), u.ID)
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	url := ""
	if s.opts.Remote != nil {
		url = strings.TrimSuffix(s.opts.Remote.URL, "/") + "/invite/" + token
	}
	writeJSON(w, code, InvitationResponse{User: u, Token: token, URL: url})
}

// handleInviteMe gives the logged-in user a link to add a passkey on another device.
func (s *Server) handleInviteMe(w http.ResponseWriter, r *http.Request) {
	p := PrincipalOf(r)
	if p.User == nil {
		writeError(w, http.StatusBadRequest, "the owner has no account – create one with `ade user add`")
		return
	}
	s.invitation(w, r, p.User, http.StatusCreated)
}

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	us, err := s.opts.Accounts.Users(r.Context())
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, us)
}

// CreateUserRequest is the body of POST /api/users.
type CreateUserRequest struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name,omitempty"`
	Role        string `json:"role,omitempty"`
	// OIDCEmail links the account at its first OIDC login with this address (#165).
	OIDCEmail string `json:"oidc_email,omitempty"`
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var in CreateUserRequest
	if err := decodeBody(r, &in); err != nil {
		s.writeAppError(w, err)
		return
	}
	u, err := s.opts.Accounts.CreateUser(r.Context(), in.Name, in.DisplayName, in.Role)
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	if in.OIDCEmail != "" {
		if err := s.opts.Accounts.SetOIDCEmail(r.Context(), u.ID, in.OIDCEmail); err != nil {
			s.writeAppError(w, err)
			return
		}
		if u, err = s.opts.Users.FindUser(r.Context(), u.ID); err != nil {
			s.writeAppError(w, err)
			return
		}
		auditNote(r, "oidc_email", u.OIDCEmail)
	}
	s.opts.Logger.Info("user created", "user", u.Name, "by", PrincipalOf(r).Name())
	auditNote(r, "object", "user:"+u.Name)
	auditNote(r, "role", u.Role)
	s.invitation(w, r, u, http.StatusCreated)
}

// UpdateUserRequest is the body of PATCH /api/users/{id}.
type UpdateUserRequest struct {
	Role     *string `json:"role,omitempty"`
	Disabled *bool   `json:"disabled,omitempty"`
	// DailyBudgetUSD and MonthlyBudgetUSD set the user's budgets in USD (0: none, #142).
	DailyBudgetUSD   *float64 `json:"daily_budget_usd,omitempty"`
	MonthlyBudgetUSD *float64 `json:"monthly_budget_usd,omitempty"`
	// OIDCEmail sets the address for OIDC linking ("" removes it and the linked identity).
	OIDCEmail *string `json:"oidc_email,omitempty"`
}

func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	var in UpdateUserRequest
	if err := decodeBody(r, &in); err != nil {
		s.writeAppError(w, err)
		return
	}
	u, err := s.opts.Users.FindUser(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	if me := PrincipalOf(r).User; me != nil && me.ID == u.ID && ((in.Disabled != nil && *in.Disabled) || (in.Role != nil && *in.Role != store.RoleAdmin)) {
		writeError(w, http.StatusConflict, "you can't disable yourself or take away your own admin role")
		return
	}
	if in.Role != nil {
		if err := s.opts.Accounts.SetRole(r.Context(), u.ID, *in.Role); err != nil {
			s.writeAppError(w, err)
			return
		}
	}
	if in.Disabled != nil {
		if err := s.opts.Accounts.SetDisabled(r.Context(), u.ID, *in.Disabled); err != nil {
			s.writeAppError(w, err)
			return
		}
	}
	if in.OIDCEmail != nil {
		if err := s.opts.Accounts.SetOIDCEmail(r.Context(), u.ID, *in.OIDCEmail); err != nil {
			s.writeAppError(w, err)
			return
		}
	}
	auditNote(r, "object", "user:"+u.Name)
	for k, v := range map[string]any{"role": in.Role, "disabled": in.Disabled, "daily_budget_usd": in.DailyBudgetUSD, "monthly_budget_usd": in.MonthlyBudgetUSD, "oidc_email": in.OIDCEmail} {
		if !reflect.ValueOf(v).IsNil() {
			auditNote(r, k, v)
		}
	}
	if in.DailyBudgetUSD != nil || in.MonthlyBudgetUSD != nil {
		for name, v := range map[string]*float64{"daily_budget_usd": in.DailyBudgetUSD, "monthly_budget_usd": in.MonthlyBudgetUSD} {
			if v != nil && (*v < 0 || *v > project.MaxBudgetUSD || *v != *v) {
				s.writeAppError(w, apperr.Invalid("%s: between 0 and %.0f", name, project.MaxBudgetUSD))
				return
			}
		}
		if err := s.opts.Accounts.SetBudgets(r.Context(), u.ID, in.DailyBudgetUSD, in.MonthlyBudgetUSD); err != nil {
			s.writeAppError(w, err)
			return
		}
		s.opts.Logger.Info("user budgets changed", "user", u.Name, "by", PrincipalOf(r).Name())
	}
	u, err = s.opts.Users.FindUser(r.Context(), u.ID)
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

func (s *Server) handleInviteUser(w http.ResponseWriter, r *http.Request) {
	u, err := s.opts.Users.FindUser(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	s.invitation(w, r, u, http.StatusCreated)
}

// sessionView is the answer of GET /api/session.
type sessionView struct {
	Authenticated bool        `json:"authenticated"`
	User          *store.User `json:"user,omitempty"`
	// Accounts: user accounts are possible (remote listener configured).
	Accounts bool `json:"accounts,omitempty"`
	// LoginWithPasskey: the remote listener expects a passkey login (users exist).
	LoginWithPasskey bool `json:"login_with_passkey,omitempty"`
}

// handleSessionState answers GET /api/session without requireAuth: 401 with a hint whether a
// passkey login is possible.
func (s *Server) handleSessionState(w http.ResponseWriter, r *http.Request) {
	p, ok := s.authenticate(r)
	if !ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		answer := map[string]any{
			"error":              "not logged in – run `ade start`",
			"login_with_passkey": siteOf(r).remote() && s.accountsActive(r.Context()),
		}
		if siteOf(r).remote() && s.opts.OIDC != nil {
			answer["oidc"] = s.opts.OIDC.Name()
		}
		_ = json.NewEncoder(w).Encode(answer)
		return
	}
	writeJSON(w, http.StatusOK, sessionView{Authenticated: true, User: p.User, Accounts: s.opts.Accounts != nil})
}

// logoutAccount ends the account session of the cookie (if it is one).
func (s *Server) logoutAccount(r *http.Request, token string) {
	if s.opts.Accounts == nil {
		return
	}
	if u, err := s.opts.Accounts.SessionUser(r.Context(), token); err == nil {
		if err := s.opts.Accounts.Logout(r.Context(), u.ID, token); err != nil && !errors.Is(err, apperr.ErrNotFound) {
			s.opts.Logger.Warn("logout", "err", err)
		}
	}
}
