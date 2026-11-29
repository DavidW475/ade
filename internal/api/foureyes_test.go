package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DavidW475/ade/internal/approval"
	"github.com/DavidW475/ade/internal/store"
)

func TestFourEyesRuleForGates(t *testing.T) {
	ctx := context.Background()
	var svc *approval.Service
	e, p1, _, ws1, _ := newPermEnv(t, func(o *Options, st *store.Store) {
		svc = approval.New(approval.Options{Store: st, Timeout: time.Minute, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		t.Cleanup(svc.Close)
		o.Approvals = svc
	})
	_, dev := e.register("dev", store.RoleMember)
	_, other := e.register("other", store.RoleMember)
	_, admin := e.register("root", store.RoleAdmin)
	for _, u := range []string{"dev", "other"} {
		if w := e.local("PUT", "/api/projects/"+p1+"/members/"+u, SetMemberRequest{Role: "maintainer"}); w.Code != http.StatusOK {
			t.Fatalf("set member: %d %s", w.Code, w.Body)
		}
	}
	gate := func(startedBy string) string {
		detail, _ := json.Marshal(map[string]any{"run_id": "r1", "factory": "feature", "step": "approve", "started_by": startedBy})
		a := &store.Approval{ProjectID: p1, WorkspaceID: ws1, Title: "gate", Detail: detail}
		if err := svc.RequestGate(ctx, a, func(*store.Approval) {}); err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	decide := func(id, cookie string, req DecideRequest) int {
		return e.remote("POST", "/api/approvals/"+id, cookie, req).Code
	}

	// Without the rule the starter approves their own gate.
	if c := decide(gate("dev"), dev, DecideRequest{Decision: "allow"}); c != http.StatusOK {
		t.Fatalf("without the rule: %d", c)
	}

	p, err := e.st.GetProject(ctx, p1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(p.RepoPath, ".ade"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.RepoPath, ".ade", "project.yaml"), []byte("approvals:\n  require_other_user: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	own := gate("dev")
	w := e.remote("POST", "/api/approvals/"+own, dev, DecideRequest{Decision: "allow"})
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "someone other") {
		t.Fatalf("starter approves: %d %s", w.Code, w.Body)
	}
	if c := decide(own, dev, DecideRequest{Decision: "allow", Override: true}); c != http.StatusForbidden {
		t.Errorf("override by a non-admin: %d", c)
	}
	if c := decide(own, other, DecideRequest{Decision: "allow"}); c != http.StatusOK {
		t.Errorf("another maintainer approves: %d", c)
	}
	// Denying the own gate stays possible.
	if c := decide(gate("dev"), dev, DecideRequest{Decision: "deny"}); c != http.StatusOK {
		t.Errorf("starter denies: %d", c)
	}
	// An admin who started the run needs the override.
	mine := gate("root")
	if c := decide(mine, admin, DecideRequest{Decision: "allow"}); c != http.StatusForbidden {
		t.Errorf("admin without override: %d", c)
	}
	if c := decide(mine, admin, DecideRequest{Decision: "allow", Override: true}); c != http.StatusOK {
		t.Errorf("admin with override: %d", c)
	}
	// Runs of the owner or triggers have no starter: anybody with maintain approves.
	if c := decide(gate(""), dev, DecideRequest{Decision: "allow"}); c != http.StatusOK {
		t.Errorf("gate without a starter: %d", c)
	}
}
