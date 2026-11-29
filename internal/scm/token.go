package scm

import (
	"context"
	"net/url"
	"strings"
)

// CredentialName is the name of a provider's token in the credential store (#142): a GitHub
// token (classic or fine-grained) or an Azure DevOps personal access token.
func CredentialName(k Kind) string { return string(k) }

type tokenKey struct{}

// WithToken makes the provider calls in ctx use token instead of the host's login (gh auth,
// scm.azure.token): the token of the user who acts (#142). An empty token changes nothing.
func WithToken(ctx context.Context, token string) context.Context {
	if token == "" {
		return ctx
	}
	return context.WithValue(ctx, tokenKey{}, token)
}

// tokenFrom returns the token set with WithToken ("" = the host's login).
func tokenFrom(ctx context.Context) string {
	t, _ := ctx.Value(tokenKey{}).(string)
	return t
}

// PushTarget is where and how to push with a user's token.
type PushTarget struct {
	// URL is the HTTPS URL of the repository (SSH remotes are rewritten, since the token only
	// works over HTTPS).
	URL string
	// Username goes with the token as password (GitHub: x-access-token; Azure DevOps ignores it).
	Username string
}

// PushTarget returns the HTTPS URL to push to with a token. ok is false if the remote can't
// be reached over HTTPS (e.g. a local path or an unknown SSH host form).
func (r Repo) PushTarget(k Kind) (PushTarget, bool) {
	if r.URL == "" {
		return PushTarget{}, false
	}
	if k == Azure {
		ar, ok := parseAzureRemote(r.URL)
		if !ok {
			return PushTarget{}, false
		}
		return PushTarget{URL: ar.Base + "/" + url.PathEscape(ar.Project) + "/_git/" + url.PathEscape(ar.Repo), Username: "ade"}, true
	}
	if strings.Contains(r.URL, "://") {
		u, err := url.Parse(r.URL)
		if err != nil {
			return PushTarget{}, false
		}
		switch u.Scheme {
		case "https":
			u.User = nil // a user name in the URL would make git ask for that user's password
			return PushTarget{URL: u.String(), Username: "x-access-token"}, true
		case "ssh": // rewritten below
		default:
			return PushTarget{}, false // never send a token over plain HTTP or to a file URL
		}
	}
	if r.Host == "" || r.Path == "" {
		return PushTarget{}, false
	}
	// SSH (git@host:o/r or ssh://git@host:2222/o/r): HTTPS on the same host, default port.
	return PushTarget{URL: "https://" + r.Host + "/" + r.Path + ".git", Username: "x-access-token"}, true
}
