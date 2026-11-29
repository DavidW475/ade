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

	"github.com/DavidW475/ade/internal/agent"
	"github.com/DavidW475/ade/internal/approval"
	"github.com/DavidW475/ade/internal/store"
)

func TestUserBudgetsAndUsage(t *testing.T) {
	ctx := context.Background()
	var svc *approval.Service
	e, p1, p2, ws1, ws2 := newPermEnv(t, func(o *Options, st *store.Store) {
		svc = approval.New(approval.Options{Store: st, Timeout: time.Minute, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		t.Cleanup(svc.Close)
		o.Approvals = svc
	})
	_, dev := e.register("dev", store.RoleMember)
	_, admin := e.register("root", store.RoleAdmin)
	if w := e.local("PUT", "/api/projects/"+p1+"/members/dev", SetMemberRequest{Role: "developer"}); w.Code != http.StatusOK {
		t.Fatalf("set member: %d %s", w.Code, w.Body)
	}

	// Only admins set budgets, within the limits.
	if w := e.remote("PATCH", "/api/users/dev", dev, UpdateUserRequest{DailyBudgetUSD: store.Ptr(100.0)}); w.Code != http.StatusForbidden {
		t.Errorf("dev raises own budget: %d", w.Code)
	}
	if w := e.remote("PATCH", "/api/users/dev", admin, UpdateUserRequest{MonthlyBudgetUSD: store.Ptr(-1.0)}); w.Code != http.StatusBadRequest {
		t.Errorf("negative budget: %d", w.Code)
	}
	w := e.remote("PATCH", "/api/users/dev", admin, UpdateUserRequest{DailyBudgetUSD: store.Ptr(5.0), MonthlyBudgetUSD: store.Ptr(50.0)})
	var u store.User
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &u) != nil || u.DailyBudgetUSD != 5 || u.MonthlyBudgetUSD != 50 {
		t.Fatalf("set budgets: %d %s", w.Code, w.Body)
	}
	// Changing only one keeps the other.
	if w := e.local("PATCH", "/api/users/dev", UpdateUserRequest{DailyBudgetUSD: store.Ptr(0.0)}); !strings.Contains(w.Body.String(), `"monthly_budget_usd":50`) ||
		strings.Contains(w.Body.String(), "daily_budget_usd") {
		t.Fatalf("clear daily budget: %d %s", w.Code, w.Body)
	}

	for _, us := range []store.Usage{
		{ProjectID: p1, WorkspaceID: ws1, CostUSD: 3, User: "dev"},
		{ProjectID: p2, WorkspaceID: ws2, CostUSD: 2, User: "dev"},
		{ProjectID: p1, WorkspaceID: ws1, CostUSD: 10},
	} {
		us.Source, us.Priced = store.UsageCLI, true
		if err := e.st.AddUsage(ctx, &us); err != nil {
			t.Fatal(err)
		}
	}
	// The user sees everything they spent, broken down only by the projects they can see.
	var mine MyUsageResponse
	w = e.remote("GET", "/api/me/usage", dev, nil)
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &mine) != nil {
		t.Fatalf("me/usage: %d %s", w.Code, w.Body)
	}
	if mine.User != "dev" || mine.Day.CostUSD != 5 || mine.Month.CostUSD != 5 || mine.MonthlyBudgetUSD != 50 || mine.DailyBudgetUSD != 0 ||
		len(mine.Projects) != 1 || mine.Projects[p1].CostUSD != 3 {
		t.Errorf("me/usage = %+v", mine)
	}
	if w := e.local("GET", "/api/me/usage", nil); w.Code != http.StatusBadRequest {
		t.Errorf("owner me/usage: %d", w.Code)
	}
	// Costs per user only for admins.
	var resp UsageResponse
	if w := e.remote("GET", "/api/usage", dev, nil); json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.Users != nil {
		t.Errorf("dev sees users: %s", w.Body)
	}
	if w := e.remote("GET", "/api/usage", admin, nil); json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.Users["dev"].CostUSD != 5 || resp.Users[""].CostUSD != 10 {
		t.Errorf("admin usage = %s", w.Body)
	}

	// A user's budget only an admin may raise; the session budget the developer may.
	if err := e.st.CreateSession(ctx, &store.Session{ID: "s1", WorkspaceID: ws1, Adapter: "claude", Status: store.SessionPaused, CreatedBy: "dev"}); err != nil {
		t.Fatal(err)
	}
	budget := func(scope string) string {
		detail, _ := json.Marshal(agent.BudgetDetail{Scope: scope, LimitUSD: 5, SpentUSD: 6, StepUSD: 1, User: "dev"})
		a := &store.Approval{ProjectID: p1, WorkspaceID: ws1, SessionID: "s1", Title: "budget", Detail: detail}
		if err := svc.RequestBudget(ctx, a, func(*store.Approval) {}); err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	userID, sessID := budget(agent.BudgetUserDaily), budget(agent.BudgetSession)
	if w := e.remote("POST", "/api/approvals/"+userID, dev, DecideRequest{Decision: "allow"}); w.Code != http.StatusForbidden {
		t.Errorf("dev approves own user budget: %d %s", w.Code, w.Body)
	}
	if w := e.remote("POST", "/api/approvals/"+sessID, dev, DecideRequest{Decision: "allow"}); w.Code != http.StatusOK {
		t.Errorf("dev approves session budget: %d %s", w.Code, w.Body)
	}
	if w := e.remote("POST", "/api/approvals/"+userID, admin, DecideRequest{Decision: "allow"}); w.Code != http.StatusOK {
		t.Errorf("admin approves user budget: %d %s", w.Code, w.Body)
	}
}
