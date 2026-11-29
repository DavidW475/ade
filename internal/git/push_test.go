package git

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// tokenServer serves the bare repositories in root through git http-backend over TLS and only
// lets requests with the basic auth user/token in.
func tokenServer(t *testing.T, root, user, token string) *httptest.Server {
	t.Helper()
	bin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not found")
	}
	backend := &cgi.Handler{
		Path: bin, Args: []string{"http-backend"}, Dir: root,
		Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "PATH=" + os.Getenv("PATH")},
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != user || p != token {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_SSL_CAINFO", ca)
	return srv
}

func TestPushWithToken(t *testing.T) {
	repo := newTestRepo(t)
	root := t.TempDir()
	run(t, root, "init", "-q", "--bare", "r.git")
	run(t, filepath.Join(root, "r.git"), "config", "http.receivepack", "true")
	srv := tokenServer(t, root, "x-access-token", "s3cret")
	// A helper from the user's configuration must neither answer nor learn the token.
	marker := filepath.Join(t.TempDir(), "helper-called")
	run(t, repo, "config", "credential.helper", "!f() { echo called >> "+marker+"; echo username=x-access-token; echo password=wrong; }; f")
	ctx := context.Background()

	err := PushWithToken(ctx, repo, srv.URL+"/r.git", "main", "x-access-token", "wrong")
	if err == nil {
		t.Fatal("push with a wrong token succeeded")
	}
	if strings.Contains(err.Error(), "wrong") {
		t.Errorf("error shows the token: %v", err)
	}
	if err := PushWithToken(ctx, repo, srv.URL+"/r.git", "main", "x-access-token", "s3cret"); err != nil {
		t.Fatal(err)
	}
	if got, want := run(t, filepath.Join(root, "r.git"), "rev-parse", "main"), run(t, repo, "rev-parse", "main"); got != want {
		t.Errorf("remote main = %s, want %s", got, want)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the user's credential helper was called")
	}
	if cfg, _ := os.ReadFile(filepath.Join(repo, ".git", "config")); strings.Contains(string(cfg), "s3cret") {
		t.Error("token written to the repository configuration")
	}
}
