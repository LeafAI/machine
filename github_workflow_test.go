package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gopkg.in/yaml.v3"
)

func workflowTestConfig(t *testing.T) (Config, *syncFixture) {
	t.Helper()
	c, s, _ := syncFixtureConfig(t)
	s.workflow = true
	c.GitHubProjects.Workflows = []GitHubWorkflowConfig{{
		Organization: "LeafAI", ProjectNumber: 1, StatusField: "Status", Statuses: []GitHubWorkflowStatus{
			{Option: "Backlog", Category: "backlog"}, {Option: "Ready", Category: "ready"}, {Option: "Doing", Category: "in_progress"}, {Option: "Blocked", Category: "blocked"}, {Option: "Review", Category: "in_review"}, {Option: "Done", Category: "done"},
		}, PriorityField: "Priority", PriorityOrder: []string{"P0", "P1"}, IterationField: "Sprint", ExternalBlockerField: "External blocker", AcceptanceField: "Acceptance", NotesField: "Notes",
		Transitions: []GitHubWorkflowRule{{From: "Backlog", To: "Ready"}, {From: "Ready", To: "Doing"}, {From: "Doing", To: "Blocked"}, {From: "Blocked", To: "Ready"}, {From: "Doing", To: "Review"}, {From: "Review", To: "Done", RequireAcceptance: true, RequireMergedPR: true}},
	}}
	return c, s
}
func workflowFixtureTask(s *syncFixture, title, status, priority string) *syncFixtureIssue {
	i := s.add(title, "")
	i.ItemID = fmt.Sprintf("PVTI_%d", i.Number)
	i.Fields["F_status"] = map[string]any{"singleSelectOptionId": status}
	if priority != "" {
		i.Fields["F_priority"] = map[string]any{"singleSelectOptionId": priority}
	}
	return i
}
func workflowPR(n int, state string) map[string]any {
	return map[string]any{"id": fmt.Sprintf("PR_%d", n), "number": n, "state": state, "merged": state == "MERGED", "reviewDecision": "APPROVED", "repository": map[string]any{"nameWithOwner": "LeafAI/test"}}
}
func workflowComplete(i *syncFixtureIssue) {
	i.State = "closed"
	i.StateReason = "completed"
	i.Fields["F_status"] = map[string]any{"singleSelectOptionId": "opt_done"}
	i.Fields["F_accept"] = map[string]any{"text": "Verified test evidence"}
	i.PRs = []map[string]any{workflowPR(i.Number+100, "MERGED")}
}
func workflowScope() GitHubWorkflowScope {
	return GitHubWorkflowScope{GitHubProjectRef: GitHubProjectRef{Organization: "LeafAI", ProjectNumber: 1}, Repository: "LeafAI/test"}
}
func workflowFind(tasks []GitHubWorkflowTask, n int) *GitHubWorkflowTask {
	for _, v := range tasks {
		if v.Issue.Number == n {
			return &v
		}
	}
	return nil
}
func TestGitHubWorkflowSummaryAndNext(t *testing.T) {
	c, s := workflowTestConfig(t)
	ctx := context.Background()
	parent := workflowFixtureTask(s, "Epic", "opt_progress", "p0")
	done := workflowFixtureTask(s, "Complete", "opt_done", "p0")
	done.Parent = parent.Number
	workflowComplete(done)
	p1 := workflowFixtureTask(s, "P1 ready", "opt_ready", "p1")
	p1.Parent = parent.Number
	p0 := workflowFixtureTask(s, "P0 ready", "opt_ready", "p0")
	p0.Parent = parent.Number
	p0.Fields["F_iteration"] = map[string]any{"iterationId": "it1"}
	p0.Milestone = &GitHubWorkflowMilestone{Number: 1, Title: "Release"}
	assigned := workflowFixtureTask(s, "Assigned", "opt_ready", "p0")
	assigned.Assignees = []string{"alice"}
	blocked := workflowFixtureTask(s, "Blocked", "opt_ready", "p0")
	blocked.Blockers = []int{p1.Number}
	external := workflowFixtureTask(s, "External", "opt_ready", "p0")
	external.Fields["F_block"] = map[string]any{"text": "external dependency"}
	linked := workflowFixtureTask(s, "Active PR", "opt_ready", "p0")
	linked.PRs = []map[string]any{workflowPR(90, "OPEN")}
	blockedParent := workflowFixtureTask(s, "Blocked parent", "opt_blocked", "p0")
	child := workflowFixtureTask(s, "Child of blocked parent", "opt_ready", "p0")
	child.Parent = blockedParent.Number
	// A closed direct blocker whose own prerequisite is open must not clear readiness.
	done.Blockers = []int{p1.Number}
	transitive := workflowFixtureTask(s, "Transitive blocker", "opt_ready", "p0")
	transitive.Blockers = []int{done.Number}
	out, e := githubProjectWorkflowSummary(ctx, c, workflowScope())
	if e != nil || !out.Complete || out.TotalTasks != 9 || out.CompletedTasks != 0 || out.ReadyTasks != 3 || out.BlockedTasks != 5 || len(out.ByParent) != 2 || s.mutations != 0 {
		t.Fatalf("summary: %+v %v", out, e)
	}
	if v := workflowFind(out.Tasks, transitive.Number); v == nil || v.Eligible || len(v.BlockedBy) != 1 || v.BlockedBy[0].Number != p1.Number {
		t.Fatal("transitive dependency not qualified")
	}
	if v := workflowFind(out.Tasks, child.Number); v == nil || v.Eligible || !workflowHasReason(*v, "ancestor_blocked") {
		t.Fatal("blocked ancestor not qualified")
	}
	// Parent's native completion and workflow completion are distinct.
	if out.ByParent[0].Progress.LeafTasks != 3 || out.ByParent[0].Progress.CompletedLeaves != 1 {
		t.Fatal("parent rollup double counted or missed leaf")
	}
	in := GitHubWorkflowNextInput{GitHubWorkflowScope: workflowScope()}
	next, e := githubProjectNextTasks(ctx, c, in)
	if e != nil || !next.Complete || len(next.Tasks) != 2 || next.Tasks[0].Issue.Number != p0.Number || next.Tasks[1].Issue.Number != p1.Number {
		t.Fatalf("next: %+v %v", next, e)
	}
	in.Assignee = "alice"
	next, e = githubProjectNextTasks(ctx, c, in)
	if e != nil || len(next.Tasks) != 1 || next.Tasks[0].Issue.Number != assigned.Number {
		t.Fatal("assignee filter", e)
	}
	in.Assignee = "*"
	in.Milestone = "Release"
	in.Iteration = "Sprint 1"
	next, e = githubProjectNextTasks(ctx, c, in)
	if e != nil || len(next.Tasks) != 1 || next.Tasks[0].Issue.Number != p0.Number {
		t.Fatal("milestone/iteration filter", e)
	}
	// Once the prerequisite and its own evidence are complete, its dependent can become ready.
	done.Blockers = nil
	out, e = githubProjectWorkflowSummary(ctx, c, workflowScope())
	if e != nil || out.CompletedTasks != 1 || out.CompletionPercent == nil || *out.CompletionPercent != 100.0/9 {
		t.Fatalf("qualified progress: %+v %v", out, e)
	}
	for q := range s.graphql {
		t.Logf("graphql: %q", q)
	}
}
func TestGitHubWorkflowIncompleteScanFailsClosed(t *testing.T) {
	c, s := workflowTestConfig(t)
	ctx := context.Background()
	workflowFixtureTask(s, "Ready", "opt_ready", "p0")
	workflowFixtureTask(s, "Other", "opt_ready", "p1")
	in := GitHubWorkflowNextInput{GitHubWorkflowScope: workflowScope()}
	in.MaxItems = 1
	next, e := githubProjectNextTasks(ctx, c, in)
	if e != nil || next.Complete || len(next.Tasks) != 0 || next.Error == nil {
		t.Fatalf("partial selection: %+v %v", next, e)
	}
	in.MaxItems = 100
	s.invalidPR = true
	next, e = githubProjectNextTasks(ctx, c, in)
	if e != nil || next.Complete || len(next.Tasks) != 0 || next.UnverifiedItems != 2 {
		t.Fatal("incomplete linked PR evidence allowed selection", e)
	}
	s.invalidPR = false
	s.foreignItem = true
	in.Repository = ""
	next, e = githubProjectNextTasks(ctx, c, in)
	if e != nil || next.Complete || len(next.Tasks) != 0 {
		t.Fatal("mixed unauthorized scope allowed global selection", e)
	}
	in.Repository = "LeafAI/test"
	next, e = githubProjectNextTasks(ctx, c, in)
	if e != nil || !next.Complete || len(next.Tasks) != 2 {
		t.Fatal("authorized explicit scope", e)
	}
	b, _ := json.Marshal(next)
	if strings.Contains(string(b), "LeafAI/private") || strings.Contains(string(b), "I_foreign") {
		t.Fatal("foreign identity leaked")
	}
}
func workflowTransition(i *syncFixtureIssue, from, to string) GitHubWorkflowTransitionInput {
	return GitHubWorkflowTransitionInput{GitHubProjectRef: workflowScope().GitHubProjectRef, Issue: wbsRef(i.Number), ExpectedStatus: from, TargetStatus: to}
}
func TestGitHubWorkflowTransitions(t *testing.T) {
	c, s := workflowTestConfig(t)
	ctx := context.Background()
	i := workflowFixtureTask(s, "Implement", "opt_ready", "p0")
	blocker := workflowFixtureTask(s, "Blocker", "opt_progress", "p0")
	i.Blockers = []int{blocker.Number}
	in := workflowTransition(i, "Ready", "Doing")
	if out, e := githubProjectTransition(ctx, c, in); e == nil || out.Allowed || s.mutations != 0 || githubErrorDetails(e, "").Code != "dependency_blocked" {
		t.Fatalf("dependency gate: %+v %v", out, e)
	}
	workflowComplete(blocker)
	in.DryRun = true
	out, e := githubProjectTransition(ctx, c, in)
	if e != nil || !out.Allowed || out.Confirmed || s.mutations != 0 {
		t.Fatalf("dry run: %+v %v", out, e)
	}
	in.DryRun = false
	out, e = githubProjectTransition(ctx, c, in)
	if e != nil || !out.Confirmed || !out.Changed || s.mutations != 1 {
		t.Fatalf("transition: %+v %v", out, e)
	}
	if _, e = githubProjectTransition(ctx, c, in); e == nil || githubErrorDetails(e, "").Code != "stale_status" || s.mutations != 1 {
		t.Fatal("stale expected status accepted")
	}
	in = workflowTransition(i, "Doing", "Done")
	if _, e = githubProjectTransition(ctx, c, in); e == nil || s.mutations != 1 {
		t.Fatal("unconfigured edge accepted")
	}
	in = workflowTransition(i, "Doing", "Review")
	if _, e = githubProjectTransition(ctx, c, in); e != nil {
		t.Fatal(e)
	}
	i.State = "closed"
	i.StateReason = "completed"
	in = workflowTransition(i, "Review", "Done")
	out, e = githubProjectTransition(ctx, c, in)
	if e == nil || out.Allowed || s.mutations != 2 || len(out.Reasons) < 2 {
		t.Fatalf("missing evidence: %+v %v", out, e)
	}
	i.Fields["F_accept"] = map[string]any{"text": "Verified"}
	i.PRs = []map[string]any{workflowPR(91, "MERGED"), workflowPR(92, "OPEN")}
	if _, e = githubProjectTransition(ctx, c, in); e == nil || s.mutations != 2 {
		t.Fatal("open PR accepted despite merged PR")
	}
	i.PRs = i.PRs[:1]
	in.CompletionNotes = "All criteria met"
	out, e = githubProjectTransition(ctx, c, in)
	if e != nil || !out.Confirmed || !out.NotesConfirmed || s.mutations != 4 || i.Fields["F_text"]["text"] != "All criteria met" {
		t.Fatalf("done: %+v %v", out, e)
	}
	in.ExpectedStatus = "Done"
	out, e = githubProjectTransition(ctx, c, in)
	if e != nil || !out.Confirmed || out.Changed || s.mutations != 4 {
		t.Fatalf("repeat: %+v %v", out, e)
	}
}
func TestGitHubWorkflowParentAndConcurrentTransition(t *testing.T) {
	c, s := workflowTestConfig(t)
	ctx := context.Background()
	parent := workflowFixtureTask(s, "Feature", "opt_review", "p0")
	parent.State = "closed"
	parent.StateReason = "completed"
	parent.Fields["F_accept"] = map[string]any{"text": "verified"}
	parent.PRs = []map[string]any{workflowPR(100, "MERGED")}
	child := workflowFixtureTask(s, "Child", "opt_progress", "p0")
	child.Parent = parent.Number
	in := workflowTransition(parent, "Review", "Done")
	out, e := githubProjectTransition(ctx, c, in)
	if e == nil || out.Allowed || s.mutations != 0 || githubErrorDetails(e, "").Code != "children_incomplete" {
		t.Fatalf("parent allowed: %+v %v", out, e)
	}
	workflowComplete(child)
	delete(child.Fields, "F_accept")
	if _, e = githubProjectTransition(ctx, c, in); e == nil || s.mutations != 0 {
		t.Fatal("closed child lacking acceptance accepted")
	}
	child.Fields["F_accept"] = map[string]any{"text": "verified"}
	out, e = githubProjectTransition(ctx, c, in)
	if e != nil || !out.Confirmed || s.mutations != 1 {
		t.Fatalf("parent completion: %+v %v", out, e)
	}
	other := workflowFixtureTask(s, "Concurrent", "opt_ready", "p0")
	s.fieldReads = 0
	s.changeField = other.Number
	in = workflowTransition(other, "Ready", "Doing")
	if _, e = githubProjectTransition(ctx, c, in); e == nil || githubErrorDetails(e, "").Code != "conflict" || s.mutations != 1 {
		t.Fatalf("concurrent status change: %v", e)
	}
}
func TestGitHubWorkflowPolicyAndMCP(t *testing.T) {
	c, s := workflowTestConfig(t)
	workflowFixtureTask(s, "Ready", "opt_ready", "p0")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if e := c.GitHubProjects.validate(); e != nil {
		t.Fatal(e)
	}
	bad := c.GitHubProjects
	bad.Workflows = append(append([]GitHubWorkflowConfig{}, bad.Workflows...), bad.Workflows[0])
	if e := bad.validate(); e == nil {
		t.Fatal("duplicate workflow accepted")
	}
	c.AuthRequired = false
	c.Tools.Enabled = githubWorkflowTools
	config := map[string]any{"auth_required": false, "tools": map[string]any{"enabled": githubWorkflowTools}, "github_projects": c.GitHubProjects}
	raw, e := yaml.Marshal(config)
	if e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(t.TempDir(), "machine.yaml")
	if e = os.WriteFile(path, raw, 0600); e != nil {
		t.Fatal(e)
	}
	c, e = loadConfig(path)
	if e != nil {
		t.Fatal(e)
	}
	srv := newMachineServer(c, path)
	st, ct := mcp.NewInMemoryTransports()
	go func() { _ = srv.Run(ctx, st) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "workflow-test", Version: "1"}, nil)
	session, e := client.Connect(ctx, ct, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer session.Close()
	list, e := session.ListTools(ctx, nil)
	if e != nil || len(list.Tools) != len(githubWorkflowTools) {
		t.Fatalf("tool registration: %+v %v", list, e)
	}
	result, e := session.CallTool(ctx, &mcp.CallToolParams{Name: "github_project_next_tasks", Arguments: map[string]any{"organization": "LeafAI", "project_number": 1, "repository": "LeafAI/test"}})
	if e != nil || result == nil || result.IsError {
		t.Fatalf("MCP result %v %v", result, e)
	}
	b, _ := json.Marshal(result.StructuredContent)
	var out ToolResponse[GitHubWorkflowNextOutput]
	if e = json.Unmarshal(b, &out); e != nil || out.Error != "" || len(out.Result.Tasks) != 1 {
		t.Fatalf("MCP result %s %v", b, e)
	}
	result, e = session.CallTool(ctx, &mcp.CallToolParams{Name: "github_project_reconcile", Arguments: map[string]any{"organization": "LeafAI", "project_number": 1, "repository": "LeafAI/test"}})
	if e != nil || result == nil || result.IsError {
		t.Fatalf("MCP reconcile: %v %v", result, e)
	}
	b, _ = json.Marshal(result.StructuredContent)
	var reconciled ToolResponse[GitHubWorkflowReconcileOutput]
	if e = json.Unmarshal(b, &reconciled); e != nil || reconciled.Error != "" || !reconciled.Result.DryRun || !reconciled.Result.Complete || reconciled.Result.Candidates != 0 {
		t.Fatalf("MCP reconcile: %s %v", b, e)
	}

}
