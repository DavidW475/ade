package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/DavidW475/ade/internal/update"
)

// fakeReleases serves one release whose archive download blocks until release is closed.
func fakeReleases(t *testing.T) (*httptest.Server, chan struct{}) {
	release := make(chan struct{})
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/" + update.Repo + "/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v9.0.0", "html_url": "https://example.invalid/v9.0.0",
				"assets": []map[string]string{
					{"name": update.AssetName("amd64"), "browser_download_url": srv.URL + "/a"},
					{"name": "checksums.txt", "browser_download_url": srv.URL + "/sums"},
				},
			})
		case "/sums":
			_, _ = w.Write([]byte("0000000000000000000000000000000000000000000000000000000000000000  " + update.AssetName("amd64") + "\n"))
		case "/a":
			select {
			case <-release:
			case <-r.Context().Done():
			}
			http.Error(w, "gone", http.StatusGone)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
		srv.Close()
	})
	return srv, release
}

func TestUpdateAPI(t *testing.T) {
	gh, _ := fakeReleases(t)
	exe := filepath.Join(t.TempDir(), "ade")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil { //nolint:gosec // test binary
		t.Fatal(err)
	}
	newServer := func(version string) *Server {
		u := update.New(update.Options{
			Current: version, Check: true, API: gh.URL, Client: gh.Client(), Arch: "amd64", GH: "-",
			Executable: func() (string, error) { return exe, nil },
		})
		return New(Options{
			Version: version, Port: "7000", Store: fakeStore{}, Auth: NewAuth(testSecret), Update: u,
			Busy: func(context.Context) (int, int, error) { return 2, 1, nil },
		})
	}
	auth := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+testSecret) }

	s := newServer("v1.0.0")
	if w := do(s, "GET", "/api/update", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("GET without auth: %d", w.Code)
	}
	if w := do(s, "POST", "/api/update", func(r *http.Request) { r.Body = http.NoBody }); w.Code != http.StatusUnauthorized {
		t.Fatalf("POST without auth: %d", w.Code)
	}
	if w := do(s, "POST", "/api/update", func(r *http.Request) {
		auth(r)
		r.Header.Set("Origin", "https://evil.example")
	}); w.Code != http.StatusForbidden {
		t.Fatalf("foreign origin: %d", w.Code)
	}

	w := do(s, "GET", "/api/update?refresh=1", auth)
	var st UpdateStatus
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &st) != nil {
		t.Fatalf("GET: %d %s", w.Code, w.Body)
	}
	if st.Latest != "v9.0.0" || !st.Available || !st.CanUpdate || !st.MayUpdate || st.RunningSessions != 2 || st.RunningRuns != 1 {
		t.Fatalf("status = %+v", st)
	}

	if w := do(s, "POST", "/api/update", auth); w.Code != http.StatusAccepted {
		t.Fatalf("start: %d %s", w.Code, w.Body)
	}
	// The download blocks: a second update conflicts.
	if w := do(s, "POST", "/api/update", auth); w.Code != http.StatusConflict {
		t.Fatalf("second start: %d %s", w.Code, w.Body)
	}

	dev := newServer("v1.0.0-2-gabcdef0")
	if w := do(dev, "POST", "/api/update", auth); w.Code != http.StatusBadRequest {
		t.Fatalf("dev build: %d %s", w.Code, w.Body)
	}
	w = do(dev, "GET", "/api/update?refresh=1", auth)
	st = UpdateStatus{}
	if json.Unmarshal(w.Body.Bytes(), &st) != nil || st.CanUpdate || st.Available || st.Latest != "" || st.CheckedAt != nil {
		t.Fatalf("dev status = %+v", st)
	}
}
