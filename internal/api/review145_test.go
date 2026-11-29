package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DavidW475/ade/internal/approval"
	"github.com/DavidW475/ade/internal/store"
)

// TestUserIDESessionFollowsLoginAndRole: a user's IDE session ends when the user is removed
// from the project, logs out or is disabled (security review #145).
func TestUserIDESessionFollowsLoginAndRole(t *testing.T) {
	e, p1, _, ws1, _ := newPermEnv(t)
	now := time.Now()
	e.auth.now = func() time.Time { return now }
	_, dev := e.register("dev", store.RoleMember)
	setRole := func(role string) {
		t.Helper()
		var w int
		if role == "" {
			w = e.local("DELETE", "/api/projects/"+p1+"/members/dev", nil).Code
		} else {
			w = e.local("PUT", "/api/projects/"+p1+"/members/dev", SetMemberRequest{Role: role}).Code
		}
		if w != http.StatusOK && w != http.StatusNoContent {
			t.Fatalf("member %q: %d", role, w)
		}
	}
	ideSession := func() string {
		t.Helper()
		// What handleIDETicket does for a user (the IDE routes need an IDE manager).
		r, _ := http.NewRequest("POST", "/api/workspaces/"+ws1+"/ide/ticket", nil)
		r.AddCookie(&http.Cookie{Name: SessionCookie, Value: dev})
		u, err := e.st.FindUser(context.Background(), "dev")
		if err != nil {
			t.Fatal(err)
		}
		id, ok := e.auth.RedeemIDE(e.auth.NewUserIDETicket(ws1, "", e.s.recheck(r, u.ID, permWork, p1)), ws1)
		if !ok {
			t.Fatal("ticket not redeemable")
		}
		return id
	}
	later := func() { now = now.Add(ideRecheck + time.Second) }

	setRole("developer")
	id := ideSession()
	if !e.auth.ValidIDESession(id, ws1) {
		t.Fatal("fresh IDE session invalid")
	}
	// Removed from the project: the IDE goes away at the next check, not after 7 days.
	setRole("")
	if !e.auth.ValidIDESession(id, ws1) {
		t.Fatal("checked again before ideRecheck")
	}
	later()
	if e.auth.ValidIDESession(id, ws1) {
		t.Fatal("IDE session survives the removal from the project")
	}
	// Viewers can't work in the IDE either.
	setRole("developer")
	id = ideSession()
	setRole("viewer")
	later()
	if e.auth.ValidIDESession(id, ws1) {
		t.Fatal("IDE session survives the downgrade to viewer")
	}
	// Disabled user.
	setRole("developer")
	id = ideSession()
	u, _ := e.st.FindUser(context.Background(), "dev")
	if w := e.local("PATCH", "/api/users/"+u.ID, UpdateUserRequest{Disabled: store.Ptr(true)}); w.Code != http.StatusOK {
		t.Fatalf("disable: %d", w.Code)
	}
	later()
	if e.auth.ValidIDESession(id, ws1) {
		t.Fatal("IDE session survives disabling the user")
	}
}

// TestLastingEgressExceptionNeedsMaintain: deciding an egress approval with a lasting
// exception needs the same role as adding one directly (security review #145).
func TestLastingEgressExceptionNeedsMaintain(t *testing.T) {
	var svc *approval.Service
	e, p1, _, ws1, _ := newPermEnv(t, func(o *Options, st *store.Store) {
		svc = approval.New(approval.Options{Store: st, Timeout: time.Minute, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		t.Cleanup(svc.Close)
		o.Approvals = svc
	})
	_, dev := e.register("dev", store.RoleMember)
	_, lead := e.register("lead", store.RoleMember)
	for user, role := range map[string]string{"dev": "developer", "lead": "maintainer"} {
		if w := e.local("PUT", "/api/projects/"+p1+"/members/"+user, SetMemberRequest{Role: role}); w.Code != http.StatusOK {
			t.Fatalf("member: %d", w.Code)
		}
	}
	ask := func(host string) string {
		t.Helper()
		go svc.Egress(context.Background(), ws1, host, 443)
		for range 200 {
			as, _ := e.st.ListApprovals(context.Background(), store.ApprovalFilter{Status: store.ApprovalPending})
			for _, a := range as {
				if a.Title == host+":443" {
					return a.ID
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("no egress approval")
		return ""
	}
	a := ask("one.example.com")
	for _, d := range []string{store.DecisionAllowWorkspace, store.DecisionAllowProject} {
		if w := e.remote("POST", "/api/approvals/"+a, dev, DecideRequest{Decision: d}); w.Code != http.StatusForbidden {
			t.Errorf("developer %s: %d %s", d, w.Code, w.Body)
		}
	}
	if w := e.remote("POST", "/api/approvals/"+a, dev, DecideRequest{Decision: store.DecisionAllow}); w.Code != http.StatusOK {
		t.Errorf("developer allows once: %d %s", w.Code, w.Body)
	}
	b := ask("two.example.com")
	if w := e.remote("POST", "/api/approvals/"+b, lead, DecideRequest{Decision: store.DecisionAllowProject}); w.Code != http.StatusOK {
		t.Errorf("maintainer allows for the project: %d %s", w.Code, w.Body)
	}
}

func TestWatchAccessEndsTheConnection(t *testing.T) {
	old := wsRecheck
	wsRecheck = 5 * time.Millisecond
	t.Cleanup(func() { wsRecheck = old })
	s := New(Options{Version: "test", Port: "7000", Store: fakeStore{}, Auth: NewAuth(testSecret), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	var allowed atomic.Bool
	allowed.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.watchAccess(ctx, cancel, allowed.Load)
	time.Sleep(30 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatal("connection ended while allowed")
	}
	allowed.Store(false)
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("connection not ended after the access was lost")
	}
}
