package trigger

import (
	"context"
	"fmt"
	"strconv"

	"github.com/DavidW475/ade/internal/apperr"
	"github.com/DavidW475/ade/internal/factory"
	"github.com/DavidW475/ade/internal/project"
	"github.com/DavidW475/ade/internal/store"
)

// issueTrigger returns the issue trigger name of project p.
func issueTrigger(p *project.View, name string) (*project.Trigger, error) {
	for i := range p.Config.Triggers {
		t := &p.Config.Triggers[i]
		if t.Name == name {
			if t.GitHubIssues == nil {
				return nil, apperr.Invalid("trigger %s doesn't start runs for issues", name)
			}
			return t, nil
		}
	}
	return nil, apperr.NotFound("project %s has no trigger %s", p.ID, name)
}

// Retried comments on the issue of a triggered run that was retried (#131); its end is reported
// again because RetryRun reset the report (factory.Options.OnRetry).
func (s *Service) Retried(ctx context.Context, run *store.Run, fromStep string) {
	if run.Trigger == "" || run.Closes <= 0 {
		return
	}
	p, err := s.opts.Projects.Get(ctx, run.ProjectID)
	if err != nil || p.Config == nil {
		return
	}
	t, err := issueTrigger(p, run.Trigger)
	if err != nil || !t.GitHubIssues.Comments() {
		return
	}
	msg := fmt.Sprintf("ADE: run `%s` (factory `%s`) continues from step `%s`.", run.ID, run.Factory, fromStep)
	if err := s.comment(ctx, p, run.Closes, msg); err != nil {
		s.log.Warn("comment on issue", "project", p.ID, "issue", run.Closes, "err", err)
	}
}

// RunAgain starts a new run of an issue trigger for an issue whose run ended, with the same
// settings (sandbox, budget, comments, Closes #N), and records it instead of the old one
// (#131). The task and reference come from the old run. by is the user who asks.
func (s *Service) RunAgain(ctx context.Context, projectID, triggerName string, issue int, by string) (*factory.View, error) {
	p, err := s.opts.Projects.Get(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if p.Config == nil {
		return nil, apperr.Invalid("project %s has no valid .ade/project.yaml", projectID)
	}
	t, err := issueTrigger(p, triggerName)
	if err != nil {
		return nil, err
	}
	key := strconv.Itoa(issue)
	tr, err := s.opts.Store.GetTriggerRun(ctx, projectID, triggerName, key)
	if err != nil {
		return nil, apperr.Invalid("trigger %s has no run for issue #%d yet – it starts one at its next check", triggerName, issue)
	}
	old, err := s.opts.Runs.Get(ctx, tr.RunID)
	if err != nil {
		return nil, err
	}
	if store.RunActive(old.Status) {
		return nil, apperr.Conflict("run %s for issue #%d is still %s", old.ID, issue, old.Status)
	}
	v, err := s.startRunAs(ctx, p, t, key, factory.StartRequest{
		Task: old.Task, TriggerRef: old.TriggerRef, Closes: issue, CreatedBy: by,
	}, true)
	if err != nil {
		return v, err
	}
	if t.GitHubIssues.Comments() {
		msg := fmt.Sprintf("ADE: run `%s` of factory `%s` started again (instead of run `%s`). The pull request will follow here when it is done.", v.ID, v.Factory, old.ID)
		if err := s.comment(ctx, p, issue, msg); err != nil {
			s.log.Warn("comment on issue", "project", p.ID, "issue", issue, "err", err)
		}
	}
	return v, nil
}
