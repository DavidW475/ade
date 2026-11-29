package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DavidW475/ade/internal/cluster"
	"github.com/DavidW475/ade/internal/store"
)

func TestNodeRoutes(t *testing.T) {
	var hub *cluster.Hub
	var nodeSrv *httptest.Server
	e, _, _, _, _ := newPermEnv(t, func(o *Options, st *store.Store) {
		ca, err := cluster.LoadCA(filepath.Join(t.TempDir(), cluster.CADir), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		nodeSrv = httptest.NewUnstartedServer(nil)
		nodeSrv.TLS = &tls.Config{ClientAuth: tls.VerifyClientCertIfGiven, ClientCAs: ca.Pool(), MinVersion: tls.VersionTLS12}
		nodeSrv.StartTLS()
		t.Cleanup(nodeSrv.Close)
		hub = cluster.NewHub(cluster.HubOptions{Store: st, CA: ca, Pin: cluster.Pin(nodeSrv.Certificate()), Version: "test",
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		nodeSrv.Config.Handler = hub.Handler()
		o.Nodes, o.HubURL, o.Audit = hub, nodeSrv.URL, st
	})
	_, dev := e.register("dev", store.RoleMember)
	_, admin := e.register("root", store.RoleAdmin)

	for _, c := range []struct{ method, path string }{{"GET", "/api/nodes"}, {"POST", "/api/nodes/tokens"}, {"POST", "/api/nodes/x/revoke"}} {
		if w := e.remote(c.method, c.path, dev, map[string]any{}); w.Code != http.StatusForbidden {
			t.Errorf("member %s %s: %d", c.method, c.path, w.Code)
		}
	}
	w := e.remote("POST", "/api/nodes/tokens", admin, NodeTokenRequest{Name: "gpu-box"})
	var tok NodeTokenResponse
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &tok) != nil || !strings.HasPrefix(tok.Token, cluster.EnrollPrefix) ||
		!strings.Contains(tok.Command, "ade node enroll "+nodeSrv.URL+" --token "+tok.Token) {
		t.Fatalf("token: %d %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "--name") {
		t.Errorf("named token asks for a name: %s", tok.Command)
	}
	if _, err := cluster.Enroll(context.Background(), t.TempDir(), nodeSrv.URL, tok.Token, ""); err != nil {
		t.Fatal(err)
	}
	var ns []cluster.NodeView
	if w := e.remote("GET", "/api/nodes", admin, nil); json.Unmarshal(w.Body.Bytes(), &ns) != nil || len(ns) != 1 || ns[0].Name != "gpu-box" || ns[0].Online {
		t.Fatalf("list: %s", w.Body)
	}
	if w := e.remote("POST", "/api/nodes/gpu-box/drain", admin, DrainRequest{Draining: true}); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"draining"`) {
		t.Errorf("drain: %d %s", w.Code, w.Body)
	}
	if w := e.remote("POST", "/api/nodes/gpu-box/revoke", admin, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"revoked"`) {
		t.Errorf("revoke: %d %s", w.Code, w.Body)
	}
	if w := e.remote("POST", "/api/nodes/gpu-box/drain", admin, DrainRequest{Draining: false}); w.Code != http.StatusConflict {
		t.Errorf("drain a revoked node: %d", w.Code)
	}
	es, _ := e.st.ListAudit(context.Background(), store.AuditFilter{Action: "node."})
	got := map[string]bool{}
	for _, a := range es {
		got[a.Action] = true
	}
	for _, want := range []string{"node.token", "node.enroll", "node.drain", "node.revoke"} {
		if !got[want] {
			t.Errorf("audit misses %s: %+v", want, es)
		}
	}
}
