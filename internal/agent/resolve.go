package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/DavidW475/ade/internal/agent/adapter"
	"github.com/DavidW475/ade/internal/store"
	"github.com/DavidW475/ade/internal/workspace"
)

// ResolveResult is the answer of ResolveConflicts.
type ResolveResult struct {
	workspace.BaseMerge
	// Session resolves the conflicts (nil: the merge had none and is delivered).
	Session *store.Session `json:"session,omitempty"`
	// Workspace is the state after a merge without conflicts.
	Workspace *store.Workspace `json:"workspace,omitempty"`
}

// resolvePoll is how often the end of a resolve session's turn is checked.
var resolvePoll = 2 * time.Second

// ResolveConflicts merges the current base branch into the workspace (#128). Without conflicts
// the result is delivered right away (pushed again if there is a pull request). With conflicts an
// agent session gets the instruction to resolve them; when its turn ends, ADE checks that no
// conflicts are left, commits the merge, collects and pushes again. user is the acting user
// (SCM token, session owner).
func (m *Manager) ResolveConflicts(ctx context.Context, workspaceID, user string) (*ResolveResult, error) {
	if _, err := m.opts.Workspaces.Get(ctx, workspaceID); err != nil {
		return nil, err
	}
	if err := m.WorkspaceBusy(ctx, workspaceID); err != nil {
		return nil, err
	}
	if err := m.stopIdleAgents(ctx, workspaceID); err != nil {
		return nil, err
	}
	// A merge already waits (e.g. resolved by hand in the IDE): finish it.
	if pending, files, err := m.opts.Workspaces.PendingBaseMerge(ctx, workspaceID); err != nil {
		return nil, err
	} else if pending {
		w, err := m.opts.Workspaces.FinishBaseMerge(ctx, workspaceID, user, files)
		if err != nil {
			return nil, err
		}
		return &ResolveResult{BaseMerge: workspace.BaseMerge{Base: w.BaseBranch}, Workspace: w}, nil
	}
	bm, err := m.opts.Workspaces.StartBaseMerge(ctx, workspaceID, user)
	if err != nil {
		return nil, err
	}
	res := &ResolveResult{BaseMerge: *bm}
	if len(bm.Conflicts) == 0 {
		if res.Workspace, err = m.opts.Workspaces.FinishBaseMerge(ctx, workspaceID, user, nil); err != nil {
			return nil, err
		}
		return res, nil
	}
	start := StartRequest{WorkspaceID: workspaceID, Task: "Resolve merge conflicts with " + bm.Base, CreatedBy: user}
	if err := m.lastAgentSettings(ctx, &start); err != nil {
		return nil, err
	}
	sess, err := m.start(ctx, start, startExtra{Role: workspace.RoleResolve, Prompt: ResolvePrompt(bm.Base, bm.Conflicts)})
	if err != nil {
		// Leave the workspace as it was: no half merge without anybody resolving it.
		if aerr := m.opts.Workspaces.AbortBaseMerge(context.WithoutCancel(ctx), workspaceID); aerr != nil {
			m.log.Warn("abort the base merge", "workspace", workspaceID, "err", aerr)
		}
		return nil, err
	}
	res.Session = sess
	m.log.Info("resolve session started", "id", sess.ID, "workspace", workspaceID, "conflicts", len(bm.Conflicts))
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.finishResolve(sess.ID, workspaceID, user, bm.Conflicts)
	}()
	return res, nil
}

// finishResolve waits until the resolve session's turn is over and then completes the merge.
func (m *Manager) finishResolve(sessionID, workspaceID, user string, files []string) {
	t := time.NewTicker(resolvePoll)
	defer t.Stop()
	for working := true; working; {
		select {
		case <-m.ctx.Done():
			return
		case <-t.C:
		}
		s, err := m.opts.Store.GetSession(m.ctx, sessionID)
		if err != nil {
			return
		}
		// Idle (turn over) or ended; a paused session (budget) waits for its approval.
		working = s.Status == store.SessionStarting || s.Status == store.SessionRunning || s.Status == store.SessionPaused
	}
	ctx, cancel := context.WithTimeout(m.ctx, 10*time.Minute)
	defer cancel()
	w, err := m.opts.Workspaces.FinishBaseMerge(ctx, workspaceID, user, files)
	if err != nil {
		m.log.Warn("resolve conflicts not finished", "session", sessionID, "workspace", workspaceID, "err", err)
		m.emit(sessionID, adapter.TypeError, adapter.Error{Message: "merge not completed: " + err.Error() +
			" – tell the agent what is left, or resolve it in the IDE and choose “Resolve conflicts” again"})
		return
	}
	msg := "Merge completed and collected."
	if w.PRURL != "" {
		msg = "Merge completed and pushed to the pull request " + w.PRURL + "."
	}
	m.emit(sessionID, adapter.TypeMessage, adapter.Message{Role: "system", Text: msg})
}

// ResolvePrompt is the instruction of a resolve session.
func ResolvePrompt(base string, conflicts []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "ADE has merged the current %s into this branch. The merge has conflicts that you need to resolve.\n\n", base)
	b.WriteString("## Files with conflicts\n\n")
	for i, f := range conflicts {
		if i == 200 {
			fmt.Fprintf(&b, "- … and %d more (`git diff --name-only --diff-filter=U`)\n", len(conflicts)-200)
			break
		}
		fmt.Fprintf(&b, "- %s\n", f)
	}
	b.WriteString(`
## What to do

1. Resolve every conflict: keep the intent of both sides – the changes of this branch and those that came with ` + base + `. Remove all conflict markers.
2. Build and run the tests, and fix what the merge broke.
3. Stage the files (` + "`git add`" + `) and conclude the merge with ` + "`git commit --no-edit`" + `.

Don't push and don't rebase; ADE delivers the result when you are done.
`)
	return b.String()
}
