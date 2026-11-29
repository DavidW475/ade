package accounttest

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// Issuer is an OIDC provider: discovery, JWKS, and a token endpoint that checks PKCE.
type Issuer struct {
	t *testing.T
	// Server is the provider; Server.URL is the issuer, Server.Client() trusts it.
	Server *httptest.Server
	key    *rsa.PrivateKey
	mu     sync.Mutex
	auth   map[string]authReq // code → request
	// claims for the next code; nonce "" means: the one of the request
	claims map[string]any
}

type authReq struct {
	challenge, nonce string
	claims           map[string]any
}

// NewIssuer starts a fake OIDC provider with discovery, JWKS and a token endpoint that checks
// PKCE. The client ID is "ade"; the redirect URL https://ade.example.lan/auth/oidc/callback.
func NewIssuer(t *testing.T) *Issuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &Issuer{t: t, key: key, auth: map[string]authReq{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": f.Server.URL, "authorization_endpoint": f.Server.URL + "/authorize", "token_endpoint": f.Server.URL + "/token",
			"jwks_uri": f.Server.URL + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		req, ok := f.auth[r.Form.Get("code")]
		delete(f.auth, r.Form.Get("code"))
		f.mu.Unlock()
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != req.challenge || r.Form.Get("client_id") != "ade" && !strings.HasPrefix(r.Header.Get("Authorization"), "Basic ") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		claims := map[string]any{"iss": f.Server.URL, "aud": "ade", "sub": "s-1", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": req.nonce}
		for k, v := range req.claims {
			claims[k] = v
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "id_token": f.sign(claims)})
	})
	f.Server = httptest.NewTLSServer(mux)
	t.Cleanup(f.Server.Close)
	return f
}

func (f *Issuer) sign(claims map[string]any) string {
	sig, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: f.key}, (&jose.SignerOptions{}).WithHeader("kid", "k1"))
	if err != nil {
		f.t.Fatal(err)
	}
	raw, err := jwt.Signed(sig).Claims(claims).Serialize()
	if err != nil {
		f.t.Fatal(err)
	}
	return raw
}

// Authorize plays the user at the provider: it checks the login URL (PKCE, nonce, state,
// redirect) and returns a code for an ID token with claims (iss, aud ade, sub s-1, exp, nonce
// as defaults; claims override them).
func (f *Issuer) Authorize(t *testing.T, authURL string, claims map[string]any) string {
	t.Helper()
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("nonce") == "" || q.Get("state") == "" ||
		q.Get("redirect_uri") != "https://ade.example.lan/auth/oidc/callback" || !strings.Contains(q.Get("scope"), "openid") {
		t.Fatalf("auth URL %s", authURL)
	}
	nonce := q.Get("nonce")
	if n, ok := claims["nonce"].(string); ok {
		nonce = n
	}
	code := rand.Text()
	f.mu.Lock()
	f.auth[code] = authReq{challenge: q.Get("code_challenge"), nonce: nonce, claims: claims}
	f.mu.Unlock()
	return code
}
