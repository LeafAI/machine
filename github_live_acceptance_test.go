package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const acceptancePrefix = "machine-acceptance-"
const acceptanceDescription = "Disposable machine live acceptance fixture"
const acceptanceField = "Acceptance evidence"

type acceptanceTarget struct {
	Ref   GitHubProjectRef
	Repo  string
	Title string
}

// Both a dedicated resource naming convention and exact confirmation are
// mandatory. The ordinary test suite does not consult a configured Runner PAT.
func parseAcceptanceTarget(target, confirmation string) (acceptanceTarget, error) {
	var out acceptanceTarget
	if target == "" || target != confirmation {
		return out, fmt.Errorf("exact acceptance target confirmation required")
	}
	repo, number, ok := strings.Cut(target, "#")
	if !ok {
		return out, fmt.Errorf("expected organization/repository#project-number")
	}
	org, name, e := githubRepoParts(repo)
	if e != nil || !strings.HasPrefix(name, acceptancePrefix) || len(name) == len(acceptancePrefix) {
		return out, fmt.Errorf("dedicated machine-acceptance-* repository required")
	}
	n, e := strconv.Atoi(number)
	if e != nil || n < 1 || n > 2147483647 || strconv.Itoa(n) != number {
		return out, fmt.Errorf("invalid acceptance project number")
	}
	return acceptanceTarget{Ref: GitHubProjectRef{Organization: org, ProjectNumber: n}, Repo: repo, Title: "Machine acceptance: " + name}, nil
}

func acceptanceConfig(target acceptanceTarget, pat string) Config {
	return Config{GitHubProjects: GitHubProjectConfig{
		PAT: pat, Organizations: []string{target.Ref.Organization}, Repositories: []string{target.Repo}, AllowWrite: true,
		Workflows: []GitHubWorkflowConfig{{
			Organization: target.Ref.Organization, ProjectNumber: target.Ref.ProjectNumber, StatusField: "Status",
			Statuses:        []GitHubWorkflowStatus{{Option: "Todo", Category: "ready"}, {Option: "In Progress", Category: "in_progress"}, {Option: "Done", Category: "done"}},
			AcceptanceField: acceptanceField,
			Transitions:     []GitHubWorkflowRule{{From: "Todo", To: "In Progress"}, {From: "In Progress", To: "Done", RequireAcceptance: true}},
		}},
	}}
}
func acceptancePreflight(ctx context.Context, g githubProjectClient, target acceptanceTarget) (string, error) {
	if e := g.config.authorizeRepository(target.Repo, true); e != nil {
		return "", e
	}
	var repo struct {
		FullName    string  `json:"full_name"`
		Private     *bool   `json:"private"`
		Archived    *bool   `json:"archived"`
		HasIssues   *bool   `json:"has_issues"`
		Description *string `json:"description"`
	}
	if _, e := g.rest(ctx, http.MethodGet, "/repos/"+target.Repo, nil, nil, &repo); e != nil {
		return "", e
	}
	if !strings.EqualFold(repo.FullName, target.Repo) || repo.Private == nil || !*repo.Private || repo.Archived == nil || *repo.Archived || repo.HasIssues == nil || !*repo.HasIssues || repo.Description == nil || *repo.Description != acceptanceDescription {
		return "", fmt.Errorf("repository must be private, active, issues-enabled and explicitly marked disposable")
	}
	p, e := g.project(ctx, target.Ref, false)
	if e != nil {
		return "", e
	}
	public, pok := p["public"].(bool)
	closed, cok := p["closed"].(bool)
	number, nok := p["number"].(float64)
	if !pok || public || !cok || closed || !nok || number != float64(target.Ref.ProjectNumber) || githubString(p["title"]) != target.Title {
		return "", fmt.Errorf("project must be private, open and exactly match the dedicated acceptance title")
	}
	pid := githubString(p["id"])
	_, total, complete, e := g.workflowItems(ctx, GitHubWorkflowScope{GitHubProjectRef: target.Ref, MaxItems: 1}, pid)
	if e != nil {
		return "", e
	}
	if !complete || total != 0 {
		return "", fmt.Errorf("acceptance project must be empty")
	}
	var issues []githubIssueWire
	next, e := g.rest(ctx, http.MethodGet, "/repos/"+target.Repo+"/issues", url.Values{"state": {"all"}, "per_page": {"1"}}, nil, &issues)
	if e != nil {
		return "", e
	}
	if issues == nil || len(issues) != 0 || next {
		return "", fmt.Errorf("acceptance repository must contain no issues or pull requests")
	}
	fields, e := g.syncFields(ctx, target.Ref, pid)
	if e != nil {
		return "", e
	}
	status, e := workflowField(fields, "Status", "SINGLE_SELECT")
	if e != nil || status == nil {
		return "", fmt.Errorf("default Status field required")
	}
	for _, name := range []string{"Todo", "In Progress", "Done"} {
		if _, e := workflowOption(*status, name); e != nil {
			return "", fmt.Errorf("required default status option missing: %s", name)
		}
	}
	for _, field := range fields {
		if strings.EqualFold(field.Name, acceptanceField) {
			return "", fmt.Errorf("acceptance field already exists; use fresh fixtures")
		}
	}
	return pid, nil
}

func TestGitHubLiveAcceptanceTargetGuard(t *testing.T) {
	for _, target := range []string{"LeafAI/apexes#1", "LeafAI/machine#1", "LeafAI/machine-acceptance-#1", "LeafAI/machine-acceptance-test#0", "LeafAI/machine-acceptance-test#01", "LeafAI/machine-acceptance-test#1#2", "LeafAI/machine-acceptance-test/evil#1"} {
		if _, e := parseAcceptanceTarget(target, target); e == nil {
			t.Errorf("unsafe target accepted: %s", target)
		}
	}
	const good = "LeafAI/machine-acceptance-example#12"
	if _, e := parseAcceptanceTarget(good, "different"); e == nil {
		t.Fatal("mismatched confirmation accepted")
	}
	target, e := parseAcceptanceTarget(good, good)
	if e != nil || target.Ref.ProjectNumber != 12 || target.Title != "Machine acceptance: machine-acceptance-example" {
		t.Fatal("valid dedicated target rejected", e)
	}
}

// Deliberately never enabled in routine CI. The test leaves its fixtures
// for inspection and requires a fresh private repo/project for each run.
func TestGitHubLiveAcceptance(t *testing.T) {
	if os.Getenv("MACHINE_LIVE_ACCEPTANCE") != "1" {
		t.Skip("live acceptance explicitly disabled")
	}
	target, e := parseAcceptanceTarget(os.Getenv("MACHINE_ACCEPTANCE_TARGET"), os.Getenv("MACHINE_ACCEPTANCE_CONFIRM"))
	if e != nil {
		t.Fatal(e)
	}
	pat := os.Getenv("MACHINE_ACCEPTANCE_PAT")
	if len(pat) < 20 || len(pat) > 1024 || !githubPATPattern.MatchString(pat) {
		t.Fatal("separate MACHINE_ACCEPTANCE_PAT required")
	}
	// Avoid credential fallback even if the user has a normal Runner PAT.
	t.Setenv("MACHINE_GITHUB_PAT", pat)
	c := acceptanceConfig(target, pat)
	if e = c.GitHubProjects.validate(); e != nil {
		t.Fatal(e)
	}
	g := newGitHubProjectClient(c.GitHubProjects)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	pid, e := acceptancePreflight(ctx, g, target)
	if e != nil {
		t.Fatal("preflight:", e)
	}
	t.Log("verified dedicated empty private repository and project; beginning fixture writes")
	field, e := githubProjectCreateField(ctx, c, GitHubAdminCreateFieldInput{GitHubProjectRef: target.Ref, Name: acceptanceField, DataType: "TEXT"})
	if e != nil || !field.Confirmed || field.Field == nil {
		t.Fatalf("create acceptance field: %v", e)
	}
	// Test-only fixture operations stand in for the external issue CRUD plugin.
	// No standalone issue CRUD MCP tool is introduced.
	var sentinel syncIssueWire
	if _, e = g.rest(ctx, http.MethodPost, "/repos/"+target.Repo+"/issues", nil, map[string]any{"title": "Unmanaged acceptance sentinel", "body": "Preserve this unrelated issue."}, &sentinel); e != nil {
		t.Fatal("create sentinel:", e)
	}
	original, e := g.decodeSyncIssue(sentinel, target.Repo)
	if e != nil {
		t.Fatal(e)
	}
	in := GitHubSyncInput{Organization: target.Ref.Organization, ProjectNumber: target.Ref.ProjectNumber, Repository: target.Repo, Items: []GitHubSyncTask{{
		ExternalID: "acceptance.feature", Title: "Acceptance feature", Status: syncPtr("In Progress"),
		Children: []GitHubSyncTask{
			{ExternalID: "acceptance.a", Title: "First task", Status: syncPtr("Todo")},
			{ExternalID: "acceptance.b", Title: "Dependent task", Status: syncPtr("Todo"), BlockedBy: []string{"acceptance.a"}},
		},
	}}}
	in.DryRun = true
	out, e := githubProjectSync(ctx, c, in)
	if e != nil || out.WouldCreate != 3 || out.Created != 0 {
		t.Fatalf("sync preview: %+v %v", out, e)
	}
	_, total, complete, e := g.workflowItems(ctx, GitHubWorkflowScope{GitHubProjectRef: target.Ref, MaxItems: 10}, pid)
	if e != nil || !complete || total != 0 {
		t.Fatal("dry run changed project membership", e)
	}
	in.DryRun = false
	out, e = githubProjectSync(ctx, c, in)
	if e != nil || out.Created != 3 || out.Failed != 0 {
		t.Fatalf("sync: %+v %v", out, e)
	}
	ids := map[string]GitHubSyncItemResult{}
	for _, item := range out.Items {
		if item.IssueNumber < 1 || !githubID(item.ProjectItemID) {
			t.Fatal("missing synchronized identity")
		}
		ids[item.ExternalID] = item
	}
	parent, a, b := ids["acceptance.feature"], ids["acceptance.a"], ids["acceptance.b"]
	ref := func(i GitHubSyncItemResult) GitHubIssueRef {
		return GitHubIssueRef{GitHubRepositoryRef: GitHubRepositoryRef{Repository: target.Repo}, Number: i.IssueNumber}
	}
	again, e := githubProjectSync(ctx, c, in)
	if e != nil || again.Unchanged != 3 || again.Created != 0 || again.Updated != 0 {
		t.Fatalf("repeat sync: %+v %v", again, e)
	}
	children, e := g.allRelated(ctx, ref(parent), "/sub_issues")
	if e != nil || len(children) != 2 {
		t.Fatal("hierarchy not retained", e)
	}
	blockers, e := g.allRelated(ctx, ref(b), "/dependencies/blocked_by")
	if e != nil || len(blockers) != 1 || blockers[0].Number != a.IssueNumber {
		t.Fatal("dependency not retained", e)
	}
	scope := GitHubWorkflowScope{GitHubProjectRef: target.Ref, Repository: target.Repo, MaxItems: 20}
	assertNext := func(number int) {
		t.Helper()
		r, e := githubProjectNextTasks(ctx, c, GitHubWorkflowNextInput{GitHubWorkflowScope: scope, Assignee: "*"})
		if e != nil || !r.Complete || len(r.Tasks) != 1 || r.Tasks[0].Issue.Number != number {
			t.Fatalf("eligible task: %+v %v", r, e)
		}
	}
	transition := func(i GitHubSyncItemResult, from, to string) (GitHubWorkflowTransitionOutput, error) {
		return githubProjectTransition(ctx, c, GitHubWorkflowTransitionInput{GitHubProjectRef: target.Ref, Issue: ref(i), ExpectedStatus: from, TargetStatus: to})
	}
	assertNext(a.IssueNumber)
	if _, e = transition(b, "Todo", "In Progress"); e == nil || githubErrorDetails(e, "").Code != "dependency_blocked" {
		t.Fatal("blocked task transitioned", e)
	}
	finish := func(i GitHubSyncItemResult) {
		t.Helper()
		if _, e := githubProjectUpdateField(ctx, c, GitHubProjectFieldUpdateInput{GitHubProjectRef: target.Ref, ItemID: i.ProjectItemID, FieldID: field.Field.ID, Text: syncPtr("Verified disposable acceptance fixture")}); e != nil {
			t.Fatal("record acceptance:", e)
		}
		path, e := ref(i).path(g.config, true)
		if e != nil {
			t.Fatal(e)
		}
		var issue githubIssueWire
		if _, e = g.rest(ctx, http.MethodPatch, path, nil, map[string]any{"state": "closed", "state_reason": "completed"}, &issue); e != nil {
			t.Fatal("complete fixture issue:", e)
		}
		actual, e := g.issueIdentity(issue)
		if e != nil || actual.ref().key() != ref(i).key() || !actual.completed() {
			t.Fatal("fixture issue completion not confirmed", e)
		}
	}
	if r, e := transition(a, "Todo", "In Progress"); e != nil || !r.Confirmed {
		t.Fatal("start first task", e)
	}
	finish(a)
	preview, e := githubProjectReconcile(ctx, c, GitHubWorkflowReconcileInput{GitHubWorkflowScope: scope})
	if e != nil || preview.WouldChange != 1 || !preview.DryRun {
		t.Fatalf("reconcile preview: %+v %v", preview, e)
	}
	apply := GitHubWorkflowReconcileInput{GitHubWorkflowScope: scope, Apply: true}
	r, e := githubProjectReconcile(ctx, c, apply)
	if e != nil || r.Changed != 1 {
		t.Fatalf("reconcile first: %+v %v", r, e)
	}
	assertNext(b.IssueNumber)
	if r, e := transition(b, "Todo", "In Progress"); e != nil || !r.Confirmed {
		t.Fatal("start dependent task", e)
	}
	finish(b)
	finish(parent)
	if _, e = transition(parent, "In Progress", "Done"); e == nil || githubErrorDetails(e, "").Code != "children_incomplete" {
		t.Fatal("premature parent completion accepted", e)
	}
	r, e = githubProjectReconcile(ctx, c, apply)
	if e != nil || r.Changed != 2 || len(r.Items) != 2 || r.Items[0].Issue.Number != b.IssueNumber || r.Items[1].Issue.Number != parent.IssueNumber {
		t.Fatalf("child-first reconcile: %+v %v", r, e)
	}
	summary, e := githubProjectWorkflowSummary(ctx, c, scope)
	if e != nil || !summary.Complete || summary.TotalTasks != 2 || summary.CompletedTasks != 2 || summary.InconsistentItems != 0 || len(summary.ByParent) != 1 || !summary.ByParent[0].Qualified.Complete || summary.ByParent[0].Qualified.CompletedLeaves != 2 {
		t.Fatalf("final progress: %+v %v", summary, e)
	}
	r, e = githubProjectReconcile(ctx, c, apply)
	if e != nil || r.Candidates != 0 || r.Changed != 0 {
		t.Fatal("repeat reconciliation was not a no-op", e)
	}
	in.Items[0].Status = nil
	for n := range in.Items[0].Children {
		in.Items[0].Children[n].Status = nil
	}
	again, e = githubProjectSync(ctx, c, in)
	if e != nil || again.Unchanged != 3 || again.Created != 0 || again.Updated != 0 {
		t.Fatalf("final repeated sync: %+v %v", again, e)
	}
	path, e := original.Identity.ref().path(g.config, false)
	if e != nil {
		t.Fatal(e)
	}
	var live syncIssueWire
	if _, e = g.rest(ctx, http.MethodGet, path, nil, nil, &live); e != nil {
		t.Fatal(e)
	}
	actual, e := g.decodeSyncIssue(live, target.Repo)
	if e != nil || actual.Identity.State != "open" || actual.Identity.ID != original.Identity.ID || actual.Body != original.Body || actual.Identity.Title != original.Identity.Title || actual.UpdatedAt != original.UpdatedAt {
		t.Fatal("unrelated issue changed", e)
	}
	member, e := g.syncMembership(ctx, actual.Identity, pid)
	if e != nil || member != nil {
		t.Fatal("unrelated issue was attached", e)
	}
	t.Logf("live acceptance passed; retained fixture issues #%d, #%d, #%d and sentinel #%d", parent.IssueNumber, a.IssueNumber, b.IssueNumber, actual.Identity.Number)
}

func TestGitHubLiveAcceptancePreflight(t *testing.T) {
	t.Setenv("MACHINE_GITHUB_PAT", "")
	const name = "LeafAI/machine-acceptance-example#12"
	target, e := parseAcceptanceTarget(name, name)
	if e != nil {
		t.Fatal(e)
	}
	for _, scenario := range []string{"valid", "public repo", "unmarked repo", "wrong repo", "archived repo", "public project", "wrong project", "wrong number", "closed project", "nonempty project", "nonempty repo", "missing status", "existing acceptance field"} {
		t.Run(scenario, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+fakeProjectPAT {
					t.Error("unexpected credential")
					w.WriteHeader(401)
					return
				}
				switch r.URL.Path {
				case "/repos/" + target.Repo:
					if r.Method != "GET" {
						t.Error("preflight mutation")
						w.WriteHeader(405)
						return
					}
					row := map[string]any{"full_name": target.Repo, "private": scenario != "public repo", "archived": scenario == "archived repo", "has_issues": true, "description": acceptanceDescription}
					if scenario == "unmarked repo" {
						row["description"] = "ordinary repo"
					}
					if scenario == "wrong repo" {
						row["full_name"] = "LeafAI/apexes"
					}
					wbsJSON(w, 200, row)
				case "/repos/" + target.Repo + "/issues":
					if r.Method != "GET" {
						t.Error("preflight mutation")
						w.WriteHeader(405)
						return
					}
					rows := []any{}
					if scenario == "nonempty repo" {
						rows = append(rows, map[string]any{"id": 1})
					}
					wbsJSON(w, 200, rows)
				case "/graphql":
					var req struct {
						Query     string
						Variables map[string]any
					}
					if e := json.NewDecoder(r.Body).Decode(&req); e != nil {
						t.Error(e)
						w.WriteHeader(400)
						return
					}
					if !strings.HasPrefix(req.Query, "query") {
						t.Error("preflight GraphQL mutation")
						w.WriteHeader(405)
						return
					}
					if req.Variables["org"] != target.Ref.Organization || req.Variables["number"] != float64(target.Ref.ProjectNumber) {
						t.Error("wrong project requested")
					}
					p := map[string]any{"id": "PVT_test", "number": 12, "title": target.Title, "public": scenario == "public project", "closed": scenario == "closed project"}
					if scenario == "wrong project" {
						p["title"] = "Production"
					}
					if scenario == "wrong number" {
						p["number"] = 13
					}
					if strings.Contains(req.Query, "items(first:") {
						nodes := []any{}
						if scenario == "nonempty project" {
							nodes = append(nodes, map[string]any{"id": "PVTI_fixture", "type": "ISSUE", "isArchived": false, "content": map[string]any{"__typename": "Issue", "id": "I_fixture", "number": 1, "repository": map[string]any{"nameWithOwner": target.Repo}}})
						}
						p["items"] = adminFixturePage(nodes, 1, nil)
					}
					if strings.Contains(req.Query, "fields(first:") {
						opts := []syncOption{{ID: "opt_todo", Name: "Todo"}, {ID: "opt_progress", Name: "In Progress"}, {ID: "opt_done", Name: "Done"}}
						if scenario == "missing status" {
							opts = opts[:2]
						}
						fields := []any{map[string]any{"id": "F_status", "name": "Status", "dataType": "SINGLE_SELECT", "options": opts}}
						if scenario == "existing acceptance field" {
							fields = append(fields, map[string]any{"id": "F_evidence", "name": acceptanceField, "dataType": "TEXT"})
						}
						p["fields"] = adminFixturePage(fields, 50, nil)
					}
					wbsJSON(w, 200, map[string]any{"data": map[string]any{"organization": map[string]any{"projectV2": p}}})
				default:
					t.Errorf("unexpected path: %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer srv.Close()
			u, e := url.Parse(srv.URL)
			if e != nil {
				t.Fatal(e)
			}
			g := newGitHubProjectClient(acceptanceConfig(target, fakeProjectPAT).GitHubProjects)
			g.http.Transport = wbsTestTransport{mu: &sync.Mutex{}, target: u, transport: srv.Client().Transport}
			pid, e := acceptancePreflight(context.Background(), g, target)
			if scenario == "valid" {
				if e != nil || pid != "PVT_test" {
					t.Fatal("valid fixture rejected", e)
				}
			} else if e == nil {
				t.Fatal("unsafe fixture accepted")
			}
		})
	}
}
