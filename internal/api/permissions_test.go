package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/DavidW475/ade/internal/account"
	"github.com/DavidW475/ade/internal/credential"
	"github.com/DavidW475/ade/internal/project"
	"github.com/DavidW475/ade/internal/store"
	"github.com/DavidW475/ade/internal/workspace"
)

// TestEveryRouteHasAPermission: every route behind requireAuth/requireAdmin has an entry in
// routePerms, and every entry belongs to a route (no stale permissions).
func TestEveryRouteHasAPermission(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`mux\.HandleFunc\("([A-Z]+ [^"]+)", s\.(requireAuth|requireAdmin)\(`)
	seen := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		data, err := os.ReadFile(f) //nolint:gosec // G304: source files of the package
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(data), -1) {
			seen[m[1]] = true
			if _, ok := routePerms[m[1]]; !ok {
				t.Errorf("%s: route %q has no entry in routePerms", f, m[1])
			}
		}
	}
	if len(seen) < 60 {
		t.Fatalf("only %d routes found – did the registration change?", len(seen))
	}
	for p := range routePerms {
		if !seen[p] {
			t.Errorf("routePerms has %q, but no such route is registered", p)
		}
	}
}

func TestAccessMay(t *testing.T) {
	a := &access{cap: permMaintain, roles: map[string]string{"p1": "maintainer", "p2": "developer", "p3": "viewer"}}
	for _, c := range []struct {
		need    perm
		project string
		want    bool
	}{
		{permLogin, "", true}, {permRead, "", true}, {permAdmin, "", false},
		{permMaintain, "p1", true}, {permWork, "p2", true}, {permMaintain, "p2", false},
		{permRead, "p3", true}, {permWork, "p3", false}, {permRead, "p4", false},
	} {
		if got := a.may(c.need, c.project); got != c.want {
			t.Errorf("may(%d, %s) = %v", c.need, c.project, got)
		}
	}
	// Global viewer: at most reading, also as maintainer of a project.
	v := &access{cap: permRead, roles: map[string]string{"p1": "maintainer"}}
	if !v.may(permRead, "p1") || v.may(permWork, "p1") {
		t.Error("global viewer")
	}
}

// newPermEnv is an accountsEnv with two registered projects and a workspace in each.
// newPermEnv builds a server with two projects; extra can add options (e.g. approvals).
func newPermEnv(t *testing.T, extra ...func(*Options, *store.Store)) (e *accountsEnv, p1, p2, ws1, ws2 string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "ade.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ps := project.NewService(st)
	wm := workspace.NewManager(st, ps, filepath.Join(t.TempDir(), "ws"), log)
	t.Cleanup(wm.Close)
	acc, err := account.New(account.Options{Store: st, RPID: "ade.example.lan", Origin: publicOrigin, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	creds, err := credential.Open(t.TempDir(), st)
	if err != nil {
		t.Fatal(err)
	}
	auth := NewAuth(testSecret)
	opts := Options{Version: "test", Port: "7000", Store: st, Auth: auth, Logger: log, Projects: ps, Workspaces: wm,
		Accounts: acc, Users: st, Members: st, Usage: st, Credentials: creds,
		Remote: &Remote{Host: "ade.example.lan", Port: "7443", URL: publicOrigin + "/"}}
	for _, f := range extra {
		f(&opts, st)
	}
	s := New(opts)
	e = &accountsEnv{t: t, s: s, auth: auth, st: st}
	mk := func() (string, string) {
		repo := t.TempDir()
		for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"commit", "-q", "--allow-empty", "-m", "init"}} {
			cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
			cmd.Dir = repo
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		p, err := ps.Add(ctx, repo)
		if err != nil {
			t.Fatal(err)
		}
		w, err := wm.Create(ctx, p.ID, workspace.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return p.ID, w.ID
	}
	p1, ws1 = mk()
	p2, ws2 = mk()
	return e, p1, p2, ws1, ws2
}

func TestProjectPermissions(t *testing.T) {
	// Host workspaces for users (remote.users_without_sandbox): the test has no sandbox.
	e, p1, p2, ws1, ws2 := newPermEnv(t, func(o *Options, _ *store.Store) { o.UsersWithoutSandbox = true })
	_, dev := e.register("dev", store.RoleMember)
	_, view := e.register("view", store.RoleViewer)
	_, admin := e.register("root", store.RoleAdmin)
	// The owner (local secret) makes dev a developer of p1 and view a maintainer of p1 (capped to
	// reading by the global viewer role).
	for user, role := range map[string]string{"dev": "developer", "view": "maintainer"} {
		if w := e.local("PUT", "/api/projects/"+p1+"/members/"+user, SetMemberRequest{Role: role}); w.Code != http.StatusOK {
			t.Fatalf("set member %s: %d %s", user, w.Code, w.Body)
		}
	}

	var ps []map[string]any
	w := e.remote("GET", "/api/projects", dev, nil)
	if err := json.Unmarshal(w.Body.Bytes(), &ps); err != nil || len(ps) != 1 || ps[0]["id"] != p1 {
		t.Fatalf("dev sees projects %v", ps)
	}
	if w := e.remote("GET", "/api/projects", admin, nil); !strings.Contains(w.Body.String(), p2) {
		t.Fatal("admin doesn't see all projects")
	}
	for _, c := range []struct {
		name, method, path, cookie string
		want                       int
	}{
		{"dev reads p1", "GET", "/api/projects/" + p1, dev, http.StatusOK},
		{"dev reads p2", "GET", "/api/projects/" + p2, dev, http.StatusNotFound},
		{"dev reads ws1", "GET", "/api/workspaces/" + ws1, dev, http.StatusOK},
		{"dev reads ws2", "GET", "/api/workspaces/" + ws2, dev, http.StatusNotFound},
		{"dev diff ws2", "GET", "/api/workspaces/" + ws2 + "/diff", dev, http.StatusNotFound},
		{"dev merges ws1", "POST", "/api/workspaces/" + ws1 + "/merge", dev, http.StatusForbidden},
		{"dev discards ws1", "DELETE", "/api/workspaces/" + ws1, dev, http.StatusForbidden},
		{"dev manages members", "PUT", "/api/projects/" + p1 + "/members/view", dev, http.StatusForbidden},
		{"dev adds project", "POST", "/api/projects", dev, http.StatusForbidden},
		{"dev lists users", "GET", "/api/users", dev, http.StatusForbidden},
		{"viewer reads p1", "GET", "/api/workspaces/" + ws1 + "/diff", view, http.StatusOK},
		{"viewer creates workspace", "POST", "/api/projects/" + p1 + "/workspaces", view, http.StatusForbidden},
		{"viewer collects", "POST", "/api/workspaces/" + ws1 + "/collect", view, http.StatusForbidden},
		{"usage of p2", "GET", "/api/usage?project_id=" + p2, dev, http.StatusNotFound},
		{"runs of p2", "GET", "/api/runs?project_id=" + p2, dev, http.StatusNotFound},
		{"admin reads ws2", "GET", "/api/workspaces/" + ws2, admin, http.StatusOK},
	} {
		var body any
		if c.method == "PUT" {
			body = SetMemberRequest{Role: "viewer"}
		}
		if c.method == "POST" && strings.HasSuffix(c.path, "/api/projects") {
			body = AddProjectRequest{Path: "/tmp"}
		}
		if w := e.remote(c.method, c.path, c.cookie, body); w.Code != c.want {
			t.Errorf("%s: %d, want %d (%s)", c.name, w.Code, c.want, w.Body)
		}
	}
	// dev can create a workspace in p1; it records dev as creator.
	w = e.remote("POST", "/api/projects/"+p1+"/workspaces", dev, map[string]any{})
	if w.Code != http.StatusCreated || !strings.Contains(w.Body.String(), `"created_by":"dev"`) {
		t.Fatalf("dev creates workspace: %d %s", w.Code, w.Body)
	}
	// Removing the membership hides the project again.
	if w := e.local("DELETE", "/api/projects/"+p1+"/members/dev", nil); w.Code != http.StatusNoContent {
		t.Fatalf("remove member: %d", w.Code)
	}
	if w := e.remote("GET", "/api/projects/"+p1, dev, nil); w.Code != http.StatusNotFound {
		t.Fatalf("after removal: %d", w.Code)
	}
}
