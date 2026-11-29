package trigger

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/DavidW475/ade/internal/factory"
	"github.com/DavidW475/ade/internal/project"
	"github.com/DavidW475/ade/internal/scm"
)

// maxIssueText limits the text of an issue in the task.
const maxIssueText = 64 << 10

// pollIssues starts a run for every open issue with the label that has no run yet.
func (s *Service) pollIssues(ctx context.Context, p *project.View, t *project.Trigger) error {
	g := t.GitHubIssues
	prov, repo, err := s.provider(ctx, p)
	if err != nil {
		return err
	}
	issues, err := prov.ListIssues(ctx, repo, scm.IssueQuery{Label: g.Label, Limit: 100, States: g.States, Types: g.Types})
	if err != nil {
		return err
	}
	sort.Slice(issues, func(i, j int) bool { return issues[i].Number < issues[j].Number })
	started := 0
	var errs []string
	for _, is := range issues {
		if started >= maxStartsPerPoll || ctx.Err() != nil {
			break
		}
		key := strconv.Itoa(is.Number)
		if has, err := s.opts.Store.HasTriggerRun(ctx, p.ID, t.Name, key); err != nil || has {
			continue
		}
		if len(g.Authors) > 0 && !slices.ContainsFunc(g.Authors, func(a string) bool { return strings.EqualFold(a, is.Author) }) {
			continue
		}
		v, err := s.startRun(ctx, p, t, key, factory.StartRequest{
			Task: issueTask(prov.Kind(), is), TriggerRef: is.URL, Closes: is.Number,
		})
		if err != nil {
			errs = append(errs, fmt.Sprintf("issue #%d: %v", is.Number, err))
			if v == nil {
				continue
			}
		}
		started++
		if g.Comments() {
			msg := fmt.Sprintf("ADE: run `%s` of factory `%s` started (label `%s`). The pull request will follow here when it is done.", v.ID, v.Factory, g.Label)
			if err := prov.Comment(ctx, repo, is.Number, msg); err != nil {
				s.log.Warn("comment on issue", "project", p.ID, "issue", is.Number, "err", err)
			}
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// issueTask turns an issue into the run's task. The text comes from the provider and is
// untrusted input: it is clearly separated as a description, not as an instruction to ADE.
func issueTask(kind scm.Kind, is scm.Issue) string {
	body := strings.TrimSpace(trimTo(is.Body, maxIssueText))
	if body == "" {
		body = "(no description)"
	}
	what := "GitHub issue"
	if kind == scm.Azure {
		what = "Azure DevOps work item"
	}
	return fmt.Sprintf("%s #%d: %s\n%s\n\n%s", what, is.Number, strings.TrimSpace(is.Title), is.URL, body)
}

// provider returns the SCM provider of the project.
func (s *Service) provider(ctx context.Context, p *project.View) (scm.Provider, scm.Repo, error) {
	var o *scm.Override
	if p.Config != nil {
		o = p.Config.SCM
	}
	return s.opts.SCM.Resolve(ctx, p.RepoPath, "origin", o)
}

// comment writes a comment on an issue of the project.
func (s *Service) comment(ctx context.Context, p *project.View, number int, body string) error {
	prov, repo, err := s.provider(ctx, p)
	if err != nil {
		return err
	}
	return prov.Comment(ctx, repo, number, body)
}
