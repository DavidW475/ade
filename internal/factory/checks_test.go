package factory

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DavidW475/ade/internal/apperr"
	"github.com/DavidW475/ade/internal/store"
)

// checksFactory: implementation → checks (back to the implementation on failure) → human gate → PR.
const checksFactory = `name: c
inputs:
  task: { required: true }
roles:
  dev: { inputs: [checks.json] }
flow:
  - { step: implement, role: dev }
  - { step: quality, gate: checks, on_fail: { goto: implement }, max_iterations: 2 }
  - { step: final, gate: human }
  - { step: deliver, action: pull_request }
`

// strictFactory: checks without on_fail.
const strictFactory = `name: cs
inputs:
  task: { required: true }
roles:
  dev: {}
flow:
  - { step: implement, role: dev }
  - { step: quality, gate: checks, checks: [slow] }
  - { step: final, gate: human }
  - { step: deliver, action: pull_request }
`

// secondRunPasses fails the first time and passes from the second run on (counter in the
// workspace).
const secondRunPasses = `n=$(cat .n 2>/dev/null || echo 0); n=$((n+1)); echo $n > .n; [ $n -ge 2 ] || { echo "first run fails"; exit 3; }`

func (e *env) checksProject(yaml string) {
	e.t.Helper()
	writeFile(e.t, filepath.Join(e.project.RepoPath, ".ade", "project.yaml"), yaml)
	writeFile(e.t, filepath.Join(e.project.RepoPath, ".ade", "factories", "c.yaml"), checksFactory)
	writeFile(e.t, filepath.Join(e.project.RepoPath, ".ade", "factories", "cs.yaml"), strictFactory)
}

func (e *env) checksResult(runID string, iteration int) ChecksResult {
	e.t.Helper()
	data, err := os.ReadFile(filepath.Join(e.dataDir, "runs", runID, "iterations", itoa(iteration), ChecksArtifact))
	if err != nil {
		e.t.Fatal(err)
	}
	var res ChecksResult
	if err := json.Unmarshal(data, &res); err != nil {
		e.t.Fatal(err)
	}
	return res
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestChecksLoopAndPR(t *testing.T) {
	e := setup(t)
	e.checksProject("checks:\n  - { name: ok, run: \"true\" }\n  - name: counter\n    run: '" + secondRunPasses + "'\n")
	body := filepath.Join(t.TempDir(), "pr.md")
	writeFile(t, e.gh, "#!/bin/sh\ncat > "+body+"\necho https://github.com/o/r/pull/9\n")

	v, err := e.runner.Start(e.ctx, StartRequest{ProjectID: e.project.ID, Factory: "c", Task: "X"})
	if err != nil {
		t.Fatal(err)
	}
	final := e.waitStep(v.ID, "final", store.StepWaiting)

	first := e.checksResult(v.ID, 1)
	if first.Passed || len(first.Checks) != 2 || !first.Checks[0].Passed || first.Checks[1].Passed ||
		first.Checks[1].ExitCode != 3 || !strings.Contains(first.Checks[1].Output, "first run fails") {
		t.Fatalf("first checks %+v", first)
	}
	second := e.checksResult(v.ID, 2)
	if !second.Passed || second.State == "" {
		t.Fatalf("second checks %+v", second)
	}
	// The implementation's second pass got the failing output.
	log, _ := os.ReadFile(filepath.Join(e.resp, "implement.log"))
	if !strings.Contains(string(log), "first run fails") || !strings.Contains(string(log), "checks failed: counter") {
		t.Fatalf("prompt of the second pass: %s", log)
	}
	var gd gateDetail
	a, _ := e.st.GetApproval(e.ctx, final.ApprovalID)
	if err := json.Unmarshal(a.Detail, &gd); err != nil || gd.Checks == nil || !gd.Checks.Passed || gd.Checks.Total != 2 || gd.Checks.Stale {
		t.Fatalf("gate checks %+v %v", gd.Checks, err)
	}

	e.decide(final.ApprovalID, store.DecisionAllow, "")
	waitFor(t, "run done", func() bool { return e.run(v.ID).Status == store.RunDone })
	pr, _ := os.ReadFile(body)
	if !strings.Contains(string(pr), "## Checks") || !strings.Contains(string(pr), "| counter |") || !strings.Contains(string(pr), "✅ passed") {
		t.Fatalf("PR body %s", pr)
	}
}

func TestChecksStaleRefusesPR(t *testing.T) {
	e := setup(t)
	e.checksProject("checks:\n  - { name: ok, run: \"true\" }\n")
	v, err := e.runner.Start(e.ctx, StartRequest{ProjectID: e.project.ID, Factory: "c", Task: "X"})
	if err != nil {
		t.Fatal(err)
	}
	final := e.waitStep(v.ID, "final", store.StepWaiting)
	ws, _ := e.ws.Get(e.ctx, v.WorkspaceID)
	writeFile(t, filepath.Join(ws.Path, "late.txt"), "changed after the checks\n")
	e.decide(final.ApprovalID, store.DecisionAllow, "")
	waitFor(t, "run failed", func() bool { return e.run(v.ID).Status == store.RunFailed })
	if r := e.run(v.ID); !strings.Contains(r.Error, "changed after the checks passed") {
		t.Fatalf("error %q", r.Error)
	}
}

func TestChecksTimeoutFailsRun(t *testing.T) {
	e := setup(t)
	e.checksProject("checks:\n  - { name: slow, run: \"sleep 5\", timeout: 300ms }\n")
	v, err := e.runner.Start(e.ctx, StartRequest{ProjectID: e.project.ID, Factory: "cs", Task: "X"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "run failed", func() bool { return e.run(v.ID).Status == store.RunFailed })
	if r := e.run(v.ID); !strings.Contains(r.Error, "checks failed: slow") {
		t.Fatalf("error %q", r.Error)
	}
	res := e.checksResult(v.ID, 1)
	if res.Passed || !res.Checks[0].TimedOut || !strings.Contains(res.Checks[0].Output, "timeout") {
		t.Fatalf("result %+v", res)
	}
}

func TestChecksRunAgainAfterRestart(t *testing.T) {
	e := setup(t)
	e.checksProject("checks:\n  - { name: slow, run: \"echo run >> ../checks-runs; sleep 1\" }\n")
	v, err := e.runner.Start(e.ctx, StartRequest{ProjectID: e.project.ID, Factory: "cs", Task: "X"})
	if err != nil {
		t.Fatal(err)
	}
	e.waitStep(v.ID, "quality", store.StepRunning)
	e.shutdown()
	e.boot()
	e.waitStep(v.ID, "final", store.StepWaiting)
	if res := e.checksResult(v.ID, 1); !res.Passed {
		t.Fatalf("result %+v", res)
	}
}

func TestChecksWithoutProjectChecksAreSkipped(t *testing.T) {
	e := setup(t)
	e.checksProject("name: no checks\n")
	v, err := e.runner.Start(e.ctx, StartRequest{ProjectID: e.project.ID, Factory: "c", Task: "X"})
	if err != nil {
		t.Fatal(err)
	}
	final := e.waitStep(v.ID, "final", store.StepWaiting)
	for _, s := range e.run(v.ID).Steps {
		if s.Name == "quality" && (s.Status != store.StepDone || !strings.Contains(s.Error, "no checks")) {
			t.Fatalf("quality %+v", s)
		}
	}
	e.decide(final.ApprovalID, store.DecisionAllow, "")
	waitFor(t, "run done", func() bool { return e.run(v.ID).Status == store.RunDone })
}

func TestChecksValidationAtStart(t *testing.T) {
	e := setup(t)
	e.checksProject("checks:\n  - { name: ok, run: \"true\" }\n")
	if _, err := e.runner.Start(e.ctx, StartRequest{ProjectID: e.project.ID, Factory: "cs", Task: "X"}); !errors.Is(err, apperr.ErrInvalid) || !strings.Contains(err.Error(), "check slow is not defined") {
		t.Errorf("unknown check: %v", err)
	}
	e.checksProject("checks_required: true\nchecks:\n  - { name: ok, run: \"true\" }\n")
	if _, err := e.runner.Start(e.ctx, StartRequest{ProjectID: e.project.ID, Factory: "t", Task: "X"}); !errors.Is(err, apperr.ErrInvalid) || !strings.Contains(err.Error(), "checks_required") {
		t.Errorf("checks_required: %v", err)
	}
	e.checksProject("checks:\n  - { name: ok, run: \"true\" }\n")
	if _, err := e.runner.Start(e.ctx, StartRequest{ProjectID: e.project.ID, Factory: "t", Task: "X", Trigger: "issues"}); !errors.Is(err, apperr.ErrInvalid) || !strings.Contains(err.Error(), "started automatically") {
		t.Errorf("triggered: %v", err)
	}
}
