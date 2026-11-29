package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DavidW475/ade/internal/apperr"
	"github.com/DavidW475/ade/internal/git"
)

func TestBaseMergeFromTheMainRepository(t *testing.T) {
	e := setup(t, "")
	ctx := context.Background()
	w := e.create()
	// Same line changed in the workspace and, later, on main.
	writeFile(t, filepath.Join(w.Path, "README.md"), "hello from the workspace\n")
	writeFile(t, filepath.Join(e.repo, "README.md"), "hello from main\n")
	gitRun(t, e.repo, "commit", "-q", "-am", "main moves on")
	writeFile(t, filepath.Join(e.repo, "other.txt"), "new on main\n")
	gitRun(t, e.repo, "add", ".")
	gitRun(t, e.repo, "commit", "-q", "-m", "another file")
	refsBefore := gitRun(t, e.repo, "for-each-ref", "--format=%(refname)")

	bm, err := e.m.StartBaseMerge(ctx, w.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if bm.Base != "main" || len(bm.Conflicts) != 1 || bm.Conflicts[0] != "README.md" {
		t.Fatalf("merge = %+v", bm)
	}
	// The workspace got the base without a remote; the main repository is unchanged except
	// for the workspace branch the WIP collect may not have touched.
	if remotes := gitRun(t, w.Path, "remote"); remotes != "" {
		t.Errorf("workspace has remotes: %q", remotes)
	}
	if _, err := os.Stat(filepath.Join(w.Path, ".git", "ade-base.bundle")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("bundle left: %v", err)
	}
	if got := gitRun(t, e.repo, "for-each-ref", "--format=%(refname)"); got != refsBefore {
		t.Errorf("refs of the main repository changed:\n%s\nwant\n%s", got, refsBefore)
	}
	if b, _ := os.ReadFile(filepath.Join(w.Path, "other.txt")); string(b) != "new on main\n" {
		t.Errorf("clean part of the merge missing: %q", b)
	}
	// While the merge waits, nothing collects (the WIP commit would take the markers).
	if _, err := e.m.Collect(ctx, w.ID, ""); !errors.Is(err, apperr.ErrConflict) || !strings.Contains(err.Error(), "merge") {
		t.Errorf("collect during the merge: %v", err)
	}
	if _, err := e.m.StartBaseMerge(ctx, w.ID, ""); !errors.Is(err, apperr.ErrConflict) {
		t.Errorf("second merge: %v", err)
	}
	// Staged with markers: refused.
	gitRun(t, w.Path, "add", "README.md")
	if _, err := e.m.FinishBaseMerge(ctx, w.ID, "", bm.Conflicts); err == nil || !strings.Contains(err.Error(), "conflict markers") {
		t.Fatalf("finish with markers: %v", err)
	}
	// Resolved (not even committed): ADE concludes and collects.
	writeFile(t, filepath.Join(w.Path, "README.md"), "hello from both\n")
	got, err := e.m.FinishBaseMerge(ctx, w.ID, "", bm.Conflicts)
	if err != nil {
		t.Fatal(err)
	}
	if parents := gitRun(t, e.repo, "rev-list", "--parents", "-n", "1", got.HeadCommit); len(strings.Fields(parents)) != 3 {
		t.Errorf("head %s is not a merge commit: %s", got.HeadCommit, parents)
	}
	if ok, _ := git.IsAncestor(ctx, e.repo, "main", got.HeadCommit); !ok {
		t.Error("main is not contained in the collected branch")
	}
	// Nothing new on main: nothing to resolve.
	if _, err := e.m.StartBaseMerge(ctx, w.ID, ""); !errors.Is(err, apperr.ErrInvalid) {
		t.Errorf("merge without anything new: %v", err)
	}
}

func TestBaseMergeFromTheRemoteAndPush(t *testing.T) {
	e := setup(t, "")
	ctx := context.Background()
	remote := filepath.Join(t.TempDir(), "remote.git")
	gitRun(t, e.repo, "init", "-q", "--bare", "-b", "main", remote)
	gitRun(t, e.repo, "remote", "add", "origin", remote)
	gitRun(t, e.repo, "push", "-q", "origin", "main")
	gh, _ := fakeGH(t, `case "$1 $2" in
"pr create") echo https://github.com/o/r/pull/7 ;;
"pr view") echo '{"url":"https://github.com/o/r/pull/7","number":7,"state":"OPEN","mergeable":"MERGEABLE"}' ;;
esac
`)
	e.m.SetGitHubCLI(gh)
	w := e.create()
	writeFile(t, filepath.Join(w.Path, "new.txt"), "from the workspace\n")
	if _, err := e.m.PullRequest(ctx, w.ID, PRRequest{Title: "T", Body: "B"}); err != nil {
		t.Fatal(err)
	}
	// Someone else moves main at the remote; the local main stays behind.
	other := t.TempDir()
	gitRun(t, other, "clone", "-q", remote, ".")
	writeFile(t, filepath.Join(other, "new.txt"), "from somebody else\n")
	gitRun(t, other, "add", ".")
	gitRun(t, other, "commit", "-q", "-m", "conflicting")
	gitRun(t, other, "push", "-q", "origin", "HEAD:main")
	localMain := gitRun(t, e.repo, "rev-parse", "main")

	bm, err := e.m.StartBaseMerge(ctx, w.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if bm.Base != "origin/main" || len(bm.Conflicts) != 1 || bm.Conflicts[0] != "new.txt" {
		t.Fatalf("merge = %+v", bm)
	}
	if got := gitRun(t, e.repo, "rev-parse", "main"); got != localMain {
		t.Error("the local main was changed")
	}
	writeFile(t, filepath.Join(w.Path, "new.txt"), "from both\n")
	gitRun(t, w.Path, "add", "new.txt")
	gitRun(t, w.Path, "-c", "core.hooksPath=/dev/null", "commit", "-q", "--no-edit")
	got, err := e.m.FinishBaseMerge(ctx, w.ID, "", bm.Conflicts)
	if err != nil {
		t.Fatal(err)
	}
	// The pull request's branch at the remote now contains the remote main.
	if head := gitRun(t, remote, "rev-parse", w.Branch); head != got.HeadCommit {
		t.Errorf("remote branch %s, want %s", head, got.HeadCommit)
	}
	if ok, _ := git.IsAncestor(ctx, remote, "main", w.Branch); !ok {
		t.Error("the pushed branch doesn't contain the remote main")
	}
}
