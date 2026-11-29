package factory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/DavidW475/ade/internal/apperr"
	"github.com/DavidW475/ade/internal/project"
	"github.com/DavidW475/ade/internal/store"
	"github.com/DavidW475/ade/internal/workspace"
)

// Checks gate (gate: checks, #130, ADR-031): the daemon runs the project's quality commands in
// the workspace. No LLM decides whether they passed.

// ChecksResult is the artifact checks.json.
type ChecksResult struct {
	Passed bool                    `json:"passed"`
	Checks []workspace.CheckResult `json:"checks"`
	// State is the fingerprint of the workspace's changes after the checks ran
	// (workspace.Manager.State); a pull request needs the same state.
	State string `json:"state"`
	// Skipped is set if the project has no checks (the gate passes without running anything).
	Skipped string `json:"skipped,omitempty"`
}

// Failed returns the names of the failed checks.
func (c *ChecksResult) Failed() []string {
	var out []string
	for _, r := range c.Checks {
		if !r.Passed {
			out = append(out, r.Name)
		}
	}
	return out
}

// checksJob is a running checks gate; the runner polls it on the next advance.
type checksJob struct {
	cancel context.CancelFunc
	done   chan struct{}
	res    *ChecksResult
	err    error
}

func checksKey(run *store.Run, st store.RunStep) string { return fmt.Sprintf("%s/%d", run.ID, st.Row) }

// selectChecks returns the checks of a gate from the project configuration.
func selectChecks(cfg *project.Config, def *Step) ([]project.Check, error) {
	if cfg == nil || len(cfg.Checks) == 0 {
		return nil, nil
	}
	if len(def.Checks) == 0 {
		return cfg.Checks, nil
	}
	var out []project.Check
	for _, name := range def.Checks {
		c := cfg.FindCheck(name)
		if c == nil {
			return nil, apperr.Invalid("step %s: check %s is not defined under checks in %s", def.Step, name, project.ConfigFile)
		}
		out = append(out, *c)
	}
	return out, nil
}

// validateChecks checks at start: every gate: checks only names existing checks, and with
// checks_required (or for triggered runs of a project with checks) a pull request needs a
// checks gate.
func validateChecks(f *Factory, cfg *project.Config, triggered bool) error {
	hasGate, hasPR := false, false
	for _, s := range f.Flat() {
		switch s.Kind() {
		case KindChecks:
			hasGate = true
			if _, err := selectChecks(cfg, s.Step); err != nil {
				return err
			}
			if len(s.Checks) > 0 && (cfg == nil || len(cfg.Checks) == 0) {
				return apperr.Invalid("step %s names checks, but %s has none", s.Step.Step, project.ConfigFile)
			}
		case KindAction:
			hasPR = true
		}
	}
	required := cfg != nil && (cfg.ChecksRequired || (triggered && len(cfg.Checks) > 0))
	if hasPR && required && !hasGate {
		why := "checks_required is set in " + project.ConfigFile
		if !cfg.ChecksRequired {
			why = "the run is started automatically and the project defines checks"
		}
		return apperr.Invalid("factory %s creates a pull request without a gate: checks step, but %s", f.Name, why)
	}
	return nil
}

// startChecks starts the checks of the step in the background.
func (r *Runner) startChecks(ctx context.Context, run *store.Run, st store.RunStep, def *Step) error {
	p, err := r.opts.Projects.Get(ctx, run.ProjectID)
	if err != nil {
		return err
	}
	checks, err := selectChecks(p.Config, def)
	if err != nil {
		return err
	}
	if err := r.opts.Store.UpdateRunStep(ctx, run.ID, st.Row, store.StepUpdate{Status: store.Ptr(store.StepRunning), Started: st.StartedAt == nil, Error: store.Ptr("")}); err != nil {
		return err
	}
	jctx, cancel := context.WithCancel(r.ctx)
	job := &checksJob{cancel: cancel, done: make(chan struct{})}
	key := checksKey(run, st)
	r.mu.Lock()
	if r.checks == nil {
		r.checks = map[string]*checksJob{}
	}
	r.checks[key] = job
	r.wg.Add(1)
	r.mu.Unlock()
	runID, wsID := run.ID, run.WorkspaceID
	r.log.Info("checks started", "run", runID, "step", st.Name, "checks", len(checks))
	go func() {
		defer r.wg.Done()
		defer close(job.done)
		defer cancel()
		res := &ChecksResult{Passed: true, Checks: []workspace.CheckResult{}}
		if len(checks) == 0 {
			res.Skipped = "no checks in " + project.ConfigFile
		}
		for _, c := range checks {
			cr, err := r.opts.Workspaces.RunCheck(jctx, wsID, c.Name, c.Run, c.CheckTimeout())
			if err != nil {
				job.err = err
				r.kick(runID)
				return
			}
			res.Checks = append(res.Checks, *cr)
			res.Passed = res.Passed && cr.Passed
		}
		res.State, job.err = r.opts.Workspaces.State(jctx, wsID)
		job.res = res
		r.kick(runID)
	}()
	return nil
}

// pollChecks evaluates a finished checks job: passed → next step, failed → jump back
// (on_fail) or fail. Without a job (daemon restart) the checks run again.
func (r *Runner) pollChecks(ctx context.Context, run *store.Run, st store.RunStep, def *Step) (bool, error) {
	key := checksKey(run, st)
	r.mu.Lock()
	job := r.checks[key]
	r.mu.Unlock()
	if job == nil {
		r.log.Info("checks interrupted, running them again", "run", run.ID, "step", st.Name)
		return false, r.startChecks(ctx, run, st, def)
	}
	select {
	case <-job.done:
	default:
		return false, nil
	}
	r.mu.Lock()
	delete(r.checks, key)
	r.mu.Unlock()
	if job.err != nil {
		if errors.Is(job.err, context.Canceled) {
			return false, nil
		}
		return false, fmt.Errorf("checks: %w", job.err)
	}
	data, _ := json.MarshalIndent(job.res, "", "  ")
	if err := r.writeArtifact(run.ID, ChecksArtifact, st.Iteration, string(data)); err != nil {
		return false, err
	}
	if job.res.Passed {
		msg := ""
		if job.res.Skipped != "" {
			msg = "skipped: " + job.res.Skipped
		}
		if err := r.opts.Store.UpdateRunStep(ctx, run.ID, st.Row, store.StepUpdate{Status: store.Ptr(store.StepDone), Error: &msg, Ended: true}); err != nil {
			return false, err
		}
		r.log.Info("checks passed", "run", run.ID, "step", st.Name)
		return true, nil
	}
	failed := strings.Join(job.res.Failed(), ", ")
	r.log.Info("checks failed", "run", run.ID, "step", st.Name, "failed", failed)
	reason := "checks failed: " + failed
	if def.OnFail != nil {
		if st.Iteration < def.Iterations() {
			return true, r.loop(ctx, run, st, def.OnFail.Goto, reason)
		}
		if def.OnExhausted == ExhaustedContinue {
			msg := fmt.Sprintf("%s after %d passes – continuing", reason, st.Iteration)
			if err := r.opts.Store.UpdateRunStep(ctx, run.ID, st.Row, store.StepUpdate{Status: store.Ptr(store.StepDone), Error: &msg, Ended: true}); err != nil {
				return false, err
			}
			return true, nil
		}
		return false, fmt.Errorf("%s (still after %d passes)", reason, st.Iteration)
	}
	return false, errors.New(reason)
}

// cancelChecks stops running checks of a run.
func (r *Runner) cancelChecks(runID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, j := range r.checks {
		if strings.HasPrefix(k, runID+"/") {
			j.cancel()
		}
	}
}

// latestChecks returns the result of the latest finished checks gate of the run (nil: none).
func (r *Runner) latestChecks(run *store.Run) *ChecksResult {
	var last *store.RunStep
	execs := run.Executions()
	for i := range execs {
		if execs[i].Kind == KindChecks && store.StepFinished(execs[i].Status) && execs[i].Status != store.StepSkipped {
			last = &execs[i]
		}
	}
	if last == nil {
		return nil
	}
	data, err := os.ReadFile(r.iterationPath(run.ID, ChecksArtifact, last.Iteration))
	if err != nil {
		return nil
	}
	var res ChecksResult
	if json.Unmarshal(data, &res) != nil {
		return nil
	}
	return &res
}

// requireChecks refuses a pull request if the factory has a checks gate whose latest result
// didn't pass or no longer matches the workspace's changes.
func (r *Runner) requireChecks(ctx context.Context, run *store.Run, f *Factory) (*ChecksResult, error) {
	if !slices.ContainsFunc(f.Flat(), func(s FlatStep) bool { return s.Kind() == KindChecks }) {
		return nil, nil
	}
	res := r.latestChecks(run)
	if res == nil {
		return nil, errors.New("pull request refused: the checks gate has no result")
	}
	if !res.Passed {
		return nil, fmt.Errorf("pull request refused: checks failed (%s)", strings.Join(res.Failed(), ", "))
	}
	if res.Skipped != "" {
		return res, nil
	}
	state, err := r.opts.Workspaces.State(ctx, run.WorkspaceID)
	if err != nil {
		return nil, fmt.Errorf("check workspace state: %w", err)
	}
	if state != res.State {
		return nil, errors.New("pull request refused: the workspace changed after the checks passed")
	}
	return res, nil
}

// checksTable is the checks section of the PR description.
func checksTable(res *ChecksResult) string {
	if res == nil {
		return ""
	}
	if res.Skipped != "" {
		return "## Checks\n\nNone (" + res.Skipped + ").\n\n"
	}
	var b strings.Builder
	b.WriteString("## Checks\n\nRun by ADE in the workspace:\n\n| Check | Command | Result | Duration |\n|---|---|---|---|\n")
	for _, c := range res.Checks {
		mark := "✅ passed"
		if !c.Passed {
			mark = fmt.Sprintf("❌ exit %d", c.ExitCode)
		}
		fmt.Fprintf(&b, "| %s | `%s` | %s | %s |\n", c.Name, strings.ReplaceAll(c.Command, "|", "\\|"), mark,
			(time.Duration(c.DurationMS) * time.Millisecond).Round(time.Second))
	}
	return b.String() + "\n"
}
