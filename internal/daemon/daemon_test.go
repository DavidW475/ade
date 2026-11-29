package daemon

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DavidW475/ade/internal/config"
)

func testConfig(t *testing.T) *config.Config {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	dir := t.TempDir()
	return &config.Config{
		Listen:        addr,
		DataDir:       filepath.Join(dir, "data"),
		WorkspacesDir: filepath.Join(dir, "ws"),
	}
}

func TestRunServesAndCleansUp(t *testing.T) {
	cfg := testConfig(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, "", "test", slog.New(slog.NewTextHandler(io.Discard, nil))) }()

	c := NewClient(cfg)
	// Generous: under -race and with parallel packages the start sometimes takes over 5 s in CI.
	waitCtx, waitCancel := context.WithTimeout(ctx, 30*time.Second)
	defer waitCancel()
	h, err := c.WaitHealthy(waitCtx)
	if err != nil {
		// If Run ended early, report its error instead of only the timeout.
		select {
		case runErr := <-done:
			t.Fatalf("daemon ended: %v (%v)", runErr, err)
		default:
		}
		t.Fatal(err)
	}
	if h.Version != "test" || h.Schema < 1 {
		t.Fatalf("Health = %#v", h)
	}

	st, err := os.Stat(cfg.SecretPath())
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("secret permissions = %v", st.Mode().Perm())
	}

	login, err := c.LoginURL(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(login, "http://localhost:"+cfg.Port()+"/auth/login?ticket=") {
		t.Fatalf("LoginURL = %q", login)
	}

	// Redeem the ticket over the real connection.
	req, _ := http.NewRequest("GET", strings.Replace(login, "localhost", "127.0.0.1", 1), nil)
	req.Host = "localhost:" + cfg.Port()
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login: HTTP %d", resp.StatusCode)
	}

	if pid := readPID(cfg.LockPath()); pid != os.Getpid() {
		t.Errorf("PID in lock file = %d, want %d", pid, os.Getpid())
	}

	// A second daemon on the same data directory – even on another port – does not start
	// and does not overwrite the secret.
	before, _ := os.ReadFile(cfg.SecretPath())
	other := *cfg
	other.Listen = testConfig(t).Listen
	err = Run(ctx, &other, "", "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("second daemon: err = %v, want ErrAlreadyRunning", err)
	}
	after, _ := os.ReadFile(cfg.SecretPath())
	if string(before) != string(after) {
		t.Fatal("second daemon overwrote the secret")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon does not stop")
	}
	if _, err := os.Stat(cfg.SecretPath()); !os.IsNotExist(err) {
		t.Errorf("secret still exists after shutdown: %v", err)
	}

	// After stopping, the lock is free.
	l, err := acquireLock(cfg.LockPath())
	if err != nil {
		t.Fatalf("lock after shutdown: %v", err)
	}
	l.release()
}

func TestHealthNotRunning(t *testing.T) {
	cfg := testConfig(t)
	if _, err := NewClient(cfg).Health(context.Background()); err == nil {
		t.Fatal("expected an error")
	}
}

func TestPrivateDirTightensPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil { // bypass the umask
		t.Fatal(err)
	}
	if err := privateDir(dir, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m := fi.Mode().Perm(); m != 0o700 {
		t.Fatalf("permissions %o, want 700", m)
	}
}

func TestRunRemoteListener(t *testing.T) {
	cfg := testConfig(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	remoteAddr := ln.Addr().String()
	_ = ln.Close()
	_, port, _ := net.SplitHostPort(remoteAddr)
	cfg.Remote = &config.Remote{Listen: remoteAddr, PublicURL: "https://ade.example.lan:" + port, TLS: config.TLS{SelfSigned: true}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, "", "test", slog.New(slog.NewTextHandler(io.Discard, nil))) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	}()
	c := NewClient(cfg)
	waitCtx, waitCancel := context.WithTimeout(ctx, 30*time.Second)
	defer waitCancel()
	if _, err := c.WaitHealthy(waitCtx); err != nil {
		t.Fatal(err)
	}

	caPEM, err := os.ReadFile(filepath.Join(cfg.TLSDir(), "ca.crt"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	client := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "ade.example.lan", MinVersion: tls.VersionTLS12},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	type answer struct {
		StatusCode int
		Proto      string
		cookies    []*http.Cookie
	}
	get := func(path string, mod func(*http.Request)) answer {
		t.Helper()
		req, _ := http.NewRequest("GET", "https://"+remoteAddr+path, nil)
		req.Host = "ade.example.lan:" + port
		if mod != nil {
			mod(req)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return answer{resp.StatusCode, resp.Proto, resp.Cookies()}
	}
	if r := get("/api/health", nil); r.StatusCode != http.StatusOK || r.Proto != "HTTP/1.1" {
		t.Fatalf("health over TLS: %d %s", r.StatusCode, r.Proto)
	}
	secret, _ := os.ReadFile(cfg.SecretPath())
	if r := get("/api/session", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(secret))) }); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("secret over the remote listener: %d", r.StatusCode)
	}
	// User accounts are wired up with the remote listener.
	var session struct {
		Accounts bool `json:"accounts"`
	}
	if err := c.Do(ctx, http.MethodGet, "/api/session", nil, &session); err != nil || !session.Accounts {
		t.Fatalf("accounts not enabled: %+v %v", session, err)
	}
	link, err := c.RemoteLoginURL(ctx)
	if err != nil || !strings.HasPrefix(link, "https://ade.example.lan:"+port+"/auth/login?ticket=") {
		t.Fatalf("remote link %q %v", link, err)
	}
	if r := get(strings.TrimPrefix(link, "https://ade.example.lan:"+port), nil); r.StatusCode != http.StatusSeeOther || len(r.cookies) != 1 || !r.cookies[0].Secure {
		t.Fatalf("remote login: %d %v", r.StatusCode, r.cookies)
	}
}
