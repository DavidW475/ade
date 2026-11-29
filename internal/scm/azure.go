package scm

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/DavidW475/ade/internal/apperr"
)

// AzureTimeout limits one call of the Azure DevOps REST API.
const AzureTimeout = 30 * time.Second

// azureAPIVersion is the REST API version ADE uses.
const azureAPIVersion = "7.1"

// azureMaxDescription is the longest PR description Azure DevOps accepts (characters).
const azureMaxDescription = 4000

// azureMaxResponse limits the size of an API answer.
const azureMaxResponse = 8 << 20

// azure talks to Azure DevOps (Services and Server) over the REST API with a personal access
// token from the global configuration. The token stays in the daemon.
type azure struct {
	token  func() (string, error)
	client *http.Client
}

// azureRepo is a repository at Azure DevOps.
type azureRepo struct {
	// Base is the organization (or collection) URL, e.g. https://dev.azure.com/org.
	Base    string
	Project string
	Repo    string
}

// api returns the URL of a REST path below the project, with the API version.
func (r azureRepo) api(path string, query url.Values) string {
	if query == nil {
		query = url.Values{}
	}
	query.Set("api-version", azureAPIVersion)
	return r.Base + "/" + url.PathEscape(r.Project) + "/_apis/" + path + "?" + query.Encode()
}

// repoAPI returns the URL of a REST path below the repository.
func (r azureRepo) repoAPI(path string, query url.Values) string {
	return r.api("git/repositories/"+url.PathEscape(r.Repo)+path, query)
}

// ParseAzureRemote parses an Azure DevOps remote URL:
//
//	https://dev.azure.com/{org}/{project}/_git/{repo}   (also https://{org}@dev.azure.com/…)
//	git@ssh.dev.azure.com:v3/{org}/{project}/{repo}
//	https://{org}.visualstudio.com/[DefaultCollection/]{project}/_git/{repo}
//	https://{server}/{collection}/{project}/_git/{repo}  (Azure DevOps Server)
func ParseAzureRemote(raw string) (azureRepo, bool) {
	host, path, ok := ParseRemote(raw)
	if !ok {
		return azureRepo{}, false
	}
	parts := strings.Split(path, "/")
	h := strings.ToLower(host)
	switch {
	case h == "ssh.dev.azure.com" || h == "vs-ssh.visualstudio.com":
		// v3/{org}/{project}/{repo}
		if len(parts) != 4 || parts[0] != "v3" {
			return azureRepo{}, false
		}
		return azureRepo{Base: "https://dev.azure.com/" + url.PathEscape(parts[1]), Project: parts[2], Repo: parts[3]}, true
	case len(parts) == 3 && parts[1] == "_git" && strings.HasSuffix(h, ".visualstudio.com"):
		return azureRepo{Base: "https://" + host, Project: parts[0], Repo: parts[2]}, true
	case len(parts) == 4 && parts[2] == "_git":
		return azureRepo{Base: "https://" + host + "/" + url.PathEscape(parts[0]), Project: parts[1], Repo: parts[3]}, true
	}
	return azureRepo{}, false
}

func (a *azure) Kind() Kind { return Azure }

// azurePR is a pull request in the REST API.
type azurePR struct {
	ID          int       `json:"pullRequestId"`
	Status      string    `json:"status"`
	MergeStatus string    `json:"mergeStatus"`
	ClosedDate  time.Time `json:"closedDate"`
	SourceRef   string    `json:"sourceRefName"`
	Repository  struct {
		WebURL  string `json:"webUrl"`
		Project struct {
			ID string `json:"id"`
		} `json:"project"`
	} `json:"repository"`
	LastMergeSourceCommit struct {
		CommitID string `json:"commitId"`
	} `json:"lastMergeSourceCommit"`
}

func (p azurePR) url() string {
	return strings.TrimSuffix(p.Repository.WebURL, "/") + "/pullrequest/" + strconv.Itoa(p.ID)
}

func (a *azure) CreatePR(ctx context.Context, r Repo, spec PRSpec) (PR, error) {
	ar, err := a.repo(r)
	if err != nil {
		return PR{}, err
	}
	body := spec.Body
	if spec.Closes > 0 {
		body = fmt.Sprintf("Fixes #%d\n\n%s", spec.Closes, body)
	}
	in := map[string]any{
		"sourceRefName": "refs/heads/" + spec.Head,
		"targetRefName": "refs/heads/" + spec.Base,
		"title":         spec.Title,
		"description":   truncateRunes(body, azureMaxDescription),
		"isDraft":       spec.Draft,
	}
	if spec.Closes > 0 {
		in["workItemRefs"] = []map[string]string{{"id": strconv.Itoa(spec.Closes)}}
	}
	var pr azurePR
	err = a.do(ctx, http.MethodPost, ar.repoAPI("/pullrequests", nil), in, &pr)
	var he *azureHTTPError
	if errors.As(err, &he) && he.Status == http.StatusConflict {
		// TF401179: an active pull request for the branch already exists.
		existing, ferr := a.findPR(ctx, ar, spec.Head, "active")
		if errors.Is(ferr, apperr.ErrNotFound) {
			return PR{}, err
		}
		return existing, ferr
	}
	if err != nil {
		return PR{}, err
	}
	return a.toPR(ctx, ar, pr, false)
}

// findPR returns the newest pull request of a branch with the status (active, all).
func (a *azure) findPR(ctx context.Context, ar azureRepo, branch, status string) (PR, error) {
	q := url.Values{"searchCriteria.sourceRefName": {"refs/heads/" + branch}, "searchCriteria.status": {status}, "$top": {"1"}}
	var list struct {
		Value []azurePR `json:"value"`
	}
	if err := a.do(ctx, http.MethodGet, ar.repoAPI("/pullrequests", q), nil, &list); err != nil {
		return PR{}, err
	}
	if len(list.Value) == 0 {
		return PR{}, apperr.NotFound("no pull request for branch %s", branch)
	}
	return a.toPR(ctx, ar, list.Value[0], true)
}

var azurePRURLRE = regexp.MustCompile(`/pullrequest/([0-9]+)/?$`)

// prID turns a reference (URL, number) into the ID; 0 means a branch name.
func prID(ref string) int {
	if m := azurePRURLRE.FindStringSubmatch(ref); m != nil {
		ref = m[1]
	}
	n, err := strconv.Atoi(ref)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func (a *azure) getPR(ctx context.Context, ar azureRepo, ref string) (azurePR, error) {
	var pr azurePR
	id := prID(ref)
	if id == 0 {
		q := url.Values{"searchCriteria.sourceRefName": {"refs/heads/" + ref}, "searchCriteria.status": {"all"}, "$top": {"1"}}
		var list struct {
			Value []azurePR `json:"value"`
		}
		if err := a.do(ctx, http.MethodGet, ar.repoAPI("/pullrequests", q), nil, &list); err != nil {
			return pr, err
		}
		if len(list.Value) == 0 {
			return pr, apperr.NotFound("no pull request for branch %s", ref)
		}
		id = list.Value[0].ID
	}
	err := a.do(ctx, http.MethodGet, ar.repoAPI("/pullrequests/"+strconv.Itoa(id), nil), nil, &pr)
	return pr, err
}

func (a *azure) GetPR(ctx context.Context, r Repo, ref string) (PR, error) {
	ar, err := a.repo(r)
	if err != nil {
		return PR{}, err
	}
	pr, err := a.getPR(ctx, ar, ref)
	if err != nil {
		return PR{}, err
	}
	return a.toPR(ctx, ar, pr, true)
}

// toPR converts the API answer; with checks it also reads the policy evaluations.
func (a *azure) toPR(ctx context.Context, ar azureRepo, p azurePR, checks bool) (PR, error) {
	pr := PR{URL: p.url(), Number: p.ID}
	switch p.Status {
	case "active":
		pr.State = "open"
	case "completed":
		pr.State, pr.MergedAt = "merged", p.ClosedDate
	case "abandoned":
		pr.State = "closed"
	}
	switch p.MergeStatus {
	case "succeeded":
		pr.Mergeable = "mergeable"
	case "conflicts":
		pr.Mergeable = "conflicting"
	default:
		pr.Mergeable = "unknown"
	}
	if !checks || p.Repository.Project.ID == "" {
		return pr, nil
	}
	// Branch policies (build validation, status checks, reviewers) are the checks of a PR.
	q := url.Values{"artifactId": {fmt.Sprintf("vstfs:///CodeReview/CodeReviewId/%s/%d", p.Repository.Project.ID, p.ID)}}
	u := ar.api("policy/evaluations", q)
	u = strings.Replace(u, "api-version="+azureAPIVersion, "api-version="+azureAPIVersion+"-preview.1", 1)
	var ev struct {
		Value []struct {
			Status string `json:"status"`
		} `json:"value"`
	}
	if err := a.do(ctx, http.MethodGet, u, nil, &ev); err != nil {
		return PR{}, err
	}
	for _, e := range ev.Value {
		switch e.Status {
		case "rejected", "broken":
			pr.Checks = "failure"
		case "queued", "running":
			if pr.Checks != "failure" {
				pr.Checks = "pending"
			}
		case "approved":
			if pr.Checks == "" {
				pr.Checks = "success"
			}
		}
	}
	return pr, nil
}

func (a *azure) MergePR(ctx context.Context, r Repo, ref string, opt MergeOptions) error {
	strategy := map[string]string{"": "noFastForward", "merge": "noFastForward", "squash": "squash", "rebase": "rebase"}[opt.Strategy]
	if strategy == "" {
		return apperr.Invalid("unknown merge strategy %q (merge, squash or rebase)", opt.Strategy)
	}
	ar, err := a.repo(r)
	if err != nil {
		return err
	}
	pr, err := a.getPR(ctx, ar, ref)
	if err != nil {
		return err
	}
	if pr.Status != "active" {
		return apperr.Conflict("pull request %d is %s", pr.ID, pr.Status)
	}
	in := map[string]any{
		"status":                "completed",
		"lastMergeSourceCommit": map[string]string{"commitId": pr.LastMergeSourceCommit.CommitID},
		"completionOptions":     map[string]any{"mergeStrategy": strategy, "deleteSourceBranch": opt.DeleteBranch},
	}
	return a.do(ctx, http.MethodPatch, ar.repoAPI("/pullrequests/"+strconv.Itoa(pr.ID), nil), in, nil)
}

func (a *azure) ListIssues(context.Context, Repo, IssueQuery) ([]Issue, error) {
	return nil, apperr.Invalid("issue triggers for Azure DevOps work items are not supported yet (#134)")
}

func (a *azure) Comment(context.Context, Repo, int, string) error {
	return apperr.Invalid("comments on Azure DevOps work items are not supported yet (#134)")
}

// repo parses the repository from the remote URL.
func (a *azure) repo(r Repo) (azureRepo, error) {
	ar, ok := ParseAzureRemote(r.URL)
	if !ok {
		return azureRepo{}, apperr.Invalid("remote %q is not an Azure DevOps repository URL (…/{project}/_git/{repo})", r.URL)
	}
	return ar, nil
}

// azureHTTPError is an error answer of the API.
type azureHTTPError struct {
	Status int
	Msg    string
}

func (e *azureHTTPError) Error() string { return e.Msg }

func (e *azureHTTPError) Unwrap() error { return apperr.ErrConflict }

// do sends a request with the token and decodes the JSON answer into out (nil: ignore).
func (a *azure) do(ctx context.Context, method, u string, in, out any) error {
	token, err := a.token()
	if err != nil {
		return apperr.Invalid("Azure DevOps token (scm.azure.token in config.yaml): %v", err)
	}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	ctx, cancel := context.WithTimeout(ctx, AzureTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(":"+token)))
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return apperr.Conflict("Azure DevOps not reachable: %v", redact(err.Error(), token))
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, azureMaxResponse))
	if err != nil {
		return apperr.Conflict("Azure DevOps answer not readable: %v", err)
	}
	// An invalid token gets a 203 with the HTML sign-in page instead of a 401.
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusNonAuthoritativeInfo ||
		(resp.StatusCode == http.StatusOK && !strings.Contains(resp.Header.Get("Content-Type"), "json")) {
		return apperr.Invalid("Azure DevOps rejected the token (expired, or missing scopes Code read & write / Work items read & write)")
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Message string `json:"message"`
		}
		msg := http.StatusText(resp.StatusCode)
		if json.Unmarshal(data, &e) == nil && e.Message != "" {
			msg = e.Message
		}
		msg = redact(trimRunes(msg, 500), token)
		he := &azureHTTPError{Status: resp.StatusCode, Msg: "Azure DevOps: " + msg}
		switch resp.StatusCode {
		case http.StatusForbidden:
			return apperr.Invalid("Azure DevOps denied access (%s) – check the token's scopes", msg)
		case http.StatusNotFound:
			return apperr.NotFound("Azure DevOps: %s", msg)
		case http.StatusConflict:
			return he
		}
		return apperr.Conflict("%s", he.Msg)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return apperr.Conflict("Azure DevOps answer not readable: %v", err)
	}
	return nil
}

// redact removes the token from a message.
func redact(msg, token string) string {
	if token == "" {
		return msg
	}
	return strings.ReplaceAll(msg, token, "***")
}

// truncateRunes shortens s to at most n characters, marking the cut.
func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	const note = "\n\n… (shortened, Azure DevOps allows 4000 characters)"
	r := []rune(s)
	return string(r[:n-utf8.RuneCountInString(note)]) + note
}

func trimRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}
