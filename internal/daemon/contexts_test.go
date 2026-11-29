package daemon

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemoteContextClient(t *testing.T) {
	var gotAuth, gotHost string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotHost = r.Header.Get("Authorization"), r.Host
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/health":
			_, _ = w.Write([]byte(`{"service":"ade","status":"ok","version":"remote","schema":17}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ADE_CREDENTIALS", filepath.Join(dir, "credentials.yaml"))
	t.Setenv("ADE_CONTEXT", "")
	creds := &Credentials{Current: "work", Contexts: map[string]*Context{"work": {URL: srv.URL, Token: "ade_pat_x", CAFile: ca}}}
	if err := creds.Save(); err != nil {
		t.Fatal(err)
	}

	cfg := testConfig(t)
	c := NewClient(cfg)
	if c.Remote() != "work" {
		t.Fatalf("Remote = %q", c.Remote())
	}
	var out map[string]bool
	if err := c.Do(context.Background(), "GET", "/api/projects", nil, &out); err != nil || !out["ok"] {
		t.Fatalf("Do %v %v", out, err)
	}
	if gotAuth != "Bearer ade_pat_x" || strings.HasPrefix(gotHost, "localhost") {
		t.Fatalf("auth %q host %q", gotAuth, gotHost)
	}
	// EnsureRunning doesn't start a local daemon but checks the remote one.
	h, started, err := EnsureRunning(context.Background(), cfg, "")
	if err != nil || started || h.Version != "remote" {
		t.Fatalf("EnsureRunning %+v %v %v", h, started, err)
	}
	// ADE_CONTEXT=local switches back to the local daemon.
	t.Setenv("ADE_CONTEXT", "local")
	if NewClient(cfg).Remote() != "" {
		t.Fatal("local override ignored")
	}
	// A credentials file readable by others is refused.
	t.Setenv("ADE_CONTEXT", "")
	p, _ := CredentialsPath()
	if err := os.Chmod(p, 0o644); err != nil { //nolint:gosec // G302: the test checks this refusal
		t.Fatal(err)
	}
	if _, err := LoadCredentials(); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("readable credentials: %v", err)
	}
	// Unknown context.
	_ = os.Chmod(p, 0o600)
	t.Setenv("ADE_CONTEXT", "nope")
	if err := NewClient(cfg).Do(context.Background(), "GET", "/x", nil, nil); err == nil {
		t.Fatal("unknown context accepted")
	}
}
