package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/DavidW475/ade/internal/provider"
	"github.com/DavidW475/ade/internal/store"
)

func (s *Server) routesUsage(mux *http.ServeMux) {
	if s.opts.Usage == nil {
		return
	}
	mux.HandleFunc("GET /api/usage", s.requireAuth(s.handleUsage))
	mux.HandleFunc("GET /api/me/usage", s.requireAuth(s.handleMyUsage))
}

// UsageResponse is the answer of GET /api/usage.
type UsageResponse struct {
	// Total are all costs (of the project, if project_id is set).
	Total store.UsageTotal `json:"total"`
	// Month are the costs in the current calendar month (UTC).
	Month      store.UsageTotal `json:"month"`
	MonthStart time.Time        `json:"month_start"`
	// MonthlyBudgetUSD is the project's budget.monthly_usd (0: none).
	MonthlyBudgetUSD float64 `json:"monthly_budget_usd,omitempty"`
	// Projects: monthly sums per project (without project_id).
	Projects map[string]store.UsageTotal `json:"projects,omitempty"`
	// Users: monthly sums per user name ('' = owner, daemon and triggers); for admins only,
	// without project_id.
	Users map[string]store.UsageTotal `json:"users,omitempty"`
	// Workspaces: sums per workspace (with project_id).
	Workspaces map[string]store.UsageTotal `json:"workspaces,omitempty"`
	// PricesAsOf is the date of the built-in price table.
	PricesAsOf string `json:"prices_as_of"`
}

func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	projectID := r.URL.Query().Get("project_id")
	month := store.MonthStart(time.Now())
	resp := UsageResponse{MonthStart: month, PricesAsOf: provider.PricesAsOf}
	var err error
	if projectID != "" && s.opts.Projects != nil {
		p, perr := s.opts.Projects.Get(ctx, projectID)
		if perr != nil {
			s.writeAppError(w, perr)
			return
		}
		resp.MonthlyBudgetUSD = p.Config.MonthlyBudget()
	}
	if resp.Total, err = s.opts.Usage.UsageTotal(ctx, store.UsageFilter{ProjectID: projectID}); err != nil {
		s.writeAppError(w, err)
		return
	}
	if resp.Month, err = s.opts.Usage.UsageTotal(ctx, store.UsageFilter{ProjectID: projectID, Since: month}); err != nil {
		s.writeAppError(w, err)
		return
	}
	if projectID == "" {
		if PrincipalOf(r).Admin() {
			if resp.Users, err = s.opts.Usage.UsageByUser(ctx, store.UsageFilter{Since: month}); err != nil {
				s.writeAppError(w, err)
				return
			}
		}
		resp.Projects, err = s.opts.Usage.UsageByProject(ctx, month)
		if a := accessFor(r); err == nil && !a.all {
			// Only the principal's projects, and totals over them.
			resp.Total, resp.Month = store.UsageTotal{}, store.UsageTotal{}
			for id := range resp.Projects {
				if !a.canSee(id) {
					delete(resp.Projects, id)
					continue
				}
				t, terr := s.opts.Usage.UsageTotal(ctx, store.UsageFilter{ProjectID: id})
				m, merr := s.opts.Usage.UsageTotal(ctx, store.UsageFilter{ProjectID: id, Since: month})
				if terr != nil || merr != nil {
					s.writeAppError(w, errors.Join(terr, merr))
					return
				}
				resp.Total.Add(t)
				resp.Month.Add(m)
			}
		}
	} else {
		resp.Workspaces, err = s.opts.Usage.UsageByWorkspace(ctx, projectID)
	}
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// MyUsageResponse is the answer of GET /api/me/usage: the costs of the sessions the user
// started, over all projects, and the user's budgets (#142).
type MyUsageResponse struct {
	User       string           `json:"user"`
	Day        store.UsageTotal `json:"day"`
	DayStart   time.Time        `json:"day_start"`
	Month      store.UsageTotal `json:"month"`
	MonthStart time.Time        `json:"month_start"`
	// DailyBudgetUSD and MonthlyBudgetUSD are the user's budgets (0: none).
	DailyBudgetUSD   float64 `json:"daily_budget_usd,omitempty"`
	MonthlyBudgetUSD float64 `json:"monthly_budget_usd,omitempty"`
	// Projects: monthly sums per project the user can still see.
	Projects   map[string]store.UsageTotal `json:"projects"`
	PricesAsOf string                      `json:"prices_as_of"`
}

func (s *Server) handleMyUsage(w http.ResponseWriter, r *http.Request) {
	u := PrincipalOf(r).User
	if u == nil {
		writeError(w, http.StatusBadRequest, "the owner has no account – see GET /api/usage")
		return
	}
	ctx := r.Context()
	// The principal's copy (session, token) carries no budgets.
	if s.opts.Users != nil {
		fresh, err := s.opts.Users.FindUser(ctx, u.ID)
		if err != nil {
			s.writeAppError(w, err)
			return
		}
		u = fresh
	}
	now := time.Now()
	resp := MyUsageResponse{
		User: u.Name, DayStart: store.DayStart(now), MonthStart: store.MonthStart(now),
		DailyBudgetUSD: u.DailyBudgetUSD, MonthlyBudgetUSD: u.MonthlyBudgetUSD, PricesAsOf: provider.PricesAsOf,
	}
	var err error
	if resp.Day, err = s.opts.Usage.UsageTotal(ctx, store.UsageFilter{User: u.Name, Since: resp.DayStart}); err == nil {
		resp.Month, err = s.opts.Usage.UsageTotal(ctx, store.UsageFilter{User: u.Name, Since: resp.MonthStart})
	}
	if err == nil {
		resp.Projects, err = s.opts.Usage.UsageByProjectOf(ctx, store.UsageFilter{User: u.Name, Since: resp.MonthStart})
	}
	if err != nil {
		s.writeAppError(w, err)
		return
	}
	// The totals count everything the user spent; the breakdown leaves out projects the user
	// lost access to (their IDs are none of the user's business any more).
	a := accessFor(r)
	for id := range resp.Projects {
		if !a.canSee(id) {
			delete(resp.Projects, id)
		}
	}
	writeJSON(w, http.StatusOK, resp)
}
