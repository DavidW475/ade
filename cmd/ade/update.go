package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/DavidW475/ade/internal/api"
	"github.com/DavidW475/ade/internal/config"
	"github.com/DavidW475/ade/internal/daemon"
	"github.com/DavidW475/ade/internal/update"
)

const updateUsage = `Usage:
  ade update [--check] [--yes] [--config <path>]
  ade update --rollback [--config <path>]

Updates ADE to the latest release: downloads the archive of the release from GitHub, verifies
its SHA-256 from checksums.txt (and the build provenance with "gh attestation verify" if gh is
logged in), replaces the binary and restarts the daemon. Running agent sessions and runs become
interrupted and can be resumed. The old binary stays as ade.previous.

  --check     only show whether a new release is available
  --yes       don't ask for confirmation
  --rollback  go back to the previous binary (ade.previous) and restart the daemon

Development builds never update themselves; update.check: false in config.yaml disables it.
`

// stdin is replaceable for tests.
var stdin io.Reader = os.Stdin

func cmdUpdate(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = fmt.Fprint(stderr, updateUsage) }
	check := fs.Bool("check", false, "only show whether a new release is available")
	yes := fs.Bool("yes", false, "don't ask for confirmation")
	rollback := fs.Bool("rollback", false, "go back to the previous binary")
	cfg, cfgPath, err := loadConfig(fs, args)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	if *rollback {
		return updateRollback(ctx, cfg, cfgPath, stdout)
	}
	c := daemon.NewLocalClient(cfg)
	if _, err := c.Health(ctx); err == nil {
		err := updateViaDaemon(ctx, c, *check, *yes, stdout)
		var ae *daemon.APIError
		if !errors.As(err, &ae) || ae.Status != http.StatusNotFound {
			return err
		}
		// An older daemon without /api/update: update the binary here and restart it.
	} else if !errors.Is(err, daemon.ErrNotRunning) {
		return err
	}
	return updateLocal(ctx, cfg, cfgPath, *check, *yes, stdout)
}

// printStatus prints the check's result; ok reports whether an update can be started.
func printStatus(st update.Status, stdout io.Writer) (ok bool, err error) {
	switch {
	case st.CheckError != "":
		return false, fmt.Errorf("update check failed: %s", st.CheckError)
	case !st.Available && st.Reason != "" && st.Latest == "":
		_, _ = fmt.Fprintf(stdout, "ADE %s: %s\n", st.Current, st.Reason)
		return false, nil
	case !st.Available:
		_, _ = fmt.Fprintf(stdout, "ADE %s is up to date (latest release: %s)\n", st.Current, st.Latest)
		return false, nil
	}
	_, _ = fmt.Fprintf(stdout, "New release available: %s → %s\n  Release notes: %s\n", st.Current, st.Latest, st.NotesURL)
	if !st.CanUpdate {
		return false, fmt.Errorf("cannot update: %s", st.Reason)
	}
	return true, nil
}

func confirm(stdout io.Writer, question string) bool {
	_, _ = fmt.Fprintf(stdout, "%s [y/N] ", question)
	line, _ := bufio.NewReader(stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}

func updateViaDaemon(ctx context.Context, c *daemon.Client, check, yes bool, stdout io.Writer) error {
	var st api.UpdateStatus
	if err := c.Do(ctx, http.MethodGet, "/api/update?refresh=1", nil, &st); err != nil {
		return err
	}
	ok, err := printStatus(st.Status, stdout)
	if err != nil || !ok || check {
		return err
	}
	q := fmt.Sprintf("Update to %s and restart the daemon?", st.Latest)
	if st.RunningSessions > 0 || st.RunningRuns > 0 {
		q = fmt.Sprintf("Update to %s and restart the daemon? %d running agent session(s) and %d run(s) become interrupted (they can be resumed).",
			st.Latest, st.RunningSessions, st.RunningRuns)
	}
	if !yes && !confirm(stdout, q) {
		return errors.New("update cancelled")
	}
	if err := c.Do(ctx, http.MethodPost, "/api/update", nil, &st); err != nil {
		return err
	}
	target, phase := st.Target, ""
	for {
		var cur api.UpdateStatus
		err := c.Do(ctx, http.MethodGet, "/api/update", nil, &cur)
		if err != nil {
			break // the daemon is restarting
		}
		if cur.State == update.StateFailed {
			return fmt.Errorf("update failed: %s", cur.Error)
		}
		if cur.Phase != phase && cur.Phase != "" {
			phase = cur.Phase
			_, _ = fmt.Fprintf(stdout, "  %s …\n", phase)
		}
		if cur.State == update.StateRestarting {
			if cur.Note != "" {
				_, _ = fmt.Fprintf(stdout, "  Note: %s\n", cur.Note)
			}
			break
		}
		if err := sleepCtx(ctx, 500*time.Millisecond); err != nil {
			return err
		}
	}
	return waitForVersion(ctx, c, target, stdout)
}

// waitForVersion waits until the daemon reports the version (after its restart).
func waitForVersion(ctx context.Context, c *daemon.Client, target string, stdout io.Writer) error {
	wctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	for {
		if h, err := c.Health(wctx); err == nil && h.Version == target {
			_, _ = fmt.Fprintf(stdout, "ADE updated to %s and restarted.\n", target)
			return nil
		}
		if err := sleepCtx(wctx, 500*time.Millisecond); err != nil {
			return fmt.Errorf("%s is installed, but the daemon does not answer with it yet – check the log or run `ade restart`", target)
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// updateLocal updates without the daemon's API (daemon not running or too old).
func updateLocal(ctx context.Context, cfg *config.Config, cfgPath string, check, yes bool, stdout io.Writer) error {
	u := daemon.NewUpdater(cfg, version, nil)
	if err := u.Check(ctx); err != nil {
		return fmt.Errorf("update check failed: %w", err)
	}
	ok, err := printStatus(u.Status(), stdout)
	if err != nil || !ok || check {
		return err
	}
	running := daemon.Running(cfg)
	q := fmt.Sprintf("Update to %s?", u.Latest().Tag)
	if running {
		q = fmt.Sprintf("Update to %s and restart the daemon? Running agents become interrupted (they can be resumed).", u.Latest().Tag)
	}
	if !yes && !confirm(stdout, q) {
		return errors.New("update cancelled")
	}
	res, err := u.Apply(ctx, u.Latest(), func(p string) { _, _ = fmt.Fprintf(stdout, "  %s …\n", p) })
	if err != nil {
		return err
	}
	if res.Note != "" {
		_, _ = fmt.Fprintf(stdout, "  Note: %s\n", res.Note)
	}
	_, _ = fmt.Fprintf(stdout, "ADE updated from %s to %s (%s; previous version: %s).\n", res.From, res.To, res.Binary, res.Previous)
	if running {
		return restartAfter(ctx, cfg, cfgPath, stdout)
	}
	return nil
}

func updateRollback(ctx context.Context, cfg *config.Config, cfgPath string, stdout io.Writer) error {
	exe, err := update.Executable()
	if err != nil {
		return err
	}
	previous, err := update.Rollback(exe)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "%s restored from %s (the replaced version is now %s).\n", exe, previous, previous)
	if daemon.Running(cfg) {
		return restartAfter(ctx, cfg, cfgPath, stdout)
	}
	return nil
}

// restartAfter restarts a running daemon with the new binary.
func restartAfter(ctx context.Context, cfg *config.Config, cfgPath string, stdout io.Writer) error {
	if _, err := stopDaemon(ctx, cfg, cfgPath); err != nil {
		return err
	}
	h, _, err := ensureRunning(ctx, cfg, cfgPath)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "ADE daemon restarted (%s).\n", h.Version)
	return nil
}
