package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DavidW475/ade/internal/apperr"
)

func TestParseVersion(t *testing.T) {
	for _, tc := range []struct {
		in string
		ok bool
	}{
		{"v1.2.3", true}, {"v0.2.0-rc.1", true},
		{"dev", false}, {"v0.2.0-3-gabc1234", false}, {"v0.2.0-dirty", false},
		{"v0.2.0-3-gabc1234-dirty", false}, {"1.2.3", false}, {"v1.2", false}, {"v1.2.3-rc.0", false},
	} {
		if _, ok := ParseVersion(tc.in); ok != tc.ok {
			t.Errorf("ParseVersion(%q) ok = %v, want %v", tc.in, ok, tc.ok)
		}
	}
	order := []string{"v0.1.9", "v0.2.0-rc.1", "v0.2.0-rc.2", "v0.2.0", "v0.2.1", "v0.10.0", "v1.0.0"}
	for i := range order {
		for j := range order {
			a, _ := ParseVersion(order[i])
			b, _ := ParseVersion(order[j])
			if got := a.Less(b); got != (i < j) {
				t.Errorf("%s < %s = %v", order[i], order[j], got)
			}
		}
	}
}

// fakeGitHub serves releases and their assets.
type fakeGitHub struct {
	*httptest.Server
	releases []map[string]any
	files    map[string][]byte
	requests atomic.Int32
	etag     string
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	g := &fakeGitHub{files: map[string][]byte{}, etag: `"v1"`}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.requests.Add(1)
		switch {
		case r.URL.Path == "/repos/"+Repo+"/releases/latest":
			if r.Header.Get("If-None-Match") == g.etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			for _, rel := range g.releases {
				if !rel["prerelease"].(bool) {
					w.Header().Set("ETag", g.etag)
					_ = json.NewEncoder(w).Encode(rel)
					return
				}
			}
			http.NotFound(w, r)
		case r.URL.Path == "/repos/"+Repo+"/releases":
			_ = json.NewEncoder(w).Encode(g.releases)
		case strings.HasPrefix(r.URL.Path, "/download/"):
			data, ok := g.files[strings.TrimPrefix(r.URL.Path, "/download/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(g.Close)
	return g
}

// addRelease publishes a release whose binary reports version (default: the tag).
func (g *fakeGitHub) addRelease(t *testing.T, tag string, pre bool, reports string) {
	t.Helper()
	if reports == "" {
		reports = tag
	}
	archive := tarGz(t, "ade", fmt.Sprintf("#!/bin/sh\necho 'ade %s (commit abc, go1.26 linux/amd64)'\n", reports))
	sum := sha256.Sum256(archive)
	g.files[tag+"/ade_linux_amd64.tar.gz"] = archive
	g.files[tag+"/checksums.txt"] = fmt.Appendf(nil, "%s  ade_linux_amd64.tar.gz\n%s  ade_linux_arm64.tar.gz\n",
		hex.EncodeToString(sum[:]), strings.Repeat("0", 64))
	assets := []map[string]string{}
	for _, n := range []string{"ade_linux_amd64.tar.gz", "checksums.txt"} {
		assets = append(assets, map[string]string{"name": n, "browser_download_url": g.URL + "/download/" + tag + "/" + n})
	}
	g.releases = append([]map[string]any{{
		"tag_name": tag, "html_url": "https://github.com/" + Repo + "/releases/tag/" + tag,
		"draft": false, "prerelease": pre, "assets": assets,
	}}, g.releases...)
}

func tarGz(t *testing.T, name, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, f := range []struct{ name, body string }{{"README.md", "readme"}, {name, content}} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o755, Size: int64(len(f.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// installed creates a fake installed binary and returns its path.
func installed(t *testing.T) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "ade")
	if err := os.WriteFile(exe, []byte("old binary"), 0o755); err != nil { //nolint:gosec // test binary
		t.Fatal(err)
	}
	return exe
}

func newTestUpdater(g *fakeGitHub, current, exe string, pre bool) *Updater {
	u := New(Options{
		Current: current, Check: true, Prereleases: pre, API: g.URL, Arch: "amd64", GH: "-",
		Executable: func() (string, error) { return exe, nil },
	})
	u.opts.allowHTTP = true
	return u
}

func TestCheck(t *testing.T) {
	g := newFakeGitHub(t)
	g.addRelease(t, "v0.2.0", false, "")
	g.addRelease(t, "v0.3.0-rc.1", true, "")
	exe := installed(t)
	ctx := context.Background()

	for _, tc := range []struct {
		name, current string
		pre           bool
		latest        string
		available     bool
	}{
		{"newer", "v0.1.0", false, "v0.2.0", true},
		{"equal", "v0.2.0", false, "v0.2.0", false},
		{"older", "v0.3.0", false, "v0.2.0", false},
		{"rc not offered", "v0.2.0", false, "v0.2.0", false},
		{"rc offered", "v0.2.0", true, "v0.3.0-rc.1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newTestUpdater(g, tc.current, exe, tc.pre)
			if err := u.Check(ctx); err != nil {
				t.Fatal(err)
			}
			s := u.Status()
			if s.Latest != tc.latest || s.Available != tc.available || s.CanUpdate != tc.available {
				t.Fatalf("status = %+v", s)
			}
		})
	}

	t.Run("etag", func(t *testing.T) {
		u := newTestUpdater(g, "v0.1.0", exe, false)
		for range 2 {
			if err := u.Check(ctx); err != nil {
				t.Fatal(err)
			}
		}
		if s := u.Status(); s.Latest != "v0.2.0" || !s.Available {
			t.Fatalf("after 304: %+v", s)
		}
	})
}

func TestDevBuildsAndDisabledCheckMakeNoRequests(t *testing.T) {
	g := newFakeGitHub(t)
	g.addRelease(t, "v0.2.0", false, "")
	exe := installed(t)
	for _, current := range []string{"dev", "v0.1.0-3-gabc1234", "v0.1.0-dirty"} {
		u := newTestUpdater(g, current, exe, false)
		if err := u.Check(context.Background()); err != nil {
			t.Fatal(err)
		}
		s := u.Status()
		if s.Available || s.CanUpdate || !strings.Contains(s.Reason, "built from source") {
			t.Errorf("%s: %+v", current, s)
		}
		if err := u.Start(nil); !errors.Is(err, apperr.ErrInvalid) {
			t.Errorf("%s: Start = %v", current, err)
		}
	}
	u := newTestUpdater(g, "v0.1.0", exe, false)
	u.opts.Check = false
	if err := u.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	u.Run(ctx, time.Hour)
	if s := u.Status(); s.CanUpdate || !strings.Contains(s.Reason, "update.check") {
		t.Errorf("disabled: %+v", s)
	}
	if n := g.requests.Load(); n != 0 {
		t.Fatalf("%d requests to GitHub", n)
	}
}

func TestApply(t *testing.T) {
	g := newFakeGitHub(t)
	g.addRelease(t, "v0.2.0", false, "")
	exe := installed(t)
	u := newTestUpdater(g, "v0.1.0", exe, false)
	if err := u.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	var phases []string
	res, err := u.Apply(context.Background(), u.Latest(), func(p string) { phases = append(phases, p) })
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(exe); !strings.Contains(string(got), "ade v0.2.0") {
		t.Fatalf("binary not replaced: %q", got)
	}
	if got, _ := os.ReadFile(exe + PreviousSuffix); string(got) != "old binary" {
		t.Fatalf("previous = %q", got)
	}
	if res.Attested || !strings.Contains(res.Note, "only the checksum") {
		t.Errorf("result = %+v", res)
	}
	if strings.Join(phases, ",") != "downloading,verifying,installing" {
		t.Errorf("phases = %v", phases)
	}
	assertNoTemp(t, filepath.Dir(exe), "ade", "ade.previous")

	// Rollback swaps both binaries; a second rollback undoes it.
	if _, err := Rollback(exe); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(exe); string(got) != "old binary" {
		t.Fatalf("after rollback: %q", got)
	}
	if got, _ := os.ReadFile(exe + PreviousSuffix); !strings.Contains(string(got), "v0.2.0") {
		t.Fatalf("previous after rollback: %q", got)
	}
	assertNoTemp(t, filepath.Dir(exe), "ade", "ade.previous")
}

func TestRollbackWithoutPrevious(t *testing.T) {
	exe := installed(t)
	if _, err := Rollback(exe); err == nil || !strings.Contains(err.Error(), "no previous version") {
		t.Fatalf("err = %v", err)
	}
}

func TestApplyRejectsBrokenDownloads(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spoil func(g *fakeGitHub)
		arch  string
		want  string
	}{
		{"wrong checksum", func(g *fakeGitHub) {
			g.files["v0.2.0/ade_linux_amd64.tar.gz"] = append(g.files["v0.2.0/ade_linux_amd64.tar.gz"], 0)
		}, "", "checksum"},
		{"missing asset", func(g *fakeGitHub) {
			g.releases[0]["assets"] = g.releases[0]["assets"].([]map[string]string)[1:]
		}, "", "has no ade_linux_amd64.tar.gz"},
		{"missing checksums", func(g *fakeGitHub) {
			g.releases[0]["assets"] = g.releases[0]["assets"].([]map[string]string)[:1]
		}, "", "has no checksums.txt"},
		{"wrong architecture", func(*fakeGitHub) {}, "arm64", "has no ade_linux_arm64.tar.gz"},
		{"truncated archive", func(g *fakeGitHub) {
			a := g.files["v0.2.0/ade_linux_amd64.tar.gz"]
			a = a[:len(a)/2]
			g.files["v0.2.0/ade_linux_amd64.tar.gz"] = a
			sum := sha256.Sum256(a)
			g.files["v0.2.0/checksums.txt"] = fmt.Appendf(nil, "%s  ade_linux_amd64.tar.gz\n", hex.EncodeToString(sum[:]))
		}, "", "unpack"},
		{"asset not downloadable", func(g *fakeGitHub) {
			delete(g.files, "v0.2.0/ade_linux_amd64.tar.gz")
		}, "", "404"},
		{"wrong version", nil, "", "instead of v0.2.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newFakeGitHub(t)
			reports := ""
			if tc.spoil == nil {
				reports = "v0.1.5"
			}
			g.addRelease(t, "v0.2.0", false, reports)
			if tc.spoil != nil {
				tc.spoil(g)
			}
			exe := installed(t)
			u := newTestUpdater(g, "v0.1.0", exe, false)
			if tc.arch != "" {
				u.opts.Arch = tc.arch
			}
			if err := u.Check(context.Background()); err != nil {
				t.Fatal(err)
			}
			_, err := u.Apply(context.Background(), u.Latest(), nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if got, _ := os.ReadFile(exe); string(got) != "old binary" {
				t.Fatalf("binary changed: %q", got)
			}
			assertNoTemp(t, filepath.Dir(exe), "ade")
		})
	}
}

func TestNotWritableFailsBeforeDownload(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write everywhere")
	}
	g := newFakeGitHub(t)
	g.addRelease(t, "v0.2.0", false, "")
	exe := installed(t)
	dir := filepath.Dir(exe)
	if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // test directory
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // test directory
	u := newTestUpdater(g, "v0.1.0", exe, false)
	if err := u.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := u.Status(); s.CanUpdate || !strings.Contains(s.Reason, "not writable") {
		t.Fatalf("status = %+v", s)
	}
	before := g.requests.Load()
	if _, err := u.Apply(context.Background(), u.Latest(), nil); err == nil || !strings.Contains(err.Error(), "not writable") {
		t.Fatalf("err = %v", err)
	}
	if g.requests.Load() != before {
		t.Fatal("downloaded although the binary is not writable")
	}
}

func TestStart(t *testing.T) {
	g := newFakeGitHub(t)
	g.addRelease(t, "v0.2.0", false, "")
	exe := installed(t)
	u := newTestUpdater(g, "v0.1.0", exe, false)
	if err := u.Start(nil); !errors.Is(err, apperr.ErrInvalid) {
		t.Fatalf("without check: %v", err)
	}
	if err := u.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	done := make(chan Result, 1)
	release := make(chan struct{})
	if err := u.Start(func(r Result) { <-release; done <- r }); err != nil {
		t.Fatal(err)
	}
	if err := u.Start(nil); !errors.Is(err, apperr.ErrConflict) {
		t.Fatalf("second start: %v", err)
	}
	// Wait for the restart phase: the update is installed, installed() blocks.
	deadline := time.Now().Add(10 * time.Second)
	for u.Status().State != StateRestarting {
		if time.Now().After(deadline) {
			t.Fatalf("status = %+v", u.Status())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := u.Start(nil); !errors.Is(err, apperr.ErrConflict) {
		t.Fatalf("start while restarting: %v", err)
	}
	close(release)
	if r := <-done; r.To != "v0.2.0" || r.Binary != exe {
		t.Fatalf("result = %+v", r)
	}
}

func TestStartFailure(t *testing.T) {
	g := newFakeGitHub(t)
	g.addRelease(t, "v0.2.0", false, "")
	g.files["v0.2.0/ade_linux_amd64.tar.gz"] = []byte("tampered")
	exe := installed(t)
	u := newTestUpdater(g, "v0.1.0", exe, false)
	if err := u.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := u.Start(func(Result) { t.Error("installed called") }); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for u.Status().State != StateFailed {
		if time.Now().After(deadline) {
			t.Fatalf("status = %+v", u.Status())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if s := u.Status(); !strings.Contains(s.Error, "checksum") || !s.CanUpdate {
		t.Fatalf("status = %+v", s)
	}
}

func TestRefusesPlainHTTPDownloads(t *testing.T) {
	g := newFakeGitHub(t)
	g.addRelease(t, "v0.2.0", false, "")
	exe := installed(t)
	u := newTestUpdater(g, "v0.1.0", exe, false)
	if err := u.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	u.opts.allowHTTP = false
	if _, err := u.Apply(context.Background(), u.Latest(), nil); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("err = %v", err)
	}
}

func assertNoTemp(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("files in %s = %v, want %v", dir, got, want)
	}
}

func TestAttestation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		script   string
		attested bool
		note     string
		err      string
	}{
		{"gh too old", `[ "$1" = attestation ] && exit 1; exit 0`, false, "too old", ""},
		{"not logged in", `[ "$1" = auth ] && exit 1; exit 0`, false, "not logged in", ""},
		{"verification fails", `[ "$1 $3" = "attestation --help" ] && exit 0
[ "$1" = attestation ] && { echo "no matching attestation"; exit 1; }; exit 0`, false, "", "no matching attestation"},
		{"verified", `exit 0`, true, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newFakeGitHub(t)
			g.addRelease(t, "v0.2.0", false, "")
			exe := installed(t)
			gh := filepath.Join(t.TempDir(), "gh")
			if err := os.WriteFile(gh, []byte("#!/bin/sh\n"+tc.script+"\n"), 0o755); err != nil { //nolint:gosec // test script
				t.Fatal(err)
			}
			u := newTestUpdater(g, "v0.1.0", exe, false)
			u.opts.GH = gh
			if err := u.Check(context.Background()); err != nil {
				t.Fatal(err)
			}
			res, err := u.Apply(context.Background(), u.Latest(), nil)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v", err)
				}
				if got, _ := os.ReadFile(exe); string(got) != "old binary" {
					t.Fatalf("binary changed: %q", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if res.Attested != tc.attested || !strings.Contains(res.Note, tc.note) {
				t.Fatalf("result = %+v", res)
			}
		})
	}
}
