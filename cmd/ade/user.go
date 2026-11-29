package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"text/tabwriter"
	"time"

	"github.com/DavidW475/ade/internal/api"
	"github.com/DavidW475/ade/internal/daemon"
	"github.com/DavidW475/ade/internal/store"
)

const userUsage = `Usage:
  ade user add [--admin] [--viewer] [--display <name>] [--email <address>] <name>
                                  create a user and print a one-time link to register a passkey;
                                  --email links the account at its first single sign-on (auth.oidc)
  ade user list                   list users
  ade user invite <name>          new registration link (e.g. for another device)
  ade user disable <name>         disable a user (ends all its sessions)
  ade user enable <name>          enable a user again
  ade user budget [--daily <usd>] [--monthly <usd>] <name>
                                  set the user's cost limits over all projects (0: none)

User accounts log in on the remote listener (remote in config.yaml) with passkeys. Locally
ade start keeps logging you in without an account.
`

func cmdUser(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, userUsage)
		return usageError{"no subcommand given"}
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("user "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = fmt.Fprint(stderr, userUsage) }
	var admin, viewer bool
	var display, email string
	daily, monthly := -1.0, -1.0
	if sub == "budget" {
		fs.Float64Var(&daily, "daily", -1, "budget per UTC day in USD (0: none)")
		fs.Float64Var(&monthly, "monthly", -1, "budget per UTC month in USD (0: none)")
	}
	if sub == "add" {
		fs.BoolVar(&admin, "admin", false, "the user may manage users and global settings")
		fs.BoolVar(&viewer, "viewer", false, "the user may only read")
		fs.StringVar(&display, "display", "", "display name")
		fs.StringVar(&email, "email", "", "e-mail address for single sign-on (auth.oidc)")
	}
	cfg, cfgPath, err := loadConfig(fs, rest, true)
	if err != nil {
		return err
	}
	if name, _, _ := daemon.ActiveContext(); cfg.Remote == nil && name == "" {
		return fmt.Errorf("user accounts need the remote listener – configure remote in config.yaml first (doc/guide.md)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, _, err := daemon.EnsureRunning(ctx, cfg, cfgPath); err != nil {
		return err
	}
	c := daemon.NewClient(cfg)

	one := func(usage string) (string, error) {
		if fs.NArg() != 1 {
			return "", usageError{usage}
		}
		return url.PathEscape(fs.Arg(0)), nil
	}
	printLink := func(inv api.InvitationResponse) {
		_, _ = fmt.Fprintf(stdout, "Open on the user's device to register a passkey (once, within 7 days):\n  %s\n", inv.URL)
	}
	switch sub {
	case "add":
		if fs.NArg() != 1 {
			return usageError{"ade user add [--admin] <name>"}
		}
		role := store.RoleMember
		switch {
		case admin && viewer:
			return usageError{"--admin or --viewer, not both"}
		case admin:
			role = store.RoleAdmin
		case viewer:
			role = store.RoleViewer
		}
		var inv api.InvitationResponse
		if err := c.Do(ctx, http.MethodPost, "/api/users", api.CreateUserRequest{Name: fs.Arg(0), DisplayName: display, Role: role, OIDCEmail: email}, &inv); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "user %s created (%s)\n", inv.User.Name, inv.User.Role)
		printLink(inv)
		return nil
	case "list":
		var us []store.User
		if err := c.Do(ctx, http.MethodGet, "/api/users", nil, &us); err != nil {
			return err
		}
		if len(us) == 0 {
			_, _ = fmt.Fprintln(stdout, "No users. Create one with: ade user add --admin <name>")
			return nil
		}
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "NAME\tROLE\tSTATUS\tBUDGET DAY\tBUDGET MONTH\tCREATED")
		for _, u := range us {
			status := "active"
			if u.DisabledAt != nil {
				status = "disabled"
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", u.Name, u.Role, status, budgetText(u.DailyBudgetUSD),
				budgetText(u.MonthlyBudgetUSD), u.CreatedAt.Local().Format("2006-01-02"))
		}
		return tw.Flush()
	case "invite":
		ref, err := one("ade user invite <name>")
		if err != nil {
			return err
		}
		var inv api.InvitationResponse
		if err := c.Do(ctx, http.MethodPost, "/api/users/"+ref+"/invitation", nil, &inv); err != nil {
			return err
		}
		printLink(inv)
		return nil
	case "disable", "enable":
		ref, err := one("ade user " + sub + " <name>")
		if err != nil {
			return err
		}
		disabled := sub == "disable"
		var u store.User
		if err := c.Do(ctx, http.MethodPatch, "/api/users/"+ref, api.UpdateUserRequest{Disabled: &disabled}, &u); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "user %s %sd\n", u.Name, sub)
		return nil
	case "budget":
		ref, err := one("ade user budget [--daily <usd>] [--monthly <usd>] <name>")
		if err != nil {
			return err
		}
		var req api.UpdateUserRequest
		if daily >= 0 {
			req.DailyBudgetUSD = &daily
		}
		if monthly >= 0 {
			req.MonthlyBudgetUSD = &monthly
		}
		if req.DailyBudgetUSD == nil && req.MonthlyBudgetUSD == nil {
			return usageError{"give --daily and/or --monthly"}
		}
		var u store.User
		if err := c.Do(ctx, http.MethodPatch, "/api/users/"+ref, req, &u); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "user %s: daily budget %s, monthly budget %s\n", u.Name, budgetText(u.DailyBudgetUSD), budgetText(u.MonthlyBudgetUSD))
		return nil
	}
	_, _ = fmt.Fprint(stderr, userUsage)
	return usageError{"unknown subcommand " + sub}
}

// budgetText formats a budget in USD ("–": none).
func budgetText(v float64) string {
	if v <= 0 {
		return "–"
	}
	return fmt.Sprintf("%.2f $", v)
}
