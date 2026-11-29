package factory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/DavidW475/ade/internal/git"
	"github.com/DavidW475/ade/internal/project"
	"github.com/DavidW475/ade/internal/risk"
	"github.com/DavidW475/ade/internal/store"
)

// Auto-merge (M14, #137, ADR-033): the project's auto_merge policy approves the last human gate
// before pull_request when every condition holds; after the PR ADE waits for its checks and
// merges it through the provider. Otherwise everything stays as without a policy.

// autoMergeDecision is the evaluation of the policy at the gate (shown on the gate card).
type autoMergeDecision struct {
	// Eligible: every condition held, the gate is approved by the policy.
	Eligible bool `json:"eligible"`
	// Held are the conditions that held, Missing those that didn't (empty if Eligible).
	Held    []string `json:"held,omitempty"`
	Missing []string `json:"missing,omitempty"`
}

// DefaultPRCheckInterval is how often a run waiting for auto-merge reads the PR state.
const DefaultPRCheckInterval = 30 * time.Second

// noChecksGrace is how long ADE waits for the provider to report any check of a new PR.
const noChecksGrace = 10 * time.Minute

// policyGate reports whether def is the gate that approves the pull request: the last human
// gate without a condition before action: pull_request, with no writing role in between.
func policyGate(f *Factory, def *Step) bool {
	if def == nil || def.Kind() != KindGate || def.When != "" {
		return false
	}
	flat := f.Flat()
	if len(flat) == 0 || flat[len(flat)-1].Kind() != KindAction {
		return false
	}
	last := -1
	for _, s := range flat[:len(flat)-1] {
		if s.Kind() == KindGate && s.When == "" {
			last = s.Pos
		}
	}
	if last < 0 || flat[last].Step.Step != def.Step {
		return false
	}
	return reviewedBefore(f, flat, len(flat)-1)
}

// autoMergeAllowed checks the daemon-wide switches (config.yaml, pause in the dashboard).
func (r *Runner) autoMergeAllowed(ctx context.Context) error {
	if r.opts.AutoMergeAllowed == nil {
		return nil
	}
	return r.opts.AutoMergeAllowed(ctx)
}

// evalAutoMerge evaluates the project's policy for the gate.
func (r *Runner) evalAutoMerge(ctx context.Context, run *store.Run, f *Factory, st store.RunStep, d *gateDetail) *autoMergeDecision {
	p, err := r.opts.Projects.Get(ctx, run.ProjectID)
	if err != nil || p.Config.AutoMergeOn() == nil {
		return nil
	}
	pol := p.Config.AutoMergeOn()
	dec := &autoMergeDecision{}
	check := func(ok bool, held, missing string) {
		if ok {
			dec.Held = append(dec.Held, held)
		} else {
			dec.Missing = append(dec.Missing, missing)
		}
	}
	if err := r.autoMergeAllowed(ctx); err != nil {
		check(false, "", err.Error())
	}
	if len(pol.Factories) > 0 {
		check(slices.Contains(pol.Factories, run.Factory), "factory "+run.Factory+" is covered",
			"the policy doesn't cover factory "+run.Factory)
	}
	if d.Risk == nil {
		check(false, "", "risk not assessable")
	} else {
		check(risk.Rank(d.Risk.Level) >= 0 && risk.Rank(d.Risk.Level) <= risk.Rank(pol.MaxRisk),
			fmt.Sprintf("risk %s (at most %s)", d.Risk.Level, pol.MaxRisk),
			fmt.Sprintf("risk %s is above %s", d.Risk.Level, pol.MaxRisk))
	}
	// Workflows and .ade/ are critical anyway; this keeps it true if the risk rules change.
	check(len(d.Sensitive) == 0, "no workflows or .ade/ changed", "workflows or .ade/ changed")
	if pol.NeedChecks() {
		res, err := r.requireChecks(ctx, run, f)
		switch {
		case err != nil:
			check(false, "", err.Error())
		case res == nil:
			check(false, "", "the factory has no gate: checks")
		case res.Skipped != "":
			check(false, "", "no checks ran ("+res.Skipped+")")
		default:
			check(true, fmt.Sprintf("%d checks passed", len(res.Checks)), "")
		}
	}
	if pol.Require.Review != "" {
		ok, err := r.cond(ctx, run, f, pol.Require.Review)
		switch {
		case err != nil:
			check(false, "", fmt.Sprintf("review condition %q: %v", pol.Require.Review, err))
		default:
			check(ok, pol.Require.Review, pol.Require.Review+" is false")
		}
	}
	// A human who denied this gate before gave feedback; they decide again themselves.
	if st.Iteration > 1 {
		check(false, "", "the gate was denied by a human in an earlier pass")
	}
	dec.Eligible = len(dec.Missing) == 0
	return dec
}

// policyApproved reports whether the run's latest approved gate was approved by the policy.
func (r *Runner) policyApproved(ctx context.Context, run *store.Run) bool {
	var last *store.RunStep
	execs := run.Executions()
	for i := range execs {
		if execs[i].Kind == KindGate && execs[i].Status == store.StepDone && execs[i].ApprovalID != "" {
			last = &execs[i]
		}
	}
	if last == nil {
		return false
	}
	a, err := r.opts.Store.GetApproval(ctx, last.ApprovalID)
	return err == nil && a.DecidedBy == store.DecidedByPolicy
}

// awaitMerge waits for the checks of the run's pull request and merges it. Returns without
// waiting; the runner comes back at the next tick.
func (r *Runner) awaitMerge(ctx context.Context, run *store.Run, st store.RunStep) error {
	r.mu.Lock()
	if r.prChecked == nil {
		r.prChecked = map[string]time.Time{}
	}
	last := r.prChecked[run.ID]
	interval := r.opts.PRCheckInterval
	if interval <= 0 {
		interval = DefaultPRCheckInterval
	}
	if time.Since(last) < interval {
		r.mu.Unlock()
		return nil
	}
	r.prChecked[run.ID] = time.Now()
	r.mu.Unlock()

	finish := func(msg string) error {
		r.mu.Lock()
		delete(r.prChecked, run.ID)
		r.mu.Unlock()
		if err := r.opts.Store.UpdateRunStep(ctx, run.ID, st.Row, store.StepUpdate{Status: store.Ptr(store.StepDone), Error: &msg, Ended: true}); err != nil {
			return err
		}
		r.log.Info("auto-merge finished", "run", run.ID, "result", msg)
		r.endRun(ctx, run, store.RunDone, "")
		return nil
	}
	stop := func(why string) error {
		return finish("auto-merge stopped: " + why + " – the pull request is left for a human")
	}

	p, err := r.opts.Projects.Get(ctx, run.ProjectID)
	if err != nil {
		return err
	}
	pol := p.Config.AutoMergeOn()
	if pol == nil {
		return stop("the auto_merge policy was switched off")
	}
	if err := r.autoMergeAllowed(ctx); err != nil {
		return stop(err.Error())
	}
	waited := time.Duration(0)
	if st.StartedAt != nil {
		waited = time.Since(*st.StartedAt)
	}
	w, err := r.opts.Workspaces.RefreshPR(ctx, run.WorkspaceID)
	if err != nil {
		if waited > pol.CIWait() {
			return stop("PR state not readable: " + err.Error())
		}
		r.log.Warn("auto-merge: PR state not readable", "run", run.ID, "err", err)
		return nil
	}
	switch {
	case w.PRState == "merged":
		return finish("pull request merged")
	case w.PRState == "closed":
		return finish("pull request closed without merge")
	case w.PRMergeable == "conflicting":
		return stop("the pull request has conflicts")
	case w.PRChecks == "failure":
		return stop("the pull request's checks failed")
	}
	if waited > pol.CIWait() {
		return stop(fmt.Sprintf("the checks didn't finish within %s", pol.CIWait()))
	}
	if pol.NeedCI() {
		switch w.PRChecks {
		case "pending":
			return r.waitMsg(ctx, run, st, "auto-merge: waiting for the pull request's checks")
		case "":
			if waited > noChecksGrace {
				return stop("the provider reports no checks for the pull request (require.ci)")
			}
			return r.waitMsg(ctx, run, st, "auto-merge: waiting for the pull request's checks to start")
		}
	}
	if w.PRMergeable != "mergeable" {
		return r.waitMsg(ctx, run, st, "auto-merge: waiting until the provider has computed mergeability")
	}
	if err := r.opts.Workspaces.MergePR(ctx, run.WorkspaceID, pol.Strategy, run.CreatedBy); err != nil {
		if errors.Is(err, context.Canceled) {
			return err
		}
		return stop("merge refused: " + err.Error())
	}
	actx := store.WithAuditActor(ctx, store.AuditActor{Kind: store.ActorPolicy})
	if err := r.opts.Store.Audit(actx, "workspace.merge_pr", "workspace:"+run.WorkspaceID, run.ProjectID,
		map[string]any{"run": run.ID, "strategy": strategyName(pol), "on_behalf_of": run.CreatedBy}); err != nil {
		r.log.Error("write audit log", "run", run.ID, "err", err)
	}
	if _, err := r.opts.Workspaces.RefreshPR(ctx, run.WorkspaceID); err != nil {
		r.log.Warn("auto-merge: PR state after the merge not readable", "run", run.ID, "err", err)
	}
	return finish("merged automatically by the auto_merge policy (" + strategyName(pol) + ")")
}

func strategyName(pol *project.AutoMerge) string {
	if pol.Strategy == "" {
		return "merge"
	}
	return pol.Strategy
}

// waitMsg stores what the step is waiting for (shown on the run page).
func (r *Runner) waitMsg(ctx context.Context, run *store.Run, st store.RunStep, msg string) error {
	if st.Error == msg {
		return nil
	}
	return r.opts.Store.UpdateRunStep(ctx, run.ID, st.Row, store.StepUpdate{Error: &msg})
}

// autoMergeReason is the reason stored on the policy's approval.
func autoMergeReason(d *autoMergeDecision) string {
	return "approved by the auto_merge policy: " + strings.Join(d.Held, "; ")
}

// AutoMergeEntry is a gate approved by the auto_merge policy and what became of its PR.
type AutoMergeEntry struct {
	ApprovalID  string    `json:"approval_id"`
	RunID       string    `json:"run_id"`
	ProjectID   string    `json:"project_id"`
	WorkspaceID string    `json:"workspace_id"`
	Factory     string    `json:"factory"`
	Task        string    `json:"task,omitempty"`
	DecidedAt   time.Time `json:"decided_at"`
	// Reason lists the conditions that held.
	Reason string `json:"reason"`
	Risk   string `json:"risk,omitempty"`
	PRURL  string `json:"pr_url,omitempty"`
	// Result: merged (by ADE), merged_elsewhere, stopped, waiting or closed.
	Result string `json:"result"`
	// Message is the final message of the pull_request step (e.g. why auto-merge stopped).
	Message     string `json:"message,omitempty"`
	MergeCommit string `json:"merge_commit,omitempty"`
	// Reverted: a commit on the base branch reverts the merge commit.
	Reverted bool `json:"reverted,omitempty"`
}

// AutoMergeSummary counts the policy decisions of a period.
type AutoMergeSummary struct {
	Since    time.Time `json:"since"`
	Approved int       `json:"approved"`
	Merged   int       `json:"merged"`
	Stopped  int       `json:"stopped"`
	Waiting  int       `json:"waiting"`
	Reverted int       `json:"reverted"`
	// RunsDone are all finished runs with a pull request in the period (with and without
	// auto-merge).
	RunsDone int `json:"runs_done"`
}

// AutoMerges lists the gates approved by the policy since since (projectID empty: all).
func (r *Runner) AutoMerges(ctx context.Context, projectID string, since time.Time) ([]AutoMergeEntry, AutoMergeSummary, error) {
	sum := AutoMergeSummary{Since: since}
	as, err := r.opts.Store.ListApprovals(ctx, store.ApprovalFilter{ProjectID: projectID, DecidedBy: store.DecidedByPolicy, Since: since, Limit: 500})
	if err != nil {
		return nil, sum, err
	}
	out := []AutoMergeEntry{}
	for _, a := range as {
		var d gateDetail
		_ = json.Unmarshal(a.Detail, &d)
		e := AutoMergeEntry{ApprovalID: a.ID, RunID: d.RunID, ProjectID: a.ProjectID, WorkspaceID: a.WorkspaceID,
			Factory: d.Factory, Task: firstLine(d.Task), Reason: a.Reason, Result: "waiting"}
		if a.DecidedAt != nil {
			e.DecidedAt = *a.DecidedAt
		}
		if d.Risk != nil {
			e.Risk = d.Risk.Level
		}
		if run, err := r.opts.Store.GetRun(ctx, d.RunID); err == nil && len(run.Steps) > 0 {
			last := run.Steps[len(run.Steps)-1]
			e.Message = last.Error
			switch {
			case strings.HasPrefix(last.Error, "merged automatically"):
				e.Result = "merged"
			case strings.HasPrefix(last.Error, "auto-merge stopped"):
				e.Result = "stopped"
			case last.Error == "pull request merged":
				e.Result = "merged_elsewhere"
			case strings.HasPrefix(last.Error, "pull request closed"):
				e.Result = "closed"
			}
		}
		if w, err := r.opts.Store.GetWorkspace(ctx, a.WorkspaceID); err == nil {
			e.PRURL, e.MergeCommit = w.PRURL, w.MergeCommit
			if e.MergeCommit != "" {
				if p, err := r.opts.Store.GetProject(ctx, w.ProjectID); err == nil {
					e.Reverted = git.Reverted(ctx, p.RepoPath, e.MergeCommit, w.BaseBranch, "origin/"+w.BaseBranch)
				}
			}
		}
		sum.Approved++
		switch e.Result {
		case "merged", "merged_elsewhere":
			sum.Merged++
		case "stopped", "closed":
			sum.Stopped++
		default:
			sum.Waiting++
		}
		if e.Reverted {
			sum.Reverted++
		}
		out = append(out, e)
	}
	runs, err := r.opts.Store.ListRuns(ctx, store.RunFilter{ProjectID: projectID, Limit: 1000})
	if err == nil {
		for _, run := range runs {
			if run.Status == store.RunDone && run.EndedAt != nil && !run.EndedAt.Before(since) && hasAction(run) {
				sum.RunsDone++
			}
		}
	}
	return out, sum, nil
}

func hasAction(run *store.Run) bool {
	return slices.ContainsFunc(run.Steps, func(s store.RunStep) bool { return s.Kind == KindAction })
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if r := []rune(s); len(r) > 120 {
		s = string(r[:120]) + "…"
	}
	return s
}
