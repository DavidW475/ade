package factory

import (
	"errors"
	"strings"
	"testing"

	"github.com/DavidW475/ade/internal/apperr"
	"github.com/DavidW475/ade/internal/store"
)

const approveLine = `{"type":"message","payload":{"role":"assistant","text":"{\"verdict\": \"approve\", \"comments\": []}"}}`

func (e *env) waitStatus(id, status string) *store.Run {
	e.t.Helper()
	var r *store.Run
	waitFor(e.t, "run "+status, func() bool {
		r = e.run(id)
		if status != store.RunFailed && r.Status == store.RunFailed {
			e.t.Fatalf("run failed: %s", r.Error)
		}
		return r.Status == status
	})
	return r
}

func TestRetryRepeatsOnlyTheFailedStep(t *testing.T) {
	e := setup(t)
	// review works, fix fails once (usage limit without a reset time = error), then works.
	e.answerRaw("review", approveLine)
	e.answerRaw("fix", errLine("boom", "", ""))
	id := e.startS()
	failed := e.waitStatus(id, store.RunFailed)
	if failed.Current != 1 || failed.Steps[1].Status != store.StepFailed {
		t.Fatalf("failed run %+v", failed.Steps)
	}
	reviewSession := failed.Steps[0].SessionID

	// Running and done runs can't be retried; neither with an unknown step.
	if _, err := e.runner.Retry(e.ctx, id, RetryRequest{FromStep: "nope"}); !errors.Is(err, apperr.ErrInvalid) {
		t.Errorf("unknown step: %v", err)
	}
	v, err := e.runner.Retry(e.ctx, id, RetryRequest{By: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Retries) != 1 || v.Retries[0].FromStep != "fix" || v.Retries[0].By != "alice" || v.Retries[0].PrevStatus != store.RunFailed {
		t.Errorf("retries %+v", v.Retries)
	}
	if _, err := e.runner.Retry(e.ctx, id, RetryRequest{}); !errors.Is(err, apperr.ErrConflict) && !errors.Is(err, apperr.ErrInvalid) {
		t.Errorf("retry of an active run: %v", err)
	}
	done := e.waitStatus(id, store.RunDone)
	if done.Steps[0].Iteration != 1 || done.Steps[0].SessionID != reviewSession {
		t.Errorf("review was repeated: %+v", done.Steps[0])
	}
	if done.Steps[1].Iteration != 2 || done.Steps[1].Status != store.StepDone || done.Steps[1].SessionID == failed.Steps[1].SessionID {
		t.Errorf("fix not repeated with a new session: %+v", done.Steps[1])
	}
	if done.Error != "" || done.EndedAt == nil {
		t.Errorf("done run %+v", done)
	}
	// The review artifact went into the repeated fix unchanged.
	if in := e.inputs("fix"); strings.Count(in, "approve") < 2 {
		t.Errorf("fix didn't get review.json both times:\n%s", in)
	}
	if _, err := e.runner.Retry(e.ctx, id, RetryRequest{}); !errors.Is(err, apperr.ErrInvalid) {
		t.Errorf("retry of a done run: %v", err)
	}
}

func TestRetryFromAnEarlierStep(t *testing.T) {
	e := setup(t)
	e.answerRaw("review", approveLine, approveLine)
	e.answerRaw("fix", errLine("boom", "", ""))
	id := e.startS()
	e.waitStatus(id, store.RunFailed)
	if _, err := e.runner.Retry(e.ctx, id, RetryRequest{FromStep: "review"}); err != nil {
		t.Fatal(err)
	}
	done := e.waitStatus(id, store.RunDone)
	if done.Steps[0].Iteration != 2 || done.Steps[1].Iteration != 2 {
		t.Errorf("steps %+v", done.Steps)
	}
	// The first passes stay as history.
	if len(done.History) != 2 {
		t.Errorf("history %+v", done.History)
	}
}

func TestRetryParallelRepeatsOnlyFailedMembers(t *testing.T) {
	e := setup(t)
	e.answerRaw("review", errLine("boom", "", ""), approveLine)
	e.answer("test", `{"failed": 0}`, `{"failed": 0}`)
	v, err := e.runner.Start(e.ctx, StartRequest{ProjectID: e.project.ID, Factory: "p", Task: "Build P"})
	if err != nil {
		t.Fatal(err)
	}
	failed := e.waitStatus(v.ID, store.RunFailed)
	var testSession string
	for _, st := range failed.Steps {
		if st.Name == "test" {
			testSession = st.SessionID
		}
	}
	waitFor(t, "test member done", func() bool {
		for _, st := range e.run(v.ID).Steps {
			if st.Name == "test" {
				return st.Status == store.StepDone || st.Status == store.StepCanceled
			}
		}
		return false
	})
	r := e.run(v.ID)
	testDone := false
	for _, st := range r.Steps {
		if st.Name == "test" {
			testDone, testSession = st.Status == store.StepDone, st.SessionID
		}
	}
	if _, err := e.runner.Retry(e.ctx, v.ID, RetryRequest{}); err != nil {
		t.Fatal(err)
	}
	done := e.waitStatus(v.ID, store.RunDone)
	for _, st := range done.Steps {
		switch st.Name {
		case "review":
			if st.Iteration != 2 {
				t.Errorf("review not repeated: %+v", st)
			}
		case "test":
			if testDone && (st.Iteration != 1 || st.SessionID != testSession) {
				t.Errorf("done member test was repeated: %+v", st)
			}
		case "implement":
			if st.Iteration != 1 {
				t.Errorf("implement repeated: %+v", st)
			}
		}
	}
}

func TestRetryNeedsTheWorkspaceAndBudget(t *testing.T) {
	e := setup(t)
	e.answerRaw("fix", errLine("boom", "", ""))
	e.answerRaw("review", approveLine)
	id := e.startS()
	r := e.waitStatus(id, store.RunFailed)
	if _, err := e.runner.Retry(e.ctx, id, RetryRequest{AddBudgetUSD: 5}); !errors.Is(err, apperr.ErrInvalid) {
		t.Errorf("raising a budget the run doesn't have: %v", err)
	}
	if err := e.ws.Delete(e.ctx, r.WorkspaceID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.runner.Retry(e.ctx, id, RetryRequest{}); !errors.Is(err, apperr.ErrInvalid) || !strings.Contains(err.Error(), "discarded") {
		t.Errorf("retry without workspace: %v", err)
	}
}
