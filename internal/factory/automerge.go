package factory

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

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
	if err := r.opts.Workspaces.MergePR(ctx, run.WorkspaceID, pol.Strategy); err != nil {
		if errors.Is(err, context.Canceled) {
			return err
		}
		return stop("merge refused: " + err.Error())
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
