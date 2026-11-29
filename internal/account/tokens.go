package account

import (
	"context"
	"crypto/rand"
	"strings"
	"time"

	"github.com/DavidW475/ade/internal/apperr"
	"github.com/DavidW475/ade/internal/store"
)

// TokenPrefix marks personal API tokens (#143).
const TokenPrefix = "ade_pat_"

// Limits of tokens and the CLI login.
const (
	MaxTokenTTL   = 365 * 24 * time.Hour
	cliLoginTTL   = 10 * time.Minute
	maxCLILogins  = 200
	userCodeChars = "BCDFGHJKLMNPQRSTVWXZ" // no vowels: no words, no 0/O confusion
)

// CreateToken creates a personal API token (ttl 0: no expiry). The token is only returned
// here; only its hash is stored.
func (s *Service) CreateToken(ctx context.Context, userID, name, scope string, ttl time.Duration) (string, *store.APIToken, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 {
		return "", nil, apperr.Invalid("name: 1 to 100 characters")
	}
	if scope != store.ScopeRead && scope != store.ScopeWrite {
		return "", nil, apperr.Invalid("scope: read or write")
	}
	if ttl < 0 || ttl > MaxTokenTTL {
		return "", nil, apperr.Invalid("expiry: at most 365 days")
	}
	t := &store.APIToken{ID: randomID(), UserID: userID, Name: name, Scope: scope}
	if ttl > 0 {
		exp := s.opts.Now().Add(ttl)
		t.ExpiresAt = &exp
	}
	token := TokenPrefix + randomToken()
	if err := s.opts.Store.CreateAPIToken(ctx, t, hash(token)); err != nil {
		return "", nil, err
	}
	s.opts.Logger.Info("API token created", "user", userID, "name", name, "scope", scope)
	return token, t, nil
}

// TokenUser returns the user and scope of a token.
func (s *Service) TokenUser(ctx context.Context, token string) (*store.User, string, error) {
	if !strings.HasPrefix(token, TokenPrefix) {
		return nil, "", apperr.NotFound("token invalid")
	}
	return s.opts.Store.APITokenUser(ctx, hash(token), s.opts.Now())
}

// Tokens lists the tokens of a user; RevokeToken deletes one.
func (s *Service) Tokens(ctx context.Context, userID string) ([]*store.APIToken, error) {
	return s.opts.Store.ListAPITokens(ctx, userID)
}

// RevokeToken deletes a token of a user.
func (s *Service) RevokeToken(ctx context.Context, userID, id string) error {
	return s.opts.Store.DeleteAPIToken(ctx, userID, id)
}

// cliLogin is a pending `ade login` (device flow).
type cliLogin struct {
	userCode string
	name     string
	expires  time.Time
	// token is set once a logged-in user approved the code.
	token string
	user  string
}

// BeginCLILogin starts `ade login`: deviceCode is the CLI's secret for polling, userCode what
// the user confirms in the browser.
func (s *Service) BeginCLILogin(name string) (deviceCode, userCode string, err error) {
	if len(name) > 100 {
		name = name[:100]
	}
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	var sb strings.Builder
	for i, v := range b {
		if i == 4 {
			sb.WriteByte('-')
		}
		sb.WriteByte(userCodeChars[int(v)%len(userCodeChars)])
	}
	deviceCode, userCode = randomToken(), sb.String()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cliLogins == nil {
		s.cliLogins = map[string]*cliLogin{}
	}
	now := s.opts.Now()
	for k, l := range s.cliLogins {
		if now.After(l.expires) {
			delete(s.cliLogins, k)
		}
	}
	if len(s.cliLogins) >= maxCLILogins {
		return "", "", apperr.Conflict("too many pending CLI logins – try again in a few minutes")
	}
	s.cliLogins[deviceCode] = &cliLogin{userCode: userCode, name: strings.TrimSpace(name), expires: now.Add(cliLoginTTL)}
	return deviceCode, userCode, nil
}

// CLILoginName returns the name of the pending login with the user code (NotFound: unknown).
func (s *Service) CLILoginName(userCode string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.cliLogins {
		if l.userCode == strings.ToUpper(userCode) && l.token == "" && s.opts.Now().Before(l.expires) {
			return l.name, nil
		}
	}
	return "", apperr.NotFound("code unknown or expired – run ade login again")
}

// ApproveCLILogin creates a write token for the user and hands it to the waiting CLI.
func (s *Service) ApproveCLILogin(ctx context.Context, userID, userCode string) error {
	name, err := s.CLILoginName(userCode)
	if err != nil {
		return err
	}
	if name == "" {
		name = "ade login"
	}
	token, _, err := s.CreateToken(ctx, userID, name, store.ScopeWrite, 90*24*time.Hour)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.cliLogins {
		if l.userCode == strings.ToUpper(userCode) && l.token == "" {
			l.token, l.user = token, userID
			return nil
		}
	}
	return apperr.NotFound("code expired")
}

// PollCLILogin returns the token once the login was approved ("" while pending); the token is
// handed out only once.
func (s *Service) PollCLILogin(deviceCode string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.cliLogins[deviceCode]
	if l == nil || s.opts.Now().After(l.expires) {
		delete(s.cliLogins, deviceCode)
		return "", apperr.NotFound("login expired – run ade login again")
	}
	if l.token == "" {
		return "", nil
	}
	delete(s.cliLogins, deviceCode)
	return l.token, nil
}
