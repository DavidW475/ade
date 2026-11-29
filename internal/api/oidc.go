package api

import (
	"crypto/subtle"
	"net/http"
	"net/url"

	"github.com/DavidW475/ade/internal/account"
)

// oidcStateCookie binds a started OIDC login to the browser that started it (against login
// CSRF: a callback with somebody else's code and state is refused).
const oidcStateCookie = "ade_oidc"

func (s *Server) routesOIDC(mux *http.ServeMux) {
	if s.opts.OIDC == nil || s.opts.Accounts == nil {
		return
	}
	mux.HandleFunc("GET /auth/oidc/login", s.remoteOnly(s.handleOIDCLogin))
	mux.HandleFunc("GET /auth/oidc/callback", s.remoteOnly(s.handleOIDCCallback))
}

func (s *Server) handleOIDCLogin(w http.ResponseWriter, r *http.Request) {
	authURL, state, err := s.opts.OIDC.Begin(r.Context(), safeNext(r.URL.Query().Get("next")))
	if err != nil {
		s.oidcFailed(w, r, err.Error(), false)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: oidcStateCookie, Value: state, Path: "/auth/oidc/", MaxAge: int(account.OIDCLoginTTL.Seconds()),
		// Lax: the provider sends the browser back with a cross-site top-level GET.
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, authURL, http.StatusSeeOther) //nolint:gosec // G710: the provider's URL from its discovery document
}

func (s *Server) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !s.logins.allow(ip) {
		http.Error(w, "too many failed logins – try again in a minute", http.StatusTooManyRequests)
		return
	}
	q := r.URL.Query()
	http.SetCookie(w, &http.Cookie{Name: oidcStateCookie, Value: "", Path: "/auth/oidc/", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	c, err := r.Cookie(oidcStateCookie)
	state := q.Get("state")
	if err != nil || state == "" || subtle.ConstantTimeCompare([]byte(c.Value), []byte(state)) != 1 {
		s.oidcFailed(w, r, "this login was not started in this browser – please start again", true)
		return
	}
	if e := q.Get("error"); e != "" {
		msg := "the identity provider refused the login: " + e
		if d := q.Get("error_description"); d != "" {
			msg += " (" + d + ")"
		}
		s.oidcFailed(w, r, msg, true)
		return
	}
	id, next, err := s.opts.OIDC.Finish(r.Context(), state, q.Get("code"))
	if err != nil {
		s.oidcFailed(w, r, err.Error(), true)
		return
	}
	token, u, err := s.opts.OIDC.Login(r.Context(), id, meta(r))
	if err != nil {
		s.oidcFailed(w, r, err.Error(), true)
		return
	}
	s.auditLogin(r, u.Name, false, map[string]any{"method": "oidc"})
	s.setUserCookie(w, r, token)
	http.Redirect(w, r, next, http.StatusSeeOther) //nolint:gosec // G710: next went through safeNext
}

// loginErrorCookie carries the reason of a failed OIDC login to the login page for a minute.
// A cookie instead of a query parameter: a link from elsewhere can't put its own text on ADE's
// login page (#145).
const loginErrorCookie = "ade_login_error"

// oidcFailed sends the browser back to the login page with the reason.
func (s *Server) oidcFailed(w http.ResponseWriter, r *http.Request, msg string, count bool) {
	if count {
		s.logins.fail(clientIP(r))
		s.auditLogin(r, "", true, map[string]any{"method": "oidc", "reason": msg})
	}
	s.opts.Logger.Warn("OIDC login failed", "remote", r.RemoteAddr, "reason", msg)
	if len(msg) > 300 {
		msg = msg[:300]
	}
	// Readable by the page (not HttpOnly); it holds no secret and is deleted after reading.
	http.SetCookie(w, &http.Cookie{Name: loginErrorCookie, Value: url.QueryEscape(msg), Path: "/", MaxAge: 60, Secure: true, SameSite: http.SameSiteLaxMode}) //nolint:gosec // G124: the page reads it
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
