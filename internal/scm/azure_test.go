package scm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/DavidW475/ade/internal/apperr"
)

func TestParseAzureRemote(t *testing.T) {
	for _, c := range []struct {
		in   string
		want azureRepo
		ok   bool
	}{
		{"https://dev.azure.com/org/proj/_git/repo", azureRepo{"https://dev.azure.com/org", "proj", "repo"}, true},
		{"https://org@dev.azure.com/org/proj/_git/repo", azureRepo{"https://dev.azure.com/org", "proj", "repo"}, true},
		{"https://dev.azure.com/org/My%20Project/_git/My%20Repo", azureRepo{"https://dev.azure.com/org", "My Project", "My Repo"}, true},
		{"git@ssh.dev.azure.com:v3/org/proj/repo", azureRepo{"https://dev.azure.com/org", "proj", "repo"}, true},
		{"org@vs-ssh.visualstudio.com:v3/org/proj/repo", azureRepo{"https://dev.azure.com/org", "proj", "repo"}, true},
		{"https://org.visualstudio.com/proj/_git/repo", azureRepo{"https://org.visualstudio.com", "proj", "repo"}, true},
		{"https://org.visualstudio.com/DefaultCollection/proj/_git/repo", azureRepo{"https://org.visualstudio.com/DefaultCollection", "proj", "repo"}, true},
		{"https://tfs.example.com/coll/proj/_git/repo", azureRepo{"https://tfs.example.com/coll", "proj", "repo"}, true},
		{"https://github.com/o/r", azureRepo{}, false},
		{"git@ssh.dev.azure.com:org/proj/repo", azureRepo{}, false},
		{"/tmp/x.git", azureRepo{}, false},
	} {
		got, ok := parseAzureRemote(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("parseAzureRemote(%q) = %+v, %v; want %+v, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

// fakeAzure is an Azure DevOps REST API for one repository org/proj/repo.
type fakeAzure struct {
	t     *testing.T
	token string
	mu    sync.Mutex
	prs   map[int]map[string]any
	evals []string
	calls []string
	last  map[string]any
	// wiql and comment are the last WIQL query and work item comment.
	wiql, comment string
}

const testPAT = "s3cr3t-pat"

func newFakeAzure(t *testing.T) (*fakeAzure, Provider) {
	f := &fakeAzure{t: t, token: testPAT, prs: map[int]map[string]any{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	target, _ := url.Parse(srv.URL)
	client := &http.Client{Transport: rewrite{target}}
	reg := New(Options{AzureToken: func() (string, error) { return testPAT, nil }, HTTPClient: client})
	p, err := reg.Provider(Azure)
	if err != nil {
		t.Fatal(err)
	}
	return f, p
}

// rewrite sends every request to the test server.
type rewrite struct{ target *url.URL }

func (r rewrite) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.URL.Scheme, req.URL.Host = r.target.Scheme, r.target.Host
	return http.DefaultTransport.RoundTrip(req)
}

func (f *fakeAzure) pr(id int, status string) map[string]any {
	return map[string]any{
		"pullRequestId": id, "status": status, "mergeStatus": "succeeded", "sourceRefName": "refs/heads/ade/x",
		"closedDate":            "2026-11-29T10:00:00Z",
		"repository":            map[string]any{"webUrl": "https://dev.azure.com/org/proj/_git/repo", "project": map[string]any{"id": "p-guid"}},
		"lastMergeSourceCommit": map[string]any{"commitId": "abc123"},
	}
}

func (f *fakeAzure) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.EscapedPath()+"?"+r.URL.RawQuery)
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(":"+f.token))
	if r.Header.Get("Authorization") != want {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusNonAuthoritativeInfo)
		_, _ = io.WriteString(w, "<html>sign in</html>")
		return
	}
	if r.URL.Query().Get("api-version") == "" {
		http.Error(w, "no api-version", http.StatusBadRequest)
		return
	}
	f.last = nil
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&f.last)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	path := r.URL.EscapedPath()
	switch {
	case r.Method == http.MethodPost && path == "/org/proj/_apis/git/repositories/repo/pullrequests":
		for _, p := range f.prs {
			if p["status"] == "active" {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "TF401179: An active pull request for the source and target branch already exists."})
				return
			}
		}
		f.prs[42] = f.pr(42, "active")
		_ = json.NewEncoder(w).Encode(f.prs[42])
	case r.Method == http.MethodGet && path == "/org/proj/_apis/git/repositories/repo/pullrequests":
		var list []map[string]any
		for _, p := range f.prs {
			if r.URL.Query().Get("searchCriteria.status") == "all" || p["status"] == r.URL.Query().Get("searchCriteria.status") {
				list = append(list, p)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"value": list})
	case strings.HasPrefix(path, "/org/proj/_apis/git/repositories/repo/pullrequests/"):
		p := f.prs[42]
		if p == nil || !strings.HasSuffix(path, "/42") {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "TF401180: The requested pull request was not found."})
			return
		}
		if r.Method == http.MethodPatch {
			p["status"] = "completed"
		}
		_ = json.NewEncoder(w).Encode(p)
	case path == "/org/proj/_apis/policy/evaluations":
		if r.URL.Query().Get("artifactId") != "vstfs:///CodeReview/CodeReviewId/p-guid/42" {
			http.Error(w, "bad artifact", http.StatusBadRequest)
			return
		}
		var v []map[string]string
		for _, s := range f.evals {
			v = append(v, map[string]string{"status": s})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"value": v})
	case r.Method == http.MethodPost && path == "/org/proj/_apis/wit/wiql":
		f.wiql, _ = f.last["query"].(string)
		_ = json.NewEncoder(w).Encode(map[string]any{"workItems": []map[string]int{{"id": 5}, {"id": 8}}})
	case r.Method == http.MethodGet && path == "/org/proj/_apis/wit/workitems":
		if r.URL.Query().Get("ids") != "5,8" || r.URL.Query().Get("errorPolicy") != "omit" {
			http.Error(w, "bad ids", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"value":[
			{"id":5,"fields":{"System.Title":"Login page","System.Description":"<div>Build a <b>login</b> page.</div><ul><li>email</li><li>passkey &amp; more</li></ul>","System.CreatedBy":{"displayName":"Alice","uniqueName":"alice@example.com"}}},
			null,
			{"id":8,"fields":{"System.Title":"Crash","Microsoft.VSTS.TCM.ReproSteps":"Open<br>Click","System.CreatedBy":{"uniqueName":"bob@example.com"}}}]}`)
	case r.Method == http.MethodPost && path == "/org/proj/_apis/wit/workItems/5/comments":
		if r.URL.Query().Get("api-version") != "7.1-preview.4" {
			http.Error(w, "bad version", http.StatusBadRequest)
			return
		}
		f.comment, _ = f.last["text"].(string)
		_, _ = io.WriteString(w, `{"id":1}`)
	case path == "/org/proj/_apis/git/repositories/forbidden/pullrequests":
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "TF401027: You need the Git 'PullRequestContribute' permission. Token " + testPAT})
	default:
		http.NotFound(w, r)
	}
}

var azureRepoRef = Repo{URL: "https://dev.azure.com/org/proj/_git/repo"}

func TestAzureCreatePR(t *testing.T) {
	ctx := context.Background()
	f, p := newFakeAzure(t)
	long := strings.Repeat("ä", 5000)
	pr, err := p.CreatePR(ctx, azureRepoRef, PRSpec{Head: "ade/x", Base: "main", Title: "T", Body: long, Draft: true, Closes: 7})
	if err != nil {
		t.Fatal(err)
	}
	if pr.URL != "https://dev.azure.com/org/proj/_git/repo/pullrequest/42" || pr.Number != 42 || pr.State != "open" || pr.Mergeable != "mergeable" {
		t.Errorf("CreatePR = %+v", pr)
	}
	desc, _ := f.last["description"].(string)
	if !strings.HasPrefix(desc, "Fixes #7\n\n") || len([]rune(desc)) != azureMaxDescription || !strings.Contains(desc, "shortened") {
		t.Errorf("description: %d characters, %q…", len([]rune(desc)), desc[:20])
	}
	if f.last["sourceRefName"] != "refs/heads/ade/x" || f.last["targetRefName"] != "refs/heads/main" || f.last["isDraft"] != true {
		t.Errorf("request %v", f.last)
	}
	if refs, _ := f.last["workItemRefs"].([]any); len(refs) != 1 {
		t.Errorf("workItemRefs %v", f.last["workItemRefs"])
	}

	// Again: the existing active PR is returned.
	pr2, err := p.CreatePR(ctx, azureRepoRef, PRSpec{Head: "ade/x", Base: "main", Title: "T"})
	if err != nil || pr2.URL != pr.URL {
		t.Fatalf("existing PR = %+v, %v", pr2, err)
	}
}

func TestAzureGetAndMergePR(t *testing.T) {
	ctx := context.Background()
	f, p := newFakeAzure(t)
	f.prs[42] = f.pr(42, "active")
	f.prs[42]["mergeStatus"] = "conflicts"

	for _, c := range []struct {
		evals  []string
		checks string
	}{
		{nil, ""},
		{[]string{"approved", "approved"}, "success"},
		{[]string{"approved", "running"}, "pending"},
		{[]string{"running", "rejected", "approved"}, "failure"},
	} {
		f.evals = c.evals
		for _, ref := range []string{"42", "https://dev.azure.com/org/proj/_git/repo/pullrequest/42", "ade/x"} {
			pr, err := p.GetPR(ctx, azureRepoRef, ref)
			if err != nil {
				t.Fatalf("GetPR(%s): %v", ref, err)
			}
			if pr.Number != 42 || pr.State != "open" || pr.Mergeable != "conflicting" || pr.Checks != c.checks {
				t.Errorf("GetPR(%s) with %v = %+v", ref, c.evals, pr)
			}
		}
	}

	if err := p.MergePR(ctx, azureRepoRef, "42", MergeOptions{Strategy: "squash", DeleteBranch: true}); err != nil {
		t.Fatal(err)
	}
	opts, _ := f.last["completionOptions"].(map[string]any)
	commit, _ := f.last["lastMergeSourceCommit"].(map[string]any)
	if f.last["status"] != "completed" || opts["mergeStrategy"] != "squash" || opts["deleteSourceBranch"] != true || commit["commitId"] != "abc123" {
		t.Errorf("merge request %v", f.last)
	}
	pr, err := p.GetPR(ctx, azureRepoRef, "42")
	if err != nil || pr.State != "merged" || pr.MergedAt.IsZero() {
		t.Errorf("after merge %+v, %v", pr, err)
	}
	if err := p.MergePR(ctx, azureRepoRef, "42", MergeOptions{}); !errors.Is(err, apperr.ErrConflict) {
		t.Errorf("merge of a completed PR: %v", err)
	}
	if err := p.MergePR(ctx, azureRepoRef, "42", MergeOptions{Strategy: "octopus"}); !errors.Is(err, apperr.ErrInvalid) {
		t.Errorf("unknown strategy: %v", err)
	}
	if _, err := p.GetPR(ctx, azureRepoRef, "7"); !errors.Is(err, apperr.ErrNotFound) {
		t.Errorf("unknown PR: %v", err)
	}
}

func TestAzureErrors(t *testing.T) {
	ctx := context.Background()
	f, p := newFakeAzure(t)

	_, err := p.CreatePR(ctx, Repo{URL: "https://dev.azure.com/org/proj/_git/forbidden"}, PRSpec{Head: "a", Base: "main"})
	if !errors.Is(err, apperr.ErrInvalid) || !strings.Contains(err.Error(), "PullRequestContribute") || strings.Contains(err.Error(), testPAT) {
		t.Errorf("403: %v", err)
	}

	f.token = "other"
	if _, err := p.GetPR(ctx, azureRepoRef, "42"); !errors.Is(err, apperr.ErrInvalid) || !strings.Contains(err.Error(), "rejected the token") {
		t.Errorf("wrong token: %v", err)
	}

	if _, err := p.CreatePR(ctx, Repo{URL: "https://github.com/o/r"}, PRSpec{}); !errors.Is(err, apperr.ErrInvalid) {
		t.Errorf("not an Azure URL: %v", err)
	}

	none, _ := New(Options{}).Provider(Azure)
	if _, err := none.GetPR(ctx, azureRepoRef, "1"); !errors.Is(err, apperr.ErrInvalid) || !strings.Contains(err.Error(), "scm.azure.token") {
		t.Errorf("without token: %v", err)
	}
}

func TestAzureWorkItems(t *testing.T) {
	ctx := context.Background()
	f, p := newFakeAzure(t)

	is, err := p.ListIssues(ctx, azureRepoRef, IssueQuery{Label: "ade:feature's"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.wiql, "[System.Tags] CONTAINS 'ade:feature''s'") ||
		!strings.Contains(f.wiql, "[System.State] NOT IN ('Closed', 'Done', 'Removed', 'Resolved')") ||
		!strings.Contains(f.wiql, "[System.TeamProject] = @project") || strings.Contains(f.wiql, "WorkItemType") {
		t.Errorf("WIQL %q", f.wiql)
	}
	want := []Issue{
		{Number: 5, Title: "Login page", Body: "Build a login page.\n- email\n- passkey & more", URL: "https://dev.azure.com/org/proj/_workitems/edit/5", Author: "alice@example.com"},
		{Number: 8, Title: "Crash", Body: "Open\nClick", URL: "https://dev.azure.com/org/proj/_workitems/edit/8", Author: "bob@example.com"},
	}
	if len(is) != 2 || is[0] != want[0] || is[1] != want[1] {
		t.Errorf("ListIssues = %+v", is)
	}

	if _, err := p.ListIssues(ctx, azureRepoRef, IssueQuery{Label: "x", States: []string{"New", "Active"}, Types: []string{"User Story", "Bug"}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.wiql, "[System.State] IN ('New', 'Active')") || !strings.Contains(f.wiql, "[System.WorkItemType] IN ('User Story', 'Bug')") {
		t.Errorf("WIQL with states and types %q", f.wiql)
	}

	if err := p.Comment(ctx, azureRepoRef, 5, "ADE: run `a1` <started>\nline 2"); err != nil {
		t.Fatal(err)
	}
	if f.comment != "ADE: run `a1` &lt;started&gt;<br>line 2" {
		t.Errorf("comment %q", f.comment)
	}
}

func TestGitHubRejectsWorkItemFilters(t *testing.T) {
	p, _ := New(Options{GH: "gh"}).Provider(GitHub)
	if _, err := p.ListIssues(context.Background(), Repo{}, IssueQuery{Label: "x", States: []string{"New"}}); !errors.Is(err, apperr.ErrInvalid) {
		t.Errorf("states on GitHub: %v", err)
	}
}
