package api

import (
	"net/http"
	"strings"
	"testing"
)

func TestCredentialsAPI(t *testing.T) {
	e, p1, p2, _, _ := newPermEnv(t)
	_, dev := e.register("dev", "member")
	if w := e.local("PUT", "/api/projects/"+p1+"/members/dev", SetMemberRequest{Role: "developer"}); w.Code != http.StatusOK {
		t.Fatalf("set member: %d %s", w.Code, w.Body)
	}
	const value = "sk-ant-api03-topsecret-9876"
	noValue := func(name string, w interface{ String() string }) {
		t.Helper()
		if strings.Contains(w.String(), "topsecret") {
			t.Fatalf("%s: answer contains the value: %s", name, w)
		}
	}

	// A user sets their own key; the answer only shows name and hint.
	w := e.remote("PUT", "/api/me/credentials/anthropic", dev, SetCredentialRequest{Value: value})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"hint":"…9876"`) {
		t.Fatalf("set: %d %s", w.Code, w.Body)
	}
	noValue("set", w.Body)
	w = e.remote("GET", "/api/me/credentials", dev, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"name":"anthropic"`) {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	noValue("list", w.Body)
	if w := e.remote("PUT", "/api/me/credentials/github", dev, SetCredentialRequest{Value: "x"}); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown name: %d", w.Code)
	}
	// The machine's owner has config.yaml instead.
	if w := e.local("PUT", "/api/me/credentials/anthropic", SetCredentialRequest{Value: value}); w.Code != http.StatusBadRequest {
		t.Fatalf("owner sets a personal credential: %d", w.Code)
	}

	// Project credentials: maintainers set them, developers only see them.
	for _, c := range []struct {
		name, method, path, cookie string
		want                       int
	}{
		{"dev sets p1", "PUT", "/api/projects/" + p1 + "/credentials/openai", dev, http.StatusForbidden},
		{"dev lists p1", "GET", "/api/projects/" + p1 + "/credentials", dev, http.StatusOK},
		{"dev lists p2", "GET", "/api/projects/" + p2 + "/credentials", dev, http.StatusNotFound},
		{"dev rotates", "POST", "/api/credentials/rotate-key", dev, http.StatusForbidden},
	} {
		if w := e.remote(c.method, c.path, c.cookie, SetCredentialRequest{Value: value}); w.Code != c.want {
			t.Errorf("%s: %d, want %d (%s)", c.name, w.Code, c.want, w.Body)
		}
	}
	if w := e.local("PUT", "/api/projects/"+p1+"/credentials/openai", SetCredentialRequest{Value: "sk-openai-topsecret"}); w.Code != http.StatusOK {
		t.Fatalf("owner sets project credential: %d %s", w.Code, w.Body)
	}
	if w := e.remote("GET", "/api/projects/"+p1+"/credentials", dev, nil); !strings.Contains(w.Body.String(), `"name":"openai"`) {
		t.Fatalf("project list: %s", w.Body)
	} else {
		noValue("project list", w.Body)
	}
	w = e.local("POST", "/api/credentials/rotate-key", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"reencrypted":2`) {
		t.Fatalf("rotate: %d %s", w.Code, w.Body)
	}
	if w := e.remote("DELETE", "/api/me/credentials/anthropic", dev, nil); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if w := e.remote("DELETE", "/api/me/credentials/anthropic", dev, nil); w.Code != http.StatusNotFound {
		t.Fatalf("delete again: %d", w.Code)
	}
}
