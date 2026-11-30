package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type classFixture struct {
	t                                  *testing.T
	mu                                 sync.Mutex
	labels                             map[string]map[string]any
	milestones                         map[int]map[string]any
	types                              map[int]map[string]any
	queries                            map[string]bool
	writes, requests, next, labelReads int
	failure                            string
	concurrent                         bool
	brokenPage                         bool
}

func classMock(t *testing.T) (Config, *classFixture) {
	t.Helper()
	c := wbsConfig(t)
	t.Setenv("HOME", t.TempDir())
	f := &classFixture{t: t, labels: map[string]map[string]any{}, milestones: map[int]map[string]any{}, types: map[int]map[string]any{}, queries: map[string]bool{}, next: 100}
	f.labels["L_1"] = f.label("L_1", "bug", "ff0000", "Existing label")
	f.milestones[1] = map[string]any{"id": 1001, "node_id": "M_1", "number": 1, "title": "Release", "state": "open", "description": "Old description", "due_on": "2027-01-01T00:00:00Z", "updated_at": "2026-11-30T00:00:00Z", "open_issues": 3, "closed_issues": 4}
	f.types[1] = map[string]any{"id": 1, "node_id": "IT_1", "name": "Task", "is_enabled": true, "description": "Original description", "color": "gray", "updated_at": "2026-11-30T00:00:00Z"}
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	u, e := url.Parse(srv.URL)
	if e != nil {
		t.Fatal(e)
	}
	old := http.DefaultTransport
	http.DefaultTransport = wbsTestTransport{mu: &f.mu, target: u, transport: srv.Client().Transport}
	t.Cleanup(func() { http.DefaultTransport = old; srv.Close() })
	return c, f
}
func (f *classFixture) label(id, name, color, description string) map[string]any {
	return map[string]any{"id": id, "name": name, "color": color, "description": description, "isDefault": false, "updatedAt": "2026-11-30T00:00:00Z", "repository": map[string]any{"id": "R_test", "nameWithOwner": "LeafAI/test"}}
}
func classIntRows(m map[int]map[string]any) []any {
	keys := []int{}
	for k := range m {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	rows := []any{}
	for _, k := range keys {
		rows = append(rows, m[k])
	}
	return rows
}
func (f *classFixture) fail(w http.ResponseWriter, when string) bool {
	if f.failure != when {
		return false
	}
	f.failure = ""
	wbsJSON(w, 503, map[string]string{"message": "unavailable " + fakeProjectPAT})
	return true
}
func (f *classFixture) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	if r.Header.Get("Authorization") != "Bearer "+fakeProjectPAT {
		f.t.Error("wrong PAT")
		w.WriteHeader(401)
		return
	}
	if r.URL.Path == "/graphql" {
		f.graph(w, r)
		return
	}
	if r.Header.Get("X-GitHub-Api-Version") != "2026-03-10" {
		f.t.Error("wrong API version")
	}
	if strings.HasPrefix(r.URL.Path, "/repos/LeafAI/test/milestones") {
		f.rest(w, r, "milestone", "/repos/LeafAI/test/milestones", f.milestones)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/orgs/LeafAI/issue-types") {
		f.rest(w, r, "type", "/orgs/LeafAI/issue-types", f.types)
		return
	}
	f.t.Errorf("unexpected REST path %s", r.URL.Path)
	w.WriteHeader(404)
}
func (f *classFixture) graph(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query     string
		Variables map[string]any
	}
	if e := json.NewDecoder(r.Body).Decode(&req); e != nil {
		f.t.Error(e)
		w.WriteHeader(400)
		return
	}
	q, v := req.Query, req.Variables
	f.queries[q] = true
	send := func(d map[string]any) { wbsJSON(w, 200, map[string]any{"data": d}) }
	if strings.HasPrefix(q, "mutation") {
		f.writes++
		start := strings.Index(q, "){") + 2
		end := strings.Index(q[start:], "(") + start
		op := q[start:end]
		input := githubObject(v["input"])
		if f.fail(w, "before:"+op) {
			return
		}
		var result map[string]any
		switch op {
		case "createLabel":
			if input["repositoryId"] != "R_test" {
				f.t.Error("wrong repo ID")
			}
			f.next++
			id := fmt.Sprintf("L_%d", f.next)
			row := f.label(id, githubString(input["name"]), githubString(input["color"]), githubString(input["description"]))
			f.labels[id] = row
			result = map[string]any{"label": row}
		case "updateLabel":
			id := githubString(input["id"])
			row := f.labels[id]
			if row == nil {
				f.t.Error("unknown label ID")
				w.WriteHeader(404)
				return
			}
			for _, k := range []string{"name", "color", "description"} {
				if v, ok := input[k]; ok {
					row[k] = v
				}
			}
			result = map[string]any{"label": row}
		case "deleteLabel":
			delete(f.labels, githubString(input["id"]))
			result = map[string]any{"clientMutationId": nil}
		default:
			f.t.Errorf("unexpected mutation %s", op)
			w.WriteHeader(400)
			return
		}
		if f.fail(w, "after:"+op) {
			return
		}
		send(map[string]any{op: result})
		return
	}
	if strings.Contains(q, "repository(owner:") {
		if v["owner"] != "LeafAI" || v["name"] != "test" {
			f.t.Error("unexpected repo")
			w.WriteHeader(404)
			return
		}
		send(map[string]any{"repository": map[string]any{"id": "R_test", "nameWithOwner": "LeafAI/test"}})
		return
	}
	if strings.Contains(q, "labels(first:") {
		f.labelReads++
		if f.concurrent && f.labelReads == 2 {
			f.labels["L_1"]["description"] = "Concurrent edit"
		}
		if v["id"] != "R_test" {
			f.t.Error("wrong repo node")
		}
		rows := adminFixtureRows(f.labels)
		page := adminFixturePage(rows, 50, v["after"])
		if f.brokenPage {
			page["totalCount"] = len(rows) + 1
		}
		send(map[string]any{"node": map[string]any{"id": "R_test", "nameWithOwner": "LeafAI/test", "labels": page}})
		return
	}
	f.t.Errorf("unexpected GraphQL %s", q)
	w.WriteHeader(400)
}
func (f *classFixture) rest(w http.ResponseWriter, r *http.Request, kind, path string, rows map[int]map[string]any) {
	if r.Method == "GET" {
		all := classIntRows(rows)
		if kind == "milestone" {
			if r.URL.Query().Get("state") != "all" || r.URL.Query().Get("per_page") != "100" {
				f.t.Error("milestone scan must include closed items")
			}
			p, _ := strconv.Atoi(r.URL.Query().Get("page"))
			if p < 1 {
				f.t.Error("invalid REST page")
				w.WriteHeader(400)
				return
			}
			start := (p - 1) * 100
			end := min(len(all), start+100)
			if end < len(all) {
				w.Header().Set("Link", `<https://api.github.com/unused>; rel="next"`)
			}
			all = all[start:end]
		}
		wbsJSON(w, 200, all)
		return
	}
	f.writes++
	if f.fail(w, "before:"+kind+":"+r.Method) {
		return
	}
	var input map[string]any
	if r.Method != http.MethodDelete {
		if e := json.NewDecoder(r.Body).Decode(&input); e != nil {
			f.t.Error(e)
			w.WriteHeader(400)
			return
		}
	}
	var row map[string]any
	if r.Method == http.MethodPost {
		if r.URL.Path != path {
			f.t.Error("wrong POST path")
		}
		f.next++
		id := f.next
		if kind == "milestone" {
			row = map[string]any{"id": 1000 + id, "node_id": fmt.Sprintf("M_%d", id), "number": id, "state": "open", "open_issues": 0, "closed_issues": 0}
		} else {
			row = map[string]any{"id": id, "node_id": fmt.Sprintf("IT_%d", id), "description": nil, "color": nil}
		}
		rows[id] = row
	} else {
		n, e := strconv.Atoi(strings.TrimPrefix(r.URL.Path, path+"/"))
		if e != nil || rows[n] == nil {
			f.t.Error("wrong stable resource ID")
			w.WriteHeader(404)
			return
		}
		row = rows[n]
		if r.Method == http.MethodDelete {
			delete(rows, n)
			if !f.fail(w, "after:"+kind+":"+r.Method) {
				w.WriteHeader(204)
			}
			return
		}
		if kind == "type" && r.Method != http.MethodPut || kind == "milestone" && r.Method != http.MethodPatch {
			f.t.Error("wrong REST method")
		}
	}
	if kind == "type" && (input["name"] == nil || input["is_enabled"] == nil) {
		f.t.Error("issue type PUT/POST requires name and enabled")
	}
	for k, v := range input {
		row[k] = v
	}
	row["updated_at"] = "2026-11-30T01:00:00Z"
	if f.fail(w, "after:"+kind+":"+r.Method) {
		return
	}
	wbsJSON(w, 200, row)
}
func classPtr(s string) *string      { return &s }
func classRepo() GitHubRepositoryRef { return GitHubRepositoryRef{Repository: "LeafAI/test"} }
func TestGitHubClassificationLabels(t *testing.T) {
	c, f := classMock(t)
	ctx := context.Background()
	in := GitHubLabelManageInput{GitHubRepositoryRef: classRepo(), Action: "create", Name: classPtr("area/api #?"), Color: classPtr("00FF00"), Description: classPtr("API work")}
	out, e := githubLabelManage(ctx, c, in)
	if e != nil || !out.Confirmed || out.Resource == nil || out.Resource.Name != "area/api #?" || f.writes != 1 {
		t.Fatalf("create: %+v %v", out, e)
	}
	id := out.Resource.ID
	if _, e = githubLabelManage(ctx, c, in); e == nil || f.writes != 1 {
		t.Fatal("duplicate label")
	}
	in = GitHubLabelManageInput{GitHubRepositoryRef: classRepo(), Action: "edit", Label: id, Name: classPtr("area/backend")}
	f.failure = "after:updateLabel"
	out, e = githubLabelManage(ctx, c, in)
	if e != nil || !out.Reconciled || out.Resource.ID != id || out.Resource.Name != "area/backend" || f.writes != 2 {
		t.Fatalf("reconciled update: %+v %v", out, e)
	}
	out, e = githubLabelManage(ctx, c, in)
	if e != nil || out.Changed || f.writes != 2 {
		t.Fatal("repeat label edit", e)
	}
	in = GitHubLabelManageInput{GitHubRepositoryRef: classRepo(), Action: "delete", Label: id}
	if _, e = githubLabelManage(ctx, c, in); e == nil || f.writes != 2 {
		t.Fatal("confirmation bypass")
	}
	in.Confirm = true
	c.GitHubProjects.AllowDestructive = false
	if _, e = githubLabelManage(ctx, c, in); e == nil || f.writes != 2 {
		t.Fatal("destructive permission bypass")
	}
	c.GitHubProjects.AllowDestructive = true
	out, e = githubLabelManage(ctx, c, in)
	if e != nil || !out.Confirmed || f.writes != 3 {
		t.Fatal("delete label", e)
	}
	in = GitHubLabelManageInput{GitHubRepositoryRef: classRepo(), Action: "list"}
	c.GitHubProjects.AllowWrite = false
	out, e = githubLabelManage(ctx, c, in)
	if e != nil || out.Items == nil || len(*out.Items) != 1 {
		t.Fatal("read-only labels", e)
	}
	in.Repository = "LeafAI/private"
	before := f.requests
	if _, e = githubLabelManage(ctx, c, in); e == nil || f.requests != before {
		t.Fatal("unauthorized label API call")
	}
	for q := range f.queries {
		t.Logf("graphql: %q", q)
	}
}
func TestGitHubClassificationMilestones(t *testing.T) {
	c, f := classMock(t)
	ctx := context.Background()
	in := GitHubMilestoneManageInput{GitHubRepositoryRef: classRepo(), Action: "create", Title: classPtr("Release 2"), DueOn: classPtr("2027-02-01T09:00:00+09:00")}
	out, e := githubMilestoneManage(ctx, c, in)
	if e != nil || out.Resource == nil || *out.Resource.DueOn != "2027-02-01T00:00:00Z" || f.writes != 1 {
		t.Fatalf("create: %+v %v", out, e)
	}
	n := out.Resource.Number
	in = GitHubMilestoneManageInput{GitHubRepositoryRef: classRepo(), Action: "close", Number: n}
	out, e = githubMilestoneManage(ctx, c, in)
	if e != nil || out.Resource.State != "closed" || f.writes != 2 {
		t.Fatal("close", e)
	}
	out, e = githubMilestoneManage(ctx, c, in)
	if e != nil || out.Changed || f.writes != 2 {
		t.Fatal("repeat close", e)
	}
	in.Action = "reopen"
	f.failure = "after:milestone:PATCH"
	out, e = githubMilestoneManage(ctx, c, in)
	if e != nil || !out.Reconciled || out.Resource.State != "open" || f.writes != 3 {
		t.Fatal("reopen", e)
	}
	in.Action = "edit"
	in.Description = classPtr("Updated")
	out, e = githubMilestoneManage(ctx, c, in)
	if e != nil || *out.Resource.Description != "Updated" || f.writes != 4 {
		t.Fatal("edit", e)
	}
	in.DueOn = classPtr("")
	if _, e = githubMilestoneManage(ctx, c, in); e == nil || f.writes != 4 {
		t.Fatal("undocumented null due_on accepted")
	}
	in = GitHubMilestoneManageInput{GitHubRepositoryRef: classRepo(), Action: "delete", Number: n, Confirm: true}
	out, e = githubMilestoneManage(ctx, c, in)
	if e != nil || !out.Confirmed || f.writes != 5 {
		t.Fatal("delete", e)
	}
	for i := 2; i <= 105; i++ {
		f.milestones[i] = map[string]any{"id": 1000 + i, "node_id": fmt.Sprintf("M_%d", i), "number": i, "title": fmt.Sprintf("Milestone %d", i), "state": "closed"}
	}
	in = GitHubMilestoneManageInput{GitHubRepositoryRef: classRepo(), Action: "list", GitHubClassificationPage: GitHubClassificationPage{Page: 2, PerPage: 100}}
	out, e = githubMilestoneManage(ctx, c, in)
	if e != nil || out.TotalCount == nil || *out.TotalCount != 105 || len(*out.Items) != 5 || out.NextPage != nil {
		t.Fatalf("pagination: %+v %v", out, e)
	}
}
func TestGitHubClassificationIssueTypes(t *testing.T) {
	c, f := classMock(t)
	ctx := context.Background()
	enabled := true
	in := GitHubIssueTypeManageInput{Organization: "LeafAI", Action: "create", Name: classPtr("Epic"), Enabled: &enabled, Color: classPtr("purple")}
	out, e := githubIssueTypeManage(ctx, c, in)
	if e != nil || out.Resource == nil || *out.Resource.Color != "purple" || f.writes != 1 {
		t.Fatalf("create type: %+v %v", out, e)
	}
	in = GitHubIssueTypeManageInput{Organization: "LeafAI", Action: "edit", Type: "Task", Name: classPtr("Work")}
	out, e = githubIssueTypeManage(ctx, c, in)
	if e != nil || out.Resource == nil || *out.Resource.Description != "Original description" || *out.Resource.Color != "gray" || !*out.Resource.Enabled || f.writes != 2 {
		t.Fatalf("PUT preserve: %+v %v", out, e)
	}
	in = GitHubIssueTypeManageInput{Organization: "LeafAI", Action: "disable", Type: "Work"}
	if _, e = githubIssueTypeManage(ctx, c, in); e == nil || f.writes != 2 {
		t.Fatal("disable confirm bypass")
	}
	in.Confirm = true
	out, e = githubIssueTypeManage(ctx, c, in)
	if e != nil || *out.Resource.Enabled || f.writes != 3 {
		t.Fatal("disable", e)
	}
	in.Action = "enable"
	in.Confirm = false
	out, e = githubIssueTypeManage(ctx, c, in)
	if e != nil || !*out.Resource.Enabled || f.writes != 4 {
		t.Fatal("enable", e)
	}
	in.Action = "delete"
	in.Confirm = true
	out, e = githubIssueTypeManage(ctx, c, in)
	if e != nil || !out.Confirmed || f.writes != 5 {
		t.Fatal("delete", e)
	}
	listed, e := githubIssueTypes(ctx, c, GitHubIssueTypesInput{Organization: "LeafAI"})
	if e != nil || len(listed.Types) != 1 || listed.Types[0].Name != "Epic" {
		t.Fatal("existing listing compatibility", e)
	}
	in.Organization = "Other"
	before := f.requests
	if _, e = githubIssueTypeManage(ctx, c, in); e == nil || f.requests != before {
		t.Fatal("org allowlist bypass")
	}
}
func TestGitHubClassificationRecoveryAndConflict(t *testing.T) {
	c, f := classMock(t)
	ctx := context.Background()
	in := GitHubLabelManageInput{GitHubRepositoryRef: classRepo(), Action: "create", Name: classPtr("Pending"), Color: classPtr("111111")}
	f.failure = "before:createLabel"
	out, e := githubLabelManage(ctx, c, in)
	if e == nil || out.Confirmed || githubErrorDetails(e, "").Outcome != "uncertain" || f.writes != 1 || strings.Contains(e.Error(), fakeProjectPAT) {
		t.Fatalf("uncertain creation: %+v %v", out, e)
	}
	in.Color = classPtr("222222")
	if _, e = githubLabelManage(ctx, c, in); e == nil || f.writes != 1 {
		t.Fatal("pending journal bypass")
	}
	in.Name = classPtr("Recovered")
	f.failure = "after:createLabel"
	out, e = githubLabelManage(ctx, c, in)
	if e != nil || !out.Reconciled || f.writes != 2 {
		t.Fatal("creation reconciliation", e)
	}
	f.labelReads = 0
	f.concurrent = true
	in = GitHubLabelManageInput{GitHubRepositoryRef: classRepo(), Action: "edit", Label: "bug", Color: classPtr("dddddd")}
	if _, e = githubLabelManage(ctx, c, in); e == nil || githubErrorDetails(e, "").Code != "conflict" || f.writes != 2 {
		t.Fatal("concurrent edit not detected", e)
	}
	f.concurrent = false
	f.brokenPage = true
	if _, e = githubLabelManage(ctx, c, in); e == nil || f.writes != 2 {
		t.Fatal("incomplete inventory accepted")
	}
}
func TestGitHubClassificationMCP(t *testing.T) {
	_, f := classMock(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cfg := "auth_required: false\ntools:\n  enabled: [" + strings.Join(githubClassificationTools, ", ") + "]\ngithub_projects:\n  organizations: [LeafAI]\n  repositories: [LeafAI/test]\n  pat: " + fakeProjectPAT + "\n  allow_write: true\n"
	path := filepath.Join(t.TempDir(), "machine.yaml")
	if e := os.WriteFile(path, []byte(cfg), 0600); e != nil {
		t.Fatal(e)
	}
	c, e := loadConfig(path)
	if e != nil {
		t.Fatal(e)
	}
	srv := newMachineServer(c, path)
	st, ct := mcp.NewInMemoryTransports()
	go func() { _ = srv.Run(ctx, st) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "class-test", Version: "1"}, nil)
	session, e := client.Connect(ctx, ct, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer session.Close()
	list, e := session.ListTools(ctx, nil)
	if e != nil || len(list.Tools) != 3 {
		t.Fatalf("inventory: %+v %v", list, e)
	}
	res, e := session.CallTool(ctx, &mcp.CallToolParams{Name: "github_label_manage", Arguments: map[string]any{"repository": "LeafAI/test", "action": "list"}})
	if e != nil || res == nil || res.IsError {
		t.Fatalf("MCP call: %+v %v", res, e)
	}
	b, _ := json.Marshal(res.StructuredContent)
	var out ToolResponse[GitHubClassificationResult[GitHubLabelDefinition]]
	if e = json.Unmarshal(b, &out); e != nil || out.Error != "" || out.Result.Items == nil || len(*out.Result.Items) != 1 {
		t.Fatalf("MCP result: %s %v", b, e)
	}
	res, e = session.CallTool(ctx, &mcp.CallToolParams{Name: "github_label_manage", Arguments: map[string]any{"repository": "LeafAI/private", "action": "list"}})
	if e != nil || res == nil {
		t.Fatal("MCP error call", e)
	}
	b, _ = json.Marshal(res.StructuredContent)
	if !strings.Contains(string(b), "permission_denied") || strings.Contains(string(b), fakeProjectPAT) {
		t.Fatalf("unsafe structured error: %s", b)
	}
	if f.writes != 0 {
		t.Fatal("read-only calls wrote")
	}
}

func TestGitHubClassificationLabelPaginationAndAmbiguity(t *testing.T) {
	c, f := classMock(t)
	ctx := context.Background()
	for i := 2; i <= 55; i++ {
		id := fmt.Sprintf("L_%d", i)
		f.labels[id] = f.label(id, fmt.Sprintf("Label %d", i), "111111", "")
	}
	in := GitHubLabelManageInput{GitHubRepositoryRef: classRepo(), Action: "list", GitHubClassificationPage: GitHubClassificationPage{Page: 2, PerPage: 50}}
	out, e := githubLabelManage(ctx, c, in)
	if e != nil || out.TotalCount == nil || *out.TotalCount != 55 || out.Items == nil || len(*out.Items) != 5 || out.NextPage != nil || f.labelReads != 2 {
		t.Fatalf("cursor traversal: %+v %v", out, e)
	}
	f.labels["L_2"]["name"] = "BUG"
	in = GitHubLabelManageInput{GitHubRepositoryRef: classRepo(), Action: "edit", Label: "bug", Color: classPtr("ffffff")}
	if _, e = githubLabelManage(ctx, c, in); e == nil || f.writes != 0 {
		t.Fatal("ambiguous name accepted")
	}
	c.GitHubProjects.AllowWrite = false
	before := f.requests
	in.Label = "L_1"
	if _, e = githubLabelManage(ctx, c, in); e == nil || f.requests != before {
		t.Fatal("read-only PAT configuration bypass")
	}
}
