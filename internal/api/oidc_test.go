package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DavidW475/ade/internal/account"
	"github.com/DavidW475/ade/internal/account/accounttest"
	"github.com/DavidW475/ade/internal/config"
	"github.com/DavidW475/ade/internal/store"
)

func TestOIDCLoginFlow(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "ade.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	acc, err := account.New(account.Options{Store: st, RPID: "ade.example.lan", Origin: publicOrigin, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	issuer := accounttest.NewIssuer(t)
	oidc := acc.NewOIDC(account.OIDCOptions{
		Config:      &config.OIDC{Name: "Example SSO", Issuer: issuer.Server.URL, ClientID: "ade", AutoCreate: store.RoleMember},
		RedirectURL: "https://ade.example.lan/auth/oidc/callback", HTTPClient: issuer.Server.Client(),
	})
	auth := NewAuth(testSecret)
	s := New(Options{Version: "test", Port: "7000", Store: fakeStore{}, Auth: auth, Logger: log, Accounts: acc, Users: st, OIDC: oidc, Audit: st,
		Remote: &Remote{Host: "ade.example.lan", Port: "7443", URL: publicOrigin + "/"}})
	e := &accountsEnv{t: t, s: s, auth: auth, st: st}

	if w := e.remote("GET", "/api/session", "", nil); w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), `"oidc":"Example SSO"`) {
		t.Fatalf("session state: %d %s", w.Code, w.Body)
	}
	if w := e.local("GET", "/auth/oidc/login", nil); w.Code != http.StatusNotFound {
		t.Errorf("OIDC on the local listener: %d", w.Code)
	}

	w := e.remote("GET", "/auth/oidc/login?next=/runs", "", nil)
	loc := w.Header().Get("Location")
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(loc, issuer.Server.URL+"/authorize?") {
		t.Fatalf("login: %d %q", w.Code, loc)
	}
	var stateCookie *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == oidcStateCookie {
			stateCookie = c
		}
	}
	if stateCookie == nil || !stateCookie.HttpOnly || !stateCookie.Secure || stateCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("state cookie %+v", stateCookie)
	}
	u, _ := url.Parse(loc)
	state := u.Query().Get("state")
	code := issuer.Authorize(t, loc, map[string]any{"sub": "s-erin", "email": "erin@example.com", "email_verified": true})
	callback := "/auth/oidc/callback?state=" + url.QueryEscape(state) + "&code=" + url.QueryEscape(code)

	// Without the browser's state cookie (login CSRF) the callback is refused.
	w = e.remote("GET", callback, "", nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" || !strings.Contains(strings.Join(w.Header().Values("Set-Cookie"), ";"), loginErrorCookie+"=") {
		t.Fatalf("callback without cookie: %d %q %q", w.Code, w.Header().Get("Location"), w.Header().Values("Set-Cookie"))
	}
	w = remoteDo(s, "GET", callback, "ade.example.lan:7443", func(r *http.Request) { r.AddCookie(stateCookie) })
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/runs" {
		t.Fatalf("callback: %d %q %s", w.Code, w.Header().Get("Location"), w.Body)
	}
	session := sessionCookie(t, w)
	if w := e.remote("GET", "/api/me", session, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"name":"erin"`) {
		t.Fatalf("me: %d %s", w.Code, w.Body)
	}
	// The same code and state can't be used again.
	w = remoteDo(s, "GET", callback, "ade.example.lan:7443", func(r *http.Request) { r.AddCookie(stateCookie) })
	if !strings.Contains(strings.Join(w.Header().Values("Set-Cookie"), ";"), loginErrorCookie+"=") {
		t.Errorf("replay: %d %q", w.Code, w.Header().Values("Set-Cookie"))
	}
	es, _ := st.ListAudit(ctx, store.AuditFilter{Action: "auth."})
	var ok, failed int
	for _, e := range es {
		switch {
		case e.Action == "auth.login" && e.Actor == "erin":
			ok++
		case e.Action == "auth.login_failed":
			failed++
		}
	}
	if ok != 1 || failed != 2 {
		t.Errorf("audit: %d logins, %d failed; %+v", ok, failed, es)
	}
}
