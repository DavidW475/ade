package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DavidW475/ade/internal/apperr"
	"github.com/DavidW475/ade/internal/git"
	"github.com/DavidW475/ade/internal/store"
)

// RoleResolve marks the sessions that resolve merge conflicts with the base branch (#128).
const RoleResolve = "resolve"

// baseBundle is the bundle with the base commit in the workspace's git directory, relative to
// the working tree (the same path on the host and in the container).
const baseBundle = ".git/ade-base.bundle"

// baseRef is where the base commit lands in the workspace.
const baseRef = "refs/ade/base"

// BaseMerge is the result of StartBaseMerge.
type BaseMerge struct {
	// Base is the merged branch (with the remote's name if it came from there).
	Base string `json:"base"`
	// Conflicts are the files with conflicts; empty: the merge was committed.
	Conflicts []string `json:"conflicts,omitempty"`
}

// StartBaseMerge brings the current base branch into the workspace and merges it into the
// workspace's branch (#128): from the project's remote if there is one (so a pull request's
// conflicts show up), else from the main repository. Without conflicts the merge is committed;
// with conflicts they stay in the working tree for an agent or the IDE. user's SCM token is used
// for reading the remote, if there is one.
func (m *Manager) StartBaseMerge(ctx context.Context, id, user string) (*BaseMerge, error) {
	if err := m.checkBusy(ctx, id); err != nil {
		return nil, err
	}
	unlock := m.lockWorkspace(id)
	defer unlock()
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
	wt, err := m.worktree(ctx, w, true)
	if err != nil {
		return nil, err
	}
	if busy, err := git.MergeInProgress(ctx, *wt); err != nil {
		return nil, err
	} else if busy {
		return nil, apperr.Conflict("a merge is already in progress in workspace %s", id)
	}
	// Save the agent's uncommitted work first: a merge needs a clean working tree.
	if _, err := git.CommitAll(ctx, *wt, "ade: wip "+w.ID); err != nil {
		return nil, fmt.Errorf("WIP commit: %w", err)
	}

	// The base commit into a private ref of the main repository (the daemon's delivery
	// steps may write ade/ refs there, ADR-013), from the remote if there is one.
	tmp := "refs/ade/base/" + w.ID
	defer func() { _ = git.DeleteRef(context.WithoutCancel(ctx), p.RepoPath, tmp) }()
	base := w.BaseBranch
	prov, repo, _, token, err := m.provider(ctx, p.ID, p.RepoPath, user, false)
	switch {
	case err == nil && repo.URL != "":
		src, username := Remote, ""
		if token != "" {
			t, ok := repo.PushTarget(prov.Kind())
			if !ok {
				return nil, apperr.Invalid("remote %q (%s) can't be reached over HTTPS, so your SCM token can't be used", Remote, repo.URL)
			}
			src, username = t.URL, t.Username
		}
		if err := git.FetchRef(ctx, p.RepoPath, src, "refs/heads/"+w.BaseBranch, tmp, username, token); err != nil {
			return nil, apperr.Conflict("fetch %s from %s: %v", w.BaseBranch, Remote, err)
		}
		base = Remote + "/" + w.BaseBranch
	default:
		commit, err := git.ResolveCommit(ctx, p.RepoPath, "refs/heads/"+w.BaseBranch)
		if err != nil {
			return nil, apperr.Conflict("base branch %s no longer exists in the project repository", w.BaseBranch)
		}
		if _, err := git.Run(ctx, git.Cmd{Dir: p.RepoPath, Args: []string{"update-ref", tmp, commit}}); err != nil {
			return nil, err
		}
	}
	bundle := filepath.Join(w.Path, filepath.FromSlash(baseBundle))
	defer func() { _ = os.Remove(bundle) }()
	if err := git.BundleRef(ctx, p.RepoPath, tmp, bundle); err != nil {
		return nil, fmt.Errorf("bundle %s: %w", base, err)
	}
	if err := git.FetchBundle(ctx, *wt, baseBundle, tmp, baseRef); err != nil {
		return nil, fmt.Errorf("bring %s into the workspace: %w", base, err)
	}
	if contained, err := git.WorktreeIsAncestor(ctx, *wt, baseRef, "HEAD"); err != nil {
		return nil, err
	} else if contained {
		return nil, apperr.Invalid("no conflicts to resolve: the branch already contains %s", base)
	}
	conflicts, err := git.StartMerge(ctx, *wt, baseRef, fmt.Sprintf("Merge %s into %s", base, w.Branch))
	if err != nil {
		return nil, fmt.Errorf("merge %s: %w", base, err)
	}
	m.log.Info("base branch merged into the workspace", "id", id, "base", base, "conflicts", len(conflicts))
	return &BaseMerge{Base: base, Conflicts: conflicts}, nil
}

// FinishBaseMerge completes a base merge after the conflicts were resolved (by an agent or in
// the IDE): no file may still have conflicts or conflict markers. It commits the merge,
// collects the branch and, if the workspace has a pull request, pushes it again with user's SCM
// token and refreshes the PR state.
func (m *Manager) FinishBaseMerge(ctx context.Context, id, user string, files []string) (*store.Workspace, error) {
	w, err := m.store.GetWorkspace(ctx, id)
	if err != nil {
		return nil, err
	}
	wt, err := m.worktree(ctx, w, true)
	if err != nil {
		return nil, err
	}
	// Files still unmerged for git count as resolved once they have no markers (resolved in the
	// IDE without git add); ConcludeMerge stages them.
	unmerged, err := git.Unmerged(ctx, *wt)
	if err != nil {
		return nil, err
	}
	for _, f := range unmerged {
		if !slices.Contains(files, f) {
			files = append(files, f)
		}
	}
	if left, err := git.ConflictMarkers(ctx, *wt, files); err != nil {
		return nil, err
	} else if len(left) > 0 {
		return nil, apperr.Conflict("conflict markers are left in: %s", strings.Join(left, ", "))
	}
	if busy, err := git.MergeInProgress(ctx, *wt); err != nil {
		return nil, err
	} else if busy {
		if err := git.ConcludeMerge(ctx, *wt); err != nil {
			return nil, fmt.Errorf("commit the merge: %w", err)
		}
	}
	if w.PRURL == "" {
		return m.Collect(ctx, id, "")
	}
	if _, err := m.PullRequest(ctx, id, PRRequest{User: user}); err != nil {
		return nil, err
	}
	if _, err := m.RefreshPR(ctx, id); err != nil && !errors.Is(err, context.Canceled) {
		m.log.Warn("PR state after resolving conflicts not readable", "id", id, "err", err)
	}
	return m.store.GetWorkspace(ctx, id)
}

// AbortBaseMerge undoes a base merge in progress (the conflicts were not resolved).
func (m *Manager) AbortBaseMerge(ctx context.Context, id string) error {
	w, err := m.store.GetWorkspace(ctx, id)
	if err != nil {
		return err
	}
	wt, err := m.worktree(ctx, w, true)
	if err != nil {
		return err
	}
	if busy, err := git.MergeInProgress(ctx, *wt); err != nil || !busy {
		return err
	}
	return git.AbortMerge(ctx, *wt)
}

// mergeInProgress refuses to collect while a base merge waits for its conflicts to be
// resolved: the WIP commit would take the conflict markers as resolved.
func (m *Manager) mergeInProgress(ctx context.Context, wt *git.Worktree) error {
	busy, err := git.MergeInProgress(ctx, *wt)
	if err != nil {
		return err
	}
	if busy {
		return apperr.Conflict("a merge with the base branch is in progress in the workspace – resolve its conflicts first (or let the agent finish)")
	}
	return nil
}

// PendingBaseMerge reports whether a base merge waits in the workspace, and returns the files it
// changes compared to the branch (where conflict markers could be left).
func (m *Manager) PendingBaseMerge(ctx context.Context, id string) (bool, []string, error) {
	w, err := m.store.GetWorkspace(ctx, id)
	if err != nil {
		return false, nil, err
	}
	if !hasWorktree(w) {
		return false, nil, nil
	}
	wt, err := m.worktree(ctx, w, true)
	if err != nil {
		return false, nil, err
	}
	busy, err := git.MergeInProgress(ctx, *wt)
	if err != nil || !busy {
		return false, nil, err
	}
	files, err := git.ChangedAgainstHead(ctx, *wt)
	return true, files, err
}
