package scm

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DavidW475/ade/internal/apperr"
)

func TestParseRemote(t *testing.T) {
	for _, c := range []struct {
		in, host, path string
		ok             bool
	}{
		{"https://github.com/o/r.git", "github.com", "o/r", true},
		{"https://github.com/o/r", "github.com", "o/r", true},
		{"git@github.com:o/r.git", "github.com", "o/r", true},
		{"ssh://git@github.example.com:2222/o/r.git", "github.example.com", "o/r", true},
		{"https://github.example.com:8443/o/r.git", "github.example.com:8443", "o/r", true},
		{"https://dev.azure.com/org/proj/_git/repo", "dev.azure.com", "org/proj/_git/repo", true},
		{"https://org@dev.azure.com/org/proj/_git/repo", "dev.azure.com", "org/proj/_git/repo", true},
		{"git@ssh.dev.azure.com:v3/org/proj/repo", "ssh.dev.azure.com", "v3/org/proj/repo", true},
		{"https://org.visualstudio.com/proj/_git/repo", "org.visualstudio.com", "proj/_git/repo", true},
		{"/tmp/remote.git", "", "", false},
		{"./remote.git", "", "", false},
		{"file:///tmp/remote.git", "", "", false},
		{"", "", "", false},
	} {
		host, path, ok := ParseRemote(c.in)
		if host != c.host || path != c.path || ok != c.ok {
			t.Errorf("ParseRemote(%q) = %q, %q, %v; want %q, %q, %v", c.in, host, path, ok, c.host, c.path, c.ok)
		}
	}
}

func TestDetect(t *testing.T) {
	for _, c := range []struct {
		host string
		o    *Override
		want Kind
	}{
		{"github.com", nil, GitHub},
		{"github.example.com", nil, GitHub},
		{"", nil, GitHub},
		{"dev.azure.com", nil, Azure},
		{"ssh.dev.azure.com", nil, Azure},
		{"Org.VisualStudio.com", nil, Azure},
		{"tfs.example.com", &Override{Provider: Azure, Host: "tfs.example.com"}, Azure},
		{"dev.azure.com", &Override{Provider: GitHub}, GitHub},
	} {
		if got := Detect(c.host, c.o); got != c.want {
			t.Errorf("Detect(%q, %+v) = %s, want %s", c.host, c.o, got, c.want)
		}
	}
}

func TestOverrideValidate(t *testing.T) {
	var none *Override
	if msg := none.Validate(); msg != "" {
		t.Errorf("nil: %s", msg)
	}
	for _, o := range []Override{{Provider: GitHub}, {Provider: Azure, Host: "tfs.example.com:8080"}} {
		if msg := o.Validate(); msg != "" {
			t.Errorf("%+v: %s", o, msg)
		}
	}
	for _, o := range []Override{{}, {Provider: "gitlab"}, {Provider: GitHub, Host: "a/b"}, {Provider: GitHub, Host: "-x"}} {
		if msg := o.Validate(); msg == "" {
			t.Errorf("%+v: no error", o)
		}
	}
}

func TestResolve(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	r := New(Options{})

	p, repo, err := r.Resolve(ctx, dir, "origin", nil)
	if err != nil || p.Kind() != GitHub || repo.URL != "" || repo.Dir != dir {
		t.Fatalf("without remote: %v %+v %v", p, repo, err)
	}
	runGit(t, dir, "remote", "add", "origin", "git@github.com:o/r.git")
	if p, repo, err = r.Resolve(ctx, dir, "origin", nil); err != nil || p.Kind() != GitHub || repo.Host != "github.com" || repo.Path != "o/r" {
		t.Fatalf("GitHub: %v %+v %v", p, repo, err)
	}
	runGit(t, dir, "remote", "set-url", "origin", "https://dev.azure.com/org/proj/_git/repo")
	if p, _, err = r.Resolve(ctx, dir, "origin", nil); err != nil || p.Kind() != Azure {
		t.Fatalf("Azure DevOps: %v %v", p, err)
	}
	if p, _, err = r.Resolve(ctx, dir, "origin", &Override{Provider: GitHub}); err != nil || p.Kind() != GitHub {
		t.Fatalf("override: %v %v", p, err)
	}
}

// fakeGH writes a gh script that logs its arguments and stdin to dir and runs script.
func fakeGH(t *testing.T, script string) (bin, dir string) {
	t.Helper()
	dir = t.TempDir()
	bin = filepath.Join(dir, "gh")
	s := "#!/bin/sh\necho \"$@\" >> " + dir + "/calls\ncat > " + dir + "/stdin\n" + script
	if err := os.WriteFile(bin, []byte(s), 0o700); err != nil { //nolint:gosec // G306: the script must be executable
		t.Fatal(err)
	}
	return bin, dir
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, _ := os.ReadFile(path) //nolint:gosec // G304: test file
	return string(b)
}

func TestGitHubCreatePR(t *testing.T) {
	ctx := context.Background()
	bin, dir := fakeGH(t, "echo 'Creating pull request…'\necho https://github.com/o/r/pull/7\n")
	p, _ := New(Options{GH: bin}).Provider(GitHub)
	pr, err := p.CreatePR(ctx, Repo{Dir: t.TempDir()}, PRSpec{Head: "ade/x", Base: "main", Title: "T", Body: "B", Draft: true})
	if err != nil || pr.URL != "https://github.com/o/r/pull/7" {
		t.Fatalf("CreatePR = %+v, %v", pr, err)
	}
	if c := read(t, dir+"/calls"); c != "pr create --head ade/x --base main --title T --body-file - --draft\n" {
		t.Errorf("calls %q", c)
	}
	if b := read(t, dir+"/stdin"); b != "B" {
		t.Errorf("body %q", b)
	}
	if _, err := p.CreatePR(ctx, Repo{Dir: t.TempDir()}, PRSpec{Head: "ade/x", Base: "main", Title: "T", Body: "B", Closes: 5}); err != nil {
		t.Fatal(err)
	}
	if b := read(t, dir+"/stdin"); b != "Closes #5\n\nB" {
		t.Errorf("body with closes %q", b)
	}
}

func TestGitHubCreatePRExists(t *testing.T) {
	bin, dir := fakeGH(t, `case "$1 $2" in
"pr create") echo 'a pull request for branch "ade/x" already exists' >&2; exit 1 ;;
"pr view") echo https://github.com/o/r/pull/3 ;;
esac
`)
	p, _ := New(Options{GH: bin}).Provider(GitHub)
	pr, err := p.CreatePR(context.Background(), Repo{Dir: t.TempDir()}, PRSpec{Head: "ade/x", Base: "main", Title: "T"})
	if err != nil || pr.URL != "https://github.com/o/r/pull/3" {
		t.Fatalf("CreatePR = %+v, %v", pr, err)
	}
	if c := read(t, dir+"/calls"); !strings.Contains(c, "pr view ade/x --json url") {
		t.Errorf("calls %q", c)
	}
}

func TestGitHubErrors(t *testing.T) {
	ctx := context.Background()
	bin, _ := fakeGH(t, "echo 'GraphQL: broken' >&2\nexit 1\n")
	p, _ := New(Options{GH: bin}).Provider(GitHub)
	if _, err := p.CreatePR(ctx, Repo{Dir: t.TempDir()}, PRSpec{}); !errors.Is(err, apperr.ErrConflict) || !strings.Contains(err.Error(), "broken") {
		t.Errorf("CreatePR: %v", err)
	}
	if _, err := p.ListIssues(ctx, Repo{Dir: t.TempDir()}, IssueQuery{Label: "x"}); err == nil || !strings.Contains(err.Error(), "gh issue list") {
		t.Errorf("ListIssues: %v", err)
	}
	missing, _ := New(Options{GH: filepath.Join(t.TempDir(), "nope")}).Provider(GitHub)
	if err := missing.Comment(ctx, Repo{Dir: t.TempDir()}, 1, "x"); !errors.Is(err, apperr.ErrInvalid) || !strings.Contains(err.Error(), "gh auth login") {
		t.Errorf("without gh: %v", err)
	}
}

func TestGitHubGetPR(t *testing.T) {
	for _, c := range []struct {
		name, rollup, checks string
	}{
		{"none", `[]`, ""},
		{"green", `[{"status":"COMPLETED","conclusion":"SUCCESS"},{"state":"SUCCESS"}]`, "success"},
		{"pending", `[{"status":"COMPLETED","conclusion":"SUCCESS"},{"status":"IN_PROGRESS","conclusion":""}]`, "pending"},
		{"red", `[{"status":"IN_PROGRESS"},{"status":"COMPLETED","conclusion":"FAILURE"},{"state":"SUCCESS"}]`, "failure"},
		{"status error", `[{"state":"ERROR"}]`, "failure"},
	} {
		t.Run(c.name, func(t *testing.T) {
			bin, dir := fakeGH(t, `echo '{"url":"https://github.com/o/r/pull/7","number":7,"state":"MERGED","mergeable":"CONFLICTING","mergedAt":"2026-11-29T10:00:00Z","statusCheckRollup":`+c.rollup+`}'`+"\n")
			p, _ := New(Options{GH: bin}).Provider(GitHub)
			pr, err := p.GetPR(context.Background(), Repo{Dir: t.TempDir()}, "ade/x")
			if err != nil {
				t.Fatal(err)
			}
			if pr.Number != 7 || pr.State != "merged" || pr.Mergeable != "conflicting" || pr.MergedAt.IsZero() || pr.Checks != c.checks {
				t.Errorf("GetPR = %+v", pr)
			}
			if calls := read(t, dir+"/calls"); !strings.HasPrefix(calls, "pr view ade/x --json ") {
				t.Errorf("calls %q", calls)
			}
		})
	}
}

func TestGitHubMergePR(t *testing.T) {
	ctx := context.Background()
	bin, dir := fakeGH(t, "")
	p, _ := New(Options{GH: bin}).Provider(GitHub)
	if err := p.MergePR(ctx, Repo{Dir: t.TempDir()}, "7", MergeOptions{Strategy: "squash", DeleteBranch: true}); err != nil {
		t.Fatal(err)
	}
	if err := p.MergePR(ctx, Repo{Dir: t.TempDir()}, "8", MergeOptions{}); err != nil {
		t.Fatal(err)
	}
	if c := read(t, dir+"/calls"); c != "pr merge 7 --squash --delete-branch\npr merge 8 --merge\n" {
		t.Errorf("calls %q", c)
	}
	if err := p.MergePR(ctx, Repo{}, "7", MergeOptions{Strategy: "octopus"}); !errors.Is(err, apperr.ErrInvalid) {
		t.Errorf("unknown strategy: %v", err)
	}
}

func TestGitHubIssues(t *testing.T) {
	ctx := context.Background()
	bin, dir := fakeGH(t, `case "$1 $2" in
"issue list") echo '[{"number":3,"title":"T","body":"B","url":"https://github.com/o/r/issues/3","author":{"login":"alice"}}]' ;;
esac
`)
	p, _ := New(Options{GH: bin}).Provider(GitHub)
	is, err := p.ListIssues(ctx, Repo{Dir: t.TempDir()}, IssueQuery{Label: "ade:feature"})
	if err != nil || len(is) != 1 || is[0] != (Issue{Number: 3, Title: "T", Body: "B", URL: "https://github.com/o/r/issues/3", Author: "alice"}) {
		t.Fatalf("ListIssues = %+v, %v", is, err)
	}
	if err := p.Comment(ctx, Repo{Dir: t.TempDir()}, 3, "hello"); err != nil {
		t.Fatal(err)
	}
	if c := read(t, dir+"/calls"); c != "issue list --state open --label ade:feature --limit 100 --json number,title,body,url,author\nissue comment 3 --body-file -\n" {
		t.Errorf("calls %q", c)
	}
	if b := read(t, dir+"/stdin"); b != "hello" {
		t.Errorf("comment %q", b)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}
