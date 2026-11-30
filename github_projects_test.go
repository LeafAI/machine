package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const fakeProjectPAT = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"

type projectRoundTripper func(*http.Request) (*http.Response, error)

func (f projectRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func projectResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}
func projectTestConfig(t *testing.T) Config {
	t.Helper()
	t.Setenv("MACHINE_GITHUB_PAT", "")
	return Config{GitHubProjects: GitHubProjectConfig{PAT: fakeProjectPAT, Organizations: []string{"LeafAI"}, AllowWrite: true}}
}
func projectMock(t *testing.T, f func(string, map[string]any) (int, string)) {
	t.Helper()
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = projectRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != githubProjectEndpoint || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+fakeProjectPAT {
			t.Errorf("unexpected GitHub request")
		}
		var req struct {
			Query     string
			Variables map[string]any
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		t.Logf("graphql: %q", req.Query)
		status, body := f(req.Query, req.Variables)
		return projectResponse(status, body), nil
	})
}
func TestGitHubProjectAuthorization(t *testing.T) {
	c := projectTestConfig(t)
	requests := 0
	projectMock(t, func(string, map[string]any) (int, string) { requests++; return 500, "" })
	ref := GitHubProjectRef{Organization: "Other", ProjectNumber: 1}
	if _, err := githubProjectGet(context.Background(), c, ref); err == nil {
		t.Fatal("organization bypass")
	}
	ref.Organization = "LeafAI"
	c.GitHubProjects.AllowWrite = false
	if _, err := githubProjectCreateDraft(context.Background(), c, GitHubProjectDraftInput{GitHubProjectRef: ref, Title: "draft"}); err == nil {
		t.Fatal("write bypass")
	}
	c.GitHubProjects.PAT = ""
	if _, err := githubProjectGet(context.Background(), c, ref); err == nil {
		t.Fatal("missing PAT accepted")
	}
	if requests != 0 {
		t.Fatal("unauthorized request reached GitHub")
	}
}
func TestGitHubProjectOperations(t *testing.T) {
	c := projectTestConfig(t)
	ctx := context.Background()
	ref := GitHubProjectRef{Organization: "leafai", ProjectNumber: 3}
	page := GitHubProjectPageInput{GitHubProjectRef: ref, GitHubProjectPage: GitHubProjectPage{Limit: 5, Cursor: "cursor"}}
	mutations := 0
	projectMock(t, func(q string, v map[string]any) (int, string) {
		switch {
		case strings.HasPrefix(q, "mutation"):
			mutations++
			in := githubObject(v["input"])
			if in["projectId"] != "PVT_1" {
				t.Errorf("wrong project: %v", in)
			}
			name := strings.SplitN(strings.SplitN(q, "){", 2)[1], "(", 2)[0]
			return 200, `{"data":{"` + name + `":{"clientMutationId":"ok","item":{"id":"PVTI_1"}}}}`
		case strings.Contains(q, "projectsV2("):
			if v["first"] != float64(5) || v["after"] != "cursor" {
				t.Errorf("bad pagination: %v", v)
			}
			return 200, `{"data":{"organization":{"projectsV2":{"nodes":[],"pageInfo":{"hasNextPage":false}}}}}`
		case strings.Contains(q, "projectV2(number:"):
			if v["org"] != "leafai" || v["number"] != float64(3) {
				t.Errorf("bad project query: %v", v)
			}
			return 200, `{"data":{"organization":{"projectV2":{"id":"PVT_1","fields":{"nodes":[]},"items":{"nodes":[]}}}}}`
		case strings.Contains(q, "node(id:"):
			if v["id"] == "foreign" {
				return 200, `{"data":{"node":{"id":"foreign","project":{"id":"PVT_other"}}}}`
			}
			return 200, `{"data":{"node":{"id":"PVTI_1","project":{"id":"PVT_1"}}}}`
		case strings.Contains(q, "resource(url:"):
			return 200, `{"data":{"resource":{"id":"I_1","__typename":"Issue"}}}`
		default:
			t.Errorf("unexpected query")
			return 500, ""
		}
	})
	check := func(_ GitHubProjectOutput, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(githubProjectList(ctx, c, GitHubProjectListInput{Organization: "leafai", GitHubProjectPage: page.GitHubProjectPage}))
	check(githubProjectGet(ctx, c, ref))
	check(githubProjectFields(ctx, c, page))
	check(githubProjectItems(ctx, c, page))
	check(githubProjectItemGet(ctx, c, GitHubProjectItemInput{GitHubProjectRef: ref, ItemID: "PVTI_1"}))
	check(githubProjectAddItem(ctx, c, GitHubProjectAddInput{GitHubProjectRef: ref, URL: "https://github.com/LeafAI/machine/issues/1"}))
	check(githubProjectCreateDraft(ctx, c, GitHubProjectDraftInput{GitHubProjectRef: ref, Title: "draft"}))
	option := "done"
	update := GitHubProjectFieldUpdateInput{GitHubProjectRef: ref, ItemID: "PVTI_1", FieldID: "field", SingleSelectOptionID: &option}
	check(githubProjectUpdateField(ctx, c, update))
	update.SingleSelectOptionID = nil
	update.Clear = true
	check(githubProjectUpdateField(ctx, c, update))
	for _, action := range []string{"archive", "restore", "remove", "move"} {
		in := GitHubProjectManageItemInput{GitHubProjectRef: ref, ItemID: "PVTI_1", Action: action}
		if action == "move" {
			in.AfterID = "PVTI_2"
		}
		check(githubProjectManageItem(ctx, c, in))
	}
	closed := false
	check(githubProjectUpdate(ctx, c, GitHubProjectUpdateInput{GitHubProjectRef: ref, Closed: &closed}))
	if mutations != 9 {
		t.Fatalf("mutations=%d", mutations)
	}
	if _, err := githubProjectManageItem(ctx, c, GitHubProjectManageItemInput{GitHubProjectRef: ref, ItemID: "foreign", Action: "remove"}); err == nil {
		t.Fatal("foreign item accepted")
	}
	if mutations != 9 {
		t.Fatal("foreign item mutation reached GitHub")
	}
}
func TestGitHubProjectErrors(t *testing.T) {
	c := projectTestConfig(t)
	g := newGitHubProjectClient(c.GitHubProjects)
	ctx := context.Background()
	for _, tc := range []struct {
		status int
		body   string
	}{
		{401, fakeProjectPAT}, {200, `{"data":{"x":"partial"},"errors":[{"type":"FORBIDDEN","message":"` + fakeProjectPAT + `"}]}`}, {200, "invalid JSON"}, {302, ""}, {200, strings.Repeat("x", 4<<20+1)},
	} {
		g.http.Transport = projectRoundTripper(func(r *http.Request) (*http.Response, error) { return projectResponse(tc.status, tc.body), nil })
		d, err := g.call(ctx, "query{x}", nil)
		if err == nil || d != nil || strings.Contains(err.Error(), fakeProjectPAT) {
			t.Fatal("unsafe API error handling")
		}
	}
	zero := float64(0)
	empty := ""
	if v, err := (GitHubProjectFieldUpdateInput{Number: &zero}).value(); err != nil || v["number"] != zero {
		t.Fatal("zero rejected")
	}
	if _, err := (GitHubProjectFieldUpdateInput{Number: &zero, Text: &empty}).value(); err == nil {
		t.Fatal("multiple values accepted")
	}
	if _, err := g.contentID(ctx, GitHubProjectAddInput{URL: "https://evil.example/LeafAI/machine/issues/1"}); err == nil {
		t.Fatal("external URL accepted")
	}
}
func TestGitHubProjectMCPRegistration(t *testing.T) {
	t.Setenv("MACHINE_GITHUB_PAT", "")
	path := filepath.Join(t.TempDir(), "machine.yaml")
	cfg := "api_key: " + strings.Repeat("x", 32) + "\ntools:\n  enabled: [" + strings.Join(githubProjectTools, ", ") + "]\ngithub_projects:\n  organizations: [LeafAI]\n  pat: " + fakeProjectPAT + "\n"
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
	if err != nil || len(list.Tools) != len(githubProjectTools) {
		t.Fatalf("tools: %v %v", list, err)
	}
	for _, tool := range list.Tools {
		b, _ := json.Marshal(tool.InputSchema)
		if strings.Contains(string(b), `"pat"`) || strings.Contains(string(b), fakeProjectPAT) {
			t.Fatal("credential exposed in schema")
		}
	}
	// MCP authentication is optional; GitHub authentication is independent.
	projectMock(t, func(q string, v map[string]any) (int, string) {
		return 200, `{"data":{"organization":{"projectV2":{"id":"PVT_1"}}}}`
	})
	unauth := strings.Replace(cfg, "api_key: "+strings.Repeat("x", 32)+"\n", "auth_required: false\n", 1)
	if err = os.WriteFile(path, []byte(unauth), 0600); err != nil {
		t.Fatal(err)
	}
	reloaded, err := loadConfig(path)
	if err != nil || reloaded.AuthRequired {
		t.Fatalf("project tools must support disabled MCP authentication: %v", err)
	}
	// Exercise the actual registered tool after reloading auth_required=false.
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "github_project_get", Arguments: map[string]any{"organization": "LeafAI", "project_number": 1}})
	if err != nil || res == nil || res.IsError {
		t.Fatalf("project tool call failed: %v", err)
	}
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out ToolResponse[GitHubProjectOutput]
	if err := json.Unmarshal(b, &out); err != nil || out.Error != "" || out.Result.Data["id"] != "PVT_1" {
		t.Fatalf("project tool result: %s, %v", b, err)
	}
	// PAT is still mandatory, regardless of MCP authentication.
	withoutPAT := strings.Replace(unauth, "  pat: "+fakeProjectPAT+"\n", "", 1)
	if err = os.WriteFile(path, []byte(withoutPAT), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = loadConfig(path); err == nil {
		t.Fatal("missing GitHub PAT accepted with MCP authentication disabled")
	}
}
