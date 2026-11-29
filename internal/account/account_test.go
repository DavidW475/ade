package account

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/protocol"

	"github.com/DavidW475/ade/internal/account/accounttest"
	"github.com/DavidW475/ade/internal/apperr"
	"github.com/DavidW475/ade/internal/store"
)

const (
	rpID   = "ade.example.lan"
	origin = "https://ade.example.lan:7443"
)

func newService(t *testing.T) (*Service, *store.Store, *time.Time) {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "ade.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Now()
	s, err := New(Options{Store: st, RPID: rpID, Origin: origin, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	return s, st, &now
}

// authenticator wraps accounttest.Authenticator for the tests.
type authenticator struct{ *accounttest.Authenticator }

func newAuthenticator(t *testing.T) *authenticator {
	t.Helper()
	return &authenticator{accounttest.New(rpID, origin)}
}

func (a *authenticator) register(t *testing.T, c *protocol.CredentialCreation) []byte {
	t.Helper()
	body, err := a.Register(c)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func (a *authenticator) login(t *testing.T, c *protocol.CredentialAssertion) []byte {
	t.Helper()
	body, err := a.Login(c)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestRegisterAndLogin(t *testing.T) {
	ctx := context.Background()
	s, st, _ := newService(t)
	u, err := s.CreateUser(ctx, "Alice", "Alice A.", store.RoleAdmin)
	if err != nil || u.Name != "alice" {
		t.Fatalf("CreateUser %+v %v", u, err)
	}
	token, err := s.Invite(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	a := newAuthenticator(t)
	cid, creation, err := s.BeginRegistration(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	session, got, err := s.FinishRegistration(ctx, cid, "laptop", a.register(t, creation), SessionMeta{UserAgent: "test", IP: "192.0.2.1"})
	if err != nil || got.ID != u.ID || session == "" {
		t.Fatalf("FinishRegistration %v %v", got, err)
	}
	if su, err := s.SessionUser(ctx, session); err != nil || su.ID != u.ID {
		t.Fatalf("session after registration %v %v", su, err)
	}
	// The invitation works only once.
	if _, _, err := s.BeginRegistration(ctx, token); !errors.Is(err, apperr.ErrNotFound) {
		t.Fatalf("second use of the invitation: %v", err)
	}
	keys, _ := s.Passkeys(ctx, u.ID)
	if len(keys) != 1 || keys[0].Name != "laptop" {
		t.Fatalf("passkeys %+v", keys)
	}

	lid, assertion, err := s.BeginLogin()
	if err != nil {
		t.Fatal(err)
	}
	session2, lu, err := s.FinishLogin(ctx, lid, a.login(t, assertion), SessionMeta{})
	if err != nil || lu.ID != u.ID {
		t.Fatalf("FinishLogin %v %v", lu, err)
	}
	// A ceremony can't be replayed.
	if _, _, err := s.FinishLogin(ctx, lid, a.login(t, assertion), SessionMeta{}); !errors.Is(err, apperr.ErrInvalid) {
		t.Fatalf("replayed login: %v", err)
	}
	sessions, _ := s.Sessions(ctx, u.ID)
	if len(sessions) != 2 {
		t.Fatalf("sessions %d", len(sessions))
	}
	if err := s.EndSessions(ctx, u.ID, SessionID(session)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionUser(ctx, session); err == nil {
		t.Fatal("ended session still valid")
	}
	if _, err := s.SessionUser(ctx, session2); err != nil {
		t.Fatalf("other session ended: %v", err)
	}

	// Disabling ends all sessions and blocks logins.
	if err := s.SetDisabled(ctx, u.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionUser(ctx, session2); err == nil {
		t.Fatal("session of a disabled user still valid")
	}
	lid, assertion, _ = s.BeginLogin()
	if _, _, err := s.FinishLogin(ctx, lid, a.login(t, assertion), SessionMeta{}); err == nil {
		t.Fatal("disabled user logged in")
	}
	_ = st
}

func TestLoginRejects(t *testing.T) {
	ctx := context.Background()
	s, _, now := newService(t)
	u, _ := s.CreateUser(ctx, "bob", "", "")
	token, _ := s.Invite(ctx, u.ID)
	a := newAuthenticator(t)
	cid, creation, _ := s.BeginRegistration(ctx, token)
	if _, _, err := s.FinishRegistration(ctx, cid, "", a.register(t, creation), SessionMeta{}); err != nil {
		t.Fatal(err)
	}

	// Wrong origin (phishing site).
	evil := *a.Authenticator
	evil.Origin = "https://evil.example"
	evilA := &authenticator{&evil}
	lid, assertion, _ := s.BeginLogin()
	if _, _, err := s.FinishLogin(ctx, lid, evilA.login(t, assertion), SessionMeta{}); !errors.Is(err, apperr.ErrInvalid) {
		t.Fatalf("foreign origin: %v", err)
	}
	// Unknown passkey.
	other := newAuthenticator(t)
	other.User = a.User
	lid, assertion, _ = s.BeginLogin()
	if _, _, err := s.FinishLogin(ctx, lid, other.login(t, assertion), SessionMeta{}); !errors.Is(err, apperr.ErrInvalid) {
		t.Fatalf("unknown passkey: %v", err)
	}
	// Expired ceremony.
	lid, assertion, _ = s.BeginLogin()
	*now = now.Add(ceremonyTTL + time.Second)
	if _, _, err := s.FinishLogin(ctx, lid, a.login(t, assertion), SessionMeta{}); !errors.Is(err, apperr.ErrInvalid) {
		t.Fatalf("expired ceremony: %v", err)
	}
	// Expired invitation and session.
	token2, _ := s.Invite(ctx, u.ID)
	*now = now.Add(InvitationTTL + time.Second)
	if _, err := s.InvitationUser(ctx, token2); !errors.Is(err, apperr.ErrNotFound) {
		t.Fatalf("expired invitation: %v", err)
	}
	if _, err := s.CreateUser(ctx, "bob", "", ""); !errors.Is(err, apperr.ErrConflict) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := s.CreateUser(ctx, "Bad Name", "", ""); !errors.Is(err, apperr.ErrInvalid) {
		t.Fatalf("bad name: %v", err)
	}
	if _, err := s.CreateUser(ctx, "carol", "", "root"); !errors.Is(err, apperr.ErrInvalid) {
		t.Fatalf("bad role: %v", err)
	}
}

func TestTokensAndCLILogin(t *testing.T) {
	ctx := context.Background()
	s, _, now := newService(t)
	u, _ := s.CreateUser(ctx, "alice", "", "")
	tok, info, err := s.CreateToken(ctx, u.ID, "ci", store.ScopeRead, 24*time.Hour)
	if err != nil || !strings.HasPrefix(tok, TokenPrefix) || info.ExpiresAt == nil {
		t.Fatalf("CreateToken %q %+v %v", tok, info, err)
	}
	if got, scope, err := s.TokenUser(ctx, tok); err != nil || got.ID != u.ID || scope != store.ScopeRead {
		t.Fatalf("TokenUser %v %s %v", got, scope, err)
	}
	if _, _, err := s.TokenUser(ctx, tok+"x"); err == nil {
		t.Fatal("wrong token accepted")
	}
	*now = now.Add(25 * time.Hour)
	if _, _, err := s.TokenUser(ctx, tok); err == nil {
		t.Fatal("expired token accepted")
	}
	if _, _, err := s.CreateToken(ctx, u.ID, "x", "admin", 0); !errors.Is(err, apperr.ErrInvalid) {
		t.Fatalf("bad scope: %v", err)
	}

	dev, code, err := s.BeginCLILogin("laptop")
	if err != nil || len(code) != 9 {
		t.Fatalf("BeginCLILogin %q %v", code, err)
	}
	if tok, err := s.PollCLILogin(dev); err != nil || tok != "" {
		t.Fatalf("poll before approval %q %v", tok, err)
	}
	if err := s.ApproveCLILogin(ctx, u.ID, strings.ToLower(code)); err != nil {
		t.Fatal(err)
	}
	tok, err = s.PollCLILogin(dev)
	if err != nil || !strings.HasPrefix(tok, TokenPrefix) {
		t.Fatalf("poll after approval %q %v", tok, err)
	}
	if _, err := s.PollCLILogin(dev); err == nil {
		t.Fatal("token handed out twice")
	}
	if got, scope, err := s.TokenUser(ctx, tok); err != nil || got.ID != u.ID || scope != store.ScopeWrite {
		t.Fatalf("CLI token %v %s %v", got, scope, err)
	}
	ts, _ := s.Tokens(ctx, u.ID)
	laptop := ""
	for _, x := range ts {
		if x.Name == "laptop" {
			laptop = x.ID
		}
	}
	if len(ts) != 2 || laptop == "" {
		t.Fatalf("tokens %+v", ts)
	}
	if err := s.RevokeToken(ctx, u.ID, laptop); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.TokenUser(ctx, tok); err == nil {
		t.Fatal("revoked token accepted")
	}
	// Expired login.
	dev, _, _ = s.BeginCLILogin("")
	*now = now.Add(cliLoginTTL + time.Second)
	if _, err := s.PollCLILogin(dev); !errors.Is(err, apperr.ErrNotFound) {
		t.Fatalf("expired login: %v", err)
	}
}
