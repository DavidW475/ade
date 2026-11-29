package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

type fakeAutoMerge struct{ allowed, paused bool }

func (f *fakeAutoMerge) AutoMergeState(context.Context) (bool, bool, error) {
	return f.allowed, f.paused, nil
}
func (f *fakeAutoMerge) SetAutoMergePaused(_ context.Context, p bool) error {
	f.paused = p
	return nil
}

func TestAutoMergeAPI(t *testing.T) {
	am := &fakeAutoMerge{allowed: true}
	s := New(Options{Version: "test", Port: "7000", Store: fakeStore{}, Auth: NewAuth(testSecret), AutoMerge: am})
	auth := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+testSecret) }

	if w := do(s, "GET", "/api/auto-merge", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("without auth: %d", w.Code)
	}
	if w := do(s, "POST", "/api/auto-merge", func(r *http.Request) {
		r.Body = http.NoBody
		r.Header.Set("Origin", "https://evil.example")
		auth(r)
	}); w.Code != http.StatusForbidden {
		t.Fatalf("foreign origin: %d", w.Code)
	}
	w := do(s, "POST", "/api/auto-merge", func(r *http.Request) {
		auth(r)
		r.Header.Set("Content-Type", "application/json")
		r.Body = ioNop(`{"paused": true}`)
	})
	var st AutoMergeState
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &st) != nil || !st.Paused || !st.Allowed || !am.paused {
		t.Fatalf("pause: %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/auto-merge", func(r *http.Request) { auth(r); r.Body = ioNop(`{}`) }); w.Code != http.StatusBadRequest {
		t.Fatalf("without paused: %d", w.Code)
	}
}

type nopBody struct{ *strings.Reader }

func (nopBody) Close() error { return nil }

func ioNop(s string) nopBody { return nopBody{strings.NewReader(s)} }
