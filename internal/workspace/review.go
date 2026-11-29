package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/DavidW475/ade/internal/apperr"
	"github.com/DavidW475/ade/internal/git"
	"github.com/DavidW475/ade/internal/risk"
	"github.com/DavidW475/ade/internal/scm"
	"github.com/DavidW475/ade/internal/store"
)

// Review and delivery (architecture.md 4.2): the daemon commits open changes in the workspace,
// fetches the branch into the main repository and merges or publishes it from there. The
// agent itself has neither access to the main repository nor push rights.

// Remote is the main repository's remote that pull requests are pushed to.
const Remote = "origin"

// PushTimeout limits the push of a branch.
const PushTimeout = 3 * time.Minute

// RoleFeedback marks sessions that came from “Give feedback”.
const RoleFeedback = "feedback"

// SetBusyCheck registers a check that runs before merge and PR (e.g. "is an agent working
// right now?"). If it returns an error, the action is aborted.
func (m *Manager) SetBusyCheck(fn func(ctx context.Context, id string) error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.busyCheck = fn
}

// SetSCM sets the SCM providers for pull requests (default: scm.New with gh in PATH).
func (m *Manager) SetSCM(r *scm.Registry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.scm = r
}

// SetGitHubCLI sets the path to the gh binary (default: gh in PATH).
func (m *Manager) SetGitHubCLI(path string) { m.SetSCM(scm.New(scm.Options{GH: path})) }

// SCMAuth returns the token of user ("" = the machine's owner, the daemon or a trigger) for
// the SCM provider kind in the project (#142). An empty token without error means the host's
// login (gh auth, scm.azure.token). write is set for calls that change something (push, pull
// request, merge); reads may fall back to the host's login where writes may not.
type SCMAuth func(ctx context.Context, projectID, user string, kind scm.Kind, write bool) (token string, err error)

// SetSCMAuth sets how deliveries find the acting user's SCM token (default: always the host's
// login).
func (m *Manager) SetSCMAuth(fn SCMAuth) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.scmAuth = fn
}

// provider returns the SCM provider of the project repository. The returned context carries
// the token of user for the provider calls; token is "" for the host's login.
func (m *Manager) provider(ctx context.Context, projectID, repo, user string, write bool) (p scm.Provider, r scm.Repo, pctx context.Context, token string, err error) {
	m.mu.Lock()
	reg, auth := m.scm, m.scmAuth
	m.mu.Unlock()
	var o *scm.Override
	if v, err := m.projects.Get(ctx, projectID); err == nil && v.Config != nil {
		o = v.Config.SCM
	}
	p, r, err = reg.Resolve(ctx, repo, Remote, o)
	if err != nil || auth == nil {
		return p, r, ctx, "", err
	}
	if token, err = auth(ctx, projectID, user, p.Kind(), write); err != nil {
		return nil, scm.Repo{}, ctx, "", err
	}
	return p, r, scm.WithToken(ctx, token), token, nil
}

// push pushes the workspace branch to the project's remote: with the user's token over HTTPS
// if there is one, else with the host's git credentials.
func push(ctx context.Context, p *store.Project, kind scm.Kind, repo scm.Repo, branch, token string) error {
	if token == "" {
		return git.Push(ctx, p.RepoPath, Remote, branch)
	}
	t, ok := repo.PushTarget(kind)
	if !ok {
		return apperr.Invalid("remote %q (%s) can't be reached over HTTPS, so your SCM token can't be used for the push", Remote, repo.URL)
	}
	return git.PushWithToken(ctx, p.RepoPath, t.URL, branch, t.Username, token)
}

func (m *Manager) checkBusy(ctx context.Context, id string) error {
	m.mu.Lock()
	fn := m.busyCheck
	m.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(ctx, id)
}

// lockWorkspace serializes commit, fetch, merge and push of a workspace.
func (m *Manager) lockWorkspace(id string) func() {
	m.mu.Lock()
	l := m.locks[id]
	if l == nil {
		l = &wsLock{ch: make(chan struct{}, 1)}
		m.locks[id] = l
	}
	l.refs++
	m.mu.Unlock()
	l.ch <- struct{}{}
	return func() {
		<-l.ch
		m.mu.Lock()
		l.refs--
		if l.refs == 0 {
			delete(m.locks, id)
		}
		m.mu.Unlock()
	}
}

type wsLock struct {
	ch   chan struct{}
	refs int
}

// Collect commits open changes in the workspace (“ade: wip <label>”) and fetches the branch
// ade/<id> into the main repository. label is e.g. the ID of the ended session.
func (m *Manager) Collect(ctx context.Context, id, label string) (*store.Workspace, error) {
	unlock := m.lockWorkspace(id)
	defer unlock()
	return m.collect(ctx, id, label)
}

func (m *Manager) collect(ctx context.Context, id, label string) (*store.Workspace, error) {
	w, err := m.store.GetWorkspace(ctx, id)
	if err != nil {
		return nil, err
	}
	if !hasWorktree(w) {
		return nil, apperr.Conflict("workspace %s has no working tree (status %s)", id, w.Status)
	}
	p, err := m.store.GetProject(ctx, w.ProjectID)
	if err != nil {
		return nil, err
	}
	if label == "" {
		label = w.ID
	}
	wt, err := m.worktree(ctx, w, true)
	if err != nil {
		return nil, err
	}
	if err := m.mergeInProgress(ctx, wt); err != nil {
		return nil, err
	}
	committed, err := git.CommitAll(ctx, *wt, "ade: wip "+label)
	if err != nil {
		return nil, fmt.Errorf("WIP commit: %w", err)
	}
	if err := git.FetchBranch(ctx, p.RepoPath, w.Path, w.Branch); err != nil {
		return nil, fmt.Errorf("fetch branch into the project repository: %w", err)
	}
	head, err := git.ResolveCommit(ctx, p.RepoPath, "refs/heads/"+w.Branch)
	if err != nil {
		return nil, err
	}
	if err := m.store.UpdateWorkspace(ctx, id, store.WorkspaceUpdate{HeadCommit: &head}); err != nil {
		return nil, err
	}
	if committed || head != w.HeadCommit {
		m.log.Info("workspace collected", "id", id, "commit", head, "wip_commit", committed)
	}
	return m.store.GetWorkspace(ctx, id)
}

// MergeConflictError reports conflicts when merging into the base branch.
type MergeConflictError struct {
	Branch string
	Files  []string
}

func (e *MergeConflictError) Error() string {
	return fmt.Sprintf("merge into %s has conflicts in %d file(s): %s – give feedback or resolve them in the workspace",
		e.Branch, len(e.Files), strings.Join(e.Files, ", "))
}

func (e *MergeConflictError) Unwrap() error { return apperr.ErrConflict }

// Merge takes the workspace's branch into the main repository's base branch with a merge
// commit. If the base branch is checked out there, git merge runs in its working tree,
// otherwise the merge is computed without a working tree. Conflicts change nothing.
func (m *Manager) Merge(ctx context.Context, id string) (*store.Workspace, error) {
	if err := m.checkBusy(ctx, id); err != nil {
		return nil, err
	}
	unlock := m.lockWorkspace(id)
	defer unlock()
	w, err := m.collect(ctx, id, "")
	if err != nil {
		return nil, err
	}
	p, err := m.store.GetProject(ctx, w.ProjectID)
	if err != nil {
		return nil, err
	}
	repo := p.RepoPath
	if w.HeadCommit == w.BaseCommit {
		return nil, apperr.Invalid("no changes to merge")
	}
	base, err := git.ResolveCommit(ctx, repo, "refs/heads/"+w.BaseBranch)
	if err != nil {
		return nil, apperr.Conflict("base branch %s no longer exists in the project repository", w.BaseBranch)
	}
	if done, err := git.IsAncestor(ctx, repo, w.HeadCommit, base); err != nil {
		return nil, err
	} else if done {
		return nil, apperr.Conflict("%s is already fully contained in %s", w.Branch, w.BaseBranch)
	}
	tree, conflicts, err := git.MergeTree(ctx, repo, base, w.HeadCommit)
	if err != nil {
		return nil, fmt.Errorf("compute merge: %w", err)
	}
	if len(conflicts) > 0 {
		return nil, &MergeConflictError{Branch: w.BaseBranch, Files: conflicts}
	}

	msg := fmt.Sprintf("Merge %s: %s", w.Branch, m.title(ctx, w))
	wt, err := git.CheckedOutIn(ctx, repo, w.BaseBranch)
	if err != nil {
		return nil, err
	}
	var commit string
	if wt != "" {
		commit, err = git.MergeInWorktree(ctx, wt, "refs/heads/"+w.Branch, msg)
		if err != nil {
			return nil, apperr.Conflict("merge in the working tree %s failed (changes there? Then commit or stash them first): %v", wt, err)
		}
	} else {
		commit, err = git.MergeCommit(ctx, repo, w.BaseBranch, base, w.HeadCommit, tree, msg)
		if err != nil {
			return nil, fmt.Errorf("create merge commit: %w", err)
		}
	}
	if err := m.store.UpdateWorkspace(ctx, id, store.WorkspaceUpdate{MergeCommit: &commit}); err != nil {
		return nil, err
	}
	m.log.Info("workspace merged", "id", id, "base", w.BaseBranch, "commit", commit, "worktree", wt)
	return m.store.GetWorkspace(ctx, id)
}

// PRDraft is the suggestion for a pull request.
type PRDraft struct {
	Title  string `json:"title"`
	Body   string `json:"body"`
	Base   string `json:"base"`
	Head   string `json:"head"`
	Remote string `json:"remote"`
	// RemoteURL is empty if the project repository has no remote.
	RemoteURL string `json:"remote_url,omitempty"`
	// URL is the existing PR (then a push only updates it).
	URL string `json:"url,omitempty"`
}

// PullRequestDraft creates title and description for a PR from task, feedback and diff.
func (m *Manager) PullRequestDraft(ctx context.Context, id string) (*PRDraft, error) {
	w, err := m.store.GetWorkspace(ctx, id)
	if err != nil {
		return nil, err
	}
	p, err := m.store.GetProject(ctx, w.ProjectID)
	if err != nil {
		return nil, err
	}
	d := &PRDraft{Title: m.title(ctx, w), Base: w.BaseBranch, Head: w.Branch, Remote: Remote, URL: w.PRURL}
	d.RemoteURL, _ = git.RemoteURL(ctx, p.RepoPath, Remote)

	var b strings.Builder
	sessions, _ := m.store.ListSessions(ctx, store.SessionFilter{WorkspaceID: id, Limit: 1000})
	var task string
	var feedback []string
	var cost float64
	for i := len(sessions) - 1; i >= 0; i-- { // oldest first
		s := sessions[i]
		cost += s.CostUSD
		switch {
		case s.Role == RoleFeedback && s.Task != "":
			feedback = append(feedback, s.Task)
		case task == "" && s.Task != "":
			task = s.Task
		}
	}
	if task != "" {
		b.WriteString("## Task\n\n" + task + "\n\n")
	}
	if len(feedback) > 0 {
		b.WriteString("## Feedback\n\n")
		for _, f := range feedback {
			b.WriteString("- " + strings.ReplaceAll(strings.TrimSpace(f), "\n", "\n  ") + "\n")
		}
		b.WriteString("\n")
	}
	if diff, err := m.Diff(ctx, id, false); err == nil && len(diff.Files) > 0 {
		fmt.Fprintf(&b, "## Changes\n\n%d file(s), +%d −%d\n\n", len(diff.Files), diff.Additions, diff.Deletions)
		for i, f := range diff.Files {
			if i == 50 {
				fmt.Fprintf(&b, "- … and %d more\n", len(diff.Files)-50)
				break
			}
			fmt.Fprintf(&b, "- `%s` (%s)\n", f.Path, statusLabel(f.Status))
		}
		b.WriteString("\n")
	}
	b.WriteString("---\n")
	fmt.Fprintf(&b, "Created with [ADE](https://github.com/DavidW475/ade) · workspace `%s`", w.ID)
	if len(sessions) > 0 {
		fmt.Fprintf(&b, " · %d agent session(s)", len(sessions))
	}
	if cost > 0 {
		fmt.Fprintf(&b, " · costs $%.2f", cost)
	}
	b.WriteString("\n")
	d.Body = b.String()
	return d, nil
}

var statusLabels = map[string]string{
	"added": "new", "modified": "modified", "deleted": "deleted", "renamed": "renamed",
	"copied": "copied", "type_changed": "type changed", "unmerged": "conflict",
}

func statusLabel(s string) string {
	if l, ok := statusLabels[s]; ok {
		return l
	}
	return s
}

// title is the first line of the first task in the workspace (at most 72 characters).
func (m *Manager) title(ctx context.Context, w *store.Workspace) string {
	sessions, _ := m.store.ListSessions(ctx, store.SessionFilter{WorkspaceID: w.ID, Limit: 1000})
	for i := len(sessions) - 1; i >= 0; i-- {
		s := sessions[i]
		if s.Role == RoleFeedback || strings.TrimSpace(s.Task) == "" {
			continue
		}
		t := strings.TrimSpace(s.Task)
		if j := strings.IndexByte(t, '\n'); j >= 0 {
			t = strings.TrimSpace(t[:j])
		}
		if utf8.RuneCountInString(t) > 72 {
			r := []rune(t)
			t = strings.TrimSpace(string(r[:71])) + "…"
		}
		return t
	}
	return "Changes from " + w.Branch
}

// PRRequest is the body of POST /api/workspaces/{id}/pull-request.
type PRRequest struct {
	Title string `json:"title,omitempty"`
	Body  string `json:"body,omitempty"`
	Draft bool   `json:"draft,omitempty"`
	// Closes is an issue that the pull request closes on merge (0: none); the provider writes
	// the matching line at the top of the description.
	Closes int `json:"closes,omitempty"`
	// User is the name of the user who delivers (set by the API and the factory, "" = the
	// owner or a trigger); push and pull request use their SCM token (#142).
	User string `json:"-"`
}

// PullRequest pushes the branch from the host to the remote and creates a pull request through
// the project's SCM provider.
// If one already exists, the push only updates it.
func (m *Manager) PullRequest(ctx context.Context, id string, req PRRequest) (*store.Workspace, error) {
	if err := m.checkBusy(ctx, id); err != nil {
		return nil, err
	}
	if len(req.Title) > 256 || len(req.Body) > 64<<10 {
		return nil, apperr.Invalid("title or description too long")
	}
	if strings.ContainsRune(req.Title, '\n') {
		return nil, apperr.Invalid("the title must not contain a line break")
	}
	unlock := m.lockWorkspace(id)
	defer unlock()
	w, err := m.collect(ctx, id, "")
	if err != nil {
		return nil, err
	}
	p, err := m.store.GetProject(ctx, w.ProjectID)
	if err != nil {
		return nil, err
	}
	prov, repo, sctx, token, err := m.provider(ctx, p.ID, p.RepoPath, req.User, true)
	if err != nil {
		return nil, err
	}
	if repo.URL == "" {
		return nil, apperr.Invalid("the project repository has no remote %q – pull requests need one", Remote)
	}
	if w.HeadCommit == w.BaseCommit {
		return nil, apperr.Invalid("no changes for a pull request")
	}

	pctx, cancel := context.WithTimeout(ctx, PushTimeout)
	err = push(pctx, p, prov.Kind(), repo, w.Branch, token)
	cancel()
	if errors.Is(err, apperr.ErrInvalid) {
		return nil, err
	}
	if err != nil {
		return nil, apperr.Conflict("push to %s failed: %v", Remote, err)
	}
	m.log.Info("branch pushed", "id", id, "remote", Remote, "branch", w.Branch, "user_token", token != "")
	if w.PRURL != "" {
		return w, nil
	}

	if req.Title == "" || req.Body == "" {
		d, err := m.PullRequestDraft(ctx, id)
		if err != nil {
			return nil, err
		}
		if req.Title == "" {
			req.Title = d.Title
		}
		if req.Body == "" {
			req.Body = d.Body
		}
	}
	pr, err := prov.CreatePR(sctx, repo, scm.PRSpec{Head: w.Branch, Base: w.BaseBranch, Title: req.Title, Body: req.Body, Draft: req.Draft, Closes: req.Closes})
	if err != nil {
		return nil, err
	}
	url := pr.URL
	if err := m.store.UpdateWorkspace(ctx, id, store.WorkspaceUpdate{PRURL: &url, PR: &store.PRStatus{State: "open", Mergeable: "unknown"}}); err != nil {
		return nil, err
	}
	m.log.Info("pull request created", "id", id, "url", url)
	return m.store.GetWorkspace(ctx, id)
}

// FileSide is one side of a changed file.
type FileSide struct {
	Exists   bool   `json:"exists"`
	Binary   bool   `json:"binary,omitempty"`
	TooLarge bool   `json:"too_large,omitempty"`
	Text     string `json:"text,omitempty"`
}

// FileContents are the base and current version of a file for the diff editor.
type FileContents struct {
	Path     string   `json:"path"`
	OldPath  string   `json:"old_path,omitempty"`
	Original FileSide `json:"original"`
	Modified FileSide `json:"modified"`
}

// File returns a file in the base commit (under oldPath if renamed) and in the workspace's
// working tree.
func (m *Manager) File(ctx context.Context, id, file, oldPath string) (*FileContents, error) {
	if err := checkRelPath(file); err != nil {
		return nil, err
	}
	if oldPath == "" {
		oldPath = file
	} else if err := checkRelPath(oldPath); err != nil {
		return nil, err
	}
	w, err := m.store.GetWorkspace(ctx, id)
	if err != nil {
		return nil, err
	}
	if !hasWorktree(w) {
		return nil, apperr.Conflict("workspace %s has no working tree (status %s)", id, w.Status)
	}
	fc := &FileContents{Path: file}
	if oldPath != file {
		fc.OldPath = oldPath
	}
	wt, err := m.worktree(ctx, w, true)
	if err != nil {
		return nil, err
	}
	data, ok, err := git.Blob(ctx, *wt, w.BaseCommit, oldPath)
	if fc.Original, err = side(data, ok, err); err != nil {
		return nil, err
	}
	data, ok, err = git.WorktreeBlob(ctx, *wt, file)
	if fc.Modified, err = side(data, ok, err); err != nil {
		return nil, err
	}
	return fc, nil
}

func side(data []byte, ok bool, err error) (FileSide, error) {
	switch {
	case errors.Is(err, git.ErrTooLarge):
		return FileSide{Exists: true, TooLarge: true}, nil
	case err != nil:
		return FileSide{}, err
	case !ok:
		return FileSide{}, nil
	case git.IsBinary(data) || !utf8.Valid(data):
		return FileSide{Exists: true, Binary: true}, nil
	}
	return FileSide{Exists: true, Text: string(data)}, nil
}

// checkRelPath only allows relative paths within the repository.
func checkRelPath(p string) error {
	if p == "" || strings.ContainsRune(p, 0) || strings.HasPrefix(p, "/") || path.Clean(p) != p ||
		p == ".." || strings.HasPrefix(p, "../") || len(p) > 4096 {
		return apperr.Invalid("invalid file path %q", p)
	}
	return nil
}

// Risk assesses the workspace's changes against the base commit with the project's risk
// configuration (risk.Assess).
func (m *Manager) Risk(ctx context.Context, id string) (*risk.Assessment, error) {
	w, err := m.store.GetWorkspace(ctx, id)
	if err != nil {
		return nil, err
	}
	d, err := m.Diff(ctx, id, true)
	if err != nil {
		return nil, err
	}
	var cfg *risk.Config
	if v, err := m.projects.Get(ctx, w.ProjectID); err == nil && v.Config != nil {
		cfg = v.Config.Risk
	}
	a := risk.Assess(d, cfg)
	return &a, nil
}

// State returns a fingerprint of the workspace's changes against the base commit (paths,
// status and patches). It stays the same when the changes are committed and changes with every
// edit; a factory run uses it to check that a pull request contains what its checks tested.
func (m *Manager) State(ctx context.Context, id string) (string, error) {
	d, err := m.Diff(ctx, id, true)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s\n", d.Base)
	for _, f := range d.Files {
		_, _ = fmt.Fprintf(h, "%s\x00%s\x00%s\x00%d\x00%d\x00%v\x00%d\x00", f.Path, f.OldPath, f.Status, f.Additions, f.Deletions, f.Binary, len(f.Patch))
		_, _ = io.WriteString(h, f.Patch)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// SensitivePaths are paths whose changes a human must see before a push: workflows and
// actions run in CI with the repository's secrets, .ade/ controls ADE itself (#103).
// An entry ending in / is a directory.
var SensitivePaths = []string{".github/workflows/", ".github/actions/", ".ade/"}

// Sensitive returns the changed files of the diff under SensitivePaths (also old paths of
// renamed files), sorted and without duplicates.
func Sensitive(d *git.Diff) []string {
	var out []string
	for _, f := range d.Files {
		for _, p := range []string{f.Path, f.OldPath} {
			if p != "" && IsSensitive(p) && !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	slices.Sort(out)
	return out
}

// IsSensitive reports whether the path (relative to the repository) is under SensitivePaths.
func IsSensitive(p string) bool {
	p = strings.TrimPrefix(path.Clean("/"+p), "/")
	for _, s := range SensitivePaths {
		if strings.HasPrefix(p+"/", s) {
			return true
		}
	}
	return false
}
