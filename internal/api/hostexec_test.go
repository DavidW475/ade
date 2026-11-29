package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DavidW475/ade/internal/approval"
	"github.com/DavidW475/ade/internal/store"
)

func TestMayRunOnHost(t *testing.T) {
	s := New(Options{Version: "test", Port: "7000", Store: fakeStore{}, Auth: NewAuth(testSecret), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	req := func(p Principal) *http.Request {
		r := httptest.NewRequest("POST", "/", nil)
		return r.WithContext(withPrincipal(r.Context(), p))
	}
	owner := req(Principal{})
	admin := req(Principal{User: &store.User{Name: "root", Role: store.RoleAdmin}})
	member := req(Principal{User: &store.User{Name: "dev", Role: store.RoleMember}})
	if !s.mayRunOnHost(owner) || !s.mayRunOnHost(admin) || s.mayRunOnHost(member) {
		t.Fatal("owner and admins may, members may not")
	}
	var sb *bool
	w := httptest.NewRecorder()
	if !s.sandboxFor(w, member, &sb) || sb == nil || !*sb {
		t.Errorf("member's new workspace not forced into the sandbox: %v", sb)
	}
	sb = store.Ptr(false)
	if w := httptest.NewRecorder(); s.sandboxFor(w, member, &sb) || w.Code != http.StatusForbidden {
		t.Errorf("member asking for a host workspace: %d", w.Code)
	}
	sb = nil
	if !s.sandboxFor(httptest.NewRecorder(), admin, &sb) || sb != nil {
		t.Errorf("admin's default changed: %v", sb)
	}
	s.opts.UsersWithoutSandbox = true
	if !s.mayRunOnHost(member) {
		t.Error("users_without_sandbox ignored")
	}
}

func TestUsersOnlyWorkInTheSandbox(t *testing.T) {
	ctx := context.Background()
	var svc *approval.Service
	e, p1, _, ws1, _ := newPermEnv(t, func(o *Options, st *store.Store) {
		svc = approval.New(approval.Options{Store: st, Timeout: time.Minute, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		t.Cleanup(svc.Close)
		o.Approvals = svc
	})
	_, dev := e.register("dev", store.RoleMember)
	_, admin := e.register("root", store.RoleAdmin)
	if w := e.local("PUT", "/api/projects/"+p1+"/members/dev", SetMemberRequest{Role: "maintainer"}); w.Code != http.StatusOK {
		t.Fatalf("member: %d", w.Code)
	}

	// A host workspace: refused; the default becomes the sandbox (unavailable in this test).
	if w := e.remote("POST", "/api/projects/"+p1+"/workspaces", dev, map[string]any{"sandbox": false}); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "sandbox") {
		t.Errorf("dev creates a host workspace: %d %s", w.Code, w.Body)
	}
	w := e.remote("POST", "/api/projects/"+p1+"/workspaces", dev, map[string]any{})
	var ws store.Workspace
	if w.Code == http.StatusCreated && (json.Unmarshal(w.Body.Bytes(), &ws) != nil || !ws.Sandbox) {
		t.Errorf("dev got a host workspace by default: %s", w.Body)
	}
	if w := e.remote("POST", "/api/projects/"+p1+"/workspaces", admin, map[string]any{"sandbox": false}); w.Code != http.StatusCreated {
		t.Errorf("admin creates a host workspace: %d %s", w.Code, w.Body)
	}

	// A tool call of an agent on the host: the developer may deny, not allow.
	n := 0
	toolApproval := func() string {
		n++
		a := &store.Approval{ID: fmt.Sprintf("tool%d", n), Kind: store.ApprovalTool, ProjectID: p1, WorkspaceID: ws1, Title: "Bash: cat secrets",
			Detail: json.RawMessage(`{}`), ExpiresAt: time.Now().Add(time.Hour)}
		if err := e.st.CreateApproval(ctx, a); err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	a := toolApproval()
	if w := e.remote("POST", "/api/approvals/"+a, dev, DecideRequest{Decision: "allow"}); w.Code != http.StatusForbidden {
		t.Errorf("dev allows a host tool call: %d %s", w.Code, w.Body)
	}
	if w := e.remote("POST", "/api/approvals/"+a, dev, DecideRequest{Decision: "deny"}); w.Code != http.StatusOK {
		t.Errorf("dev denies a host tool call: %d %s", w.Code, w.Body)
	}
	if w := e.remote("POST", "/api/approvals/"+toolApproval(), admin, DecideRequest{Decision: "allow"}); w.Code != http.StatusOK {
		t.Errorf("admin allows a host tool call: %d %s", w.Code, w.Body)
	}
}
