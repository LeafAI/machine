package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func wbsRef(n int) GitHubIssueRef {
	return GitHubIssueRef{GitHubRepositoryRef: GitHubRepositoryRef{Repository: "LeafAI/test"}, Number: n}
}
func wbsConfig(t *testing.T) Config {
	t.Helper()
	t.Setenv("MACHINE_GITHUB_PAT", "")
	return Config{GitHubProjects: GitHubProjectConfig{PAT: fakeProjectPAT, Organizations: []string{"LeafAI"}, Repositories: []string{"LeafAI/test", "LeafAI/other"}, AllowWrite: true, AllowDestructive: true}}
}

type wbsTestServer struct {
	mu           sync.Mutex
	t            *testing.T
	parent       map[int]int
	children     map[int][]int
	blockers     map[int][]int
	types        map[int]string
	writes       int
	uncertain    bool
	denyParent   bool
	foreignChild bool
	failGet      bool
	requests     int
}

func wbsJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func (s *wbsTestServer) issue(n int) map[string]any {
	state, reason := "open", any(nil)
	if n == 4 {
		state, reason = "closed", "completed"
	}
	if n == 5 {
		state, reason = "closed", "not_planned"
	}
	i := map[string]any{"id": 100 + n, "node_id": fmt.Sprintf("I_%d", n), "number": n, "repository_url": "https://api.github.com/repos/LeafAI/test", "title": fmt.Sprintf("Issue %d", n), "state": state, "state_reason": reason}
	if n == 7 {
		i["repository_url"] = "https://api.github.com/repos/LeafAI/other"
	}
	if s.types[n] != "" {
		i["type"] = map[string]any{"id": 41, "name": s.types[n]}
	}
	return i
}
func removeWBS(xs []int, n int) []int {
	out := []int{}
	for _, v := range xs {
		if v != n {
			out = append(out, v)
		}
	}
	return out
}
func (s *wbsTestServer) related(w http.ResponseWriter, r *http.Request, nums []int, foreign bool) {
	p, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if p < 1 {
		p = 1
	}
	size, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	if size < 1 {
		size = 100
	}
	items := []map[string]any{}
	offset := (p - 1) * size
	if offset < len(nums) {
		for _, n := range nums[offset:min(offset+size, len(nums))] {
			i := s.issue(n)
			if foreign {
				i["repository_url"] = "https://api.github.com/repos/LeafAI/secret"
			}
			items = append(items, i)
		}
	}
	if offset+size < len(nums) {
		w.Header().Set("Link", `<https://api.github.com/next>; rel="next"`)
	}
	wbsJSON(w, 200, items)
}
func (s *wbsTestServer) handler(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests++
	if r.Header.Get("Authorization") != "Bearer "+fakeProjectPAT || r.Header.Get("X-GitHub-Api-Version") != "2026-03-10" {
		s.t.Errorf("incorrect API authentication or version")
		w.WriteHeader(401)
		return
	}
	if r.URL.Path == "/orgs/LeafAI/issue-types" && r.Method == "GET" {
		wbsJSON(w, 200, []map[string]any{{"id": 41, "name": "Feature", "is_enabled": true}, {"id": 42, "name": "Disabled", "is_enabled": false}})
		return
	}
	prefix := "/repos/LeafAI/test/issues/"
	if strings.HasPrefix(r.URL.Path, "/repos/LeafAI/other/issues/") {
		prefix = "/repos/LeafAI/other/issues/"
	}
	if !strings.HasPrefix(r.URL.Path, prefix) {
		s.t.Errorf("unexpected path %s", r.URL.Path)
		w.WriteHeader(404)
		return
	}
	num, suffix, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, prefix), "/")
	n, err := strconv.Atoi(num)
	if err != nil {
		s.t.Error(err)
		w.WriteHeader(400)
		return
	}
	if r.Method == "GET" {
		switch suffix {
		case "":
			if s.failGet {
				w.Header().Set("X-RateLimit-Remaining", "0")
				wbsJSON(w, 403, map[string]string{"message": "rate limit " + fakeProjectPAT})
				return
			}
			wbsJSON(w, 200, s.issue(n))
		case "parent":
			if s.denyParent {
				wbsJSON(w, 404, map[string]string{"message": "Not Found"})
				return
			}
			if parent := s.parent[n]; parent != 0 {
				wbsJSON(w, 200, s.issue(parent))
			} else {
				wbsJSON(w, 404, map[string]string{"message": "No parent issue found"})
			}
		case "sub_issues":
			s.related(w, r, s.children[n], s.foreignChild)
		case "dependencies/blocked_by":
			s.related(w, r, s.blockers[n], false)
		case "dependencies/blocking":
			// deterministic ordering
			ns := []int{}
			for i := 1; i <= 10; i++ {
				for _, b := range s.blockers[i] {
					if b == n {
						ns = append(ns, i)
					}
				}
			}
			s.related(w, r, ns, false)
		default:
			s.t.Errorf("unexpected GET %s", suffix)
			w.WriteHeader(404)
		}
		return
	}
	s.writes++
	var body map[string]any
	if r.Body != nil && r.ContentLength != 0 {
		if err = json.NewDecoder(r.Body).Decode(&body); err != nil {
			s.t.Error(err)
			w.WriteHeader(400)
			return
		}
	}
	id := func(k string) int { v, _ := body[k].(float64); return int(v) - 100 }
	switch {
	case r.Method == "POST" && suffix == "sub_issues":
		child := id("sub_issue_id")
		if body["replace_parent"] != false {
			s.t.Error("must not replace existing parent")
		}
		s.parent[child] = n
		s.children[n] = append(s.children[n], child)
	case r.Method == "DELETE" && suffix == "sub_issue":
		child := id("sub_issue_id")
		delete(s.parent, child)
		s.children[n] = removeWBS(s.children[n], child)
	case r.Method == "PATCH" && suffix == "sub_issues/priority":
		child := id("sub_issue_id")
		xs := removeWBS(s.children[n], child)
		sibling, before := id("before_id"), true
		if _, ok := body["after_id"]; ok {
			sibling, before = id("after_id"), false
		}
		out := []int{}
		for _, v := range xs {
			if v == sibling && before {
				out = append(out, child)
			}
			out = append(out, v)
			if v == sibling && !before {
				out = append(out, child)
			}
		}
		s.children[n] = out
	case r.Method == "POST" && suffix == "dependencies/blocked_by":
		s.blockers[n] = append(s.blockers[n], id("issue_id"))
	case r.Method == "DELETE" && strings.HasPrefix(suffix, "dependencies/blocked_by/"):
		v, _ := strconv.Atoi(strings.TrimPrefix(suffix, "dependencies/blocked_by/"))
		s.blockers[n] = removeWBS(s.blockers[n], v-100)
	case r.Method == "PATCH" && suffix == "":
		s.types[n], _ = body["type"].(string)
	default:
		s.t.Errorf("unexpected mutation %s %s", r.Method, suffix)
		w.WriteHeader(400)
		return
	}
	if s.uncertain {
		s.uncertain = false
		wbsJSON(w, 503, map[string]string{"message": fakeProjectPAT})
		return
	}
	wbsJSON(w, 200, map[string]any{"ok": true})
}

type wbsTestTransport struct {
	mu        *sync.Mutex
	target    *url.URL
	transport http.RoundTripper
}

func (t wbsTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || r.URL.Host != "api.github.com" {
		return nil, fmt.Errorf("unexpected API origin")
	}
	copy := r.Clone(r.Context())
	u := *r.URL
	u.Scheme = t.target.Scheme
	u.Host = t.target.Host
	copy.URL = &u
	copy.Host = t.target.Host
	// Synchronize test fixture state across the client and HTTP server.
	t.mu.Lock()
	t.mu.Unlock()
	res, err := t.transport.RoundTrip(copy)
	t.mu.Lock()
	t.mu.Unlock()
	return res, err
}
func wbsMock(t *testing.T) *wbsTestServer {
	t.Helper()
	s := &wbsTestServer{t: t, parent: map[int]int{}, children: map[int][]int{}, blockers: map[int][]int{}, types: map[int]string{}}
	server := httptest.NewServer(http.HandlerFunc(s.handler))
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	old := http.DefaultTransport
	http.DefaultTransport = wbsTestTransport{mu: &s.mu, target: target, transport: server.Client().Transport}
	t.Cleanup(func() { http.DefaultTransport = old; server.Close() })
	return s
}
func TestGitHubWBSHierarchy(t *testing.T) {
	c := wbsConfig(t)
	s := wbsMock(t)
	ctx := context.Background()
	s.parent[2] = 1
	s.parent[3] = 1
	s.parent[4] = 2
	s.children[1] = []int{2, 3}
	s.children[2] = []int{4}
	out, err := githubIssueSubissues(ctx, c, GitHubWBSInput{GitHubIssueRef: wbsRef(1)})
	if err != nil || !out.Complete || len(out.Nodes) != 4 || out.LeafTasks != 2 || out.CompletedLeafTasks != 1 {
		t.Fatalf("unexpected hierarchy: %+v %v", out, err)
	}
	out, err = githubIssueSubissues(ctx, c, GitHubWBSInput{GitHubIssueRef: wbsRef(1), MaxDepth: 1})
	if err != nil || out.Complete || out.LeafTasks != 1 || out.CompletedLeafTasks != 0 {
		t.Fatalf("depth must not count incomplete parent as leaf: %+v %v", out, err)
	}
	s.foreignChild = true
	if out, err = githubIssueSubissues(ctx, c, GitHubWBSInput{GitHubIssueRef: wbsRef(1)}); err == nil || out.Complete || githubErrorDetails(err, "").Code != "permission_denied" {
		t.Fatal("unauthorized relationship not rejected")
	}
}
func TestGitHubWBSSubissueMutations(t *testing.T) {
	c := wbsConfig(t)
	s := wbsMock(t)
	ctx := context.Background()
	in := GitHubSubissueManageInput{GitHubIssueRef: wbsRef(1), Child: wbsRef(2), Action: "add"}
	out, err := githubIssueManageSubissue(ctx, c, in)
	if err != nil || !out.Confirmed || !out.Changed || s.writes != 1 {
		t.Fatalf("add: %+v %v", out, err)
	}
	out, err = githubIssueManageSubissue(ctx, c, in)
	if err != nil || !out.Confirmed || out.Changed || s.writes != 1 {
		t.Fatal("duplicate add")
	}
	cycle := GitHubSubissueManageInput{GitHubIssueRef: wbsRef(2), Child: wbsRef(1), Action: "add"}
	if _, err = githubIssueManageSubissue(ctx, c, cycle); err == nil || s.writes != 1 {
		t.Fatal("parent cycle accepted")
	}
	other := in
	other.GitHubIssueRef = wbsRef(3)
	if _, err = githubIssueManageSubissue(ctx, c, other); err == nil || s.writes != 1 {
		t.Fatal("implicit reparent accepted")
	}
	in.Child = wbsRef(3)
	s.uncertain = true
	out, err = githubIssueManageSubissue(ctx, c, in)
	if err != nil || !out.Reconciled || !out.Confirmed || s.writes != 2 {
		t.Fatalf("uncertain mutation not reconciled: %+v %v", out, err)
	}
	in.Action = "move"
	before := wbsRef(2)
	in.Before = &before
	out, err = githubIssueManageSubissue(ctx, c, in)
	if err != nil || !out.Confirmed || s.children[1][0] != 3 || s.writes != 3 {
		t.Fatalf("move: %+v %v", out, err)
	}
	in.Before = nil
	in.Action = "remove"
	c.GitHubProjects.AllowDestructive = false
	if _, err = githubIssueManageSubissue(ctx, c, in); err == nil || s.writes != 3 {
		t.Fatal("destructive permission bypass")
	}
	c.GitHubProjects.AllowDestructive = true
	out, err = githubIssueManageSubissue(ctx, c, in)
	if err != nil || !out.Confirmed || s.parent[3] != 0 || s.writes != 4 {
		t.Fatalf("remove: %+v %v", out, err)
	}
	out, err = githubIssueManageSubissue(ctx, c, in)
	if err != nil || out.Changed || s.writes != 4 {
		t.Fatal("duplicate remove")
	}
	s.denyParent = true
	in.Action = "add"
	if _, err = githubIssueManageSubissue(ctx, c, in); err == nil || s.writes != 4 {
		t.Fatal("generic 404 treated as no parent")
	}
}
func TestGitHubWBSDependencies(t *testing.T) {
	c := wbsConfig(t)
	s := wbsMock(t)
	ctx := context.Background()
	in := GitHubDependencyManageInput{GitHubIssueRef: wbsRef(1), Target: wbsRef(2), Direction: "blocked_by", Action: "add"}
	out, err := githubIssueManageDependency(ctx, c, in)
	if err != nil || !out.Confirmed || s.writes != 1 {
		t.Fatalf("add: %+v %v", out, err)
	}
	out, err = githubIssueManageDependency(ctx, c, in)
	if err != nil || out.Changed || s.writes != 1 {
		t.Fatal("duplicate dependency")
	}
	s.blockers[2] = []int{3}
	cycle := in
	cycle.GitHubIssueRef = wbsRef(3)
	cycle.Target = wbsRef(1)
	if _, err = githubIssueManageDependency(ctx, c, cycle); err == nil || s.writes != 1 {
		t.Fatal("transitive cycle accepted")
	}
	s.blockers[1] = []int{4, 5, 2}
	deps, err := githubIssueDependencies(ctx, c, GitHubDependencyInput{GitHubIssueRef: wbsRef(1), GitHubRESTPage: GitHubRESTPage{PerPage: 1}})
	if err != nil || !deps.BlockedBy.HasNext || deps.DependencyState != "unknown" {
		t.Fatalf("incomplete page must not be ready: %+v %v", deps, err)
	}
	deps, err = githubIssueDependencies(ctx, c, GitHubDependencyInput{GitHubIssueRef: wbsRef(1)})
	if err != nil || deps.DependencyState != "blocked" || deps.UnresolvedOnPage != 2 {
		t.Fatalf("blockers: %+v %v", deps, err)
	}
	in.Action = "remove"
	out, err = githubIssueManageDependency(ctx, c, in)
	if err != nil || !out.Confirmed || s.writes != 2 || len(s.blockers[1]) != 2 {
		t.Fatalf("remove: %+v %v", out, err)
	}
	in.Direction = "blocking"
	in.Action = "add"
	in.Target = wbsRef(6)
	out, err = githubIssueManageDependency(ctx, c, in)
	if err != nil || !out.Confirmed || s.writes != 3 || s.blockers[6][0] != 1 {
		t.Fatalf("direction: %+v %v", out, err)
	}
}
func TestGitHubWBSTypeAndAuthorization(t *testing.T) {
	c := wbsConfig(t)
	s := wbsMock(t)
	ctx := context.Background()
	types, err := githubIssueTypes(ctx, c, GitHubIssueTypesInput{Organization: "LeafAI"})
	if err != nil || len(types.Types) != 2 {
		t.Fatal("issue types", err)
	}
	in := GitHubIssueSetTypeInput{GitHubIssueRef: wbsRef(1), TypeName: "feature"}
	out, err := githubIssueSetType(ctx, c, in)
	if err != nil || !out.Confirmed || s.types[1] != "Feature" || s.writes != 1 {
		t.Fatalf("set type: %+v %v", out, err)
	}
	out, err = githubIssueSetType(ctx, c, in)
	if err != nil || out.Changed || s.writes != 1 {
		t.Fatal("duplicate type update")
	}
	in.TypeName = "Disabled"
	if _, err = githubIssueSetType(ctx, c, in); err == nil || s.writes != 1 {
		t.Fatal("disabled type accepted")
	}
	in.TypeName = ""
	in.Clear = true
	out, err = githubIssueSetType(ctx, c, in)
	if err != nil || !out.Confirmed || s.types[1] != "" || s.writes != 2 {
		t.Fatalf("clear type: %+v %v", out, err)
	}
	before := s.requests
	in.Repository = "LeafAI/private"
	if _, err = githubIssueSetType(ctx, c, in); err == nil || s.requests != before {
		t.Fatal("repository allowlist bypass")
	}
	in.GitHubIssueRef = wbsRef(1)
	c.GitHubProjects.AllowWrite = false
	if _, err = githubIssueSetType(ctx, c, in); err == nil || s.requests != before {
		t.Fatal("write permission bypass")
	}
	s.failGet = true
	_, err = githubIssueSubissues(ctx, c, GitHubWBSInput{GitHubIssueRef: wbsRef(1)})
	e := githubErrorDetails(err, "test")
	if e == nil || e.Code != "rate_limited" || !e.Retryable || strings.Contains(e.Message, fakeProjectPAT) {
		t.Fatalf("rate limit classification: %+v", e)
	}
}
func TestGitHubWBSCrossRepository(t *testing.T) {
	c := wbsConfig(t)
	s := wbsMock(t)
	ctx := context.Background()
	child := GitHubIssueRef{GitHubRepositoryRef: GitHubRepositoryRef{Repository: "LeafAI/other"}, Number: 7}
	in := GitHubSubissueManageInput{GitHubIssueRef: wbsRef(1), Child: child, Action: "add"}
	out, err := githubIssueManageSubissue(ctx, c, in)
	if err != nil || !out.Confirmed || s.parent[7] != 1 {
		t.Fatalf("authorized cross-repo sub-issue: %+v %v", out, err)
	}
	d := GitHubDependencyManageInput{GitHubIssueRef: wbsRef(1), Target: child, Direction: "blocked_by", Action: "add"}
	if result, err := githubIssueManageDependency(ctx, c, d); err != nil || !result.Confirmed {
		t.Fatalf("authorized cross-repo dependency: %+v %v", result, err)
	}
	c.GitHubProjects.Repositories = []string{"LeafAI/test"}
	before := s.requests
	if _, err = githubIssueManageDependency(ctx, c, d); err == nil || s.requests != before {
		t.Fatal("unauthorized cross-repo mutation reached GitHub")
	}
}

func TestGitHubWBSRegistration(t *testing.T) {
	c := wbsConfig(t)
	_ = wbsMock(t)
	path := filepath.Join(t.TempDir(), "machine.yaml")
	cfg := "auth_required: false\ntools:\n  enabled: [" + strings.Join(githubWBSTools, ", ") + "]\ngithub_projects:\n  organizations: [LeafAI]\n  repositories: [LeafAI/test]\n  pat: " + fakeProjectPAT + "\n"
	if err := os.WriteFile(path, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := newMachineServer(c, path)
	st, ct := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() { _ = srv.Run(ctx, st) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	list, err := session.ListTools(ctx, nil)
	if err != nil || len(list.Tools) != len(githubWBSTools) {
		t.Fatalf("unexpected tool inventory: %v", err)
	}
	for _, tool := range list.Tools {
		if !isGitHubWBSTool(tool.Name) {
			t.Fatal("redundant tool exposed")
		}
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "github_issue_dependencies", Arguments: map[string]any{"repository": "LeafAI/private", "number": 1}})
	if err != nil || result == nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(result.StructuredContent)
	var out ToolResponse[GitHubDependencyOutput]
	if err = json.Unmarshal(b, &out); err != nil || out.ErrorDetails == nil || out.ErrorDetails.Code != "permission_denied" || out.ErrorDetails.Operation != "github_issue_dependencies" {
		t.Fatalf("structured error missing: %s %v", b, err)
	}
	cfg = strings.Replace(cfg, "  repositories: [LeafAI/test]\n", "", 1)
	if err = os.WriteFile(path, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = loadConfig(path); err == nil {
		t.Fatal("missing repository allowlist accepted")
	}
}
func TestGitHubRESTRedactionAndUncertain(t *testing.T) {
	c := wbsConfig(t)
	g := newGitHubProjectClient(c.GitHubProjects)
	var calls int
	g.http.Transport = projectRoundTripper(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 503, Header: http.Header{"X-Github-Request-Id": []string{fakeProjectPAT}}, Body: io.NopCloser(strings.NewReader(fakeProjectPAT))}, nil
	})
	_, err := g.rest(context.Background(), "POST", "/repos/LeafAI/test/issues/1/sub_issues", nil, map[string]int{"sub_issue_id": 2}, nil)
	e := githubErrorDetails(err, "test")
	if calls != 1 || e == nil || e.Retryable || e.Outcome != "uncertain" || strings.Contains(e.Message, fakeProjectPAT) || e.RequestID != "" {
		t.Fatalf("mutation must not retry or leak: %+v", e)
	}
	g.http.Transport = projectRoundTripper(func(r *http.Request) (*http.Response, error) {
		return projectResponse(200, `{"value":"`+fakeProjectPAT+`"}`), nil
	})
	var m map[string]string
	if _, err = g.rest(context.Background(), "GET", "/repos/LeafAI/test/issues/1", nil, nil, &m); err != nil || m["value"] != "[redacted]" {
		t.Fatal("response redaction failed", err)
	}
}
