// Package config loads the global ADE configuration (~/.config/ade/config.yaml).
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/DavidW475/ade/internal/mcpheader"
)

// DefaultListen is the address the daemon listens on without configuration.
const DefaultListen = "127.0.0.1:7000"

// Config is the global configuration of the daemon.
type Config struct {
	// Listen is the address of the HTTP server. Only loopback addresses are allowed (ADR-008).
	Listen string `yaml:"listen"`
	// DataDir contains the SQLite database, daemon secret and log.
	DataDir string `yaml:"data_dir"`
	// WorkspacesDir contains the workspace clones (Linux file system, not /mnt/*).
	WorkspacesDir string `yaml:"workspaces_dir"`
	// Providers contains provider configurations.
	Providers map[string]Provider `yaml:"providers"`
	// Defaults are default settings for new agent sessions.
	Defaults Defaults `yaml:"defaults"`
	// IDE configures the browser IDE (openvscode-server).
	IDE IDE `yaml:"ide"`
	// Sandbox configures the Docker sandbox.
	Sandbox Sandbox `yaml:"sandbox"`
	// Approvals configures approvals.
	Approvals Approvals `yaml:"approvals"`
	// Audit configures the audit log (#144).
	Audit Audit `yaml:"audit"`
	// Auth configures further login methods of the remote listener (#165).
	Auth Auth `yaml:"auth"`
	// Role is all (default: everything in this daemon) or node (this machine runs work for a
	// hub, M16, ADR-047).
	Role string `yaml:"role"`
	// Hub configures the listener nodes connect to (M16, #147; nil: no nodes).
	Hub *Hub `yaml:"hub"`
	// Node configures this machine as a node.
	Node Node `yaml:"node"`
	// Models maps aliases (e.g. "opus") to a provider and model ID (doc/factory.md#4-models-and-providers).
	Models map[string]Model `yaml:"models"`
	// Pricing extends or overrides the built-in prices; the key is a model ID or its prefix
	// (longest match wins).
	Pricing map[string]Price `yaml:"pricing"`
	// MCP are remote MCP servers (streamable HTTP) for Claude Code agents, by name.
	MCP map[string]MCPServer `yaml:"mcp"`
	// SCM configures access to SCM providers that need credentials of their own (M13).
	SCM SCM `yaml:"scm"`
	// Remote makes the dashboard reachable from other machines over HTTPS (M15, ADR-034).
	Remote *Remote `yaml:"remote"`
	// AutoMerge false switches off auto-merge for all projects, whatever their policy says
	// (default: allowed, M14).
	AutoMerge *bool `yaml:"auto_merge"`
	// Update configures the check for new releases and the self-update (#125).
	Update Update `yaml:"update"`
}

// Update configures the self-update.
type Update struct {
	// Check false makes no requests to GitHub (default: look for new releases).
	Check *bool `yaml:"check"`
	// Prereleases also offers release candidates (-rc.N).
	Prereleases bool `yaml:"prereleases"`
}

// CheckEnabled reports whether the daemon looks for new releases.
func (u Update) CheckEnabled() bool { return u.Check == nil || *u.Check }

// Remote is a second listener with TLS for access from other machines. The local listener
// (listen, loopback, plain HTTP) stays for the CLI, the hooks and the local browser.
type Remote struct {
	// Listen is the address of the TLS listener, e.g. 0.0.0.0:7443.
	Listen string `yaml:"listen"`
	// PublicURL is the https URL under which other machines reach ADE; its host is the only
	// accepted Host (plus ws-<id>.<host> for IDEs).
	PublicURL string `yaml:"public_url"`
	TLS       TLS    `yaml:"tls"`
	// ShareHostCredentials: sessions of users fall back to the host's provider credentials
	// if neither the user nor the project has one (M15, #142).
	ShareHostCredentials bool `yaml:"share_host_credentials"`
	// UsersWithoutSandbox lets users who aren't admins run agents, terminals and IDEs outside
	// the sandbox, as the daemon's user (#182). Dangerous: they can read data_dir.
	UsersWithoutSandbox bool `yaml:"users_without_sandbox"`
}

// TLS names the certificate of the remote listener.
type TLS struct {
	CertFile string `yaml:"cert_file"`
	KeyFile  string `yaml:"key_file"`
	// SelfSigned: ADE creates a CA and a certificate for the host and *.host in data_dir/tls.
	SelfSigned bool `yaml:"self_signed"`
}

// PublicHost returns host and port of the public URL (port 443 if none).
func (r *Remote) PublicHost() (host, port string) {
	u, err := url.Parse(r.PublicURL)
	if err != nil {
		return "", ""
	}
	host, port = u.Hostname(), u.Port()
	if port == "" {
		port = "443"
	}
	return strings.ToLower(host), port
}

func (r *Remote) validate() error {
	host, port, err := net.SplitHostPort(r.Listen)
	if err != nil || port == "" || port == "0" {
		return fmt.Errorf("remote.listen %q: host:port with a fixed port required", r.Listen)
	}
	_ = host
	u, err := url.Parse(r.PublicURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
		return fmt.Errorf("remote.public_url %q: https URL without path, e.g. https://ade.example.lan:7443", r.PublicURL)
	}
	h := strings.ToLower(u.Hostname())
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || net.ParseIP(h) != nil {
		return fmt.Errorf("remote.public_url: %q must be a DNS name (IDEs need ws-<id>.<host>), not localhost or an IP address", h)
	}
	switch {
	case r.TLS.SelfSigned && (r.TLS.CertFile != "" || r.TLS.KeyFile != ""):
		return errors.New("remote.tls: either self_signed or cert_file and key_file")
	case !r.TLS.SelfSigned && (r.TLS.CertFile == "" || r.TLS.KeyFile == ""):
		return errors.New("remote.tls: cert_file and key_file (or self_signed: true) required – the remote listener only speaks HTTPS")
	}
	return nil
}

// Files returns the certificate and key paths with "~/" expanded.
func (t TLS) Files() (cert, key string, err error) {
	if cert, err = expandHome(t.CertFile); err != nil {
		return "", "", err
	}
	key, err = expandHome(t.KeyFile)
	return cert, key, err
}

// TLSDir is the directory of the self-signed certificates.
func (c *Config) TLSDir() string { return filepath.Join(c.DataDir, "tls") }

// AutoMergeAllowed reports whether projects may merge automatically.
func (c *Config) AutoMergeAllowed() bool { return c.AutoMerge == nil || *c.AutoMerge }

// SCM configures SCM providers. GitHub uses the gh login of the host and needs nothing here.
type SCM struct {
	Azure AzureDevOps `yaml:"azure"`
}

// AzureDevOps configures Azure DevOps.
type AzureDevOps struct {
	// Token is a reference (env:VAR or file:PATH) to a personal access token with the scopes
	// Code (read & write) and Work items (read & write). It stays in the daemon.
	Token string `yaml:"token"`
}

// AzureToken returns the Azure DevOps token (error: not configured or not readable).
func (c *Config) AzureToken() (string, error) {
	if c.SCM.Azure.Token == "" {
		return "", errors.New("not configured")
	}
	return Resolve(c.SCM.Azure.Token)
}

// MCPServer is a remote MCP server for agents.
type MCPServer struct {
	// URL is the server's endpoint (https), e.g. https://api.githubcopilot.com/mcp/.
	URL string `yaml:"url"`
	// Token is a reference (env:VAR or file:PATH) to the token that is sent as
	// "Authorization: Bearer". In the sandbox the egress proxy inserts it.
	Token string `yaml:"token"`
	// Headers are fixed, non-secret request headers sent with every request to the server,
	// e.g. X-MCP-Readonly: "true". In the sandbox the egress proxy sets them and overwrites
	// what the client sends. Secrets belong in Token.
	Headers map[string]string `yaml:"headers"`
}

// Model is the target of a model alias.
type Model struct {
	// Provider is the provider (anthropic, openai).
	Provider string `yaml:"provider" json:"provider"`
	// ID is the model ID at the provider.
	ID string `yaml:"id" json:"id"`
}

// Price are prices in USD per million tokens.
type Price struct {
	Input      float64 `yaml:"input" json:"input"`
	Output     float64 `yaml:"output" json:"output"`
	CacheRead  float64 `yaml:"cache_read" json:"cache_read"`
	CacheWrite float64 `yaml:"cache_write" json:"cache_write"`
}

// KnownProviders are the providers ADE knows.
var KnownProviders = []string{"anthropic", "openai"}

// DefaultApprovalTimeout is the waiting time for an approval without approvals.timeout.
const DefaultApprovalTimeout = 10 * time.Minute

// Approvals configures approvals (doc/architecture.md#43-approvals).
type Approvals struct {
	// Timeout is the waiting time for a decision in the dashboard; after that the request
	// counts as denied.
	Timeout time.Duration `yaml:"timeout"`
}

// Roles of a daemon.
const (
	RoleAll  = "all"
	RoleNode = "node"
)

// Hub is the listener for nodes (TLS with the remote listener's certificate; nodes present
// client certificates from the hub's node CA).
type Hub struct {
	// Listen is the address, e.g. 0.0.0.0:7444.
	Listen string `yaml:"listen"`
	// PublicURL is how nodes reach it (default: https://<remote public host>:<port of listen>).
	PublicURL string `yaml:"public_url"`
}

// Node configures this machine as a node.
type Node struct {
	// Labels are matched by placement (e.g. gpu, big).
	Labels []string `yaml:"labels"`
	// MaxSessions limits the agent sessions running here at the same time (0: no limit).
	MaxSessions int `yaml:"max_sessions"`
}

// IsNode reports whether this daemon runs as a node.
func (c *Config) IsNode() bool { return c.Role == RoleNode }

// HubURL returns the URL nodes use for the hub listener.
func (c *Config) HubURL() string {
	if c.Hub == nil {
		return ""
	}
	if c.Hub.PublicURL != "" {
		return strings.TrimSuffix(c.Hub.PublicURL, "/")
	}
	if c.Remote == nil {
		return ""
	}
	host, _ := c.Remote.PublicHost()
	_, port, _ := net.SplitHostPort(c.Hub.Listen)
	return "https://" + net.JoinHostPort(host, port)
}

// Auth configures login methods besides passkeys.
type Auth struct {
	// OIDC enables "Sign in with …" through an OpenID Connect provider (nil: off).
	OIDC *OIDC `yaml:"oidc"`
}

// OIDC is an OpenID Connect provider for the remote listener (Entra ID, Google, Keycloak, …).
type OIDC struct {
	// Name is the provider's name on the login button (default: "single sign-on").
	Name string `yaml:"name"`
	// Issuer is the issuer URL (https), e.g. https://login.microsoftonline.com/<tenant>/v2.0.
	Issuer   string `yaml:"issuer"`
	ClientID string `yaml:"client_id"`
	// ClientSecret is a reference (env:VAR or file:PATH); empty for public clients (PKCE only).
	ClientSecret string `yaml:"client_secret"`
	// AllowedDomains restricts logins to verified e-mail addresses of these domains.
	AllowedDomains []string `yaml:"allowed_domains"`
	// AllowedGroups restricts logins to members of one of these groups (claim GroupsClaim).
	AllowedGroups []string `yaml:"allowed_groups"`
	// GroupsClaim is the ID token claim with the groups (default "groups").
	GroupsClaim string `yaml:"groups_claim"`
	// AutoCreate is the role of users created at their first login (admin is not allowed;
	// empty: only users an admin created with their e-mail address can log in).
	AutoCreate string `yaml:"auto_create"`
}

// ButtonName returns the name for the login button.
func (o *OIDC) ButtonName() string {
	if o.Name != "" {
		return o.Name
	}
	return "single sign-on"
}

// Claim returns the groups claim.
func (o *OIDC) Claim() string {
	if o.GroupsClaim != "" {
		return o.GroupsClaim
	}
	return "groups"
}

func (o *OIDC) validate(remote bool) error {
	if !remote {
		return errors.New("auth.oidc needs the remote listener (remote)")
	}
	u, err := url.Parse(o.Issuer)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("auth.oidc.issuer %q: https URL required", o.Issuer)
	}
	if o.ClientID == "" {
		return errors.New("auth.oidc.client_id missing")
	}
	if s := o.ClientSecret; s != "" && !strings.HasPrefix(s, "env:") && !strings.HasPrefix(s, "file:") {
		return errors.New("auth.oidc.client_secret: reference (env:VAR or file:PATH) required, never the secret itself")
	}
	switch o.AutoCreate {
	case "", "member", "viewer":
	default:
		return fmt.Errorf("auth.oidc.auto_create %q: member, viewer or empty (admins are made by an admin)", o.AutoCreate)
	}
	for _, d := range o.AllowedDomains {
		if d == "" || strings.ContainsAny(d, "@/ ") {
			return fmt.Errorf("auth.oidc.allowed_domains: %q is not a domain", d)
		}
	}
	if len(o.Name) > 40 {
		return errors.New("auth.oidc.name: at most 40 characters")
	}
	return nil
}

// DefaultAuditRetention is how long the audit log keeps entries.
const DefaultAuditRetention = 365 * 24 * time.Hour

// Audit configures the audit log.
type Audit struct {
	// Retention is how long entries are kept (at least a day).
	Retention time.Duration `yaml:"retention"`
}

// Sandbox configures the Docker sandbox (doc/sandbox.md).
type Sandbox struct {
	// Image is the default image (empty: ghcr.io/davidw475/ade-agent-base matching the ADE
	// version). Projects can name their own in .ade/sandbox.yaml.
	Image string `yaml:"image"`
	// Docker is the docker binary (empty: docker in PATH), also podman (ADE detects the
	// runtime itself, doc/sandbox.md#6-container-runtimes).
	Docker string `yaml:"docker"`
}

// DefaultIDEIdleTimeout is the time without an open IDE tab after which ADE stops an IDE.
const DefaultIDEIdleTimeout = 15 * time.Minute

// IDE configures the browser IDE.
type IDE struct {
	// Binary is the path to an own openvscode-server. Empty means: ADE downloads the pinned
	// version on demand and verifies its checksum.
	Binary string `yaml:"binary"`
	// IdleTimeout is the time without a connection after which an IDE is stopped.
	IdleTimeout time.Duration `yaml:"idle_timeout"`
}

// Provider describes the access to a model provider.
type Provider struct {
	// APIKey is a reference like "env:ANTHROPIC_API_KEY", never the plain-text key itself.
	APIKey string `yaml:"api_key"`
	// OAuthToken is a reference to a subscription token from `claude setup-token`
	// (anthropic only, not together with APIKey).
	OAuthToken string `yaml:"oauth_token"`
}

// Configured reports whether an API key or an OAuth token is configured.
func (p Provider) Configured() bool { return p.APIKey != "" || p.OAuthToken != "" }

// ResolveAPIKey resolves the API key reference (see Resolve).
func (p Provider) ResolveAPIKey() (string, error) { return Resolve(p.APIKey) }

// ResolveSecret resolves the configured credential: the OAuth token if set (oauth is true),
// otherwise the API key.
func (p Provider) ResolveSecret() (secret string, oauth bool, err error) {
	if p.OAuthToken != "" {
		v, err := Resolve(p.OAuthToken)
		return v, true, err
	}
	v, err := Resolve(p.APIKey)
	return v, false, err
}

// secretFileMaxSize limits files referenced with "file:".
const secretFileMaxSize = 64 << 10

// Resolve resolves a configuration value. Values of the form "env:VAR" are replaced by the
// contents of the environment variable VAR, values of the form "file:PATH" by the contents of
// the file (without leading and trailing whitespace; "~/" is the home directory). The file must
// only be accessible to its owner (e.g. mode 0600). An empty or missing variable or file is an
// error. Other values are returned unchanged.
func Resolve(v string) (string, error) {
	if path, ok := strings.CutPrefix(v, "file:"); ok {
		return resolveFile(path)
	}
	name, ok := strings.CutPrefix(v, "env:")
	if !ok {
		return v, nil
	}
	if name == "" {
		return "", errors.New(`reference "env:" without a variable name`)
	}
	val := os.Getenv(name)
	if val == "" {
		return "", fmt.Errorf("environment variable %s is not set", name)
	}
	return val, nil
}

func resolveFile(path string) (string, error) {
	if path == "" {
		return "", errors.New(`reference "file:" without a path`)
	}
	path, err := expandHome(path)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("file:%s: absolute path or ~/ required", path)
	}
	f, err := os.Open(path) //nolint:gosec // G304: path from the user's own configuration
	if err != nil {
		return "", fmt.Errorf("read secret: %w", err)
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("read secret: %w", err)
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("secret %s is not a regular file", path)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("secret %s is accessible to others (mode %o); run: chmod 600 %s", path, st.Mode().Perm(), path)
	}
	data, err := io.ReadAll(io.LimitReader(f, secretFileMaxSize+1))
	if err != nil {
		return "", fmt.Errorf("read secret: %w", err)
	}
	if len(data) > secretFileMaxSize {
		return "", fmt.Errorf("secret %s is larger than %d KiB", path, secretFileMaxSize>>10)
	}
	val := strings.TrimSpace(string(data))
	if val == "" {
		return "", fmt.Errorf("secret %s is empty", path)
	}
	return val, nil
}

// Defaults are default settings for new agent sessions.
type Defaults struct {
	Adapter string `yaml:"adapter"`
	Sandbox bool   `yaml:"sandbox"`
}

// DefaultPath returns the default path of the configuration file
// ($ADE_CONFIG, otherwise $XDG_CONFIG_HOME/ade/config.yaml or ~/.config/ade/config.yaml).
func DefaultPath() (string, error) {
	if p := os.Getenv("ADE_CONFIG"); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("determine config directory: %w", err)
	}
	return filepath.Join(dir, "ade", "config.yaml"), nil
}

// Default returns the configuration that applies without config.yaml.
func Default() (*Config, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("determine home directory: %w", err)
	}
	dataHome := os.Getenv("XDG_DATA_HOME")
	if dataHome == "" {
		dataHome = filepath.Join(home, ".local", "share")
	}
	return &Config{
		Listen:        DefaultListen,
		DataDir:       filepath.Join(dataHome, "ade"),
		WorkspacesDir: filepath.Join(home, ".ade", "workspaces"),
		Providers:     map[string]Provider{},
		Defaults:      Defaults{Adapter: "claude", Sandbox: true},
		IDE:           IDE{IdleTimeout: DefaultIDEIdleTimeout},
		Approvals:     Approvals{Timeout: DefaultApprovalTimeout},
		Audit:         Audit{Retention: DefaultAuditRetention},
		Models:        map[string]Model{},
		Pricing:       map[string]Price{},
		MCP:           map[string]MCPServer{},
	}, nil
}

// Load reads the configuration from path. If the file is missing, the defaults apply.
// Given values override the defaults; unknown keys are an error.
func Load(path string) (*Config, error) {
	cfg, err := Default()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return cfg, cfg.validate()
	case err != nil:
		return nil, fmt.Errorf("read configuration: %w", err)
	}

	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("configuration %s: %w", path, err)
	}
	if cfg.Providers == nil {
		cfg.Providers = map[string]Provider{}
	}
	if cfg.Models == nil {
		cfg.Models = map[string]Model{}
	}
	if cfg.Pricing == nil {
		cfg.Pricing = map[string]Price{}
	}
	if cfg.MCP == nil {
		cfg.MCP = map[string]MCPServer{}
	}
	for _, p := range []*string{&cfg.DataDir, &cfg.WorkspacesDir, &cfg.IDE.Binary, &cfg.Sandbox.Docker} {
		if *p, err = expandHome(*p); err != nil {
			return nil, err
		}
	}
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("configuration %s: %w", path, err)
	}
	return cfg, nil
}

// DBPath is the path of the SQLite database.
func (c *Config) DBPath() string { return filepath.Join(c.DataDir, "ade.db") }

// LockPath is the path of the lock file that prevents a second daemon on the same data
// directory. It contains the PID of the running daemon.
func (c *Config) LockPath() string { return filepath.Join(c.DataDir, "daemon.lock") }

// SecretPath is the path of the daemon secret the CLI uses to authenticate with the daemon.
func (c *Config) SecretPath() string { return filepath.Join(c.DataDir, "daemon.secret") }

// IDEDir contains the downloaded IDE, its extensions and the data per workspace.
func (c *Config) IDEDir() string { return filepath.Join(c.DataDir, "ide") }

// LogPath is the path of the daemon log when the daemon was started via `ade start`.
func (c *Config) LogPath() string { return filepath.Join(c.DataDir, "daemon.log") }

// Port returns the port from Listen.
func (c *Config) Port() string {
	_, port, _ := net.SplitHostPort(c.Listen)
	return port
}

// BaseURL is the URL at which the dashboard is reachable in the browser.
// Under WSL, Windows forwards `localhost` to WSL.
func (c *Config) BaseURL() string { return "http://localhost:" + c.Port() }

func (c *Config) validate() error {
	host, port, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return fmt.Errorf("listen %q: %w", c.Listen, err)
	}
	if port == "" || port == "0" {
		return fmt.Errorf("listen %q: fixed port required", c.Listen)
	}
	if host != "localhost" {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return fmt.Errorf("listen %q: only loopback addresses are allowed (e.g. 127.0.0.1)", c.Listen)
		}
	}
	if c.DataDir == "" || !filepath.IsAbs(c.DataDir) {
		return fmt.Errorf("data_dir %q: absolute path required", c.DataDir)
	}
	if c.WorkspacesDir == "" || !filepath.IsAbs(c.WorkspacesDir) {
		return fmt.Errorf("workspaces_dir %q: absolute path required", c.WorkspacesDir)
	}
	if c.IDE.Binary != "" && !filepath.IsAbs(c.IDE.Binary) {
		return fmt.Errorf("ide.binary %q: absolute path required", c.IDE.Binary)
	}
	if strings.HasPrefix(c.Sandbox.Image, "-") || strings.ContainsAny(c.Sandbox.Image, " \t\n") {
		return fmt.Errorf("sandbox.image %q: invalid image name", c.Sandbox.Image)
	}
	if c.Audit.Retention < 24*time.Hour {
		return fmt.Errorf("audit.retention %s: at least 24h", c.Audit.Retention)
	}
	if c.IDE.IdleTimeout < time.Minute {
		return fmt.Errorf("ide.idle_timeout %s: at least 1m", c.IDE.IdleTimeout)
	}
	if t := c.Approvals.Timeout; t < 10*time.Second || t > 2*time.Hour {
		return fmt.Errorf("approvals.timeout %s: between 10s and 2h", t)
	}
	for name, m := range c.Models {
		if !validName(name) {
			return fmt.Errorf("models: invalid alias %q (letters, digits, . _ -)", name)
		}
		if !slices.Contains(KnownProviders, m.Provider) {
			return fmt.Errorf("models.%s.provider %q: unknown (allowed: %s)", name, m.Provider, strings.Join(KnownProviders, ", "))
		}
		if !validName(m.ID) {
			return fmt.Errorf("models.%s.id %q: invalid model ID", name, m.ID)
		}
	}
	for name, p := range c.Providers {
		if p.OAuthToken == "" {
			continue
		}
		if name != "anthropic" {
			return fmt.Errorf("providers.%s.oauth_token: only supported for anthropic", name)
		}
		if p.APIKey != "" {
			return fmt.Errorf("providers.%s: set either api_key or oauth_token, not both", name)
		}
	}
	for name, m := range c.MCP {
		if !validMCPName(name) {
			return fmt.Errorf("mcp: invalid name %q (lowercase letters, digits, _ -)", name)
		}
		u, err := url.Parse(m.URL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return fmt.Errorf("mcp.%s.url %q: https URL without credentials required", name, m.URL)
		}
		if m.Token != "" && !strings.HasPrefix(m.Token, "env:") && !strings.HasPrefix(m.Token, "file:") {
			return fmt.Errorf("mcp.%s.token: reference (env:VAR or file:PATH) required, never the token itself", name)
		}
		if err := mcpheader.Validate(m.Headers); err != nil {
			return fmt.Errorf("mcp.%s.headers: %w", name, err)
		}
	}
	if c.Remote != nil {
		if err := c.Remote.validate(); err != nil {
			return err
		}
		if c.Remote.Listen == c.Listen {
			return errors.New("remote.listen must differ from listen")
		}
	}
	switch c.Role {
	case "", RoleAll, RoleNode:
	default:
		return fmt.Errorf("role %q: all or node", c.Role)
	}
	if c.Hub != nil {
		if c.Remote == nil {
			return errors.New("hub needs the remote listener (remote): nodes use its TLS certificate")
		}
		if _, _, err := net.SplitHostPort(c.Hub.Listen); err != nil {
			return fmt.Errorf("hub.listen %q: host:port expected", c.Hub.Listen)
		}
		if c.Hub.Listen == c.Remote.Listen || c.Hub.Listen == c.Listen {
			return errors.New("hub.listen must differ from listen and remote.listen")
		}
		if u := c.Hub.PublicURL; u != "" && !strings.HasPrefix(u, "https://") {
			return fmt.Errorf("hub.public_url %q: https URL expected", u)
		}
		if c.IsNode() {
			return errors.New("a node can't be a hub (remove hub or role: node)")
		}
	}
	if c.Node.MaxSessions < 0 {
		return errors.New("node.max_sessions: not negative")
	}
	for _, l := range c.Node.Labels {
		if l == "" || len(l) > 63 || strings.ContainsAny(l, " ,") {
			return fmt.Errorf("node.labels: %q is not a label", l)
		}
	}
	if c.Auth.OIDC != nil {
		if err := c.Auth.OIDC.validate(c.Remote != nil); err != nil {
			return err
		}
	}
	if t := c.SCM.Azure.Token; t != "" && !strings.HasPrefix(t, "env:") && !strings.HasPrefix(t, "file:") {
		return errors.New("scm.azure.token: reference (env:VAR or file:PATH) required, never the token itself")
	}
	for id, p := range c.Pricing {
		if !validName(id) {
			return fmt.Errorf("pricing: invalid model ID %q", id)
		}
		if p.Input < 0 || p.Output < 0 || p.CacheRead < 0 || p.CacheWrite < 0 {
			return fmt.Errorf("pricing.%s: prices must not be negative", id)
		}
	}
	return nil
}

// validMCPName checks MCP server names: lowercase letters, digits, _ and - (they become part of
// tool names like mcp__<name>__<tool>).
func validMCPName(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' && r != '-' {
			return false
		}
	}
	return true
}

// validName checks aliases and model IDs: not empty, no leading "-", only letters,
// digits and . _ - : / @ (e.g. "claude-opus-5-5", "gpt-5.3-codex", "openai/gpt-5").
func validName(s string) bool {
	if s == "" || len(s) > 200 || s[0] == '-' {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune("._-:/@[]", r):
		default:
			return false
		}
	}
	return true
}

func expandHome(p string) (string, error) {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("determine home directory: %w", err)
	}
	return filepath.Join(home, strings.TrimPrefix(p, "~")), nil
}
