package scm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/DavidW475/ade/internal/apperr"
)

// GHTimeout limits one call of gh.
const GHTimeout = time.Minute

// errNoGH is returned when the gh binary is missing.
var errNoGH = apperr.Invalid("GitHub CLI (gh) not found – install it and run `gh auth login`")

// gitHub talks to GitHub through the GitHub CLI with the user's login on the host. gh runs in
// the repository and finds the remote (also GitHub Enterprise) itself.
type gitHub struct {
	bin string
}

func (g *gitHub) Kind() Kind { return GitHub }

func (g *gitHub) CreatePR(ctx context.Context, r Repo, spec PRSpec) (PR, error) {
	if spec.Closes > 0 {
		spec.Body = fmt.Sprintf("Closes #%d\n\n%s", spec.Closes, spec.Body)
	}
	args := []string{"pr", "create", "--head", spec.Head, "--base", spec.Base, "--title", spec.Title, "--body-file", "-"}
	if spec.Draft {
		args = append(args, "--draft")
	}
	out, stderr, err := g.run(ctx, r.Dir, spec.Body, args...)
	if err != nil && strings.Contains(stderr, "already exists") {
		out, stderr, err = g.run(ctx, r.Dir, "", "pr", "view", spec.Head, "--json", "url", "--jq", ".url")
	}
	if err != nil {
		return PR{}, ghError("gh pr create", stderr, err)
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if l := strings.TrimSpace(line); strings.HasPrefix(l, "https://") || strings.HasPrefix(l, "http://") {
			return PR{URL: l, State: "open"}, nil
		}
	}
	return PR{}, fmt.Errorf("gh returned no PR URL: %q", out)
}

// ghPR is the answer of gh pr view --json.
type ghPR struct {
	URL         string    `json:"url"`
	Number      int       `json:"number"`
	State       string    `json:"state"`
	Mergeable   string    `json:"mergeable"`
	MergedAt    time.Time `json:"mergedAt"`
	MergeCommit *struct {
		OID string `json:"oid"`
	} `json:"mergeCommit"`
	StatusCheckRollup []struct {
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		State      string `json:"state"`
	} `json:"statusCheckRollup"`
}

func (g *gitHub) GetPR(ctx context.Context, r Repo, ref string) (PR, error) {
	out, stderr, err := g.run(ctx, r.Dir, "", "pr", "view", ref, "--json", "url,number,state,mergeable,mergedAt,mergeCommit,statusCheckRollup")
	if err != nil {
		return PR{}, ghError("gh pr view", stderr, err)
	}
	var v ghPR
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return PR{}, fmt.Errorf("answer of gh pr view not readable: %w", err)
	}
	pr := PR{URL: v.URL, Number: v.Number, State: strings.ToLower(v.State), MergedAt: v.MergedAt}
	if v.MergeCommit != nil {
		pr.MergeCommit = v.MergeCommit.OID
	}
	switch v.Mergeable {
	case "MERGEABLE":
		pr.Mergeable = "mergeable"
	case "CONFLICTING":
		pr.Mergeable = "conflicting"
	default:
		pr.Mergeable = "unknown"
	}
	for _, c := range v.StatusCheckRollup {
		// Check runs have status/conclusion, commit statuses only state.
		res := strings.ToUpper(c.Conclusion)
		if res == "" {
			res = strings.ToUpper(c.State)
		}
		switch {
		case res == "FAILURE" || res == "ERROR" || res == "TIMED_OUT" || res == "CANCELLED" || res == "ACTION_REQUIRED" || res == "STARTUP_FAILURE":
			pr.Checks = "failure"
		case pr.Checks == "failure":
		case res == "" || res == "PENDING" || res == "EXPECTED" || (c.Status != "" && c.Status != "COMPLETED"):
			pr.Checks = "pending"
		case pr.Checks == "":
			pr.Checks = "success"
		}
	}
	return pr, nil
}

func (g *gitHub) MergePR(ctx context.Context, r Repo, ref string, opt MergeOptions) error {
	args := []string{"pr", "merge", ref}
	switch opt.Strategy {
	case "", "merge":
		args = append(args, "--merge")
	case "squash", "rebase":
		args = append(args, "--"+opt.Strategy)
	default:
		return apperr.Invalid("unknown merge strategy %q (merge, squash or rebase)", opt.Strategy)
	}
	if opt.DeleteBranch {
		args = append(args, "--delete-branch")
	}
	if _, stderr, err := g.run(ctx, r.Dir, "", args...); err != nil {
		return ghError("gh pr merge", stderr, err)
	}
	return nil
}

// ghIssue is an entry of gh issue list --json.
type ghIssue struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	URL    string `json:"url"`
	Author struct {
		Login string `json:"login"`
	} `json:"author"`
}

func (g *gitHub) ListIssues(ctx context.Context, r Repo, q IssueQuery) ([]Issue, error) {
	if len(q.States) > 0 || len(q.Types) > 0 {
		return nil, apperr.Invalid("states and types only exist for Azure DevOps work items")
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	out, stderr, err := g.run(ctx, r.Dir, "", "issue", "list", "--state", "open", "--label", q.Label,
		"--limit", strconv.Itoa(limit), "--json", "number,title,body,url,author")
	if err != nil {
		return nil, ghError("gh issue list", stderr, err)
	}
	var list []ghIssue
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, fmt.Errorf("answer of gh issue list not readable: %w", err)
	}
	issues := make([]Issue, 0, len(list))
	for _, is := range list {
		issues = append(issues, Issue{Number: is.Number, Title: is.Title, Body: is.Body, URL: is.URL, Author: is.Author.Login})
	}
	return issues, nil
}

func (g *gitHub) Comment(ctx context.Context, r Repo, number int, body string) error {
	if _, stderr, err := g.run(ctx, r.Dir, body, "issue", "comment", strconv.Itoa(number), "--body-file", "-"); err != nil {
		return ghError("gh issue comment", stderr, err)
	}
	return nil
}

// run calls gh in dir and returns stdout and stderr.
func (g *gitHub) run(ctx context.Context, dir, stdin string, args ...string) (string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, GHTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, g.bin, args...) //nolint:gosec // G204: fixed arguments, values from the project and the logged-in user
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "NO_COLOR=1", "GIT_TERMINAL_PROMPT=0")
	if t := tokenFrom(ctx); t != "" {
		// The acting user's token wins over the host's gh login (github.com and Enterprise).
		cmd.Env = append(cmd.Env, "GH_TOKEN="+t, "GH_ENTERPRISE_TOKEN="+t)
	}
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var pe *fs.PathError
	if errors.Is(err, exec.ErrNotFound) || (errors.As(err, &pe) && pe.Path == g.bin) {
		return "", "", errNoGH
	}
	return stdout.String(), stderr.String(), err
}

// ghError turns a failed gh call into a Conflict with gh's message.
func ghError(what, stderr string, err error) error {
	if errors.Is(err, apperr.ErrInvalid) {
		return err
	}
	msg := strings.TrimSpace(stderr)
	if msg == "" {
		msg = err.Error()
	}
	if len(msg) > 500 {
		msg = msg[:500] + "…"
	}
	return apperr.Conflict("%s failed: %s", what, msg)
}
