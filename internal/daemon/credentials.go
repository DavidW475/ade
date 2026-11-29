package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/DavidW475/ade/internal/agent"
	"github.com/DavidW475/ade/internal/agent/adapter"
	"github.com/DavidW475/ade/internal/apperr"
	"github.com/DavidW475/ade/internal/config"
	"github.com/DavidW475/ade/internal/credential"
	"github.com/DavidW475/ade/internal/provider"
	"github.com/DavidW475/ade/internal/proxy"
	"github.com/DavidW475/ade/internal/sandbox"
	"github.com/DavidW475/ade/internal/scm"
	"github.com/DavidW475/ade/internal/store"
	"github.com/DavidW475/ade/internal/workspace"
)

// providerCreds resolves the provider credential of a session (M15, #142, ADR-038): the
// starting user's, else the project's, else the host's from config.yaml. Users only get the
// host's with remote.share_host_credentials.
type providerCreds struct {
	cfg *config.Config
	svc *credential.Service // nil: only the host's
	st  credStore
	log *slog.Logger
}

type credStore interface {
	FindUser(ctx context.Context, ref string) (*store.User, error)
	GetWorkspace(ctx context.Context, id string) (*store.Workspace, error)
	CredentialUser(ctx context.Context, workspaceID string) (string, error)
}

type resolvedCred struct {
	value  string
	oauth  bool   // subscription token (sent as Bearer)
	source string // user, project or host
}

const sourceHost = "host"

// get returns the credential for provider prov in scope sc.
func (p *providerCreds) get(ctx context.Context, sc agent.Scope, prov string) (resolvedCred, bool) {
	if p.svc != nil {
		userID := ""
		if sc.User != "" {
			if u, err := p.st.FindUser(ctx, sc.User); err == nil {
				userID = u.ID
			} else {
				p.log.Warn("user of a session not found, using project credentials only", "user", sc.User, "err", err)
			}
		}
		v, src, err := p.svc.Resolve(ctx, sc.ProjectID, userID, prov)
		if err != nil {
			p.log.Warn("stored credential cannot be read", "provider", prov, "user", sc.User, "project", sc.ProjectID, "err", err)
		} else if v != "" {
			return resolvedCred{value: v, oauth: proxy.IsOAuthToken(prov, v), source: src}, true
		}
	}
	if sc.User != "" && (p.cfg.Remote == nil || !p.cfg.Remote.ShareHostCredentials) {
		return resolvedCred{}, false
	}
	c, ok := p.cfg.Providers[prov]
	if !ok || !c.Configured() {
		return resolvedCred{}, false
	}
	v, oauth, err := c.ResolveSecret()
	if err != nil {
		p.log.Warn("credential cannot be resolved", "provider", prov, "err", err)
		return resolvedCred{}, false
	}
	return resolvedCred{value: v, oauth: oauth, source: sourceHost}, true
}

// sortedInjected returns the names of injectedProviders in a fixed order.
func sortedInjected() []string {
	names := slices.Collect(maps.Keys(injectedProviders))
	slices.Sort(names)
	return names
}

func credCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Second)
}

// adapterEnv passes API keys or OAuth tokens to the matching adapters. Without one the CLI uses
// its own login (ADR-010). Only applies to agents without a sandbox.
func (p *providerCreds) adapterEnv() func(string, agent.Scope) []string {
	keys := map[string]struct{ provider, env, oauthEnv string }{
		"claude": {"anthropic", "ANTHROPIC_API_KEY", OAuthTokenEnv},
		"codex":  {"openai", "CODEX_API_KEY", ""},
	}
	return func(name string, sc agent.Scope) []string {
		k, ok := keys[name]
		if !ok {
			return nil
		}
		ctx, cancel := credCtx()
		defer cancel()
		c, ok := p.get(ctx, sc, k.provider)
		if !ok {
			return nil
		}
		if c.oauth {
			if k.oauthEnv == "" {
				return nil
			}
			return []string{k.oauthEnv + "=" + c.value}
		}
		return []string{k.env + "=" + c.value}
	}
}

// sandboxAdapterEnv returns the environment for agents in the sandbox: for every provider with
// a credential the base URL points to the proxy, the credential is only a placeholder. Without
// one the CLI uses its own login through the allowlist (preset anthropic).
func (p *providerCreds) sandboxAdapterEnv() func(string, agent.Scope) []string {
	return func(_ string, sc agent.Scope) []string {
		ctx, cancel := credCtx()
		defer cancel()
		var env []string
		for _, name := range sortedInjected() {
			v := injectedProviders[name]
			c, ok := p.get(ctx, sc, name)
			if !ok {
				continue
			}
			keyEnv := v.key
			if c.oauth && name == "anthropic" {
				// Claude Code then authenticates like with a subscription (Bearer, oauth beta).
				keyEnv = OAuthTokenEnv
			}
			env = append(env, v.baseURL+"="+sandbox.ProviderBaseURL(name), keyEnv+"="+KeyPlaceholder)
			if name == "anthropic" {
				// Telemetry and the like would otherwise go to Anthropic directly with the placeholder.
				env = append(env, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
			}
		}
		return env
	}
}

// providerAccess determines for an adapter whether the proxy inserts the key in the sandbox
// (then it also measures the usage) and which base URL the CLI needs as an argument.
func (p *providerCreds) providerAccess() func(string, bool, agent.Scope) (*adapter.ProviderAccess, bool) {
	return func(name string, sandboxed bool, sc agent.Scope) (*adapter.ProviderAccess, bool) {
		prov := provider.ForAdapter(name)
		if !sandboxed || prov == "" {
			return nil, false
		}
		if _, ok := injectedProviders[prov]; !ok {
			return nil, false
		}
		ctx, cancel := credCtx()
		defer cancel()
		if _, ok := p.get(ctx, sc, prov); !ok {
			return nil, false
		}
		if name == "codex" {
			return &adapter.ProviderAccess{BaseURL: openAIBaseURL, KeyEnv: injectedProviders[prov].key}, true
		}
		return nil, true
	}
}

// sandboxSecrets returns the credentials for a workspace's proxy (secret injection): those of
// the user whose agent works in it (store.CredentialUser). workspace "" = the host's.
func (p *providerCreds) sandboxSecrets() func(context.Context, string) map[string]string {
	return func(ctx context.Context, workspace string) map[string]string {
		var sc agent.Scope
		if workspace != "" {
			w, err := p.st.GetWorkspace(ctx, workspace)
			if err != nil {
				p.log.Warn("credentials for an unknown workspace", "workspace", workspace, "err", err)
				return map[string]string{}
			}
			by, err := p.st.CredentialUser(ctx, workspace)
			if err != nil {
				p.log.Warn("user of a workspace cannot be determined, no credentials", "workspace", workspace, "err", err)
				return map[string]string{}
			}
			sc = agent.Scope{ProjectID: w.ProjectID, User: by}
		}
		out := map[string]string{}
		for name := range injectedProviders {
			c, ok := p.get(ctx, sc, name)
			if !ok {
				continue
			}
			if c.source == sourceHost && c.oauth && !proxy.IsOAuthToken(name, c.value) {
				p.log.Warn("oauth_token does not look like a token from `claude setup-token` (sk-ant-oat…), the proxy sends it as an API key", "provider", name)
			}
			out[name] = c.value
		}
		return out
	}
}

// scmAuth resolves the SCM token for deliveries (#142): the acting user's, else the project's.
// Without one the host's login applies for the owner, the daemon and triggers, for reads, and
// for users with remote.share_host_credentials; a user's push, pull request or merge fails
// instead, so it never happens under somebody else's name.
func (p *providerCreds) scmAuth() workspace.SCMAuth {
	return func(ctx context.Context, projectID, user string, kind scm.Kind, write bool) (string, error) {
		if p.svc != nil {
			userID := ""
			if user != "" {
				if u, err := p.st.FindUser(ctx, user); err == nil {
					userID = u.ID
				}
			}
			v, _, err := p.svc.Resolve(ctx, projectID, userID, scm.CredentialName(kind))
			if err != nil {
				return "", fmt.Errorf("read the %s token: %w", kind, err)
			}
			if v != "" {
				return v, nil
			}
		}
		if user == "" || !write || (p.cfg.Remote != nil && p.cfg.Remote.ShareHostCredentials) {
			return "", nil
		}
		return "", apperr.Invalid("no %s token for %s – set one on the Account page under Credentials, or ask a maintainer to set one for the project", scmLabel(kind), user)
	}
}

func scmLabel(k scm.Kind) string {
	if k == scm.Azure {
		return "Azure DevOps"
	}
	return "GitHub"
}
