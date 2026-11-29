package daemon

import (
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/DavidW475/ade/internal/config"
	"github.com/DavidW475/ade/internal/update"
)

func TestRestartAfterUpdate(t *testing.T) {
	cfg := &config.Config{DataDir: t.TempDir()}
	for _, tc := range []struct {
		name    string
		systemd bool
		want    []string
		wait    bool
	}{
		{"service", true, []string{"systemctl", "--user", "--no-block", "restart", "ade.service"}, true},
		{"background process", false, []string{"/opt/bin/ade", "restart", "--config", "/home/u/.config/ade/config.yaml"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			var waited bool
			r := &restarter{
				cfg: cfg, cfgPath: "/home/u/.config/ade/config.yaml", log: slog.New(slog.NewTextHandler(io.Discard, nil)),
				systemd: func() bool { return tc.systemd },
				start: func(argv []string, _ string, wait bool) error {
					got, waited = argv, wait
					return nil
				},
			}
			u := update.New(update.Options{Current: "v1.0.0"})
			r.restart(u, update.Result{To: "v1.1.0", Binary: "/opt/bin/ade"})
			if !slices.Equal(got, tc.want) || waited != tc.wait {
				t.Fatalf("command = %v (wait %v), want %v (wait %v)", got, waited, tc.want, tc.wait)
			}
			if s := u.Status(); s.State == update.StateFailed {
				t.Fatalf("status = %+v", s)
			}
		})
	}

	t.Run("failure is reported", func(t *testing.T) {
		r := &restarter{
			cfg: cfg, log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			systemd: func() bool { return true },
			start:   func([]string, string, bool) error { return errors.New("boom") },
		}
		u := update.New(update.Options{Current: "v1.0.0"})
		r.restart(u, update.Result{To: "v1.1.0"})
		if s := u.Status(); s.State != update.StateFailed || !strings.Contains(s.Error, "ade restart") {
			t.Fatalf("status = %+v", s)
		}
	})
}

func TestStartDetached(t *testing.T) {
	logPath := t.TempDir() + "/daemon.log"
	if err := startDetached([]string{"sh", "-c", "echo hello"}, logPath, true); err != nil {
		t.Fatal(err)
	}
	if err := startDetached([]string{"false"}, logPath, true); err == nil {
		t.Fatal("exit code not reported")
	}
}
