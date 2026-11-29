package account

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/DavidW475/ade/internal/apperr"
	"github.com/DavidW475/ade/internal/config"
	"github.com/DavidW475/ade/internal/store"
)

// OIDCLoginTTL is how long a started OIDC login may take.
const OIDCLoginTTL = 10 * time.Minute

// OIDCOptions configures the OIDC login (#165).
type OIDCOptions struct {
	Config *config.OIDC
	// Secret returns the client secret ("" for a public client).
	Secret func() (string, error)
	// RedirectURL is the callback on the remote listener (https://host/auth/oidc/callback).
	RedirectURL string
	// HTTPClient talks to the provider (default: http.DefaultClient with a timeout; tests).
	HTTPClient *http.Client
}

// OIDC runs authorization code logins with PKCE, state and nonce against one provider.
type OIDC struct {
	opts OIDCOptions
	acc  *Service

	mu       sync.Mutex
	provider *oidc.Provider // discovered at the first login
	pending  map[string]*oidcLogin
}

type oidcLogin struct {
	verifier, nonce, next string
	expires               time.Time
}

// Identity is what the provider says about the user.
type Identity struct {
	Subject       string // "<issuer>|<sub>"
	Email         string
	EmailVerified bool
	Name          string
	Username      string
	Groups        []string
}

// NewOIDC creates the OIDC login for the account service.
func (s *Service) NewOIDC(o OIDCOptions) *OIDC {
	if o.HTTPClient == nil {
		o.HTTPClient = &http.Client{Timeout: 15 * time.Second}
	}
	if o.Secret == nil {
		o.Secret = func() (string, error) { return "", nil }
	}
	return &OIDC{opts: o, acc: s, pending: map[string]*oidcLogin{}}
}

// Name is the provider's name for the login button.
func (o *OIDC) Name() string { return o.opts.Config.ButtonName() }

func (o *OIDC) ctx(ctx context.Context) context.Context {
	return oidc.ClientContext(ctx, o.opts.HTTPClient)
}

// oauth returns the provider (discovering it once) and the OAuth2 configuration.
func (o *OIDC) oauth(ctx context.Context) (*oidc.Provider, *oauth2.Config, error) {
	o.mu.Lock()
	p := o.provider
	o.mu.Unlock()
	if p == nil {
		var err error
		if p, err = oidc.NewProvider(o.ctx(ctx), o.opts.Config.Issuer); err != nil {
			return nil, nil, apperr.Conflict("identity provider not reachable: %v", err)
		}
		o.mu.Lock()
		o.provider = p
		o.mu.Unlock()
	}
	secret, err := o.opts.Secret()
	if err != nil {
		return nil, nil, fmt.Errorf("auth.oidc.client_secret: %w", err)
	}
	return p, &oauth2.Config{
		ClientID: o.opts.Config.ClientID, ClientSecret: secret, RedirectURL: o.opts.RedirectURL,
		Endpoint: p.Endpoint(), Scopes: []string{oidc.ScopeOpenID, "profile", "email"},
	}, nil
}

// Begin starts a login and returns the provider's URL and the state, which the caller binds to
// the browser (cookie). next is the dashboard path after the login.
func (o *OIDC) Begin(ctx context.Context, next string) (authURL, state string, err error) {
	_, cfg, err := o.oauth(ctx)
	if err != nil {
		return "", "", err
	}
	l := &oidcLogin{verifier: oauth2.GenerateVerifier(), nonce: randomToken(), next: next, expires: o.acc.opts.Now().Add(OIDCLoginTTL)}
	state = randomToken()
	o.mu.Lock()
	o.gcLocked()
	if len(o.pending) >= maxCeremonies {
		o.mu.Unlock()
		return "", "", apperr.Conflict("too many logins in progress – try again in a few minutes")
	}
	o.pending[state] = l
	o.mu.Unlock()
	return cfg.AuthCodeURL(state, oidc.Nonce(l.nonce), oauth2.S256ChallengeOption(l.verifier)), state, nil
}

func (o *OIDC) gcLocked() {
	now := o.acc.opts.Now()
	for k, l := range o.pending {
		if now.After(l.expires) {
			delete(o.pending, k)
		}
	}
}

// Finish exchanges the code of the callback, verifies the ID token (signature, issuer,
// audience, expiry, nonce) and the restrictions of the configuration. It returns the identity
// and the path to go to.
func (o *OIDC) Finish(ctx context.Context, state, code string) (*Identity, string, error) {
	o.mu.Lock()
	l := o.pending[state]
	delete(o.pending, state) // single use
	o.mu.Unlock()
	if l == nil || o.acc.opts.Now().After(l.expires) || state == "" {
		return nil, "", apperr.Invalid("login expired or unknown – please start again")
	}
	if code == "" {
		return nil, "", apperr.Invalid("the identity provider sent no code")
	}
	p, cfg, err := o.oauth(ctx)
	if err != nil {
		return nil, "", err
	}
	tok, err := cfg.Exchange(o.ctx(ctx), code, oauth2.VerifierOption(l.verifier))
	if err != nil {
		return nil, "", apperr.Invalid("the identity provider refused the code: %v", err)
	}
	raw, ok := tok.Extra("id_token").(string)
	if !ok || raw == "" {
		return nil, "", apperr.Invalid("the identity provider sent no ID token")
	}
	idt, err := p.Verifier(&oidc.Config{ClientID: o.opts.Config.ClientID, Now: o.acc.opts.Now}).Verify(o.ctx(ctx), raw)
	if err != nil {
		return nil, "", apperr.Invalid("ID token invalid: %v", err)
	}
	if idt.Nonce != l.nonce {
		return nil, "", apperr.Invalid("ID token invalid: wrong nonce")
	}
	claims := map[string]any{}
	if err := idt.Claims(&claims); err != nil {
		return nil, "", apperr.Invalid("ID token claims unreadable: %v", err)
	}
	id := &Identity{Subject: idt.Issuer + "|" + idt.Subject}
	id.Email, _ = claims["email"].(string)
	id.EmailVerified = emailVerified(claims["email_verified"])
	id.Name, _ = claims["name"].(string)
	id.Username, _ = claims["preferred_username"].(string)
	switch g := claims[o.opts.Config.Claim()].(type) {
	case []any:
		for _, v := range g {
			if s, ok := v.(string); ok {
				id.Groups = append(id.Groups, s)
			}
		}
	case string:
		id.Groups = []string{g}
	}
	if err := o.allowed(id); err != nil {
		return nil, "", err
	}
	return id, l.next, nil
}

// emailVerified accepts true and "true" (some providers send a string).
func emailVerified(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case string:
		return b == "true"
	}
	return false
}

// allowed checks allowed_domains and allowed_groups.
func (o *OIDC) allowed(id *Identity) error {
	c := o.opts.Config
	if len(c.AllowedDomains) > 0 {
		_, domain, ok := strings.Cut(strings.ToLower(id.Email), "@")
		if !ok || !id.EmailVerified || !slices.ContainsFunc(c.AllowedDomains, func(d string) bool { return strings.EqualFold(d, domain) }) {
			return apperr.Invalid("login refused: a verified e-mail address of %s is required", strings.Join(c.AllowedDomains, ", "))
		}
	}
	if len(c.AllowedGroups) > 0 && !slices.ContainsFunc(id.Groups, func(g string) bool { return slices.Contains(c.AllowedGroups, g) }) {
		return apperr.Invalid("login refused: not a member of an allowed group")
	}
	return nil
}

var nameCleanRE = regexp.MustCompile(`[^a-z0-9._-]+`)

// Login finds or creates the user of an identity and starts a session: the linked user, else
// the prepared user with the verified e-mail address (linked now), else a new one with
// auto_create. Disabled users can't log in.
func (o *OIDC) Login(ctx context.Context, id *Identity, meta SessionMeta) (string, *store.User, error) {
	st := o.acc.opts.Store
	u, err := st.FindUserByOIDC(ctx, id.Subject)
	if errors.Is(err, apperr.ErrNotFound) && id.Email != "" && id.EmailVerified {
		u, err = st.LinkOIDC(ctx, id.Email, id.Subject)
		if err == nil {
			o.acc.opts.Logger.Info("OIDC identity linked", "user", u.Name)
		}
	}
	if errors.Is(err, apperr.ErrNotFound) && o.opts.Config.AutoCreate != "" {
		u, err = o.create(ctx, id)
	}
	if errors.Is(err, apperr.ErrNotFound) {
		who := id.Email
		if who == "" {
			who = id.Username
		}
		return "", nil, apperr.Invalid("no ADE account for %s – ask an admin to create one with your e-mail address", who)
	}
	if err != nil {
		return "", nil, err
	}
	if u.DisabledAt != nil {
		return "", nil, apperr.Invalid("login failed: user is disabled")
	}
	o.acc.opts.Logger.Info("user logged in", "user", u.Name, "method", "oidc", "ip", meta.IP)
	token, err := o.acc.newSession(ctx, u.ID, meta)
	return token, u, err
}

// create makes a user for a new identity; the name comes from the user name or e-mail address
// (with a number if it is taken).
func (o *OIDC) create(ctx context.Context, id *Identity) (*store.User, error) {
	base := id.Username
	if base == "" || strings.Contains(base, "@") {
		base = id.Email
	}
	base, _, _ = strings.Cut(strings.ToLower(base), "@")
	base = strings.Trim(nameCleanRE.ReplaceAllString(base, "-"), "-._")
	if base == "" {
		base = "user"
	}
	if len(base) > 56 {
		base = base[:56]
	}
	email := ""
	if id.EmailVerified {
		email = id.Email
	}
	display := id.Name
	if len(display) > 100 {
		display = display[:100]
	}
	for i := 1; i <= 50; i++ {
		name := base
		if i > 1 {
			name = fmt.Sprintf("%s-%d", base, i)
		}
		u := &store.User{ID: randomID(), Name: name, DisplayName: display, Role: o.opts.Config.AutoCreate, OIDCEmail: email, OIDCSubject: id.Subject}
		err := o.acc.opts.Store.CreateUser(ctx, u)
		if errors.Is(err, apperr.ErrConflict) {
			continue
		}
		if err != nil {
			return nil, err
		}
		o.acc.opts.Logger.Info("user created at the first OIDC login", "user", u.Name, "role", u.Role)
		return u, nil
	}
	return nil, apperr.Conflict("no free user name for %s", base)
}
