// Package scm connects ADE to source code management providers (GitHub, Azure DevOps): pull
// requests, issues and comments. Every call to a provider's CLI or API goes through this package
// (ADR-029).
package scm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/DavidW475/ade/internal/apperr"
	"github.com/DavidW475/ade/internal/git"
)

// Kind names a provider.
type Kind string

// Known providers.
const (
	GitHub Kind = "github"
	Azure  Kind = "azure"
)

// Kinds are the providers that can be set in project.yaml.
var Kinds = []Kind{GitHub, Azure}

// Override is the optional `scm` block in .ade/project.yaml. It is only needed when the
// provider can't be recognized from the remote URL, e.g. GitHub Enterprise or Azure DevOps
// Server on an own host.
type Override struct {
	// Provider is github or azure.
	Provider Kind `yaml:"provider" json:"provider,omitempty"`
	// Host is the provider's host name if it differs from the default (github.com,
	// dev.azure.com).
	Host string `yaml:"host" json:"host,omitempty"`
}

var hostRE = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?(?::[0-9]{1,5})?$`)

// Validate checks the block and returns an error text (empty: valid).
func (o *Override) Validate() string {
	if o == nil {
		return ""
	}
	switch o.Provider {
	case GitHub, Azure:
	case "":
		return "scm.provider: missing (github or azure)"
	default:
		return fmt.Sprintf("scm.provider: %q is unknown (github or azure)", o.Provider)
	}
	if o.Host != "" && !hostRE.MatchString(o.Host) {
		return fmt.Sprintf("scm.host: %q is not a host name", o.Host)
	}
	return ""
}

// Repo is a project repository at a provider.
type Repo struct {
	// Dir is the local repository (CLIs run there and find the remote themselves).
	Dir string
	// URL is the remote URL (empty: the repository has no remote).
	URL string
	// Host and Path are parsed from URL, e.g. github.com and owner/name.
	Host string
	Path string
}

// PRSpec describes a new pull request.
type PRSpec struct {
	Head, Base  string
	Title, Body string
	Draft       bool
	// Closes is an issue (work item) that the PR closes on merge (0: none). The provider adds
	// its keyword to the description and links the issue if it can.
	Closes int
}

// PR is the state of a pull request.
type PR struct {
	URL    string `json:"url"`
	Number int    `json:"number,omitempty"`
	// State is open, merged or closed.
	State string `json:"state,omitempty"`
	// Mergeable is mergeable, conflicting or unknown.
	Mergeable string `json:"mergeable,omitempty"`
	// Checks summarizes the status checks: success, failure, pending or empty (none).
	Checks   string    `json:"checks,omitempty"`
	MergedAt time.Time `json:"merged_at,omitzero"`
	// MergeCommit is the commit the merge created in the base branch (if merged).
	MergeCommit string `json:"merge_commit,omitempty"`
}

// MergeOptions controls MergePR.
type MergeOptions struct {
	// Strategy is merge, squash or rebase (empty: merge).
	Strategy string
	// DeleteBranch deletes the head branch at the provider after the merge.
	DeleteBranch bool
}

// IssueQuery selects open issues.
type IssueQuery struct {
	// Label is the GitHub label or the Azure DevOps tag.
	Label string
	Limit int
	// States and Types only exist for Azure DevOps work items (empty: all open states, all
	// types).
	States, Types []string
}

// Issue is an open issue (or work item).
type Issue struct {
	Number int
	Title  string
	Body   string
	URL    string
	Author string
}

// Provider is the connection to one SCM provider.
type Provider interface {
	Kind() Kind
	// CreatePR creates a pull request; if one already exists for the head branch it returns
	// that one.
	CreatePR(ctx context.Context, r Repo, spec PRSpec) (PR, error)
	// GetPR returns the state of a pull request (URL, number or branch).
	GetPR(ctx context.Context, r Repo, ref string) (PR, error)
	// MergePR merges a pull request at the provider (branch protection applies).
	MergePR(ctx context.Context, r Repo, ref string, opt MergeOptions) error
	// ListIssues returns open issues with the label.
	ListIssues(ctx context.Context, r Repo, q IssueQuery) ([]Issue, error)
	// Comment writes a comment on an issue.
	Comment(ctx context.Context, r Repo, number int, body string) error
}

// Options configures the registry.
type Options struct {
	// GH is the gh binary (default: gh in PATH).
	GH string
	// AzureToken returns the Azure DevOps personal access token (nil: not configured). It is
	// called for every request, so a changed token file applies without a restart.
	AzureToken func() (string, error)
	// HTTPClient is used for REST providers (default: a client with AzureTimeout).
	HTTPClient *http.Client
}

// Registry resolves the provider of a repository.
type Registry struct {
	github *gitHub
	azure  *azure
}

// New creates a registry.
func New(o Options) *Registry {
	if o.GH == "" {
		o.GH = "gh"
	}
	if o.AzureToken == nil {
		o.AzureToken = func() (string, error) { return "", errors.New("not configured") }
	}
	if o.HTTPClient == nil {
		o.HTTPClient = &http.Client{Timeout: AzureTimeout}
	}
	return &Registry{github: &gitHub{bin: o.GH}, azure: &azure{token: o.AzureToken, client: o.HTTPClient}}
}

// Provider returns the provider of the kind.
func (r *Registry) Provider(k Kind) (Provider, error) {
	switch k {
	case GitHub:
		return r.github, nil
	case Azure:
		return r.azure, nil
	}
	return nil, apperr.Invalid("unknown SCM provider %q", k)
}

// Resolve determines the provider of the repository dir from the URL of remote and the
// optional override from project.yaml.
func (r *Registry) Resolve(ctx context.Context, dir, remote string, o *Override) (Provider, Repo, error) {
	repo := Repo{Dir: dir}
	if u, err := git.RemoteURL(ctx, dir, remote); err == nil {
		repo.URL = u
		repo.Host, repo.Path, _ = ParseRemote(u)
	}
	p, err := r.Provider(Detect(repo.Host, o))
	return p, repo, err
}

// Detect returns the provider for a remote host. The override wins; Azure DevOps hosts are
// recognized; every other host (also none, e.g. a local path) counts as GitHub, whose CLI
// knows GitHub Enterprise hosts itself – that is ADE's behaviour before providers existed.
func Detect(host string, o *Override) Kind {
	if o != nil && o.Provider != "" {
		return o.Provider
	}
	h := strings.ToLower(host)
	if i := strings.LastIndexByte(h, ':'); i >= 0 {
		h = h[:i]
	}
	if h == "dev.azure.com" || h == "ssh.dev.azure.com" || strings.HasSuffix(h, ".visualstudio.com") {
		return Azure
	}
	return GitHub
}

var scpRE = regexp.MustCompile(`^(?:[A-Za-z0-9._-]+@)?([A-Za-z0-9.-]+):(.+)$`)

// ParseRemote splits a remote URL into host and repository path without ".git", e.g.
// "git@github.com:o/r.git" → "github.com", "o/r". ok is false for local paths and file URLs.
func ParseRemote(raw string) (host, path string, ok bool) {
	raw = strings.TrimSpace(raw)
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || u.Scheme == "file" {
			return "", "", false
		}
		host, path = u.Hostname(), u.Path
		if p := u.Port(); p != "" && u.Scheme != "ssh" {
			host += ":" + p
		}
	} else {
		if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, ".") {
			return "", "", false
		}
		m := scpRE.FindStringSubmatch(raw)
		if m == nil || strings.Contains(m[1], "/") {
			return "", "", false
		}
		host, path = m[1], m[2]
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if host == "" || path == "" {
		return "", "", false
	}
	return host, path, true
}
