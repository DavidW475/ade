package factory

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DavidW475/ade/internal/store"
)

const autoMergeYAML = `checks:
  - { name: ok, run: "true" }
auto_merge:
  enabled: true
  max_risk: low
  strategy: squash
`

// autoMergeGH is a gh script: pr view prints the file state, pr merge logs and marks the PR
// as merged.
func (e *env) autoMergeGH(state string, mergeSHA ...string) (stateFile, merges string) {
	e.t.Helper()
	dir := e.t.TempDir()
	stateFile, merges = filepath.Join(dir, "state.json"), filepath.Join(dir, "merges")
	writeFile(e.t, stateFile, state)
	commit := ""
	if len(mergeSHA) > 0 {
		commit = `,"mergeCommit":{"oid":"` + mergeSHA[0] + `"}`
	}
	writeFile(e.t, e.gh, `#!/bin/sh
case "$1 $2" in
"pr create") cat > /dev/null; echo https://github.com/o/r/pull/9 ;;
"pr view") cat `+stateFile+` ;;
"pr merge") echo "$@" >> `+merges+`; echo '{"url":"https://github.com/o/r/pull/9","state":"MERGED","mergeable":"UNKNOWN","mergedAt":"2026-11-29T10:00:00Z"`+commit+`}' > `+stateFile+` ;;
esac
`)
	return stateFile, merges
}

const (
	prPending = `{"url":"https://github.com/o/r/pull/9","state":"OPEN","mergeable":"MERGEABLE","statusCheckRollup":[{"status":"IN_PROGRESS"}]}`
	prGreen   = `{"url":"https://github.com/o/r/pull/9","state":"OPEN","mergeable":"MERGEABLE","statusCheckRollup":[{"status":"COMPLETED","conclusion":"SUCCESS"}]}`
	prRed     = `{"url":"https://github.com/o/r/pull/9","state":"OPEN","mergeable":"MERGEABLE","statusCheckRollup":[{"status":"COMPLETED","conclusion":"FAILURE"}]}`
)

func (e *env) gateOf(runID, step string) (*store.Approval, gateDetail) {
	e.t.Helper()
	var st store.RunStep
	waitFor(e.t, "approval of "+step, func() bool {
		for _, s := range e.run(runID).Steps {
			if s.Name == step && s.ApprovalID != "" {
				st = s
				return true
			}
		}
		return false
	})
	a, err := e.st.GetApproval(e.ctx, st.ApprovalID)
	if err != nil {
		e.t.Fatal(err)
	}
	var d gateDetail
	if err := json.Unmarshal(a.Detail, &d); err != nil {
		e.t.Fatal(err)
	}
	return a, d
}

func TestAutoMergeLowRisk(t *testing.T) {
	e := setup(t)
	e.checksProject(autoMergeYAML)
	state, merges := e.autoMergeGH(prPending)
	v, err := e.runner.Start(e.ctx, StartRequest{ProjectID: e.project.ID, Factory: "c", Task: "X"})
	if err != nil {
		t.Fatal(err)
	}
	// The gate is approved by the policy, the PR waits for its checks.
	waitFor(t, "waiting for checks", func() bool {
		for _, s := range e.run(v.ID).Steps {
			if s.Name == "deliver" && s.Status == store.StepRunning && strings.Contains(s.Error, "waiting for the pull request's checks") {
				return true
			}
		}
		return false
	})
	a, d := e.gateOf(v.ID, "final")
	if a.Status != store.ApprovalApproved || a.DecidedBy != store.DecidedByPolicy || !strings.Contains(a.Reason, "risk low") ||
		d.AutoMerge == nil || !d.AutoMerge.Eligible || !strings.Contains(strings.Join(d.AutoMerge.Held, ","), "1 checks passed") {
		t.Fatalf("approval %+v, decision %+v", a, d.AutoMerge)
	}
	if _, err := os.Stat(merges); err == nil {
		t.Fatal("merged before the checks were green")
	}

	writeFile(t, state, prGreen)
	waitFor(t, "run done", func() bool { return e.run(v.ID).Status == store.RunDone })
	m, _ := os.ReadFile(merges)
	if string(m) != "pr merge https://github.com/o/r/pull/9 --squash\n" {
		t.Fatalf("merge calls %q", m)
	}
	r := e.run(v.ID)
	last := r.Steps[len(r.Steps)-1]
	if !strings.Contains(last.Error, "merged automatically") {
		t.Fatalf("deliver %+v", last)
	}
	if ws, _ := e.ws.Get(e.ctx, v.WorkspaceID); ws.PRState != "merged" || ws.MergedAt == nil {
		t.Fatalf("workspace %+v", ws)
	}
}

func TestAutoMergeStopsOnRedCI(t *testing.T) {
	e := setup(t)
	e.checksProject(autoMergeYAML)
	_, merges := e.autoMergeGH(prRed)
	v, err := e.runner.Start(e.ctx, StartRequest{ProjectID: e.project.ID, Factory: "c", Task: "X"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "run done", func() bool { return e.run(v.ID).Status == store.RunDone })
	r := e.run(v.ID)
	if last := r.Steps[len(r.Steps)-1]; !strings.Contains(last.Error, "auto-merge stopped: the pull request's checks failed") {
		t.Fatalf("deliver %+v", last)
	}
	if _, err := os.Stat(merges); err == nil {
		t.Fatal("merged despite red checks")
	}
}

func TestAutoMergeNotEligible(t *testing.T) {
	for _, c := range []struct {
		name, yaml, missing string
		off                 error
	}{
		{"high risk", autoMergeYAML + "risk: { paths: { high: [\"touched-*\"] } }\n", "risk high is above low", nil},
		{"other factory", autoMergeYAML + "  factories: [feature]\n", "doesn't cover factory c", nil},
		{"review false", strings.Replace(autoMergeYAML, "  strategy: squash\n", "  strategy: squash\n  require: { review: \"risk.score > 100\" }\n", 1), "risk.score > 100 is false", nil},
		{"paused", autoMergeYAML, "paused", errors.New("auto-merge is paused in the dashboard")},
		{"no checks", "auto_merge: { enabled: true, max_risk: low }\n", "no checks ran", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			e.autoMergeOff = c.off
			e.shutdown()
			e.boot()
			e.checksProject(c.yaml)
			e.autoMergeGH(prGreen)
			v, err := e.runner.Start(e.ctx, StartRequest{ProjectID: e.project.ID, Factory: "c", Task: "X"})
			if err != nil {
				t.Fatal(err)
			}
			e.waitStep(v.ID, "final", store.StepWaiting)
			a, d := e.gateOf(v.ID, "final")
			if a.Status != store.ApprovalPending || d.AutoMerge == nil || d.AutoMerge.Eligible ||
				!strings.Contains(strings.Join(d.AutoMerge.Missing, ","), c.missing) {
				t.Fatalf("approval %s, decision %+v", a.Status, d.AutoMerge)
			}
		})
	}
}

func TestAutoMergeList(t *testing.T) {
	e := setup(t)
	e.checksProject(autoMergeYAML)
	// The "merge commit" of the PR, later reverted on main.
	repo := e.project.RepoPath
	writeFile(t, filepath.Join(repo, "feature.txt"), "feature\n")
	gitRun(t, repo, "add", "feature.txt")
	gitRun(t, repo, "commit", "-q", "-m", "feature")
	sha := strings.TrimSpace(gitRun(t, repo, "rev-parse", "HEAD"))
	e.autoMergeGH(prGreen, sha)
	v, err := e.runner.Start(e.ctx, StartRequest{ProjectID: e.project.ID, Factory: "c", Task: "Feature X\nmore"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "run done", func() bool { return e.run(v.ID).Status == store.RunDone })

	since := time.Now().Add(-time.Hour)
	list, sum, err := e.runner.AutoMerges(e.ctx, e.project.ID, since)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Result != "merged" || list[0].RunID != v.ID || list[0].Risk != "low" || list[0].Task != "Feature X" ||
		list[0].MergeCommit != sha || list[0].Reverted || sum.Approved != 1 || sum.Merged != 1 || sum.RunsDone != 1 {
		t.Fatalf("list %+v, summary %+v", list, sum)
	}
	gitRun(t, repo, "revert", "--no-edit", sha)
	list, sum, _ = e.runner.AutoMerges(e.ctx, e.project.ID, since)
	if !list[0].Reverted || sum.Reverted != 1 {
		t.Fatalf("revert not detected: %+v %+v", list[0], sum)
	}
	if list, _, _ := e.runner.AutoMerges(e.ctx, e.project.ID, time.Now().Add(time.Hour)); len(list) != 0 {
		t.Fatalf("since in the future: %+v", list)
	}
}
