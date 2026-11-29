package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DavidW475/ade/internal/agent/adapter"
	"github.com/DavidW475/ade/internal/store"
	"github.com/DavidW475/ade/internal/workspace"
)

func TestResolveConflictsWithAnAgent(t *testing.T) {
	old := resolvePoll
	resolvePoll = 20 * time.Millisecond
	t.Cleanup(func() { resolvePoll = old })
	e := setup(t, "")
	// The first agent changes README.md and waits.
	e.fake.Argv = []string{"sh", "-c", `printf 'from the workspace\n' > README.md; echo '{"type":"turn_done"}'; exec cat`}
	s1 := e.start(StartRequest{Task: "change the readme"})
	e.waitStatus(s1.ID, store.SessionIdle)
	// main moves on with a conflicting change.
	repo := e.project.RepoPath
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("from main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "commit", "-q", "-am", "main moves on")

	// The resolving agent writes both sides, concludes the merge and waits.
	e.fake.Argv = []string{"sh", "-c", `printf 'from both\n' > README.md && git add README.md && ` +
		`git -c user.name=t -c user.email=t@example.com -c core.hooksPath=/dev/null commit -q --no-edit; ` +
		`echo '{"type":"turn_done"}'; exec cat`}
	res, err := e.m.ResolveConflicts(e.ctx, s1.WorkspaceID, "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Session == nil || res.Session.Role != workspace.RoleResolve || !slices.Equal(res.Conflicts, []string{"README.md"}) || res.Base != "main" {
		t.Fatalf("result = %+v", res)
	}
	waitFor(t, "resolve session launched with the instruction", func() bool {
		for _, sp := range e.fake.Specs() {
			if strings.Contains(sp.Task, "README.md") && strings.Contains(sp.Task, "git commit --no-edit") {
				return true
			}
		}
		return false
	})
	waitFor(t, "merge delivered", func() bool {
		for _, ev := range e.events(res.Session.ID) {
			if ev.Type == adapter.TypeMessage && strings.Contains(string(ev.Payload), "Merge completed") {
				return true
			}
		}
		return false
	})
	w, err := e.ws.Get(e.ctx, s1.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", repo, "merge-base", "--is-ancestor", "main", w.HeadCommit).CombinedOutput(); err != nil {
		t.Errorf("collected branch doesn't contain main: %v %s", err, out)
	}
	if b, _ := os.ReadFile(filepath.Join(w.Path, "README.md")); string(b) != "from both\n" {
		t.Errorf("README.md = %q", b)
	}
}

func TestResolveConflictsReportsWhatIsLeft(t *testing.T) {
	old := resolvePoll
	resolvePoll = 20 * time.Millisecond
	t.Cleanup(func() { resolvePoll = old })
	e := setup(t, "")
	e.fake.Argv = []string{"sh", "-c", `printf 'from the workspace\n' > README.md; echo '{"type":"turn_done"}'; exec cat`}
	s1 := e.start(StartRequest{Task: "change the readme"})
	e.waitStatus(s1.ID, store.SessionIdle)
	repo := e.project.RepoPath
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("from main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "commit", "-q", "-am", "main moves on")
	// This agent gives up: the markers stay.
	e.fake.Argv = []string{"sh", "-c", `echo '{"type":"turn_done"}'; exec cat`}
	res, err := e.m.ResolveConflicts(e.ctx, s1.WorkspaceID, "")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "error about the conflicts", func() bool {
		for _, ev := range e.events(res.Session.ID) {
			if ev.Type == adapter.TypeError && strings.Contains(string(ev.Payload), "README.md") {
				return true
			}
		}
		return false
	})
	// Nothing was collected with conflict markers.
	if _, err := e.ws.Collect(e.ctx, s1.WorkspaceID, ""); err == nil {
		t.Error("collect during an unresolved merge")
	}
	// Pressing the button again with the markers still there: refused, nothing delivered.
	if _, err := e.m.ResolveConflicts(e.ctx, s1.WorkspaceID, ""); err == nil || !strings.Contains(err.Error(), "README.md") {
		t.Errorf("finish with markers: %v", err)
	}
	// Resolved by hand (as in the IDE), not committed: the button finishes the merge.
	w, _ := e.ws.Get(e.ctx, s1.WorkspaceID)
	if err := os.WriteFile(filepath.Join(w.Path, "README.md"), []byte("by hand\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err = e.m.ResolveConflicts(e.ctx, s1.WorkspaceID, "")
	if err != nil || res.Session != nil || res.Workspace == nil {
		t.Fatalf("finish by hand: %+v, %v", res, err)
	}
	if out, err := exec.Command("git", "-C", repo, "merge-base", "--is-ancestor", "main", res.Workspace.HeadCommit).CombinedOutput(); err != nil {
		t.Errorf("collected branch doesn't contain main: %v %s", err, out)
	}
}
