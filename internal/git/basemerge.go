package git

import (
	"bytes"
	"context"
	"errors"
	"strings"
)

// Bringing the base branch into a workspace (#128): workspaces have no remote to the main
// repository (ADR-005), so the daemon writes a bundle of the base commit from the trusted main
// repository into the workspace's git directory and fetches it there through the worktree (in
// the container for sandbox workspaces, without hooks).

// FetchRef fetches srcRef of the remote src (name or URL) into dstRef of repo, with the token as
// password over HTTPS if token is set (username: see PushWithToken).
func FetchRef(ctx context.Context, repo, src, srcRef, dstRef, username, token string) error {
	args := []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", "--", src, "+" + srcRef + ":" + dstRef}
	c := Cmd{Dir: repo, Args: args}
	if token != "" {
		c.Args = append([]string{"-c", "credential.helper=", "-c", "credential.helper=" + envAskHelper, "-c", "credential.interactive=never"}, args...)
		c.Env = []string{"ADE_GIT_USER=" + username, "ADE_GIT_TOKEN=" + token, "GIT_ASKPASS=", "SSH_ASKPASS="}
	}
	_, err := Run(ctx, c)
	return err
}

// DeleteRef removes a ref (no error if it is missing).
func DeleteRef(ctx context.Context, repo, ref string) error {
	_, err := Run(ctx, Cmd{Dir: repo, Args: []string{"update-ref", "-d", "--", ref}})
	return err
}

// BundleRef writes a bundle with ref (and its history) of repo to the file dst.
func BundleRef(ctx context.Context, repo, ref, dst string) error {
	_, err := Run(ctx, Cmd{Dir: repo, Args: []string{"bundle", "create", "--quiet", dst, ref}})
	return err
}

// FetchBundle fetches srcRef from the bundle file (path relative to the working tree, so it is
// the same on the host and in the container) into dstRef of the workspace.
func FetchBundle(ctx context.Context, w Worktree, bundle, srcRef, dstRef string) error {
	_, err := Run(ctx, workspaceCmd(w, nil, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules",
		"--", bundle, "+"+srcRef+":"+dstRef))
	return err
}

// StartMerge merges ref into the checked out branch of w without hooks and signature. Without
// conflicts the merge commit is made; with conflicts they stay in the working tree (merge in
// progress) and their files are returned.
func StartMerge(ctx context.Context, w Worktree, ref, message string) (conflicts []string, err error) {
	env := identityEnv(ctx, w)
	_, err = Run(ctx, workspaceCmd(w, env, "-c", "commit.gpgSign=false", "-c", "merge.conflictStyle=merge",
		"merge", "--no-ff", "--no-verify", "--no-edit", "-m", message, ref))
	if err == nil {
		return nil, nil
	}
	if conflicts, uerr := Unmerged(ctx, w); uerr == nil && len(conflicts) > 0 {
		return conflicts, nil
	}
	return nil, err
}

// Unmerged returns the files with unresolved conflicts.
func Unmerged(ctx context.Context, w Worktree) ([]string, error) {
	out, err := Run(ctx, workspaceCmd(w, nil, "diff", "--name-only", "--diff-filter=U", "-z"))
	if err != nil {
		return nil, err
	}
	var files []string
	for _, f := range splitZ(out) {
		if f != "" {
			files = append(files, f)
		}
	}
	return files, nil
}

// MergeInProgress reports whether a merge waits for its commit in w.
func MergeInProgress(ctx context.Context, w Worktree) (bool, error) {
	_, err := Run(ctx, workspaceCmd(w, nil, "rev-parse", "--quiet", "--verify", "MERGE_HEAD"))
	if err == nil {
		return true, nil
	}
	if ExitCode(err) == 1 {
		return false, nil
	}
	return false, err
}

// ErrConflictMarkers reports files that still contain conflict markers.
var ErrConflictMarkers = errors.New("conflict markers left")

// ConflictMarkers returns those of files that still contain conflict markers (lines starting with
// <<<<<<< or >>>>>>>) in the working tree.
func ConflictMarkers(ctx context.Context, w Worktree, files []string) ([]string, error) {
	var left []string
	for _, f := range files {
		data, ok, err := WorktreeBlob(ctx, w, f)
		if err != nil && !errors.Is(err, ErrTooLarge) {
			return nil, err
		}
		if !ok {
			continue // deleted while resolving
		}
		for _, line := range bytes.Split(data, []byte("\n")) {
			if bytes.HasPrefix(line, []byte("<<<<<<< ")) || bytes.HasPrefix(line, []byte(">>>>>>> ")) {
				left = append(left, f)
				break
			}
		}
	}
	return left, nil
}

// ConcludeMerge commits a merge in progress whose conflicts are resolved (all changes staged).
func ConcludeMerge(ctx context.Context, w Worktree) error {
	if _, err := Run(ctx, workspaceCmd(w, nil, "add", "--all", "--", ".")); err != nil {
		return err
	}
	env := identityEnv(ctx, w)
	_, err := Run(ctx, workspaceCmd(w, env, "-c", "commit.gpgSign=false", "commit", "--quiet", "--no-verify", "--no-edit"))
	if err != nil && strings.Contains(err.Error(), "nothing to commit") {
		return nil
	}
	return err
}

// WorktreeIsAncestor is IsAncestor in the workspace w (without its hooks and fsmonitor).
func WorktreeIsAncestor(ctx context.Context, w Worktree, a, b string) (bool, error) {
	_, err := Run(ctx, workspaceCmd(w, nil, "merge-base", "--is-ancestor", a, b))
	if err == nil {
		return true, nil
	}
	if ExitCode(err) == 1 {
		return false, nil
	}
	return false, err
}

// AbortMerge undoes a merge in progress in w.
func AbortMerge(ctx context.Context, w Worktree) error {
	_, err := Run(ctx, workspaceCmd(w, nil, "merge", "--abort"))
	return err
}

// ChangedAgainstHead returns the files of the working tree that differ from HEAD (staged or
// not, without untracked ones).
func ChangedAgainstHead(ctx context.Context, w Worktree) ([]string, error) {
	out, err := Run(ctx, workspaceCmd(w, nil, "diff", "--name-only", "-z", "HEAD"))
	if err != nil {
		return nil, err
	}
	var files []string
	for _, f := range splitZ(out) {
		if f != "" {
			files = append(files, f)
		}
	}
	return files, nil
}
