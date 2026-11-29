package api

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/DavidW475/ade/internal/gateway"
)

// site describes a listener: which Host headers, origins and scheme it accepts. The local
// listener is localhost over http (ADR-008), the remote listener the public host over https
// (ADR-034).
type site struct {
	// port is the port in the Host header and the origin.
	port string
	// scheme of the origin: http (local) or https (remote).
	scheme string
	// public is the host name of the remote listener (empty: local).
	public string
}

func (s site) remote() bool { return s.public != "" }

// dashboardHost reports whether a host name is the dashboard itself (no IDE subdomain).
func (s site) dashboardHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if s.remote() {
		return host == s.public
	}
	switch host {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

// allowedHost reports whether a host name belongs to the site: the dashboard and its IDE
// subdomains (ws-<id>.localhost, ws-<id>.<public>, ADR-004). Everything else is rejected – this
// prevents DNS rebinding, where a foreign domain points to the daemon.
func (s site) allowedHost(host string) bool {
	if s.dashboardHost(host) {
		return true
	}
	_, ok := gateway.WorkspaceFromHost(host, s.public)
	return ok
}

// siteKey stores the site of a request in its context.
type siteKey struct{}

func withSite(ctx context.Context, s site) context.Context {
	return context.WithValue(ctx, siteKey{}, s)
}

// siteOf returns the site of the request (local without one).
func siteOf(r *http.Request) site {
	if s, ok := r.Context().Value(siteKey{}).(site); ok {
		return s
	}
	return site{scheme: "http"}
}

func splitHost(hostport string) (host, port string) {
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		return h, p
	}
	return strings.Trim(hostport, "[]"), ""
}

// hostGuard rejects requests whose Host header doesn't belong to the site and its port, and
// stores the site in the request's context.
func hostGuard(s site, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, p := splitHost(r.Host)
		if p == "" && s.remote() && s.port == "443" {
			p = "443"
		}
		if !s.allowedHost(host) || p != s.port {
			http.Error(w, "invalid Host header", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r.WithContext(withSite(r.Context(), s)))
	})
}

// originGuard protects state-changing requests and WebSocket upgrades against foreign websites
// (CSRF): an Origin that is sent along must be the dashboard of the site, for an IDE
// subdomain exactly this subdomain (an IDE may neither address the dashboard nor another
// IDE).
// Requests without an Origin do not come from a browser context (e.g. CLI) and still need
// valid authentication.
func originGuard(s site, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		safe := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions
		upgrade := strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
		if !safe || upgrade {
			if site := r.Header.Get("Sec-Fetch-Site"); site == "cross-site" {
				http.Error(w, "cross-site request rejected", http.StatusForbidden)
				return
			}
			if origin := r.Header.Get("Origin"); origin != "" && !s.allowedOrigin(origin, r.Host) {
				http.Error(w, "invalid Origin", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s site) allowedOrigin(origin, reqHost string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != s.scheme {
		return false
	}
	p := u.Port()
	if p == "" {
		p = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	if p != s.port {
		return false
	}
	host, _ := splitHost(reqHost)
	if s.dashboardHost(host) {
		return s.dashboardHost(u.Hostname())
	}
	return strings.EqualFold(u.Hostname(), strings.TrimSuffix(host, "."))
}

// securityHeaders sets headers that apply to all responses; over TLS also HSTS.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy",
			"default-src 'self'; connect-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if r.TLS != nil {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}
