package account

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DavidW475/ade/internal/account/accounttest"
	"github.com/DavidW475/ade/internal/apperr"
	"github.com/DavidW475/ade/internal/config"
	"github.com/DavidW475/ade/internal/store"
)

func newOIDCFixture(t *testing.T, cfg config.OIDC) (*Service, *OIDC, *accounttest.Issuer, *store.Store) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "ade.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	acc, err := New(Options{Store: st, RPID: "ade.example.lan", Origin: "https://ade.example.lan", Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	f := accounttest.NewIssuer(t)
	cfg.Issuer, cfg.ClientID = f.Server.URL, "ade"
	o := acc.NewOIDC(OIDCOptions{Config: &cfg, RedirectURL: "https://ade.example.lan/auth/oidc/callback", HTTPClient: f.Server.Client(),
		Secret: func() (string, error) { return "client-secret", nil }})
	return acc, o, f, st
}

// login runs a whole login with the identity claims.
func login(t *testing.T, o *OIDC, f *accounttest.Issuer, claims map[string]any) (*store.User, error) {
	t.Helper()
	ctx := context.Background()
	authURL, state, err := o.Begin(ctx, "/projects")
	if err != nil {
		t.Fatal(err)
	}
	id, next, err := o.Finish(ctx, state, f.Authorize(t, authURL, claims))
	if err != nil {
		return nil, err
	}
	if next != "/projects" {
		t.Errorf("next = %q", next)
	}
	token, u, err := o.Login(ctx, id, SessionMeta{IP: "192.0.2.1"})
	if err == nil && token == "" {
		t.Error("no session token")
	}
	return u, err
}

func TestOIDCLoginLinksAndCreates(t *testing.T) {
	ctx := context.Background()
	acc, o, f, st := newOIDCFixture(t, config.OIDC{AllowedDomains: []string{"example.com"}})
	alice, err := acc.CreateUser(ctx, "alice", "", store.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if err := acc.SetOIDCEmail(ctx, alice.ID, "Alice@Example.com"); err != nil {
		t.Fatal(err)
	}
	aliceClaims := map[string]any{"email": "alice@example.com", "email_verified": true, "name": "Alice A."}

	// Without auto_create only the prepared user gets in, and is linked.
	if _, err := login(t, o, f, map[string]any{"sub": "s-bob", "email": "bob@example.com", "email_verified": true}); err == nil || !strings.Contains(err.Error(), "no ADE account") {
		t.Fatalf("unknown user: %v", err)
	}
	u, err := login(t, o, f, aliceClaims)
	if err != nil || u.ID != alice.ID {
		t.Fatalf("alice: %+v, %v", u, err)
	}
	got, _ := st.GetUser(ctx, alice.ID)
	if !got.OIDCLinked || got.OIDCSubject != f.Server.URL+"|s-1" {
		t.Errorf("not linked: %+v", got)
	}
	// Linked by subject: a changed e-mail at the provider still finds alice.
	if u, err := login(t, o, f, map[string]any{"email": "alice.new@example.com", "email_verified": true}); err != nil || u.ID != alice.ID {
		t.Fatalf("alice by subject: %+v, %v", u, err)
	}
	// Disabled users can't log in.
	if err := acc.SetDisabled(ctx, alice.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := login(t, o, f, aliceClaims); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Errorf("disabled: %v", err)
	}

	// auto_create makes new users with the configured role and a free name.
	o.opts.Config.AutoCreate = store.RoleMember
	if _, err := acc.CreateUser(ctx, "carol", "", store.RoleMember); err != nil {
		t.Fatal(err)
	}
	u, err = login(t, o, f, map[string]any{"sub": "s-carol", "email": "carol@example.com", "email_verified": true, "name": "Carol"})
	if err != nil || u.Name != "carol-2" || u.Role != store.RoleMember || u.DisplayName != "Carol" || !u.OIDCLinked {
		t.Fatalf("auto-created: %+v, %v", u, err)
	}
}

func TestOIDCRefusals(t *testing.T) {
	_, o, f, _ := newOIDCFixture(t, config.OIDC{AllowedDomains: []string{"example.com"}, AllowedGroups: []string{"ade-users"}, AutoCreate: store.RoleViewer})
	ctx := context.Background()
	ok := map[string]any{"email": "dan@example.com", "email_verified": true, "groups": []string{"ade-users", "x"}}
	for name, claims := range map[string]map[string]any{
		"unverified e-mail": {"email": "dan@example.com", "email_verified": false, "groups": []string{"ade-users"}},
		"other domain":      {"email": "dan@evil.example", "email_verified": true, "groups": []string{"ade-users"}},
		"no group":          {"email": "dan@example.com", "email_verified": true, "groups": []string{"x"}},
		"wrong nonce":       {"email": "dan@example.com", "email_verified": true, "groups": []string{"ade-users"}, "nonce": "replayed"},
		"wrong audience":    {"email": "dan@example.com", "email_verified": true, "groups": []string{"ade-users"}, "aud": "other-app"},
		"expired":           {"email": "dan@example.com", "email_verified": true, "groups": []string{"ade-users"}, "exp": time.Now().Add(-time.Hour).Unix()},
	} {
		if _, err := login(t, o, f, claims); err == nil || !errors.Is(err, apperr.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if u, err := login(t, o, f, ok); err != nil || u.Role != store.RoleViewer {
		t.Fatalf("allowed: %+v, %v", u, err)
	}

	// State: unknown or used twice is refused; a code for another login (other PKCE verifier)
	// is refused by the provider.
	authURL, state, err := o.Begin(ctx, "/")
	if err != nil {
		t.Fatal(err)
	}
	code := f.Authorize(t, authURL, ok)
	if _, _, err := o.Finish(ctx, "forged", code); err == nil {
		t.Error("unknown state accepted")
	}
	if _, _, err := o.Finish(ctx, state, code); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if _, _, err := o.Finish(ctx, state, code); err == nil {
		t.Error("state used twice")
	}
	authA, stateA, _ := o.Begin(ctx, "/")
	authB, _, _ := o.Begin(ctx, "/")
	_ = authA
	if _, _, err := o.Finish(ctx, stateA, f.Authorize(t, authB, ok)); err == nil || !strings.Contains(err.Error(), "refused the code") {
		t.Errorf("code of another login (PKCE): %v", err)
	}
	// An expired login is refused.
	_, stale, _ := o.Begin(ctx, "/")
	o.acc.opts.Now = func() time.Time { return time.Now().Add(OIDCLoginTTL + time.Minute) }
	if _, _, err := o.Finish(ctx, stale, "x"); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Errorf("expired login: %v", err)
	}
}
