// Package api provides the HTTP API and the embedded dashboard.
package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/DavidW475/ade/internal/account"
	"github.com/DavidW475/ade/internal/agent"
	"github.com/DavidW475/ade/internal/approval"
	"github.com/DavidW475/ade/internal/cluster"
	"github.com/DavidW475/ade/internal/credential"
	"github.com/DavidW475/ade/internal/factory"
	"github.com/DavidW475/ade/internal/gateway"
	"github.com/DavidW475/ade/internal/ide"
	"github.com/DavidW475/ade/internal/project"
	"github.com/DavidW475/ade/internal/sandbox"
	"github.com/DavidW475/ade/internal/store"
	"github.com/DavidW475/ade/internal/trigger"
	"github.com/DavidW475/ade/internal/update"
	"github.com/DavidW475/ade/internal/workspace"
)

// Store is the part of the database the API needed in M0.
type Store interface {
	Ping(ctx context.Context) error
	SchemaVersion(ctx context.Context) (int, error)
}

// Options configures the API server.
type Options struct {
	Version string
	// Port is the port the daemon listens on (for the origin check).
	Port   string
	Store  Store
	Auth   *Auth
	Logger *slog.Logger
	// Projects and Workspaces are optional; without them the corresponding routes are missing.
	Projects   *project.Service
	Workspaces *workspace.Manager
	// Agents is optional; without it the routes for sessions are missing.
	Agents *agent.Manager
	// DefaultAdapter is the global default adapter (for the dashboard).
	DefaultAdapter string
	// IDE is optional; without it the IDE routes and the gateway (ws-<id>.localhost) are missing.
	IDE *ide.Manager
	// Sandbox is optional; without it the sandbox routes are missing.
	Sandbox *sandbox.Manager
	// Egress returns the sandbox's egress events (optional, with sandbox).
	Egress EgressStore
	// Approvals is optional; without it the approval routes are missing.
	Approvals *approval.Service
	// Usage returns costs and tokens (optional; without it GET /api/usage is missing).
	Usage UsageStore
	// UsersWithoutSandbox lets users who aren't admins run agents, terminals and IDEs outside
	// the sandbox (remote.users_without_sandbox, #182).
	UsersWithoutSandbox bool
	// Nodes is the hub side of multi-host (optional, M16); HubURL is how nodes reach it.
	Nodes  *cluster.Hub
	HubURL string
	// OIDC is the OIDC login of the remote listener (optional, #165).
	OIDC *account.OIDC
	// Audit is the audit log (optional; without it nothing is recorded and GET /api/audit is
	// missing).
	Audit AuditStore
	// Runs is the factory runner (optional; without it /api/factories and /api/runs are missing).
	Runs *factory.Runner
	// Triggers are the factories' triggers (optional).
	Triggers *trigger.Service
	// AutoMerge controls auto-merge daemon-wide (optional; without it /api/auto-merge is missing).
	AutoMerge AutoMergeSettings
	// Remote is the remote listener (optional, ADR-034); RemoteHandler serves it.
	Remote *Remote
	// Accounts and Users enable user accounts with passkeys on the remote listener (optional,
	// ADR-035).
	Accounts *account.Service
	Users    UserStore
	// Members are the project memberships (optional; without them only admins exist).
	Members MemberStore
	// Credentials are the encrypted credentials of users and projects (optional, #142).
	Credentials *credential.Service
	// Update is the self-updater (optional; without it /api/update is missing, #125). Restart
	// is called after the new binary was installed; Busy counts running sessions and runs.
	Update  *update.Updater
	Restart func(update.Result)
	Busy    func(ctx context.Context) (sessions, runs int, err error)
}

// Remote describes the remote listener: the public host and port of remote.public_url.
type Remote struct {
	Host string
	Port string
	// URL is the dashboard's public URL (https://host[:port]/).
	URL string
}

// UsageStore is the part of the database for costs.
type UsageStore interface {
	UsageTotal(ctx context.Context, f store.UsageFilter) (store.UsageTotal, error)
	UsageByProject(ctx context.Context, since time.Time) (map[string]store.UsageTotal, error)
	UsageByWorkspace(ctx context.Context, projectID string) (map[string]store.UsageTotal, error)
	UsageByUser(ctx context.Context, f store.UsageFilter) (map[string]store.UsageTotal, error)
	UsageByProjectOf(ctx context.Context, f store.UsageFilter) (map[string]store.UsageTotal, error)
}

// EgressStore is the part of the database for the network view.
type EgressStore interface {
	ListEgress(ctx context.Context, workspaceID string, f store.EgressFilter) ([]store.EgressEvent, error)
	EgressHosts(ctx context.Context, workspaceID string) ([]store.EgressHost, error)
	ListEgressGrants(ctx context.Context, projectID, workspaceID string) ([]store.EgressGrant, error)
}

// Server is the daemon's HTTP handler.
type Server struct {
	opts    Options
	handler http.Handler
	// remote is the handler of the remote listener (nil without Remote).
	remote http.Handler
	logins *loginLimiter
}

// New builds the handler with all routes and protection layers.
func New(opts Options) *Server {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	s := &Server{opts: opts, logins: newLoginLimiter()}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("POST /api/auth/tickets", s.requireSecret(s.handleNewTicket))
	mux.HandleFunc("GET /api/session", s.handleSessionState)
	mux.HandleFunc("POST /api/auth/logout", s.requireAuth(s.handleLogout))
	s.routesProjects(mux)
	s.routesAgents(mux)
	s.routesReview(mux)
	s.routesIDE(mux)
	s.routesSandbox(mux)
	s.routesApprovals(mux)
	s.routesUsage(mux)
	s.routesRuns(mux)
	s.routesAutoMerge(mux)
	s.routesAccounts(mux)
	s.routesMembers(mux)
	s.routesCredentials(mux)
	s.routesTriggers(mux)
	s.routesUpdate(mux)
	s.routesAudit(mux)
	s.routesOIDC(mux)
	s.routesNodes(mux)
	unknown := func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "unknown API path")
	}
	mux.HandleFunc("/api/", unknown)
	mux.HandleFunc("/ws/", unknown)
	mux.HandleFunc("GET /auth/login", s.handleLogin)
	mux.Handle("/", staticHandler())

	dashboard := securityHeaders(noStoreAPI(mux))
	var ides http.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "browser IDE is not enabled", http.StatusNotFound)
	})
	if opts.IDE != nil {
		g := gateway.Options{
			Auth:         opts.Auth,
			IDEs:         opts.IDE,
			DashboardURL: "http://localhost:" + opts.Port + "/",
			Logger:       opts.Logger,
		}
		if opts.Remote != nil {
			g.PublicHost, g.PublicURL = opts.Remote.Host, opts.Remote.URL
		}
		ides = gateway.New(g)
	}
	// IDE subdomains go to the gateway – without the dashboard CSP, which would break VS Code.
	byHost := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _ := splitHost(r.Host)
		if siteOf(r).dashboardHost(host) {
			dashboard.ServeHTTP(w, r)
			return
		}
		ides.ServeHTTP(w, r)
	})
	local := site{port: opts.Port, scheme: "http"}
	s.handler = hostGuard(local, originGuard(local, byHost))
	if opts.Remote != nil {
		remote := site{port: opts.Remote.Port, scheme: "https", public: strings.ToLower(opts.Remote.Host)}
		s.remote = hostGuard(remote, originGuard(remote, byHost))
	}
	return s
}

// RemoteHandler is the handler of the remote listener (nil without Options.Remote). It must
// only be served over TLS.
func (s *Server) RemoteHandler() http.Handler {
	if s.remote == nil {
		return nil
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil {
			http.Error(w, "HTTPS only", http.StatusForbidden)
			return
		}
		s.opts.Logger.Debug("request", "method", r.Method, "host", r.Host, "path", r.URL.Path, "remote", r.RemoteAddr, "listener", "remote")
		s.remote.ServeHTTP(w, r)
	})
}

func noStoreAPI(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/ws/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.opts.Logger.Debug("request", "method", r.Method, "host", r.Host, "path", r.URL.Path, "remote", r.RemoteAddr)
	s.handler.ServeHTTP(w, r)
}

// HealthResponse is the answer of GET /api/health.
type HealthResponse struct {
	Service string `json:"service"`
	Status  string `json:"status"`
	Version string `json:"version"`
	Schema  int    `json:"schema"`
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	resp := HealthResponse{Service: "ade", Status: "ok", Version: s.opts.Version}
	code := http.StatusOK
	if err := s.opts.Store.Ping(ctx); err != nil {
		s.opts.Logger.Error("health: database not reachable", "err", err)
		resp.Status, code = "degraded", http.StatusServiceUnavailable
	} else if v, err := s.opts.Store.SchemaVersion(ctx); err == nil {
		resp.Schema = v
	}
	writeJSON(w, code, resp)
}

// TicketResponse is the answer of POST /api/auth/tickets.
type TicketResponse struct {
	Ticket    string    `json:"ticket"`
	LoginPath string    `json:"login_path"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (s *Server) handleNewTicket(w http.ResponseWriter, _ *http.Request) {
	t := s.opts.Auth.NewTicket()
	writeJSON(w, http.StatusCreated, TicketResponse{
		Ticket:    t,
		LoginPath: "/auth/login?ticket=" + t,
		ExpiresAt: time.Now().Add(TicketTTL).UTC(),
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	host, _ := splitHost(r.Host)
	if !siteOf(r).dashboardHost(host) {
		http.Error(w, "login only through the dashboard", http.StatusForbidden)
		return
	}
	ip := clientIP(r)
	if !s.logins.allow(ip) {
		http.Error(w, "too many failed logins – try again in a minute", http.StatusTooManyRequests)
		return
	}
	if siteOf(r).remote() && s.accountsActive(r.Context()) {
		http.Error(w, "Log in with your passkey on the start page – login links only work before the first user account exists.", http.StatusForbidden)
		return
	}
	id, ok := s.opts.Auth.Redeem(r.URL.Query().Get("ticket"))
	if !ok {
		s.logins.fail(ip)
		s.opts.Logger.Warn("login with an invalid or expired ticket", "remote", r.RemoteAddr)
		s.auditLogin(r, "", true, map[string]any{"method": "link"})
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("Login link invalid or expired.\nPlease run `ade start` again.\n"))
		return
	}
	// Secure over TLS (remote listener); locally the dashboard runs on http://localhost.
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124, siehe oben
		Name:     SessionCookie,
		Value:    id,
		Path:     "/",
		MaxAge:   int(SessionTTL / time.Second),
		HttpOnly: true,
		Secure:   r.TLS != nil,
		SameSite: http.SameSiteStrictMode,
	})
	s.opts.Logger.Info("browser logged in", "remote", r.RemoteAddr)
	s.auditLogin(r, "", false, map[string]any{"method": "link"})
	// The redirect removes the ticket from the address bar and the history.
	http.Redirect(w, r, safeNext(r.URL.Query().Get("next")), http.StatusSeeOther) //nolint:gosec // G710: safeNext only allows local paths
}

// safeNext only allows paths on the dashboard as the target after login (no open redirect
// to foreign sites).
func safeNext(next string) string {
	if next == "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") ||
		strings.ContainsAny(next, "\\\r\n") || strings.HasPrefix(next, "/auth/") {
		return "/"
	}
	return next
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(SessionCookie); err == nil {
		s.opts.Auth.Logout(c.Value)
		s.logoutAccount(r, c.Value)
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: no Secure flag, http://localhost
		Name:     SessionCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   r.TLS != nil,
		SameSite: http.SameSiteStrictMode,
	})
	w.WriteHeader(http.StatusNoContent)
}

// secretOK reports whether the request carries the daemon secret. The secret only counts on
// the local listener: the remote listener never accepts it (ADR-034).
func (s *Server) secretOK(r *http.Request) bool {
	return !siteOf(r).remote() && s.opts.Auth.CheckSecret(bearer(r))
}

// requireSecret only lets requests with the daemon secret through (CLI).
func (s *Server) requireSecret(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.secretOK(r) {
			writeError(w, http.StatusUnauthorized, "daemon secret missing or wrong")
			return
		}
		h(w, r)
	}
}

// requireAuth lets requests with a valid browser session or the daemon secret through.
func (s *Server) requireAuth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.authenticate(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "not logged in – run `ade start`")
			return
		}
		r = r.WithContext(store.WithAuditActor(withPrincipal(r.Context(), p), auditActor(p, r)))
		if r, ok = s.authorize(w, r, p); !ok {
			return
		}
		if p.User != nil && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			if rp, found := routePerms[r.Pattern]; found {
				projectID, _ := rp.scope(s, r)
				ctx, cancel := context.WithCancel(r.Context())
				defer cancel()
				go s.watchAccess(ctx, cancel, s.recheck(r, p.User.ID, rp.perm, projectID))
				r = r.WithContext(ctx)
			}
		}
		s.audited(w, r, h)
	}
}

func bearer(r *http.Request) string {
	v := r.Header.Get("Authorization")
	if t, ok := strings.CutPrefix(v, "Bearer "); ok {
		return strings.TrimSpace(t)
	}
	return ""
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
