package daemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/DavidW475/ade/internal/cluster"
	"github.com/DavidW475/ade/internal/config"
	"github.com/DavidW475/ade/internal/store"
)

// RunNode runs this machine as a node of a hub (M16, #147): it keeps the connection to the hub
// with heartbeats and its capabilities. Workspaces and agents on nodes follow with #148.
func RunNode(ctx context.Context, cfg *config.Config, version string, log *slog.Logger) error {
	if err := privateDir(cfg.DataDir, log); err != nil {
		return err
	}
	lock, err := acquireLock(cfg.LockPath())
	if err != nil {
		return err
	}
	defer lock.release()
	dir := filepath.Join(cfg.DataDir, cluster.NodeDir)
	st, _, err := cluster.LoadNode(dir)
	if err != nil {
		return err
	}
	log.Info("ADE node starting", "version", version, "hub", st.HubURL, "node", st.Name)
	caps := nodeCapabilities(cfg, version)
	return cluster.RunNode(ctx, cluster.ClientOptions{
		Dir: dir, Logger: log,
		Capabilities: func() cluster.Capabilities { return caps },
		Load:         nodeLoad,
		OnWelcome: func(w cluster.Welcome) {
			if w.Draining {
				log.Info("the hub drains this node: no new work")
			}
		},
	})
}

// nodeCapabilities collects what the hub needs for placement.
func nodeCapabilities(cfg *config.Config, version string) cluster.Capabilities {
	c := cluster.Capabilities{
		OS: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU(), Version: version,
		Labels: cfg.Node.Labels, MaxSessions: cfg.Node.MaxSessions, Agents: map[string]string{},
	}
	c.MemoryMB = meminfo("MemTotal")
	var fs syscall.Statfs_t
	if err := syscall.Statfs(cfg.DataDir, &fs); err == nil {
		c.DiskFreeMB = int64(fs.Bavail) * int64(fs.Bsize) >> 20 //nolint:gosec // G115: block counts fit
	}
	for _, rt := range []string{cfg.Sandbox.Docker, "docker", "podman"} {
		if rt == "" {
			continue
		}
		if v := commandVersion(rt, "version", "--format", "{{.Server.Version}}"); v != "" {
			c.ContainerRuntime = filepath.Base(rt) + " " + v
			break
		}
	}
	for name, bin := range map[string]string{"claude": "claude", "codex": "codex"} {
		if v := commandVersion(bin, "--version"); v != "" {
			c.Agents[name] = v
		}
	}
	return c
}

// commandVersion runs a version command with a short timeout (” if it fails).
func commandVersion(bin string, args ...string) string {
	if _, err := exec.LookPath(bin); err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, args...).Output() //nolint:gosec // G204: fixed binaries and arguments
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if len(line) > 80 {
		line = line[:80]
	}
	return line
}

// meminfo returns a field of /proc/meminfo in MiB (0: unknown).
func meminfo(field string) int64 {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok || k != field {
			continue
		}
		kb, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(v), " kB"), 10, 64)
		if err == nil {
			return kb >> 10
		}
	}
	return 0
}

func nodeLoad() cluster.Heartbeat {
	hb := cluster.Heartbeat{MemFreeMB: meminfo("MemAvailable")}
	if data, err := os.ReadFile("/proc/loadavg"); err == nil {
		if f := strings.Fields(string(data)); len(f) > 0 {
			hb.Load1, _ = strconv.ParseFloat(f[0], 64)
		}
	}
	return hb
}

// hubServer creates the listener for nodes: TLS with the remote listener's certificate, client
// certificates of the node CA if given (enrollment comes without one).
func hubServer(cfg *config.Config, st *store.Store, version string, log *slog.Logger) (*cluster.Hub, *http.Server, net.Listener, error) {
	cert, err := remoteCert(cfg, log)
	if err != nil {
		return nil, nil, nil, err
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return nil, nil, nil, fmt.Errorf("remote.tls: %w", err)
	}
	ca, err := cluster.LoadCA(filepath.Join(cfg.DataDir, cluster.CADir), time.Now())
	if err != nil {
		return nil, nil, nil, err
	}
	hub := cluster.NewHub(cluster.HubOptions{Store: st, CA: ca, Pin: cluster.Pin(leaf), Version: version, Logger: log})
	ln, err := net.Listen("tcp", cfg.Hub.Listen)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("listen on %s: %w", cfg.Hub.Listen, err)
	}
	srv := &http.Server{
		Handler: hub.Handler(),
		TLSConfig: &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{cert},
			ClientAuth:   tls.VerifyClientCertIfGiven,
			ClientCAs:    ca.Pool(),
		},
		TLSNextProto:      map[string]func(*http.Server, *tls.Conn, http.Handler){},
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	return hub, srv, ln, nil
}
