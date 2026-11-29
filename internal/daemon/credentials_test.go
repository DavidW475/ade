package daemon

import (
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DavidW475/ade/internal/agent"
	"github.com/DavidW475/ade/internal/config"
	"github.com/DavidW475/ade/internal/credential"
	"github.com/DavidW475/ade/internal/scm"
	"github.com/DavidW475/ade/internal/store"
)

type credFixture struct {
	st  *store.Store
	svc *credential.Service
	pc  *providerCreds
}

func newCredFixture(t *testing.T, share bool) *credFixture {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "ade.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc, err := credential.Open(dir, st)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ADE_TEST_HOST_KEY", "sk-ant-api03-host")
	cfg := &config.Config{
		Providers: map[string]config.Provider{"anthropic": {APIKey: "env:ADE_TEST_HOST_KEY"}},
		Remote:    &config.Remote{ShareHostCredentials: share},
	}
	for _, u := range []*store.User{{ID: "ua", Name: "alice", Role: "member"}, {ID: "ub", Name: "bob", Role: "member"}, {ID: "uc", Name: "carol", Role: "member"}} {
		if err := st.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.CreateProject(ctx, &store.Project{ID: "p1", Name: "demo", RepoPath: "/r", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	_ = svc.Set(ctx, credential.User("ua"), "anthropic", "sk-ant-api03-alice", "alice")
	_ = svc.Set(ctx, credential.User("ub"), "anthropic", "sk-ant-oat01-bob", "bob")
	return &credFixture{st: st, svc: svc, pc: &providerCreds{cfg: cfg, svc: svc, st: st, log: slog.New(slog.DiscardHandler)}}
}

func TestProxyInjectsTheStartingUsersKey(t *testing.T) {
	ctx := context.Background()
	f := newCredFixture(t, false)
	secrets := f.pc.sandboxSecrets()
	for _, tc := range []struct{ ws, user, want string }{
		{"wa", "alice", "sk-ant-api03-alice"},
		{"wb", "bob", "sk-ant-oat01-bob"},
		{"wo", "", "sk-ant-api03-host"}, // the machine's owner: host credentials
		{"wc", "carol", ""},             // no own key, none shared
	} {
		if err := f.st.CreateWorkspace(ctx, &store.Workspace{ID: tc.ws, ProjectID: "p1", Path: "/ws/" + tc.ws, Branch: "ade/" + tc.ws, BaseBranch: "main", Status: store.WorkspaceReady}); err != nil {
			t.Fatal(err)
		}
		if err := f.st.CreateSession(ctx, &store.Session{ID: "s-" + tc.ws, WorkspaceID: tc.ws, Adapter: "claude", Status: store.SessionRunning, CreatedBy: tc.user}); err != nil {
			t.Fatal(err)
		}
		if got := secrets(ctx, tc.ws)["anthropic"]; got != tc.want {
			t.Errorf("workspace of %q: proxy key %q, want %q", tc.user, got, tc.want)
		}
	}
	// The container environment matches: Bob's subscription token → OAuth variable, Carol
	// gets no proxy base URL (her CLI would use its own login).
	env := f.pc.sandboxAdapterEnv()
	if e := env("claude", agent.Scope{ProjectID: "p1", User: "bob"}); !slices.Contains(e, OAuthTokenEnv+"="+KeyPlaceholder) {
		t.Errorf("bob's env = %q", e)
	}
	if e := env("claude", agent.Scope{ProjectID: "p1", User: "carol"}); len(e) != 0 {
		t.Errorf("carol's env = %q", e)
	}
	if _, metered := f.pc.providerAccess()("claude", true, agent.Scope{ProjectID: "p1", User: "carol"}); metered {
		t.Error("carol: usage metered without a credential")
	}
	for _, e := range env("claude", agent.Scope{ProjectID: "p1", User: "alice"}) {
		if strings.Contains(e, "alice") {
			t.Errorf("real key in the container env: %q", e)
		}
	}
}

func TestCredentialFallbackOrder(t *testing.T) {
	ctx := context.Background()
	f := newCredFixture(t, false)
	_ = f.svc.Set(ctx, credential.Project("p1"), "anthropic", "sk-ant-api03-project", "")
	local := f.pc.adapterEnv()
	for _, tc := range []struct {
		sc   agent.Scope
		want string
	}{
		{agent.Scope{ProjectID: "p1", User: "alice"}, "ANTHROPIC_API_KEY=sk-ant-api03-alice"},
		{agent.Scope{ProjectID: "p1", User: "bob"}, OAuthTokenEnv + "=sk-ant-oat01-bob"},
		{agent.Scope{ProjectID: "p1", User: "carol"}, "ANTHROPIC_API_KEY=sk-ant-api03-project"},
		{agent.Scope{ProjectID: "p1"}, "ANTHROPIC_API_KEY=sk-ant-api03-project"},
		{agent.Scope{ProjectID: "p2"}, "ANTHROPIC_API_KEY=sk-ant-api03-host"},
	} {
		if got := local("claude", tc.sc); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("%+v: %q, want %q", tc.sc, got, tc.want)
		}
	}
	if got := local("claude", agent.Scope{ProjectID: "p2", User: "carol"}); got != nil {
		t.Errorf("carol in p2 without share_host_credentials: %q", got)
	}
	shared := newCredFixture(t, true)
	if got := shared.pc.adapterEnv()("claude", agent.Scope{ProjectID: "p2", User: "carol"}); !slices.Equal(got, []string{"ANTHROPIC_API_KEY=sk-ant-api03-host"}) {
		t.Errorf("carol with share_host_credentials: %q", got)
	}
}

func TestSCMTokenOrder(t *testing.T) {
	ctx := context.Background()
	f := newCredFixture(t, false)
	_ = f.svc.Set(ctx, credential.User("ua"), "github", "ghp_alice", "alice")
	_ = f.svc.Set(ctx, credential.Project("p1"), "github", "ghp_project", "")
	_ = f.svc.Set(ctx, credential.User("ua"), "azure", "pat-alice", "alice")
	auth := f.pc.scmAuth()
	for _, tc := range []struct {
		project, user string
		kind          scm.Kind
		write         bool
		want, err     string
	}{
		{"p1", "alice", scm.GitHub, true, "ghp_alice", ""},
		{"p1", "alice", scm.Azure, true, "pat-alice", ""},
		{"p1", "carol", scm.GitHub, true, "ghp_project", ""},
		{"p1", "", scm.GitHub, true, "ghp_project", ""},
		{"p2", "", scm.GitHub, true, "", ""},                  // owner, trigger: the host's login
		{"p2", "carol", scm.GitHub, false, "", ""},            // reading may use the host's login
		{"p2", "carol", scm.GitHub, true, "", "GitHub token"}, // writing may not
		{"p1", "carol", scm.Azure, true, "", "Azure DevOps token"},
	} {
		got, err := auth(ctx, tc.project, tc.user, tc.kind, tc.write)
		if got != tc.want || (tc.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%+v: %q, %v", tc, got, err)
		}
	}
	if got, err := newCredFixture(t, true).pc.scmAuth()(ctx, "p2", "carol", scm.GitHub, true); got != "" || err != nil {
		t.Errorf("carol with share_host_credentials: %q, %v", got, err)
	}
}
