package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/DavidW475/ade/internal/config"
	"github.com/DavidW475/ade/internal/service"
	"github.com/DavidW475/ade/internal/store"
	"github.com/DavidW475/ade/internal/update"
)

// NewUpdater creates the self-updater for the configuration (#125).
func NewUpdater(cfg *config.Config, version string, log *slog.Logger) *update.Updater {
	return update.New(update.Options{
		Current: version, Check: cfg.Update.CheckEnabled(), Prereleases: cfg.Update.Prereleases, Logger: log,
	})
}

// restarter restarts the daemon after its binary was replaced: as a systemd service through
// systemctl (--no-block, so the job survives the daemon's own stop), as a background process
// through a detached `ade restart`, which stops this daemon and starts the new binary.
type restarter struct {
	cfg     *config.Config
	cfgPath string
	log     *slog.Logger
	// systemd reports whether the daemon runs as the service of this configuration.
	systemd func() bool
	// start runs argv (replaceable for tests): wait true waits for it (systemctl), otherwise it
	// starts detached.
	start func(argv []string, logPath string, wait bool) error
	// delay gives the dashboard time to see the state "restarting".
	delay time.Duration
}

func newRestarter(cfg *config.Config, cfgPath string, log *slog.Logger) *restarter {
	return &restarter{
		cfg: cfg, cfgPath: cfgPath, log: log, start: startDetached, delay: time.Second,
		systemd: func() bool {
			if os.Getenv("INVOCATION_ID") == "" {
				return false
			}
			m, err := service.New(cfgPath, cfg.LogPath())
			return err == nil && m.InstalledConfig() == cfgPath
		},
	}
}

// command returns the restart command and whether to wait for it.
func (r *restarter) command(exe string) (argv []string, wait bool) {
	if r.systemd() {
		return []string{"systemctl", "--user", "--no-block", "restart", service.Name}, true
	}
	return []string{exe, "restart", "--config", r.cfgPath}, false
}

// restart is called once the new binary is in place.
func (r *restarter) restart(u *update.Updater, res update.Result) {
	time.Sleep(r.delay)
	argv, wait := r.command(res.Binary)
	r.log.Info("restarting after the update", "to", res.To, "command", argv)
	if err := r.start(argv, r.cfg.LogPath(), wait); err != nil {
		r.log.Error("restart after the update failed – restart ADE by hand", "err", err)
		u.Fail(fmt.Errorf("%s was installed, but the restart failed: %w – run `ade restart`", res.To, err))
	}
}

// startDetached starts argv in its own session with output to the daemon log; with wait it
// waits for the command's end.
func startDetached(argv []string, logPath string, wait bool) error {
	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // G304: the daemon log
	if err != nil {
		return err
	}
	defer func() { _ = logf.Close() }()
	cmd := exec.Command(argv[0], argv[1:]...) //nolint:gosec // G204: own binary or systemctl
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if wait {
		return cmd.Run()
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// busyCounter counts running sessions and runs for the update dialog.
func busyCounter(st *store.Store) func(context.Context) (sessions, runs int, err error) {
	return func(ctx context.Context) (int, int, error) {
		ss, err := st.ListSessions(ctx, store.SessionFilter{Active: true, Limit: 10000})
		if err != nil {
			return 0, 0, err
		}
		rs, err := st.ListRuns(ctx, store.RunFilter{Active: true, Limit: 1000})
		if err != nil {
			return 0, 0, err
		}
		return len(ss), len(rs), nil
	}
}
