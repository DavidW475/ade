package scm

import (
	"context"
	"testing"
)

func TestPushTarget(t *testing.T) {
	for _, c := range []struct {
		kind     Kind
		remote   string
		url      string
		username string
	}{
		{GitHub, "https://github.com/o/r.git", "https://github.com/o/r.git", "x-access-token"},
		{GitHub, "https://alice@github.com/o/r", "https://github.com/o/r", "x-access-token"},
		{GitHub, "git@github.com:o/r.git", "https://github.com/o/r.git", "x-access-token"},
		{GitHub, "ssh://git@ghe.example.com:2222/o/r.git", "https://ghe.example.com/o/r.git", "x-access-token"},
		{Azure, "git@ssh.dev.azure.com:v3/org/proj/repo", "https://dev.azure.com/org/proj/_git/repo", "ade"},
		{Azure, "https://org@dev.azure.com/org/proj/_git/repo", "https://dev.azure.com/org/proj/_git/repo", "ade"},
		{GitHub, "http://git.example.com/o/r.git", "", ""}, // never a token over plain HTTP
		{GitHub, "/srv/git/r.git", "", ""},
		{GitHub, "file:///srv/git/r.git", "", ""},
		{GitHub, "", "", ""},
	} {
		host, path, _ := ParseRemote(c.remote)
		got, ok := Repo{URL: c.remote, Host: host, Path: path}.PushTarget(c.kind)
		if ok != (c.url != "") || got.URL != c.url || got.Username != c.username {
			t.Errorf("%s %q → %+v, %v; want %q %q", c.kind, c.remote, got, ok, c.url, c.username)
		}
	}
}

func TestGitHubUsesToken(t *testing.T) {
	bin, dir := fakeGH(t, `echo "$GH_TOKEN|$GH_ENTERPRISE_TOKEN" > "$(dirname "$0")/token"`)
	p, _ := New(Options{GH: bin}).Provider(GitHub)
	t.Setenv("GH_TOKEN", "host-token")
	if err := p.MergePR(WithToken(context.Background(), "user-token"), Repo{Dir: t.TempDir()}, "7", MergeOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, dir+"/token"); got != "user-token|user-token\n" {
		t.Errorf("gh saw tokens %q", got)
	}
	// Without a token the host's login (here GH_TOKEN of the daemon) stays.
	if err := p.MergePR(WithToken(context.Background(), ""), Repo{Dir: t.TempDir()}, "7", MergeOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, dir+"/token"); got != "host-token|\n" {
		t.Errorf("gh saw tokens %q", got)
	}
}

func TestAzureUsesToken(t *testing.T) {
	f, p := newFakeAzure(t)
	f.token = "user-pat"
	f.prs[42] = f.pr(42, "active")
	if _, err := p.GetPR(context.Background(), azureRepoRef, "42"); err == nil {
		t.Fatal("the host's token was accepted instead of the user's")
	}
	if _, err := p.GetPR(WithToken(context.Background(), "user-pat"), azureRepoRef, "42"); err != nil {
		t.Fatalf("with the user's token: %v", err)
	}
}
