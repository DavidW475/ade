package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func setHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	return home
}

func TestLoadMissingFileUsesDefaults(t *testing.T) {
	home := setHome(t)

	cfg, err := Load(filepath.Join(home, "does-not-exist.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != DefaultListen {
		t.Errorf("Listen = %q, want %q", cfg.Listen, DefaultListen)
	}
	if want := filepath.Join(home, ".local", "share", "ade"); cfg.DataDir != want {
		t.Errorf("DataDir = %q, want %q", cfg.DataDir, want)
	}
	if want := filepath.Join(home, ".ade", "workspaces"); cfg.WorkspacesDir != want {
		t.Errorf("WorkspacesDir = %q, want %q", cfg.WorkspacesDir, want)
	}
	if cfg.IDE.IdleTimeout != DefaultIDEIdleTimeout || cfg.IDE.Binary != "" {
		t.Errorf("IDE = %#v", cfg.IDE)
	}
	if cfg.BaseURL() != "http://localhost:7000" {
		t.Errorf("BaseURL = %q", cfg.BaseURL())
	}
}

func TestLoadOverridesDefaults(t *testing.T) {
	home := setHome(t)
	path := filepath.Join(home, "config.yaml")
	writeFile(t, path, `
listen: 127.0.0.1:7100
data_dir: ~/ade-data
providers:
  anthropic:
    api_key: env:ANTHROPIC_API_KEY
defaults:
  adapter: pty
  sandbox: false
ide:
  binary: ~/bin/openvscode-server
  idle_timeout: 1h
`)

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "127.0.0.1:7100" || cfg.Port() != "7100" {
		t.Errorf("Listen = %q", cfg.Listen)
	}
	if want := filepath.Join(home, "ade-data"); cfg.DataDir != want {
		t.Errorf("DataDir = %q, want %q", cfg.DataDir, want)
	}
	if want := filepath.Join(home, ".ade", "workspaces"); cfg.WorkspacesDir != want {
		t.Errorf("WorkspacesDir = %q, want default %q", cfg.WorkspacesDir, want)
	}
	if cfg.Providers["anthropic"].APIKey != "env:ANTHROPIC_API_KEY" {
		t.Errorf("Providers = %#v", cfg.Providers)
	}
	if cfg.Defaults.Adapter != "pty" || cfg.Defaults.Sandbox {
		t.Errorf("Defaults = %#v", cfg.Defaults)
	}
	if cfg.IDE.Binary != filepath.Join(home, "bin", "openvscode-server") || cfg.IDE.IdleTimeout != time.Hour {
		t.Errorf("IDE = %#v", cfg.IDE)
	}
}

func TestLoadEmptyFile(t *testing.T) {
	home := setHome(t)
	path := filepath.Join(home, "config.yaml")
	writeFile(t, path, "")

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != DefaultListen {
		t.Errorf("Listen = %q", cfg.Listen)
	}
}

const oidcRemote = "remote: { listen: 0.0.0.0:7443, public_url: https://ade.example.lan, tls: { self_signed: true } }\n"

func TestLoadOIDC(t *testing.T) {
	home := setHome(t)
	path := filepath.Join(home, "config.yaml")
	writeFile(t, path, oidcRemote+"auth:\n  oidc: { issuer: https://id.example.com, client_id: ade, client_secret: env:OIDC_SECRET, auto_create: member }\n")
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if o := c.Auth.OIDC; o == nil || o.ButtonName() != "single sign-on" || o.Claim() != "groups" || o.AutoCreate != "member" {
		t.Errorf("oidc = %+v", c.Auth.OIDC)
	}
}

func TestLoadHubAndNode(t *testing.T) {
	home := setHome(t)
	path := filepath.Join(home, "config.yaml")
	writeFile(t, path, oidcRemote+"hub: { listen: 0.0.0.0:7444 }\n")
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.HubURL() != "https://ade.example.lan:7444" || c.IsNode() {
		t.Errorf("hub url %q, node %v", c.HubURL(), c.IsNode())
	}
	writeFile(t, path, "role: node\nnode: { labels: [gpu], max_sessions: 4 }\n")
	if c, err = Load(path); err != nil || !c.IsNode() || c.Node.MaxSessions != 4 || c.HubURL() != "" {
		t.Errorf("node config %+v, %v", c, err)
	}
}

func TestLoadRejectsInvalid(t *testing.T) {
	cases := map[string]string{
		"not-loopback":       "listen: 0.0.0.0:7000\n",
		"foreign-ip":         "listen: 192.168.1.5:7000\n",
		"without-port":       "listen: 127.0.0.1\n",
		"port-zero":          "listen: 127.0.0.1:0\n",
		"unknown-key":        "lissten: 127.0.0.1:7000\n",
		"relative-data-dir":  "data_dir: data\n",
		"relative-ide":       "ide:\n  binary: bin/ovs\n",
		"ide-idle-too-short": "ide:\n  idle_timeout: 10s\n",
		"ide-idle-broken":    "ide:\n  idle_timeout: soon\n",
		"model-provider":     "models:\n  x: { provider: mistral, id: m }\n",
		"model-without-id":   "models:\n  x: { provider: openai }\n",
		"model-id-option":    "models:\n  x: { provider: openai, id: --help }\n",
		"alias-space":        "models:\n  \"a b\": { provider: openai, id: m }\n",
		"price-negative":     "pricing:\n  gpt-5: { input: -1 }\n",
		"oauth-openai":       "providers:\n  openai: { oauth_token: env:X }\n",
		"oauth-and-key":      "providers:\n  anthropic: { api_key: env:A, oauth_token: env:B }\n",
		"mcp-http":           "mcp:\n  github: { url: http://api.githubcopilot.com/mcp/ }\n",
		"mcp-name":           "mcp:\n  GitHub: { url: https://api.githubcopilot.com/mcp/ }\n",
		"mcp-userinfo":       "mcp:\n  gh: { url: https://u:p@example.com/mcp }\n",
		"mcp-header-auth":    "mcp:\n  gh: { url: https://example.com/mcp, headers: { Authorization: x } }\n",
		"mcp-header-space":   "mcp:\n  gh: { url: https://example.com/mcp, headers: { \"X A\": x } }\n",
		"scm-azure-literal":  "scm:\n  azure: { token: abc123 }\n",
		"remote-no-tls":      "remote: { listen: 0.0.0.0:7443, public_url: https://ade.example.lan:7443 }\n",
		"remote-http":        "remote: { listen: 0.0.0.0:7443, public_url: http://ade.example.lan:7443, tls: { self_signed: true } }\n",
		"remote-localhost":   "remote: { listen: 0.0.0.0:7443, public_url: https://localhost:7443, tls: { self_signed: true } }\n",
		"remote-ip":          "remote: { listen: 0.0.0.0:7443, public_url: https://192.0.2.1:7443, tls: { self_signed: true } }\n",
		"remote-path":        "remote: { listen: 0.0.0.0:7443, public_url: https://ade.example.lan/x, tls: { self_signed: true } }\n",
		"remote-both-tls":    "remote: { listen: 0.0.0.0:7443, public_url: https://ade.example.lan, tls: { self_signed: true, cert_file: /a, key_file: /b } }\n",
		"remote-same-listen": "listen: 127.0.0.1:7000\nremote: { listen: 127.0.0.1:7000, public_url: https://ade.example.lan, tls: { self_signed: true } }\n",
		"mcp-header-newline": "mcp:\n  gh: { url: https://example.com/mcp, headers: { X-A: \"a\\nb\" } }\n",
		"mcp-header-many":    "mcp:\n  gh:\n    url: https://example.com/mcp\n    headers:\n" + strings.Repeat("      X-H: x\n", 0) + manyHeaders(21),
		"mcp-plain-token":    "mcp:\n  gh: { url: https://example.com/mcp, token: ghp_abc }\n",
		"role-unknown":       "role: hub\n",
		"hub-no-remote":      "hub: { listen: 0.0.0.0:7444 }\n",
		"hub-same-port":      oidcRemote + "hub: { listen: 0.0.0.0:7443 }\n",
		"hub-on-node":        oidcRemote + "role: node\nhub: { listen: 0.0.0.0:7444 }\n",
		"hub-http-url":       oidcRemote + "hub: { listen: 0.0.0.0:7444, public_url: http://x }\n",
		"node-label":         "node: { labels: [\"a b\"] }\n",
		"node-sessions":      "node: { max_sessions: -1 }\n",
		"oidc-no-remote":     "auth:\n  oidc: { issuer: https://id.example.com, client_id: ade }\n",
		"oidc-http":          oidcRemote + "auth:\n  oidc: { issuer: http://id.example.com, client_id: ade }\n",
		"oidc-no-client":     oidcRemote + "auth:\n  oidc: { issuer: https://id.example.com }\n",
		"oidc-plain-secret":  oidcRemote + "auth:\n  oidc: { issuer: https://id.example.com, client_id: ade, client_secret: s3cret }\n",
		"oidc-auto-admin":    oidcRemote + "auth:\n  oidc: { issuer: https://id.example.com, client_id: ade, auto_create: admin }\n",
		"oidc-bad-domain":    oidcRemote + "auth:\n  oidc: { issuer: https://id.example.com, client_id: ade, allowed_domains: [\"@x.com\"] }\n",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			home := setHome(t)
			path := filepath.Join(home, "config.yaml")
			writeFile(t, path, content)
			if _, err := Load(path); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestLoadModelsAndPricing(t *testing.T) {
	home := setHome(t)
	path := filepath.Join(home, "config.yaml")
	writeFile(t, path, "models:\n  opus: { provider: anthropic, id: claude-opus-5-5 }\npricing:\n  my-model: { input: 1, output: 2 }\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Models["opus"].ID != "claude-opus-5-5" || cfg.Pricing["my-model"].Output != 2 {
		t.Errorf("Models %+v, Pricing %+v", cfg.Models, cfg.Pricing)
	}
}

func TestLoadAcceptsLoopbackVariants(t *testing.T) {
	for _, listen := range []string{"localhost:7000", "[::1]:7000", "127.0.0.2:7000"} {
		home := setHome(t)
		path := filepath.Join(home, "config.yaml")
		writeFile(t, path, "listen: \""+listen+"\"\n")
		if _, err := Load(path); err != nil {
			t.Errorf("%s: %v", listen, err)
		}
	}
}

func TestDefaultPathEnv(t *testing.T) {
	t.Setenv("ADE_CONFIG", "/tmp/x.yaml")
	p, err := DefaultPath()
	if err != nil || p != "/tmp/x.yaml" {
		t.Fatalf("DefaultPath = %q, %v", p, err)
	}
	t.Setenv("ADE_CONFIG", "")
	t.Setenv("XDG_CONFIG_HOME", "/cfg")
	p, err = DefaultPath()
	if err != nil || !strings.HasSuffix(p, "/cfg/ade/config.yaml") {
		t.Fatalf("DefaultPath = %q, %v", p, err)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestResolve(t *testing.T) {
	t.Setenv("ADE_TEST_KEY", "sk-123")
	t.Setenv("ADE_TEST_EMPTY", "")

	if v, err := Resolve("env:ADE_TEST_KEY"); err != nil || v != "sk-123" {
		t.Errorf("env: = %q, %v", v, err)
	}
	if v, err := Resolve("klartext"); err != nil || v != "klartext" {
		t.Errorf("Klartext = %q, %v", v, err)
	}
	for _, ref := range []string{"env:ADE_TEST_EMPTY", "env:ADE_TEST_DOES_NOT_EXIST", "env:"} {
		if _, err := Resolve(ref); err == nil {
			t.Errorf("%s: expected an error", ref)
		}
	}
	p := Provider{APIKey: "env:ADE_TEST_KEY"}
	if v, err := p.ResolveAPIKey(); err != nil || v != "sk-123" {
		t.Errorf("ResolveAPIKey = %q, %v", v, err)
	}
}

func TestExampleConfigLoads(t *testing.T) {
	setHome(t)
	if _, err := Load(filepath.Join("..", "..", "examples", "config.yaml")); err != nil {
		t.Fatalf("examples/config.yaml: %v", err)
	}
}

func TestResolveFile(t *testing.T) {
	home := setHome(t)
	secret := filepath.Join(home, "token")
	writeFile(t, secret, "  sk-ant-oat01-abc\n")
	if err := os.Chmod(secret, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"file:" + secret, "file:~/token"} {
		if v, err := Resolve(ref); err != nil || v != "sk-ant-oat01-abc" {
			t.Errorf("Resolve(%q) = %q, %v", ref, v, err)
		}
	}

	if err := os.Chmod(secret, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve("file:" + secret); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("group-readable file: err = %v", err)
	}

	empty := filepath.Join(home, "empty")
	writeFile(t, empty, " \n")
	if err := os.Chmod(empty, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"file:", "file:" + empty, "file:" + filepath.Join(home, "missing"), "file:relative/token", "file:" + home} {
		if _, err := Resolve(ref); err == nil {
			t.Errorf("Resolve(%q): expected an error", ref)
		}
	}
}

func TestProviderResolveSecret(t *testing.T) {
	t.Setenv("ADE_TEST_KEY", "sk-ant-api-1")
	t.Setenv("ADE_TEST_OAUTH", "sk-ant-oat01-2")
	if v, oauth, err := (Provider{APIKey: "env:ADE_TEST_KEY"}).ResolveSecret(); err != nil || oauth || v != "sk-ant-api-1" {
		t.Errorf("api_key: %q, %v, %v", v, oauth, err)
	}
	if v, oauth, err := (Provider{OAuthToken: "env:ADE_TEST_OAUTH"}).ResolveSecret(); err != nil || !oauth || v != "sk-ant-oat01-2" {
		t.Errorf("oauth_token: %q, %v, %v", v, oauth, err)
	}
	if (Provider{}).Configured() || !(Provider{OAuthToken: "env:X"}).Configured() {
		t.Error("Configured")
	}
}

func TestLoadMCP(t *testing.T) {
	home := setHome(t)
	path := filepath.Join(home, "config.yaml")
	writeFile(t, path, "mcp:\n  github:\n    url: https://api.githubcopilot.com/mcp/\n    token: file:~/.config/ade/secrets/github-mcp-token\n    headers: { X-MCP-Readonly: \"true\", X-MCP-Toolsets: \"repos,issues\" }\n  docs: { url: https://example.com/mcp }\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if g := cfg.MCP["github"]; g.URL != "https://api.githubcopilot.com/mcp/" || g.Token != "file:~/.config/ade/secrets/github-mcp-token" || cfg.MCP["docs"].Token != "" || g.Headers["X-MCP-Readonly"] != "true" || g.Headers["X-MCP-Toolsets"] != "repos,issues" || len(cfg.MCP["docs"].Headers) != 0 {
		t.Fatalf("MCP = %#v", cfg.MCP)
	}
}

func manyHeaders(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "      X-H%d: v\n", i)
	}
	return b.String()
}

func TestAzureToken(t *testing.T) {
	var c Config
	if _, err := c.AzureToken(); err == nil {
		t.Error("without configuration: no error")
	}
	t.Setenv("ADE_TEST_AZURE_PAT", "pat")
	c.SCM.Azure.Token = "env:ADE_TEST_AZURE_PAT"
	if tok, err := c.AzureToken(); err != nil || tok != "pat" {
		t.Errorf("AzureToken = %q, %v", tok, err)
	}
}

func TestRemoteConfig(t *testing.T) {
	r := &Remote{Listen: "0.0.0.0:7443", PublicURL: "https://ADE.example.lan", TLS: TLS{SelfSigned: true}}
	if err := r.validate(); err != nil {
		t.Fatal(err)
	}
	if h, p := r.PublicHost(); h != "ade.example.lan" || p != "443" {
		t.Fatalf("PublicHost = %s %s", h, p)
	}
}
