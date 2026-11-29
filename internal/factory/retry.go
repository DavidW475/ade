package factory

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/DavidW475/ade/internal/apperr"
	"github.com/DavidW475/ade/internal/project"
	"github.com/DavidW475/ade/internal/store"
)

// RetryRequest is the body of POST /api/runs/{id}/retry.
type RetryRequest struct {
	// FromStep repeats from this earlier step (empty: the failed step; for a parallel group only
	// its members that didn't finish).
	FromStep string `json:"from_step,omitempty"`
	// AddBudgetUSD raises the run's budget (needed when it is used up).
	AddBudgetUSD float64 `json:"add_budget_usd,omitempty"`
	// By is the user who retries (set by the API).
	By string `json:"-"`
}

// Retry continues a failed or canceled run in its workspace (#131): it keeps ID, inputs,
// artifacts and costs, repeats the failed step (or from FromStep on) with new sessions and goes
// on from there. Done steps before stay done, approved gates stay approved.
func (r *Runner) Retry(ctx context.Context, id string, req RetryRequest) (*View, error) {
	unlock := r.lock(id)
	defer unlock()
	run, err := r.opts.Store.GetRun(ctx, id)
	if err != nil {
		return nil, err
	}
	if store.RunActive(run.Status) {
		return nil, apperr.Conflict("run %s is still %s", id, run.Status)
	}
	if run.Status != store.RunFailed && run.Status != store.RunCanceled {
		return nil, apperr.Invalid("only failed or canceled runs can be retried (run %s is %s)", id, run.Status)
	}
	if run.WorkspaceID == "" {
		return nil, apperr.Invalid("run %s has no workspace – start a new run", id)
	}
	if _, err := r.opts.Store.GetWorkspace(ctx, run.WorkspaceID); errors.Is(err, apperr.ErrNotFound) {
		return nil, apperr.Invalid("the workspace of run %s was discarded – start a new run", id)
	} else if err != nil {
		return nil, err
	}
	if req.AddBudgetUSD < 0 || req.AddBudgetUSD > project.MaxBudgetUSD || math.IsNaN(req.AddBudgetUSD) {
		return nil, apperr.Invalid("add_budget_usd: between 0 and %.0f", project.MaxBudgetUSD)
	}
	if req.AddBudgetUSD > 0 && run.BudgetUSD == 0 {
		return nil, apperr.Invalid("run %s has no budget to raise", id)
	}
	if run.BudgetUSD > 0 && run.CostUSD >= run.BudgetUSD+req.AddBudgetUSD {
		return nil, apperr.Conflict("the run's budget (%s of %s) is used up – retry with more budget (add_budget_usd)",
			usdText(run.CostUSD), usdText(run.BudgetUSD+req.AddBudgetUSD))
	}

	cur := min(run.Current, len(run.Steps)-1)
	if cur < 0 {
		return nil, apperr.Invalid("run %s has no steps", id)
	}
	group := current(&store.Run{Current: cur, Steps: run.Steps})
	from, positions := groupStart(run, cur), []int(nil)
	fromName := run.Steps[from].Name
	if req.FromStep == "" {
		// The failed step; of a group only the members that didn't finish.
		for _, st := range group {
			if len(group) == 1 || !store.StepFinished(st.Status) {
				positions = append(positions, st.Index)
			}
		}
	} else {
		p := -1
		for _, st := range run.Steps {
			if st.Name == req.FromStep {
				p = st.Index
			}
		}
		if p < 0 {
			return nil, apperr.Invalid("run %s has no step %q", id, req.FromStep)
		}
		if p > cur {
			return nil, apperr.Invalid("step %s hasn't run yet – retry from the failed step or an earlier one", req.FromStep)
		}
		from, fromName = groupStart(run, p), req.FromStep
		last := cur
		for _, st := range group {
			last = max(last, st.Index)
		}
		for pos := from; pos <= last; pos++ {
			positions = append(positions, pos)
		}
	}
	// A failed role's agent may still be waiting in the workspace; the new pass starts a new
	// session there.
	for _, pos := range positions {
		if sid := run.Steps[pos].SessionID; sid != "" {
			if _, err := r.opts.Agents.Stop(ctx, sid); err != nil && !errors.Is(err, apperr.ErrNotFound) && !errors.Is(err, apperr.ErrConflict) {
				return nil, fmt.Errorf("stop the session of step %s: %w", run.Steps[pos].Name, err)
			}
		}
	}
	if err := r.opts.Store.RetryRun(ctx, id, from, positions, store.RunRetry{
		FromStep: fromName, PrevStatus: run.Status, PrevError: run.Error, By: req.By, AddedBudgetUSD: req.AddBudgetUSD,
	}); err != nil {
		return nil, err
	}
	r.log.Info("run retried", "run", id, "from", fromName, "steps", len(positions), "by", req.By)
	r.mu.Lock()
	onRetry := r.opts.OnRetry
	r.mu.Unlock()
	if onRetry != nil {
		go onRetry(context.WithoutCancel(ctx), run, fromName) // gh may take a while
	}
	r.kick(id)
	return r.Get(ctx, id)
}

// groupStart returns the first position of the parallel group of pos (pos itself otherwise).
func groupStart(run *store.Run, pos int) int {
	if g := run.Steps[pos].Group; g != nil {
		return *g
	}
	return pos
}

func usdText(v float64) string { return fmt.Sprintf("$%.2f", v) }

// SetOnRetry sets Options.OnRetry (the trigger service is created after the runner).
func (r *Runner) SetOnRetry(fn func(ctx context.Context, run *store.Run, fromStep string)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.opts.OnRetry = fn
}
