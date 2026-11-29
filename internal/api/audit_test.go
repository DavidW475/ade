package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DavidW475/ade/internal/approval"
	"github.com/DavidW475/ade/internal/store"
)

// TestEveryAuditedRouteExists keeps auditActions in step with the routes.
func TestEveryAuditedRouteExists(t *testing.T) {
	for pattern := range auditActions {
		if _, ok := routePerms[pattern]; !ok {
			t.Errorf("audited route %q has no permission entry (renamed?)", pattern)
		}
	}
}

func TestAuditLogAPI(t *testing.T) {
	ctx := context.Background()
	var svc *approval.Service
	e, p1, p2, ws1, _ := newPermEnv(t, func(o *Options, st *store.Store) {
		svc = approval.New(approval.Options{Store: st, Timeout: time.Minute, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		t.Cleanup(svc.Close)
		o.Approvals = svc
		o.Audit = st
	})
	_, dev := e.register("dev", store.RoleMember)
	_, lead := e.register("lead", store.RoleMember)
	_, admin := e.register("root", store.RoleAdmin)
	for user, role := range map[string]string{"dev": "developer", "lead": "maintainer"} {
		if w := e.local("PUT", "/api/projects/"+p1+"/members/"+user, SetMemberRequest{Role: role}); w.Code != http.StatusOK {
			t.Fatalf("set member: %d %s", w.Code, w.Body)
		}
	}
	if w := e.remote("PATCH", "/api/users/dev", admin, UpdateUserRequest{MonthlyBudgetUSD: store.Ptr(50.0)}); w.Code != http.StatusOK {
		t.Fatalf("update user: %d", w.Code)
	}
	const secret = "sk-ant-api03-very-secret-value"
	if w := e.remote("PUT", "/api/me/credentials/anthropic", dev, SetCredentialRequest{Value: secret}); w.Code != http.StatusOK && w.Code != http.StatusNoContent {
		t.Fatalf("set credential: %d %s", w.Code, w.Body)
	}
	// Refused requests are not recorded.
	if w := e.remote("DELETE", "/api/workspaces/"+ws1, dev, nil); w.Code != http.StatusForbidden {
		t.Fatalf("dev discards: %d", w.Code)
	}
	// A failed login is recorded.
	if w := e.remote("POST", "/auth/passkey/login/finish?ceremony=nope", "", json.RawMessage(`{}`)); w.Code < 400 {
		t.Fatalf("bad login: %d", w.Code)
	}
	a := &store.Approval{Kind: store.ApprovalTool, ProjectID: p1, WorkspaceID: ws1, Title: "Bash: make", Detail: json.RawMessage(`{}`)}
	if err := svc.RequestBudget(ctx, a, func(*store.Approval) {}); err != nil {
		t.Fatal(err)
	}
	if w := e.remote("POST", "/api/approvals/"+a.ID, dev, DecideRequest{Decision: "allow"}); w.Code != http.StatusOK {
		t.Fatalf("decide: %d %s", w.Code, w.Body)
	}

	list := func(cookie, query string) ([]store.AuditEntry, int) {
		w := e.remote("GET", "/api/audit"+query, cookie, nil)
		var es []store.AuditEntry
		_ = json.Unmarshal(w.Body.Bytes(), &es)
		return es, w.Code
	}
	all, code := list(admin, "")
	if code != http.StatusOK {
		t.Fatalf("admin list: %d", code)
	}
	find := func(action, object string) *store.AuditEntry {
		for i := range all {
			if all[i].Action == action && (object == "" || all[i].Object == object) {
				return &all[i]
			}
		}
		t.Errorf("no %s %s in %+v", action, object, all)
		return nil
	}
	devMember := false
	for _, m := range all {
		if m.Action == "member.set" && string(m.Details) == `{"role":"developer","user":"dev"}` {
			devMember = m.ActorKind == store.ActorOwner && m.ProjectID == p1 && m.Object == "project:"+p1
		}
	}
	if !devMember {
		t.Errorf("member.set for dev missing or wrong: %+v", all)
	}
	if u := find("user.update", "user:dev"); u != nil && (u.Actor != "root" || u.IP != "192.0.2.7" || !strings.Contains(string(u.Details), `"monthly_budget_usd":50`)) {
		t.Errorf("user.update = %+v %s", u, u.Details)
	}
	find("credential.set", "credential:anthropic")
	find("auth.login", "user:dev")
	find("auth.login_failed", "")
	if d := find("approval.decide", "approval:"+a.ID); d != nil && (d.Actor != "dev" || d.ActorKind != store.ActorUser || d.IP != "192.0.2.7" || d.ProjectID != p1) {
		t.Errorf("approval.decide = %+v", d)
	}
	for _, e := range all {
		if e.Action == "workspace.discard" {
			t.Errorf("refused discard recorded: %+v", e)
		}
	}
	raw, _ := json.Marshal(all)
	if strings.Contains(string(raw), secret) || strings.Contains(string(raw), "very-secret") {
		t.Error("secret value in the audit log")
	}

	// Who sees what: admins everything, maintainers their projects, others nothing.
	if _, code := list(dev, ""); code != http.StatusForbidden {
		t.Errorf("dev lists all: %d", code)
	}
	if _, code := list(dev, "?project_id="+p1); code != http.StatusForbidden {
		t.Errorf("developer lists p1: %d", code)
	}
	if _, code := list(lead, "?project_id="+p2); code != http.StatusNotFound {
		t.Errorf("lead lists p2: %d", code)
	}
	mine, code := list(lead, "?project_id="+p1)
	if code != http.StatusOK || len(mine) == 0 {
		t.Fatalf("lead lists p1: %d %d", code, len(mine))
	}
	for _, e := range mine {
		if e.ProjectID != p1 {
			t.Errorf("foreign entry for lead: %+v", e)
		}
	}
	if es, _ := list(admin, "?action=credential.&actor=dev"); len(es) != 1 {
		t.Errorf("filter: %+v", es)
	}
	w := e.remote("GET", "/api/audit?format=jsonl", admin, nil)
	if lines := strings.Count(w.Body.String(), "\n"); w.Code != http.StatusOK || lines != len(all) || w.Header().Get("Content-Type") != "application/x-ndjson" {
		t.Errorf("export: %d, %d lines for %d entries", w.Code, lines, len(all))
	}
}
