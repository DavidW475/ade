// Package account manages user accounts for the remote listener (M15, #140, ADR-035): users,
// invitations, passkeys (WebAuthn) and persistent browser sessions. Locally `ade start` keeps
// logging in the machine's owner without an account.
package account

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/DavidW475/ade/internal/apperr"
	"github.com/DavidW475/ade/internal/store"
)

// Validity periods.
const (
	SessionTTL    = 30 * 24 * time.Hour
	InvitationTTL = 7 * 24 * time.Hour
	ceremonyTTL   = 5 * time.Minute
	maxCeremonies = 1000
)

// Options configures the service.
type Options struct {
	Store *store.Store
	// RPID is the host of the remote listener (passkeys are bound to it), Origin its URL
	// (https://host[:port]).
	RPID   string
	Origin string
	Logger *slog.Logger
	Now    func() time.Time
}

// Service is the account service.
type Service struct {
	opts Options
	wa   *webauthn.WebAuthn

	mu         sync.Mutex
	ceremonies map[string]*ceremony
	cliLogins  map[string]*cliLogin // pending `ade login` by device code
}

// ceremony is a running registration or login (WebAuthn challenge).
type ceremony struct {
	session    webauthn.SessionData
	userID     string // registration
	invitation string // hash of the invitation (registration)
	expires    time.Time
}

// New creates the service.
func New(opts Options) (*Service, error) {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	wa, err := webauthn.New(&webauthn.Config{
		RPID:          opts.RPID,
		RPDisplayName: "ADE",
		RPOrigins:     []string{opts.Origin},
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			ResidentKey:      protocol.ResidentKeyRequirementRequired,
			UserVerification: protocol.VerificationRequired,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("webauthn: %w", err)
	}
	return &Service{opts: opts, wa: wa, ceremonies: map[string]*ceremony{}}, nil
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// Roles are the valid roles.
var Roles = []string{store.RoleAdmin, store.RoleMember, store.RoleViewer}

// CreateUser creates a user (without a passkey; Invite gives the registration link).
func (s *Service) CreateUser(ctx context.Context, name, displayName, role string) (*store.User, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if !nameRE.MatchString(name) {
		return nil, apperr.Invalid("name: %q is invalid (lowercase letters, digits, . _ -, at most 63)", name)
	}
	if role == "" {
		role = store.RoleMember
	}
	if !validRole(role) {
		return nil, apperr.Invalid("role: %q is invalid (admin, member, viewer)", role)
	}
	if len(displayName) > 100 {
		return nil, apperr.Invalid("display name: at most 100 characters")
	}
	u := &store.User{ID: randomID(), Name: name, DisplayName: strings.TrimSpace(displayName), Role: role}
	if err := s.opts.Store.CreateUser(ctx, u); err != nil {
		return nil, err
	}
	s.opts.Logger.Info("user created", "user", u.Name, "role", u.Role)
	return u, nil
}

func validRole(r string) bool {
	for _, v := range Roles {
		if v == r {
			return true
		}
	}
	return false
}

// Invite creates a single-use registration token for the user (valid for InvitationTTL).
func (s *Service) Invite(ctx context.Context, userID string) (string, error) {
	u, err := s.opts.Store.GetUser(ctx, userID)
	if err != nil {
		return "", err
	}
	if u.DisabledAt != nil {
		return "", apperr.Invalid("user %s is disabled", u.Name)
	}
	token := randomToken()
	if err := s.opts.Store.CreateInvitation(ctx, hash(token), u.ID, s.opts.Now().Add(InvitationTTL)); err != nil {
		return "", err
	}
	s.opts.Logger.Info("invitation created", "user", u.Name)
	return token, nil
}

// InvitationUser returns the user an invitation is for.
func (s *Service) InvitationUser(ctx context.Context, token string) (*store.User, error) {
	return s.opts.Store.InvitationUser(ctx, hash(token), s.opts.Now())
}

// waUser adapts a user to webauthn.User.
type waUser struct {
	u     *store.User
	creds []webauthn.Credential
}

func (w *waUser) WebAuthnID() []byte          { return []byte(w.u.ID) }
func (w *waUser) WebAuthnName() string        { return w.u.Name }
func (w *waUser) WebAuthnDisplayName() string { return firstNonEmpty(w.u.DisplayName, w.u.Name) }
func (w *waUser) WebAuthnCredentials() []webauthn.Credential {
	return w.creds
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (s *Service) loadUser(ctx context.Context, id string) (*waUser, error) {
	u, err := s.opts.Store.GetUser(ctx, id)
	if err != nil {
		return nil, err
	}
	stored, err := s.opts.Store.ListCredentials(ctx, id)
	if err != nil {
		return nil, err
	}
	w := &waUser{u: u}
	for _, c := range stored {
		var cred webauthn.Credential
		if err := json.Unmarshal([]byte(c.Data), &cred); err == nil {
			w.creds = append(w.creds, cred)
		}
	}
	return w, nil
}

// BeginRegistration starts the registration of a passkey with an invitation. It returns the
// ceremony ID and the options for navigator.credentials.create.
func (s *Service) BeginRegistration(ctx context.Context, token string) (string, *protocol.CredentialCreation, error) {
	u, err := s.InvitationUser(ctx, token)
	if err != nil {
		return "", nil, err
	}
	w, err := s.loadUser(ctx, u.ID)
	if err != nil {
		return "", nil, err
	}
	creation, session, err := s.wa.BeginRegistration(w, webauthn.WithExclusions(webauthn.Credentials(w.creds).CredentialDescriptors()))
	if err != nil {
		return "", nil, fmt.Errorf("begin registration: %w", err)
	}
	id := s.putCeremony(&ceremony{session: *session, userID: u.ID, invitation: hash(token)})
	return id, creation, nil
}

// FinishRegistration checks the authenticator's answer, stores the passkey, uses up the
// invitation and returns a new session token.
func (s *Service) FinishRegistration(ctx context.Context, ceremonyID, passkeyName string, body []byte, meta SessionMeta) (string, *store.User, error) {
	c := s.takeCeremony(ceremonyID)
	if c == nil || c.userID == "" {
		return "", nil, apperr.Invalid("registration expired – start again")
	}
	w, err := s.loadUser(ctx, c.userID)
	if err != nil {
		return "", nil, err
	}
	if w.u.DisabledAt != nil {
		return "", nil, apperr.Invalid("user is disabled")
	}
	cred, err := s.wa.FinishRegistration(w, c.session, fakeRequest(body))
	if err != nil {
		return "", nil, apperr.Invalid("passkey not accepted: %v", protocolDetail(err))
	}
	if err := s.opts.Store.UseInvitation(ctx, c.invitation); err != nil {
		return "", nil, err
	}
	data, err := json.Marshal(cred)
	if err != nil {
		return "", nil, err
	}
	if len(passkeyName) > 100 {
		passkeyName = passkeyName[:100]
	}
	if err := s.opts.Store.AddCredential(ctx, &store.Credential{
		ID: base64.RawURLEncoding.EncodeToString(cred.ID), UserID: w.u.ID, Name: strings.TrimSpace(passkeyName), Data: string(data),
	}); err != nil {
		return "", nil, err
	}
	s.opts.Logger.Info("passkey registered", "user", w.u.Name)
	token, err := s.newSession(ctx, w.u.ID, meta)
	return token, w.u, err
}

// BeginLogin starts a passkey login (discoverable credential: the browser offers the
// passkeys it has for the host).
func (s *Service) BeginLogin() (string, *protocol.CredentialAssertion, error) {
	assertion, session, err := s.wa.BeginDiscoverableLogin()
	if err != nil {
		return "", nil, fmt.Errorf("begin login: %w", err)
	}
	return s.putCeremony(&ceremony{session: *session}), assertion, nil
}

// FinishLogin checks the authenticator's answer and returns a new session token.
func (s *Service) FinishLogin(ctx context.Context, ceremonyID string, body []byte, meta SessionMeta) (string, *store.User, error) {
	c := s.takeCeremony(ceremonyID)
	if c == nil || c.userID != "" {
		return "", nil, apperr.Invalid("login expired – start again")
	}
	var found *waUser
	handler := func(rawID, userHandle []byte) (webauthn.User, error) {
		uid, err := s.opts.Store.UserOfCredential(ctx, base64.RawURLEncoding.EncodeToString(rawID))
		if err != nil || uid != string(userHandle) {
			return nil, errors.New("unknown passkey")
		}
		w, err := s.loadUser(ctx, uid)
		if err != nil {
			return nil, err
		}
		found = w
		return w, nil
	}
	cred, err := s.wa.FinishDiscoverableLogin(handler, c.session, fakeRequest(body))
	if err != nil || found == nil {
		return "", nil, apperr.Invalid("login failed: %v", protocolDetail(err))
	}
	if found.u.DisabledAt != nil {
		return "", nil, apperr.Invalid("login failed: user is disabled")
	}
	if cred.Authenticator.CloneWarning {
		s.opts.Logger.Warn("passkey sign counter went backwards – possibly cloned", "user", found.u.Name)
		return "", nil, apperr.Invalid("login failed: the passkey's counter is inconsistent (possibly cloned)")
	}
	data, err := json.Marshal(cred)
	if err != nil {
		return "", nil, err
	}
	if err := s.opts.Store.UpdateCredential(ctx, base64.RawURLEncoding.EncodeToString(cred.ID), string(data)); err != nil {
		return "", nil, err
	}
	s.opts.Logger.Info("user logged in", "user", found.u.Name, "ip", meta.IP)
	token, err := s.newSession(ctx, found.u.ID, meta)
	return token, found.u, err
}

// SessionMeta describes the browser of a new session.
type SessionMeta struct {
	UserAgent, IP string
}

func (s *Service) newSession(ctx context.Context, userID string, meta SessionMeta) (string, error) {
	token := randomToken()
	ua := meta.UserAgent
	if len(ua) > 200 {
		ua = ua[:200]
	}
	err := s.opts.Store.CreateUserSession(ctx, &store.UserSession{
		Hash: hash(token), UserID: userID, ExpiresAt: s.opts.Now().Add(SessionTTL), UserAgent: ua, IP: meta.IP,
	})
	return token, err
}

// SessionUser returns the user of a session token (NotFound: invalid, expired or disabled).
func (s *Service) SessionUser(ctx context.Context, token string) (*store.User, error) {
	if token == "" {
		return nil, apperr.NotFound("no session")
	}
	return s.opts.Store.TouchUserSession(ctx, hash(token), s.opts.Now())
}

// SessionID returns the API ID of a session token (its hash).
func SessionID(token string) string { return hash(token) }

// Logout ends a session.
func (s *Service) Logout(ctx context.Context, userID, token string) error {
	return s.opts.Store.DeleteUserSessions(ctx, userID, hash(token))
}

// Sessions returns the valid sessions of a user.
func (s *Service) Sessions(ctx context.Context, userID string) ([]*store.UserSession, error) {
	return s.opts.Store.ListUserSessions(ctx, userID, s.opts.Now())
}

// EndSessions ends one session (id = SessionID) or all (id empty) of a user.
func (s *Service) EndSessions(ctx context.Context, userID, id string) error {
	return s.opts.Store.DeleteUserSessions(ctx, userID, id)
}

// Users returns all users; Passkeys the passkeys of one.
func (s *Service) Users(ctx context.Context) ([]*store.User, error) {
	return s.opts.Store.ListUsers(ctx)
}

// Passkeys returns the passkeys of a user.
func (s *Service) Passkeys(ctx context.Context, userID string) ([]*store.Credential, error) {
	return s.opts.Store.ListCredentials(ctx, userID)
}

// RemovePasskey deletes a passkey of a user.
func (s *Service) RemovePasskey(ctx context.Context, userID, id string) error {
	return s.opts.Store.DeleteCredential(ctx, userID, id)
}

// SetDisabled disables (ends all sessions) or re-enables a user.
func (s *Service) SetDisabled(ctx context.Context, userID string, disabled bool) error {
	if err := s.opts.Store.UpdateUser(ctx, userID, store.UserUpdate{Disabled: &disabled}); err != nil {
		return err
	}
	s.opts.Logger.Info("user disabled", "user", userID, "disabled", disabled)
	return nil
}

// SetRole changes the role of a user.
func (s *Service) SetRole(ctx context.Context, userID, role string) error {
	if !validRole(role) {
		return apperr.Invalid("role: %q is invalid (admin, member, viewer)", role)
	}
	return s.opts.Store.UpdateUser(ctx, userID, store.UserUpdate{Role: &role})
}

// SetOIDCEmail sets the e-mail address with which the user's account is linked at its first
// OIDC login ("" removes it); a changed address also removes a linked identity.
func (s *Service) SetOIDCEmail(ctx context.Context, userID, email string) error {
	if email != "" && (!strings.Contains(email, "@") || len(email) > 254 || strings.ContainsAny(email, " \n")) {
		return apperr.Invalid("oidc_email: %q is not an e-mail address", email)
	}
	return s.opts.Store.UpdateUser(ctx, userID, store.UserUpdate{OIDCEmail: &email})
}

// SetBudgets changes the daily and monthly budget of a user (nil: unchanged, 0: none). The
// caller validates the values.
func (s *Service) SetBudgets(ctx context.Context, userID string, daily, monthly *float64) error {
	return s.opts.Store.UpdateUser(ctx, userID, store.UserUpdate{DailyBudgetUSD: daily, MonthlyBudgetUSD: monthly})
}

// Cleanup removes expired sessions, invitations and ceremonies.
func (s *Service) Cleanup(ctx context.Context) error {
	s.mu.Lock()
	s.gcLocked()
	s.mu.Unlock()
	return s.opts.Store.DeleteExpiredUserData(ctx, s.opts.Now())
}

func (s *Service) putCeremony(c *ceremony) string {
	c.expires = s.opts.Now().Add(ceremonyTTL)
	id := randomToken()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gcLocked()
	if len(s.ceremonies) >= maxCeremonies {
		for k := range s.ceremonies { // bounded memory: drop an arbitrary one
			delete(s.ceremonies, k)
			break
		}
	}
	s.ceremonies[id] = c
	return id
}

func (s *Service) takeCeremony(id string) *ceremony {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.ceremonies[id]
	delete(s.ceremonies, id)
	if c == nil || s.opts.Now().After(c.expires) {
		return nil
	}
	return c
}

func (s *Service) gcLocked() {
	now := s.opts.Now()
	for k, c := range s.ceremonies {
		if now.After(c.expires) {
			delete(s.ceremonies, k)
		}
	}
}

// fakeRequest wraps a JSON body for the library's Finish* functions, which read an HTTP
// request.
func fakeRequest(body []byte) *http.Request {
	r, _ := http.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return r
}

// protocolDetail returns the developer info of a WebAuthn error (for the log and the answer).
func protocolDetail(err error) string {
	var pe *protocol.Error
	if errors.As(err, &pe) && pe.DevInfo != "" {
		return pe.DevInfo
	}
	if err == nil {
		return "unknown passkey"
	}
	return err.Error()
}

func randomToken() string {
	b := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func randomID() string {
	b := make([]byte, 8)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func hash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}
