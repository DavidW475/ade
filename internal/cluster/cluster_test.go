package cluster

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/DavidW475/ade/internal/store"
)

type hubEnv struct {
	t   *testing.T
	st  *store.Store
	hub *Hub
	srv *httptest.Server
	ca  *CA
	now time.Time
	mu  sync.Mutex
}

func (e *hubEnv) clock() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.now
}

func newHubEnv(t *testing.T) *hubEnv {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "ade.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	e := &hubEnv{t: t, st: st, now: time.Now()}
	ca, err := LoadCA(filepath.Join(t.TempDir(), CADir), e.now)
	if err != nil {
		t.Fatal(err)
	}
	e.ca = ca
	srv := httptest.NewUnstartedServer(nil)
	srv.TLS = &tls.Config{ClientAuth: tls.VerifyClientCertIfGiven, ClientCAs: ca.Pool(), MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	e.hub = NewHub(HubOptions{Store: st, CA: ca, Pin: Pin(srv.Certificate()), Version: "test",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: e.clock, Heartbeat: 50 * time.Millisecond})
	srv.Config.Handler = e.hub.Handler()
	e.srv = srv
	return e
}

func (e *hubEnv) token(name string) string {
	e.t.Helper()
	tok, _, err := e.hub.NewToken(context.Background(), name, "root")
	if err != nil {
		e.t.Fatal(err)
	}
	return tok
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestEnrollment(t *testing.T) {
	e := newHubEnv(t)
	ctx := context.Background()
	tok := e.token("")
	secret, pin, err := ParseToken(tok)
	if err != nil || pin != Pin(e.srv.Certificate()) || secret == "" {
		t.Fatalf("token %q: %v", tok, err)
	}

	// A token whose pin doesn't match the hub: refused before anything is sent.
	other := strings.Replace(tok, pin, strings.Repeat("0", 64), 1)
	if _, err := Enroll(ctx, t.TempDir(), e.srv.URL, other, "gpu-box"); err == nil || !strings.Contains(err.Error(), "pin") {
		t.Fatalf("wrong pin: %v", err)
	}
	// The token is still unused, so it works now.
	dir := t.TempDir()
	st, err := Enroll(ctx, dir, e.srv.URL, tok, "gpu-box")
	if err != nil {
		t.Fatal(err)
	}
	if st.Name != "gpu-box" || st.NodeID == "" || st.Pin != pin {
		t.Fatalf("state %+v", st)
	}
	if _, cert, err := LoadNode(dir); err != nil || cert == nil {
		t.Fatalf("load: %v", err)
	}
	n, err := e.st.GetNode(ctx, "gpu-box")
	if err != nil || n.Status != store.NodeActive || n.CertSerial == "" {
		t.Fatalf("node %+v, %v", n, err)
	}
	// Used once only; already enrolled machines don't enroll again.
	if _, err := Enroll(ctx, t.TempDir(), e.srv.URL, tok, "second"); err == nil || !strings.Contains(err.Error(), "invalid, used or expired") {
		t.Errorf("token used twice: %v", err)
	}
	if _, err := Enroll(ctx, dir, e.srv.URL, e.token(""), "again"); err == nil || !strings.Contains(err.Error(), "already enrolled") {
		t.Errorf("enrolled twice: %v", err)
	}
	// A token's name wins; a taken name is refused without burning the token.
	named := e.token("builder")
	if _, err := Enroll(ctx, t.TempDir(), e.srv.URL, named, "gpu-box"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("taken name: %v", err)
	}
	if st, err := Enroll(ctx, t.TempDir(), e.srv.URL, named, "whatever"); err != nil || st.Name != "builder" {
		t.Errorf("named token: %+v, %v", st, err)
	}
	// Expired.
	late := e.token("")
	e.mu.Lock()
	e.now = e.now.Add(TokenTTL + time.Minute)
	e.mu.Unlock()
	if _, err := Enroll(ctx, t.TempDir(), e.srv.URL, late, "late"); err == nil {
		t.Error("expired token accepted")
	}
}

func caps() Capabilities {
	return Capabilities{OS: "linux", Arch: "amd64", CPUs: 8, Labels: []string{"gpu"}, MaxSessions: 4, Version: "test",
		Agents: map[string]string{"claude": "2.1.0"}}
}

func TestNodeConnectionHeartbeatAndRevoke(t *testing.T) {
	e := newHubEnv(t)
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := Enroll(ctx, dir, e.srv.URL, e.token("worker"), ""); err != nil {
		t.Fatal(err)
	}
	nctx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	var welcomed sync.WaitGroup
	welcomed.Add(1)
	go func() {
		done <- RunNode(nctx, ClientOptions{Dir: dir, Capabilities: caps, Load: func() Heartbeat { return Heartbeat{Sessions: 2} },
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Backoff: 20 * time.Millisecond,
			OnWelcome: func(Welcome) { welcomed.Done() }})
	}()
	welcomed.Wait()
	waitUntil(t, "online with load", func() bool {
		v, err := e.hub.Get(ctx, "worker")
		return err == nil && v.Online && v.Load != nil && v.Load.Sessions == 2
	})
	v, _ := e.hub.Get(ctx, "worker")
	var c Capabilities
	if err := json.Unmarshal(v.Capabilities, &c); err != nil || c.CPUs != 8 || c.Labels[0] != "gpu" || c.Agents["claude"] != "2.1.0" {
		t.Fatalf("capabilities %s", v.Capabilities)
	}
	if v.LastSeen == nil {
		t.Error("last_seen not recorded")
	}

	// Drain: still online, status draining.
	if v, err := e.hub.SetDraining(ctx, "worker", true); err != nil || v.Status != store.NodeDraining || !v.Online {
		t.Fatalf("drain: %+v, %v", v, err)
	}
	// Revoke: the connection ends and the node gives up.
	if _, err := e.hub.Revoke(ctx, "worker"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		var refused *refusedError
		if !errors.As(err, &refused) {
			t.Fatalf("node after revoke: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("node keeps running after revoke")
	}
	stop()
	if v, _ := e.hub.Get(ctx, "worker"); v.Online {
		t.Error("revoked node online")
	}
}

func TestReconnectAndOffline(t *testing.T) {
	e := newHubEnv(t)
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := Enroll(ctx, dir, e.srv.URL, e.token("worker"), ""); err != nil {
		t.Fatal(err)
	}
	_, cert, err := LoadNode(dir)
	if err != nil {
		t.Fatal(err)
	}
	// A node that says hello and then goes silent is offline after three heartbeats.
	st, _, _ := LoadNode(dir)
	httpc := &http.Client{Transport: &http.Transport{TLSClientConfig: hubTLS("127.0.0.1", st.Pin, cert)}}
	c, _, err := dialHub(ctx, e.srv.URL, httpc)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.CloseNow() }()
	if err := writeMsg(ctx, c, Message{Type: "hello", Hello: &Hello{Protocol: ProtocolVersion, Capabilities: caps()}}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "online", func() bool { v, _ := e.hub.Get(ctx, "worker"); return v.Online })
	waitUntil(t, "offline after missed heartbeats", func() bool { v, _ := e.hub.Get(ctx, "worker"); return !v.Online })

	// The real client reconnects after the hub went away and came back (here: the connection is
	// cut by a second connection of the same node, which replaces the first).
	nctx, stop := context.WithCancel(ctx)
	defer stop()
	var mu sync.Mutex
	welcomes := 0
	go func() {
		_ = RunNode(nctx, ClientOptions{Dir: dir, Capabilities: caps, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Backoff: 20 * time.Millisecond, OnWelcome: func(Welcome) { mu.Lock(); welcomes++; mu.Unlock() }})
	}()
	waitUntil(t, "first connection", func() bool { mu.Lock(); defer mu.Unlock(); return welcomes == 1 })
	e.hub.mu.Lock()
	for _, nc := range e.hub.conns {
		nc.cancel()
	}
	e.hub.mu.Unlock()
	waitUntil(t, "reconnected", func() bool { mu.Lock(); defer mu.Unlock(); return welcomes >= 2 })
	waitUntil(t, "online again", func() bool { v, _ := e.hub.Get(ctx, "worker"); return v.Online })
}

func TestConnectionNeedsTheNodeCertificate(t *testing.T) {
	e := newHubEnv(t)
	ctx := context.Background()
	pin := Pin(e.srv.Certificate())
	// Without a client certificate.
	httpc := &http.Client{Transport: &http.Transport{TLSClientConfig: hubTLS("127.0.0.1", pin, nil)}}
	if _, code, err := dialHub(ctx, e.srv.URL, httpc); err == nil || code != http.StatusUnauthorized {
		t.Errorf("without a client certificate: %v", err)
	}
	// With a certificate of another CA: the TLS handshake fails.
	foreign := newHubEnv(t)
	dir := t.TempDir()
	if _, err := Enroll(ctx, dir, foreign.srv.URL, foreign.token("x"), ""); err != nil {
		t.Fatal(err)
	}
	_, cert, _ := LoadNode(dir)
	httpc = &http.Client{Transport: &http.Transport{TLSClientConfig: hubTLS("127.0.0.1", pin, cert)}}
	if _, _, err := dialHub(ctx, e.srv.URL, httpc); err == nil {
		t.Error("certificate of a foreign CA accepted")
	}
	// A replaced certificate (re-enrolled under the same ID is impossible; here the serial
	// changes in the store) is refused.
	mine := t.TempDir()
	if _, err := Enroll(ctx, mine, e.srv.URL, e.token("w2"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.GetNode(ctx, "w2"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.DB().ExecContext(ctx, `UPDATE nodes SET cert_serial = 'ff' WHERE name = 'w2'`); err != nil {
		t.Fatal(err)
	}
	err := RunNode(ctx, ClientOptions{Dir: mine, Capabilities: caps, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	var refused *refusedError
	if !errors.As(err, &refused) {
		t.Errorf("replaced certificate: %v", err)
	}
}

// dialHub opens the node connection and returns the handshake's status code.
func dialHub(ctx context.Context, hubURL string, httpc *http.Client) (*websocket.Conn, int, error) {
	c, res, err := websocket.Dial(ctx, "wss"+strings.TrimPrefix(hubURL, "https")+ConnectPath, &websocket.DialOptions{HTTPClient: httpc})
	code := 0
	if res != nil {
		code = res.StatusCode
		if res.Body != nil {
			_ = res.Body.Close()
		}
	}
	return c, code, err
}
