package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// NewTestRepo creates a repository with one commit on main.
func newTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "README.md", "hello\n")
	write(t, dir, "src/a.txt", "one\ntwo\nthree\n")
	write(t, dir, "old.txt", "rename\nplease\ndo not\nlose\n")
	write(t, dir, "gone.txt", "delete\n")
	run(t, dir, "add", ".")
	run(t, dir, "commit", "-q", "-m", "init")
	return dir
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestInspectAndDefaultBranch(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)

	info, err := Inspect(ctx, filepath.Join(repo, "src"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Bare || info.TopLevel != repo {
		t.Errorf("Inspect = %#v, want TopLevel %s", info, repo)
	}
	if b, err := DefaultBranch(ctx, repo); err != nil || b != "main" {
		t.Errorf("DefaultBranch = %q, %v", b, err)
	}

	run(t, repo, "switch", "-q", "-c", "feature")
	if b, _ := DefaultBranch(ctx, repo); b != "feature" {
		t.Errorf("DefaultBranch on feature = %q", b)
	}
	run(t, repo, "switch", "-q", "--detach", "HEAD")
	if b, _ := DefaultBranch(ctx, repo); b != "main" {
		t.Errorf("DefaultBranch detached = %q, want main", b)
	}

	if _, err := Inspect(ctx, t.TempDir()); err == nil {
		t.Error("Inspect on a non-repository: expected an error")
	}

	bare := t.TempDir()
	run(t, bare, "init", "-q", "--bare")
	if info, err := Inspect(ctx, bare); err != nil || !info.Bare {
		t.Errorf("Inspect bare = %#v, %v", info, err)
	}
}

func TestValidBranchName(t *testing.T) {
	ctx := context.Background()
	for name, want := range map[string]bool{
		"main": true, "feature/x": true, "": false, "-x": false, "a..b": false, "a b": false, "a~1": false,
	} {
		if got := ValidBranchName(ctx, name); got != want {
			t.Errorf("ValidBranchName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestWorktreeDiff(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	base, err := ResolveCommit(ctx, repo, "main")
	if err != nil {
		t.Fatal(err)
	}

	// Empty: no changes.
	d, err := WorktreeDiff(ctx, Local(repo), base, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 0 || d.Head != base {
		t.Fatalf("empty diff = %#v", d)
	}

	// Committed change.
	write(t, repo, "src/a.txt", "one\nTWO\nthree\nfour\n")
	run(t, repo, "commit", "-q", "-am", "change")
	// Unstaged change, new file, deletion, rename, binary file, ignored file.
	write(t, repo, "README.md", "hello world\n")
	write(t, repo, "new.txt", "new\n")
	write(t, repo, ".gitignore", "*.log\n")
	write(t, repo, "debug.log", "ignored\n")
	if err := os.Remove(filepath.Join(repo, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	run(t, repo, "mv", "old.txt", "new-name.txt")
	if err := os.WriteFile(filepath.Join(repo, "bild.bin"), []byte{0, 1, 2, 0, 255}, 0o644); err != nil {
		t.Fatal(err)
	}

	indexBefore, _ := os.ReadFile(filepath.Join(repo, ".git", "index"))

	d, err = WorktreeDiff(ctx, Local(repo), base, true)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]FileChange{}
	for _, f := range d.Files {
		got[f.Path] = f
	}
	want := map[string]string{
		".gitignore":   "added",
		"README.md":    "modified",
		"bild.bin":     "added",
		"new-name.txt": "renamed",
		"new.txt":      "added",
		"src/a.txt":    "modified",
		"gone.txt":     "deleted",
	}
	if len(got) != len(want) {
		t.Fatalf("files = %v", keys(got))
	}
	for p, s := range want {
		if got[p].Status != s {
			t.Errorf("%s: Status = %q, want %q", p, got[p].Status, s)
		}
		if got[p].Patch == "" || !strings.HasPrefix(got[p].Patch, "diff --git ") {
			t.Errorf("%s: patch missing or wrong: %q", p, got[p].Patch)
		}
	}
	if f := got["src/a.txt"]; f.Additions != 2 || f.Deletions != 1 {
		t.Errorf("src/a.txt: +%d -%d, want +2 -1", f.Additions, f.Deletions)
	}
	if f := got["new-name.txt"]; f.OldPath != "old.txt" {
		t.Errorf("rename: OldPath = %q", f.OldPath)
	}
	if !got["bild.bin"].Binary {
		t.Error("bild.bin not detected as binary")
	}
	if !strings.Contains(got["README.md"].Patch, "+hello world") {
		t.Errorf("README-Patch = %q", got["README.md"].Patch)
	}

	indexAfter, _ := os.ReadFile(filepath.Join(repo, ".git", "index"))
	if string(indexBefore) != string(indexAfter) {
		t.Error("WorktreeDiff changed the repository's index")
	}

	// Without patches.
	d, err = WorktreeDiff(ctx, Local(repo), base, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range d.Files {
		if f.Patch != "" {
			t.Errorf("%s: patch despite withPatch=false", f.Path)
		}
	}
	if d.Additions == 0 {
		t.Error("sum of lines missing")
	}
}

func TestParseFormats(t *testing.T) {
	files, err := parseNameStatus([]byte("M\x00a.txt\x00R087\x00old\x00new\x00A\x00b\x00"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 3 || files[1].Status != "renamed" || files[1].OldPath != "old" || files[1].Path != "new" {
		t.Fatalf("files = %#v", files)
	}
	if err := applyNumStat(files, []byte("1\t2\ta.txt\x003\t0\t\x00old\x00new\x00-\t-\tb\x00")); err != nil {
		t.Fatal(err)
	}
	if files[0].Additions != 1 || files[1].Additions != 3 || !files[2].Binary {
		t.Fatalf("files = %#v", files)
	}
	if _, err := parseNameStatus([]byte("R100\x00only-one\x00")); err == nil {
		t.Error("incomplete rename: expected an error")
	}
}

func keys(m map[string]FileChange) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// The temporary index keeps the modification time of the original: otherwise git can't tell
// "racily clean" entries (changed in the same second as the index was written, same size) and
// the diff contains the old blob.
func TestTempIndexKeepsModTime(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	idx := filepath.Join(repo, ".git", "index")
	old := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(idx, old, old); err != nil {
		t.Fatal(err)
	}
	tmp, cleanup, err := tempIndex(ctx, Local(repo))
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	info, err := os.Stat(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(old) {
		t.Fatalf("mtime of the copy %s, want %s", info.ModTime(), old)
	}
}

func TestReverted(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	write(t, repo, "x.txt", "x\n")
	run(t, repo, "add", "x.txt")
	run(t, repo, "commit", "-q", "-m", "add x")
	sha, err := ResolveCommit(ctx, repo, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if Reverted(ctx, repo, sha, "main", "origin/main") {
		t.Fatal("reverted before the revert")
	}
	run(t, repo, "revert", "--no-edit", sha)
	if !Reverted(ctx, repo, sha, "origin/main", "main") {
		t.Fatal("revert not found")
	}
	if Reverted(ctx, repo, "not-a-sha", "main") {
		t.Fatal("invalid sha")
	}
}
