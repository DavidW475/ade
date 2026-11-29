package daemon

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DavidW475/ade/internal/agent"
	"github.com/DavidW475/ade/internal/config"
	"github.com/DavidW475/ade/internal/sandbox"
)

func oauthConfig(t *testing.T) *config.Config {
	t.Helper()
	token := filepath.Join(t.TempDir(), "claude-oauth-token")
	if err := os.WriteFile(token, []byte("sk-ant-oat01-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &config.Config{Providers: map[string]config.Provider{"anthropic": {OAuthToken: "file:" + token}}}
}

// hostCreds resolves only the host's credentials (no credential store).
func hostCreds(cfg *config.Config, log *slog.Logger) *providerCreds {
	return &providerCreds{cfg: cfg, log: log}
}

func TestOAuthTokenLocal(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	env := hostCreds(oauthConfig(t), log).adapterEnv()("claude", agent.Scope{})
	if !slices.Equal(env, []string{"CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-secret"}) {
		t.Fatalf("claude env = %q", env)
	}
	if env := hostCreds(oauthConfig(t), log).adapterEnv()("codex", agent.Scope{}); env != nil {
		t.Fatalf("codex env = %q", env)
	}
}

func TestOAuthTokenSandbox(t *testing.T) {
	cfg := oauthConfig(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	pc := hostCreds(cfg, log)
	env := pc.sandboxAdapterEnv()("claude", agent.Scope{})
	want := []string{
		"ANTHROPIC_BASE_URL=" + sandbox.ProviderBaseURL("anthropic"),
		"CLAUDE_CODE_OAUTH_TOKEN=" + KeyPlaceholder,
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
	}
	if !slices.Equal(env, want) {
		t.Fatalf("sandbox env = %q, want %q", env, want)
	}
	// The real token never enters the container environment.
	for _, e := range env {
		if strings.Contains(e, "sk-ant-oat01-secret") || strings.HasPrefix(e, "ANTHROPIC_API_KEY=") {
			t.Fatalf("container env leaks credentials: %q", e)
		}
	}

	if s := pc.sandboxSecrets()(context.Background(), ""); s["anthropic"] != "sk-ant-oat01-secret" {
		t.Fatalf("proxy secrets = %v", s)
	}
	if _, ok := pc.providerAccess()("claude", true, agent.Scope{}); !ok {
		t.Fatal("providerAccess: proxy does not count usage for an OAuth token")
	}
}

func TestAPIKeySandboxUnchanged(t *testing.T) {
	t.Setenv("ADE_TEST_ANTHROPIC", "sk-ant-api03-x")
	cfg := &config.Config{Providers: map[string]config.Provider{"anthropic": {APIKey: "env:ADE_TEST_ANTHROPIC"}}}
	env := hostCreds(cfg, slog.New(slog.DiscardHandler)).sandboxAdapterEnv()("claude", agent.Scope{})
	if !slices.Contains(env, "ANTHROPIC_API_KEY="+KeyPlaceholder) || slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(e, "CLAUDE_CODE_OAUTH_TOKEN=") }) {
		t.Fatalf("sandbox env = %q", env)
	}
}

func TestAgentMCP(t *testing.T) {
	dir := t.TempDir()
	token := filepath.Join(dir, "gh")
	if err := os.WriteFile(token, []byte("ghp-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{MCP: map[string]config.MCPServer{
		"github":  {URL: "https://api.githubcopilot.com/mcp/", Token: "file:" + token, Headers: map[string]string{"X-MCP-Readonly": "true"}},
		"public":  {URL: "https://example.com/mcp"},
		"missing": {URL: "https://example.org/mcp", Token: "file:" + filepath.Join(dir, "nope")},
	}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	servers, env := agentMCP(cfg, log)(false)
	if len(servers) != 2 || servers[0].Name != "github" || servers[0].TokenEnv != "ADE_MCP_TOKEN_GITHUB" || servers[1].Name != "public" || servers[1].TokenEnv != "" {
		t.Fatalf("local servers = %+v", servers)
	}
	if servers[0].Headers["X-MCP-Readonly"] != "true" || len(servers[1].Headers) != 0 {
		t.Fatalf("local headers = %+v", servers)
	}
	if !slices.Equal(env, []string{"ADE_MCP_TOKEN_GITHUB=ghp-secret"}) {
		t.Fatalf("local env = %q", env)
	}

	servers, env = agentMCP(cfg, log)(true)
	if len(servers) != 2 || servers[0].URL != "http://proxy:8080/m/github" || servers[0].TokenEnv != "" || env != nil {
		t.Fatalf("sandbox servers = %+v, env = %q", servers, env)
	}
	if servers[0].Headers["X-MCP-Readonly"] != "true" {
		t.Fatalf("sandbox headers = %+v", servers[0].Headers)
	}
	px := proxyMCP(cfg, log)()
	if px["github"].Headers["X-MCP-Readonly"] != "true" || len(px["public"].Headers) != 0 {
		t.Fatalf("proxy headers = %+v", px)
	}
	if px["github"].Token != "ghp-secret" || px["public"].URL != "https://example.com/mcp" || len(px) != 2 {
		t.Fatalf("proxy MCP = %+v", px)
	}
}
