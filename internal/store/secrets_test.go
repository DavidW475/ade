package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestCredentialUser(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "ade.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.CreateProject(ctx, &Project{ID: "p1", Name: "demo", RepoPath: "/repo/demo", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateWorkspace(ctx, &Workspace{ID: "w1", ProjectID: "p1", Path: "/ws/w1", Branch: "ade/w1", BaseBranch: "main", Status: WorkspaceReady}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetCreatedBy(ctx, "workspaces", "w1", "carol"); err != nil {
		t.Fatal(err)
	}
	want := func(name string) {
		t.Helper()
		if got, err := s.CredentialUser(ctx, "w1"); err != nil || got != name {
			t.Fatalf("CredentialUser = %q %v, want %q", got, err, name)
		}
	}
	want("carol") // no session yet: the workspace's creator
	add := func(id, adapter, status, by string) {
		t.Helper()
		if err := s.CreateSession(ctx, &Session{ID: id, WorkspaceID: "w1", Adapter: adapter, Status: status, CreatedBy: by}); err != nil {
			t.Fatal(err)
		}
	}
	add("s1", "claude", SessionStopped, "alice")
	want("alice")
	add("s2", "claude", SessionRunning, "bob")
	want("bob")
	// A later terminal of another user doesn't take over the running agent's credentials.
	add("s3", "pty", SessionRunning, "alice")
	want("bob")
	if _, err := s.CredentialUser(ctx, "nope"); err == nil {
		t.Fatal("unknown workspace accepted")
	}
}
