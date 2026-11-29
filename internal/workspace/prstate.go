package workspace

import (
	"context"
	"time"

	"github.com/DavidW475/ade/internal/apperr"
	"github.com/DavidW475/ade/internal/scm"
	"github.com/DavidW475/ade/internal/store"
)

// PR follow-up (#128): ADE polls the state of the pull requests it created at the provider.

// DefaultPRPollInterval is the interval of the PR poller.
const DefaultPRPollInterval = 2 * time.Minute

// prPollTimeout limits one round of the poller.
const prPollTimeout = time.Minute

// RefreshPR reads the state of the workspace's pull request from the provider and stores it.
// A merged PR marks the workspace as delivered (merged_at) and, with
// delivery.discard_after_merge, discards it.
func (m *Manager) RefreshPR(ctx context.Context, id string) (*store.Workspace, error) {
	w, err := m.store.GetWorkspace(ctx, id)
	if err != nil {
		return nil, err
	}
	if w.PRURL == "" {
		return nil, apperr.Invalid("workspace %s has no pull request", id)
	}
	p, err := m.store.GetProject(ctx, w.ProjectID)
	if err != nil {
		return nil, err
	}
	// Reading uses the token of whoever created the workspace, else the host's login.
	prov, repo, sctx, _, err := m.provider(ctx, p.ID, p.RepoPath, w.CreatedBy, false)
	if err != nil {
		return nil, err
	}
	pr, err := prov.GetPR(sctx, repo, w.PRURL)
	if err != nil {
		return nil, err
	}
	u := store.WorkspaceUpdate{PR: &store.PRStatus{State: pr.State, Mergeable: pr.Mergeable, Checks: pr.Checks}}
	merged := pr.State == "merged" && w.PRState != "merged"
	if merged && w.MergedAt == nil {
		at := pr.MergedAt
		if at.IsZero() {
			at = time.Now()
		}
		u.MergedAt = &at
	}
	if merged && pr.MergeCommit != "" && w.MergeCommit == "" {
		u.PRMergeCommit = &pr.MergeCommit
	}
	if err := m.store.UpdateWorkspace(ctx, id, u); err != nil {
		return nil, err
	}
	if pr.State != w.PRState || pr.Mergeable != w.PRMergeable || pr.Checks != w.PRChecks {
		m.log.Info("pull request state", "id", id, "state", pr.State, "mergeable", pr.Mergeable, "checks", pr.Checks)
	}
	if merged {
		if v, err := m.projects.Get(ctx, w.ProjectID); err == nil && v.Config != nil && v.Config.DiscardAfterMerge() {
			if err := m.Delete(ctx, id); err != nil {
				m.log.Warn("discard workspace after merge", "id", id, "err", err)
			} else {
				m.log.Info("workspace discarded after the merge of its pull request", "id", id)
				return w, nil
			}
		}
	}
	return m.store.GetWorkspace(ctx, id)
}

// MergePR merges the workspace's pull request at the provider (branch protection and required
// reviews there apply; ADE never merges as an admin) with the SCM token of user (#142).
func (m *Manager) MergePR(ctx context.Context, id, strategy, user string) error {
	w, err := m.store.GetWorkspace(ctx, id)
	if err != nil {
		return err
	}
	if w.PRURL == "" {
		return apperr.Invalid("workspace %s has no pull request", id)
	}
	p, err := m.store.GetProject(ctx, w.ProjectID)
	if err != nil {
		return err
	}
	prov, repo, sctx, _, err := m.provider(ctx, p.ID, p.RepoPath, user, true)
	if err != nil {
		return err
	}
	if err := prov.MergePR(sctx, repo, w.PRURL, scm.MergeOptions{Strategy: strategy}); err != nil {
		return err
	}
	m.log.Info("pull request merged", "id", id, "url", w.PRURL, "strategy", strategy)
	return nil
}

// PollPRs refreshes all open pull requests. Errors (provider not reachable, CLI missing) leave
// the stored state unchanged.
func (m *Manager) PollPRs(ctx context.Context) {
	ws, err := m.store.ListOpenPRWorkspaces(ctx)
	if err != nil {
		m.log.Warn("list open pull requests", "err", err)
		return
	}
	for _, w := range ws {
		if ctx.Err() != nil {
			return
		}
		cctx, cancel := context.WithTimeout(ctx, prPollTimeout)
		if _, err := m.RefreshPR(cctx, w.ID); err != nil {
			m.log.Debug("pull request state not readable", "id", w.ID, "err", err)
		}
		cancel()
	}
}

// StartPRPoller polls the open pull requests at the interval until Close.
func (m *Manager) StartPRPoller(interval time.Duration) {
	if interval <= 0 {
		interval = DefaultPRPollInterval
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-m.ctx.Done():
				return
			case <-t.C:
				m.PollPRs(m.ctx)
			}
		}
	}()
}
