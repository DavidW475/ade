package api

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newRemoteServer(t *testing.T) (*Server, *Auth) {
	t.Helper()
	auth := NewAuth(testSecret)
	s := New(Options{Version: "test", Port: "7000", Store: fakeStore{}, Auth: auth,
		Remote: &Remote{Host: "ade.example.lan", Port: "7443", URL: "https://ade.example.lan:7443/"}})
	return s, auth
}

// remoteDo sends a request over the remote listener (with TLS state).
func remoteDo(s *Server, method, target, host string, mod func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	r.Host = host
	r.TLS = &tls.ConnectionState{}
	r.RemoteAddr = "192.0.2.7:5555"
	if mod != nil {
		mod(r)
	}
	w := httptest.NewRecorder()
	s.RemoteHandler().ServeHTTP(w, r)
	return w
}

func withSecret(r *http.Request) { r.Header.Set("Authorization", "Bearer "+testSecret) }

func TestRemoteHostCheck(t *testing.T) {
	s, _ := newRemoteServer(t)
	for host, want := range map[string]int{
		"ade.example.lan:7443":          http.StatusOK,
		"ADE.example.lan:7443":          http.StatusOK,
		"ade.example.lan:7000":          http.StatusForbidden,
		"localhost:7443":                http.StatusForbidden,
		"localhost:7000":                http.StatusForbidden,
		"127.0.0.1:7443":                http.StatusForbidden,
		"evil.example:7443":             http.StatusForbidden,
		"ade.example.lan.evil.com:7443": http.StatusForbidden,
		"ws-abc.ade.example.lan:7443":   http.StatusNotFound, // gateway without IDE
	} {
		if w := remoteDo(s, "GET", "/api/health", host, nil); w.Code != want {
			t.Errorf("%s: %d, want %d", host, w.Code, want)
		}
	}
	// Without TLS the remote handler refuses everything.
	r := httptest.NewRequest("GET", "/api/health", nil)
	r.Host = "ade.example.lan:7443"
	w := httptest.NewRecorder()
	s.RemoteHandler().ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Errorf("without TLS: %d", w.Code)
	}
	// The local listener doesn't accept the public host.
	if w := do(s, "GET", "/api/health", func(r *http.Request) { r.Host = "ade.example.lan:7443" }); w.Code != http.StatusForbidden {
		t.Errorf("public host on the local listener: %d", w.Code)
	}
	if w := remoteDo(s, "GET", "/api/health", "ade.example.lan:7443", nil); !strings.Contains(w.Header().Get("Strict-Transport-Security"), "max-age") {
		t.Errorf("HSTS missing: %v", w.Header())
	}
}

func TestRemoteRejectsDaemonSecret(t *testing.T) {
	s, _ := newRemoteServer(t)
	if w := remoteDo(s, "GET", "/api/session", "ade.example.lan:7443", withSecret); w.Code != http.StatusUnauthorized {
		t.Errorf("secret over the remote listener: %d", w.Code)
	}
	if w := remoteDo(s, "POST", "/api/auth/tickets", "ade.example.lan:7443", withSecret); w.Code != http.StatusUnauthorized {
		t.Errorf("ticket with the secret over the remote listener: %d", w.Code)
	}
	if w := do(s, "GET", "/api/session", withSecret); w.Code != http.StatusOK {
		t.Errorf("secret locally: %d", w.Code)
	}
}

func TestRemoteLogin(t *testing.T) {
	s, auth := newRemoteServer(t)
	w := remoteDo(s, "GET", "/auth/login?ticket="+auth.NewTicket()+"&next=/runs", "ade.example.lan:7443", nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/runs" {
		t.Fatalf("login: %d %v", w.Code, w.Header())
	}
	cs := w.Result().Cookies()
	if len(cs) != 1 || !cs[0].Secure || !cs[0].HttpOnly || cs[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie %+v", cs)
	}
	cookie := cs[0]
	if w := remoteDo(s, "GET", "/api/session", "ade.example.lan:7443", func(r *http.Request) { r.AddCookie(cookie) }); w.Code != http.StatusOK {
		t.Fatalf("session: %d", w.Code)
	}
	// Origin: only the public dashboard over https.
	for origin, want := range map[string]int{
		"https://ade.example.lan:7443":        http.StatusNoContent,
		"http://ade.example.lan:7443":         http.StatusForbidden,
		"https://localhost:7443":              http.StatusForbidden,
		"https://ws-abc.ade.example.lan:7443": http.StatusForbidden,
		"https://evil.example":                http.StatusForbidden,
	} {
		w := remoteDo(s, "POST", "/api/auth/logout", "ade.example.lan:7443", func(r *http.Request) {
			r.AddCookie(cookie)
			r.Header.Set("Origin", origin)
		})
		if w.Code != want {
			t.Errorf("origin %s: %d, want %d", origin, w.Code, want)
		}
	}
}

func TestRemoteLoginRateLimit(t *testing.T) {
	s, auth := newRemoteServer(t)
	for i := range maxFailedLogins {
		if w := remoteDo(s, "GET", "/auth/login?ticket=wrong", "ade.example.lan:7443", nil); w.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d", i, w.Code)
		}
	}
	if w := remoteDo(s, "GET", "/auth/login?ticket="+auth.NewTicket(), "ade.example.lan:7443", nil); w.Code != http.StatusTooManyRequests {
		t.Fatalf("after %d failures: %d", maxFailedLogins, w.Code)
	}
	// Another client is not affected.
	if w := remoteDo(s, "GET", "/auth/login?ticket="+auth.NewTicket(), "ade.example.lan:7443", func(r *http.Request) { r.RemoteAddr = "192.0.2.8:1" }); w.Code != http.StatusSeeOther {
		t.Fatalf("other client: %d", w.Code)
	}
}

func TestRemoteIDEAddress(t *testing.T) {
	s, _ := newRemoteServer(t)
	r := httptest.NewRequest("GET", "/", nil)
	r = r.WithContext(withSite(r.Context(), site{port: "7443", scheme: "https", public: "ade.example.lan"}))
	if got := s.ideBase(r, "abc"); got != "https://ws-abc.ade.example.lan:7443" {
		t.Errorf("remote IDE %q", got)
	}
	r = r.WithContext(withSite(r.Context(), site{port: "7000", scheme: "http"}))
	if got := s.ideBase(r, "abc"); got != "http://ws-abc.localhost:7000" {
		t.Errorf("local IDE %q", got)
	}
}
