package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-webauthn/webauthn/protocol"

	"github.com/DavidW475/ade/internal/account"
	"github.com/DavidW475/ade/internal/account/accounttest"
	"github.com/DavidW475/ade/internal/store"
)

const publicOrigin = "https://ade.example.lan:7443"

type accountsEnv struct {
	t    *testing.T
	s    *Server
	auth *Auth
	st   *store.Store
}

func newAccountsEnv(t *testing.T) *accountsEnv {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "ade.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	acc, err := account.New(account.Options{Store: st, RPID: "ade.example.lan", Origin: publicOrigin, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	auth := NewAuth(testSecret)
	s := New(Options{Version: "test", Port: "7000", Store: fakeStore{}, Auth: auth, Logger: log, Accounts: acc, Users: st,
		Remote: &Remote{Host: "ade.example.lan", Port: "7443", URL: publicOrigin + "/"}})
	return &accountsEnv{t: t, s: s, auth: auth, st: st}
}

// remote sends a JSON request over the remote listener with the cookie (empty: none).
func (e *accountsEnv) remote(method, target, cookie string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	return remoteDo(e.s, method, target, "ade.example.lan:7443", func(r *http.Request) {
		if body != nil {
			data, _ := json.Marshal(body)
			if raw, ok := body.(json.RawMessage); ok {
				data = raw
			}
			r.Body = io.NopCloser(bytes.NewReader(data))
			r.Header.Set("Content-Type", "application/json")
		}
		r.Header.Set("Origin", publicOrigin)
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: SessionCookie, Value: cookie})
		}
	})
}

// local sends a JSON request with the daemon secret over the local listener.
func (e *accountsEnv) local(method, target string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	return do(e.s, method, target, func(r *http.Request) {
		withSecret(r)
		if body != nil {
			data, _ := json.Marshal(body)
			r.Body = io.NopCloser(bytes.NewReader(data))
		}
	})
}

func sessionCookie(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == SessionCookie && c.Value != "" {
			if !c.Secure || !c.HttpOnly {
				t.Fatalf("cookie flags %+v", c)
			}
			return c.Value
		}
	}
	t.Fatalf("no session cookie: %d %s", w.Code, w.Body)
	return ""
}

// register creates a user locally and registers a passkey on the remote listener.
func (e *accountsEnv) register(name, role string) (*accounttest.Authenticator, string) {
	e.t.Helper()
	w := e.local("POST", "/api/users", CreateUserRequest{Name: name, Role: role})
	var inv InvitationResponse
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &inv) != nil || !strings.HasPrefix(inv.URL, publicOrigin+"/invite/") {
		e.t.Fatalf("create user: %d %s", w.Code, w.Body)
	}
	if w := e.remote("GET", "/api/invitations/"+inv.Token, "", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), name) {
		e.t.Fatalf("invitation: %d %s", w.Code, w.Body)
	}
	w = e.remote("POST", "/auth/passkey/register/begin", "", map[string]string{"token": inv.Token})
	var begin struct {
		Ceremony string                      `json:"ceremony"`
		Options  protocol.CredentialCreation `json:"options"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &begin) != nil {
		e.t.Fatalf("register begin: %d %s", w.Code, w.Body)
	}
	a := accounttest.New("ade.example.lan", publicOrigin)
	answer, err := a.Register(&begin.Options)
	if err != nil {
		e.t.Fatal(err)
	}
	w = e.remote("POST", "/auth/passkey/register/finish?ceremony="+begin.Ceremony+"&name=phone", "", json.RawMessage(answer))
	return a, sessionCookie(e.t, w)
}

func (e *accountsEnv) login(a *accounttest.Authenticator) *httptest.ResponseRecorder {
	e.t.Helper()
	w := e.remote("POST", "/auth/passkey/login/begin", "", nil)
	var begin struct {
		Ceremony string                       `json:"ceremony"`
		Options  protocol.CredentialAssertion `json:"options"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &begin) != nil {
		e.t.Fatalf("login begin: %d %s", w.Code, w.Body)
	}
	answer, err := a.Login(&begin.Options)
	if err != nil {
		e.t.Fatal(err)
	}
	return e.remote("POST", "/auth/passkey/login/finish?ceremony="+begin.Ceremony, "", json.RawMessage(answer))
}

func TestAccountsFlow(t *testing.T) {
	e := newAccountsEnv(t)
	// Before any user exists, a ticket login on the remote listener gives the owner.
	w := e.remote("GET", "/auth/login?ticket="+e.auth.NewTicket(), "", nil)
	ownerCookie := sessionCookie(t, w)
	if w := e.remote("GET", "/api/me", ownerCookie, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"user":null`) {
		t.Fatalf("owner before users: %d %s", w.Code, w.Body)
	}

	a, adminCookie := e.register("alice", store.RoleAdmin)
	// From now on the remote listener only accepts passkey sessions.
	if w := e.remote("GET", "/api/me", ownerCookie, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("ticket session after the first user: %d", w.Code)
	}
	if w := e.remote("GET", "/auth/login?ticket="+e.auth.NewTicket(), "", nil); w.Code != http.StatusForbidden {
		t.Fatalf("ticket login after the first user: %d", w.Code)
	}
	if w := e.remote("GET", "/api/session", "", nil); w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), `"login_with_passkey":true`) {
		t.Fatalf("session state: %d %s", w.Code, w.Body)
	}
	// Locally the owner keeps working with the secret.
	if w := e.local("GET", "/api/me", nil); w.Code != http.StatusOK {
		t.Fatalf("local owner: %d", w.Code)
	}

	var me MeView
	w = e.remote("GET", "/api/me", adminCookie, nil)
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &me) != nil || me.User == nil || me.User.Name != "alice" || !me.Admin ||
		len(me.Passkeys) != 1 || me.Passkeys[0].Name != "phone" || len(me.Sessions) != 1 || me.Current != me.Sessions[0].Hash {
		t.Fatalf("me: %d %s", w.Code, w.Body)
	}

	// Login with the passkey.
	w = e.login(a)
	loginCookie := sessionCookie(t, w)
	if w := e.remote("GET", "/api/session", loginCookie, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"name":"alice"`) {
		t.Fatalf("session after login: %d %s", w.Code, w.Body)
	}

	// A member can't manage users; the admin can.
	_, memberCookie := e.register("bob", store.RoleMember)
	if w := e.remote("GET", "/api/users", memberCookie, nil); w.Code != http.StatusForbidden {
		t.Fatalf("member lists users: %d", w.Code)
	}
	if w := e.remote("GET", "/api/users", adminCookie, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "bob") {
		t.Fatalf("admin lists users: %d", w.Code)
	}
	disabled := true
	if w := e.remote("PATCH", "/api/users/alice", adminCookie, UpdateUserRequest{Disabled: &disabled}); w.Code != http.StatusConflict {
		t.Fatalf("admin disables themself: %d", w.Code)
	}
	if w := e.remote("PATCH", "/api/users/bob", adminCookie, UpdateUserRequest{Disabled: &disabled}); w.Code != http.StatusOK {
		t.Fatalf("disable bob: %d %s", w.Code, w.Body)
	}
	if w := e.remote("GET", "/api/me", memberCookie, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("disabled user still logged in: %d", w.Code)
	}

	// The last passkey can't be removed; logout ends the session.
	if w := e.remote("DELETE", "/api/me/passkeys/"+me.Passkeys[0].ID, adminCookie, nil); w.Code != http.StatusConflict {
		t.Fatalf("remove last passkey: %d", w.Code)
	}
	if w := e.remote("POST", "/api/auth/logout", loginCookie, nil); w.Code != http.StatusNoContent {
		t.Fatalf("logout: %d", w.Code)
	}
	if w := e.remote("GET", "/api/me", loginCookie, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("session after logout: %d", w.Code)
	}
	if w := e.remote("DELETE", "/api/me/sessions", adminCookie, nil); w.Code != http.StatusNoContent {
		t.Fatalf("end all sessions: %d", w.Code)
	}
	if w := e.remote("GET", "/api/me", adminCookie, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("session after ending all: %d", w.Code)
	}
}

func TestAccountsRejects(t *testing.T) {
	e := newAccountsEnv(t)
	a, _ := e.register("alice", store.RoleAdmin)
	// Passkey routes don't exist on the local listener.
	if w := do(e.s, "POST", "/auth/passkey/login/begin", nil); w.Code != http.StatusNotFound {
		t.Fatalf("passkey on the local listener: %d", w.Code)
	}
	// Foreign origin on the unauthenticated ceremony routes.
	w := remoteDo(e.s, "POST", "/auth/passkey/login/begin", "ade.example.lan:7443", func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") })
	if w.Code != http.StatusForbidden {
		t.Fatalf("foreign origin: %d", w.Code)
	}
	// A passkey from another site (phishing) doesn't log in, and failures are limited.
	evil := *a
	evil.Origin = "https://ade.example.lan.evil.com"
	for range maxFailedLogins {
		if w := e.login(&evil); w.Code != http.StatusBadRequest {
			t.Fatalf("phishing origin: %d %s", w.Code, w.Body)
		}
	}
	if w := e.remote("POST", "/auth/passkey/login/begin", "", nil); w.Code != http.StatusTooManyRequests {
		t.Fatalf("after failures: %d", w.Code)
	}
	// Unknown invitation.
	if w := e.remote("POST", "/auth/passkey/register/begin", "", map[string]string{"token": "nope"}); w.Code != http.StatusNotFound {
		t.Fatalf("unknown invitation: %d", w.Code)
	}
}

// withToken sends a request over the remote listener with an API token (no cookie, no Origin,
// like the CLI).
func (e *accountsEnv) withToken(method, target, token string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	return remoteDo(e.s, method, target, "ade.example.lan:7443", func(r *http.Request) {
		if body != nil {
			data, _ := json.Marshal(body)
			r.Body = io.NopCloser(bytes.NewReader(data))
		}
		r.Header.Set("Authorization", "Bearer "+token)
	})
}

func TestAPITokensAndCLILogin(t *testing.T) {
	e := newAccountsEnv(t)
	_, cookie := e.register("alice", store.RoleAdmin)

	var created CreateTokenResponse
	w := e.remote("POST", "/api/me/tokens", cookie, CreateTokenRequest{Name: "ci", Scope: "read", Days: 30})
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &created) != nil || !strings.HasPrefix(created.Token, "ade_pat_") {
		t.Fatalf("create token: %d %s", w.Code, w.Body)
	}
	if w := e.withToken("GET", "/api/users", created.Token, nil); w.Code != http.StatusForbidden {
		t.Fatalf("read token on an admin route: %d", w.Code)
	}
	if w := e.withToken("GET", "/api/me", created.Token, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "alice") {
		t.Fatalf("read token: %d %s", w.Code, w.Body)
	}
	if w := e.withToken("POST", "/api/me/invitation", created.Token, nil); w.Code != http.StatusForbidden {
		t.Fatalf("read token writes: %d", w.Code)
	}
	if w := e.withToken("GET", "/api/me", created.Token+"x", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token: %d", w.Code)
	}

	// ade login: begin → the user approves in the browser → the CLI gets a write token.
	var begin CLIBeginResponse
	w = e.withToken("POST", "/auth/cli/begin", "", map[string]string{"name": "laptop"})
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &begin) != nil || !strings.HasPrefix(begin.VerifyURL, publicOrigin+"/cli-login?code=") {
		t.Fatalf("cli begin: %d %s", w.Code, w.Body)
	}
	if w := e.withToken("POST", "/auth/cli/poll", "", map[string]string{"device_code": begin.DeviceCode}); w.Code != http.StatusAccepted {
		t.Fatalf("poll pending: %d", w.Code)
	}
	if w := e.remote("GET", "/api/cli-login/"+begin.UserCode, cookie, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "laptop") {
		t.Fatalf("cli login info: %d %s", w.Code, w.Body)
	}
	// A token can't approve a CLI login (only a browser session).
	if w := e.withToken("POST", "/api/cli-login/"+begin.UserCode, created.Token, nil); w.Code != http.StatusForbidden {
		t.Fatalf("approve with a token: %d", w.Code)
	}
	if w := e.remote("POST", "/api/cli-login/"+begin.UserCode, cookie, nil); w.Code != http.StatusNoContent {
		t.Fatalf("approve: %d %s", w.Code, w.Body)
	}
	var polled map[string]string
	w = e.withToken("POST", "/auth/cli/poll", "", map[string]string{"device_code": begin.DeviceCode})
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &polled) != nil {
		t.Fatalf("poll: %d %s", w.Code, w.Body)
	}
	cli := polled["token"]
	if w := e.withToken("GET", "/api/users", cli, nil); w.Code != http.StatusOK {
		t.Fatalf("CLI token (write, admin): %d", w.Code)
	}
	if w := e.withToken("POST", "/api/me/tokens", cli, CreateTokenRequest{Name: "x", Scope: "write"}); w.Code != http.StatusForbidden {
		t.Fatalf("token creates a token: %d", w.Code)
	}
	// Revoking ends it.
	var ts []store.APIToken
	_ = json.Unmarshal(e.remote("GET", "/api/me/tokens", cookie, nil).Body.Bytes(), &ts)
	for _, tk := range ts {
		if w := e.remote("DELETE", "/api/me/tokens/"+tk.ID, cookie, nil); w.Code != http.StatusNoContent {
			t.Fatalf("revoke: %d", w.Code)
		}
	}
	if w := e.withToken("GET", "/api/me", cli, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("revoked token: %d", w.Code)
	}
}
