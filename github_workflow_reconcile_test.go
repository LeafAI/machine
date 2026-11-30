package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func workflowStrict(c *Config) {
	rules := c.GitHubProjects.Workflows[0].Transitions
	for n := range rules {
		if rules[n].To == "Done" {
			rules[n].RequireSuccessfulChecks = true
			rules[n].RequireApprovedReview = true
		}
	}
}
func workflowCheckedPR(n int, state, checks, review string) map[string]any {
	p := workflowPR(n, state)
	oid := strings.Repeat("a", 40)
	p["headRefOid"] = oid
	p["reviewDecision"] = review
	p["commits"] = map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{"oid": oid, "statusCheckRollup": map[string]any{"state": checks}}}}}
	return p
}
func workflowClosedWithEvidence(i *syncFixtureIssue) {
	i.State = "closed"
	i.StateReason = "completed"
	i.Fields["F_accept"] = map[string]any{"text": "Acceptance reviewed"}
	i.PRs = []map[string]any{workflowCheckedPR(i.Number+100, "MERGED", "SUCCESS", "APPROVED")}
}
func TestGitHubWorkflowStrictEvidence(t *testing.T) {
	c, s := workflowTestConfig(t)
	workflowStrict(&c)
	ctx := context.Background()
	i := workflowFixtureTask(s, "Complete", "opt_review", "p0")
	workflowClosedWithEvidence(i)
	in := workflowTransition(i, "Review", "Done")
	cases := []struct{ checks, review, code string }{
		{"FAILURE", "APPROVED", "checks_unverified"}, {"PENDING", "APPROVED", "checks_unverified"},
		{"", "APPROVED", "checks_unverified"}, {"SUCCESS", "CHANGES_REQUESTED", "review_unverified"},
	}
	for _, tc := range cases {
		i.PRs = []map[string]any{workflowCheckedPR(90, "MERGED", tc.checks, tc.review)}
		out, e := githubProjectTransition(ctx, c, in)
		if e == nil || out.Allowed || githubErrorDetails(e, "").Code != tc.code || s.mutations != 0 {
			t.Fatalf("strict evidence %s: %+v %v", tc.code, out, e)
		}
	}
	// A check on a different commit, or one successful PR masking another,
	// must never qualify completion.
	i.PRs = []map[string]any{workflowCheckedPR(90, "MERGED", "SUCCESS", "APPROVED")}
	i.PRs[0]["headRefOid"] = strings.Repeat("b", 40)
	if _, e := githubProjectTransition(ctx, c, in); e == nil || s.mutations != 0 {
		t.Fatal("stale commit accepted")
	}
	i.PRs = []map[string]any{workflowCheckedPR(90, "MERGED", "SUCCESS", "APPROVED"), workflowCheckedPR(91, "MERGED", "FAILURE", "APPROVED")}
	if _, e := githubProjectTransition(ctx, c, in); e == nil || s.mutations != 0 {
		t.Fatal("failing second PR ignored")
	}
	i.PRs = i.PRs[:1]
	out, e := githubProjectTransition(ctx, c, in)
	if e != nil || !out.Confirmed || !out.Changed || s.mutations != 1 {
		t.Fatalf("verified completion: %+v %v", out, e)
	}
	summary, e := githubProjectWorkflowSummary(ctx, c, workflowScope())
	if e != nil || summary.CompletedTasks != 1 || summary.InconsistentItems != 0 {
		t.Fatalf("summary: %+v %v", summary, e)
	}
	i.PRs[0]["reviewDecision"] = "REVIEW_REQUIRED"
	summary, e = githubProjectWorkflowSummary(ctx, c, workflowScope())
	if e != nil || summary.CompletedTasks != 0 || summary.InconsistentItems != 1 || summary.PullRequestsAwaitingVerification != 1 {
		t.Fatalf("evidence drift: %+v %v", summary, e)
	}
	for q := range s.graphql {
		t.Logf("graphql: %q", q)
	}
}
func TestGitHubWorkflowStaleDiagnostics(t *testing.T) {
	c, s := workflowTestConfig(t)
	ctx := context.Background()
	c.GitHubProjects.Workflows[0].StaleAfterDays = 7
	old := workflowFixtureTask(s, "Inactive work", "opt_progress", "p0")
	old.UpdatedAt = time.Now().Add(-8 * 24 * time.Hour).UTC().Format(time.RFC3339)
	fresh := workflowFixtureTask(s, "Recent work", "opt_review", "p0")
	fresh.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	ready := workflowFixtureTask(s, "Ready with PR", "opt_ready", "p0")
	ready.PRs = []map[string]any{workflowPR(90, "OPEN")}
	out, e := githubProjectWorkflowSummary(ctx, c, workflowScope())
	if e != nil || !out.Complete || out.StaleItems != 1 || out.InconsistentItems != 1 || !workflowFind(out.Tasks, old.Number).Stale || workflowFind(out.Tasks, fresh.Number).Stale {
		t.Fatalf("stale diagnostics: %+v %v", out, e)
	}
	old.UpdatedAt = "invalid"
	out, e = githubProjectWorkflowSummary(ctx, c, workflowScope())
	if e != nil || out.Complete || out.UnverifiedItems != 1 {
		t.Fatalf("invalid stale evidence: %+v %v", out, e)
	}
}
func TestGitHubWorkflowReconcileLifecycle(t *testing.T) {
	c, s := workflowTestConfig(t)
	workflowStrict(&c)
	ctx := context.Background()
	other := s.add("Unmanaged", "unchanged")
	// Use the real synchronization tool to build the WBS and dependency graph.
	inv := syncInput(GitHubSyncTask{ExternalID: "F1", Title: "Feature", Status: syncPtr("Review"), Children: []GitHubSyncTask{
		{ExternalID: "F1.1", Title: "Implementation", Status: syncPtr("Ready")},
		{ExternalID: "F1.2", Title: "Dependent", Status: syncPtr("Ready"), BlockedBy: []string{"F1.1"}},
	}})
	sync, e := githubProjectSync(ctx, c, inv)
	if e != nil || sync.Created != 3 {
		t.Fatalf("sync: %+v %v", sync, e)
	}
	parent, a, b := s.issues[sync.Items[0].IssueNumber], s.issues[sync.Items[1].IssueNumber], s.issues[sync.Items[2].IssueNumber]
	next, e := githubProjectNextTasks(ctx, c, GitHubWorkflowNextInput{GitHubWorkflowScope: workflowScope()})
	if e != nil || len(next.Tasks) != 1 || next.Tasks[0].Issue.Number != a.Number {
		t.Fatalf("first eligible: %+v %v", next, e)
	}
	if _, e = githubProjectTransition(ctx, c, workflowTransition(a, "Ready", "Doing")); e != nil {
		t.Fatal(e)
	}
	if _, e = githubProjectTransition(ctx, c, workflowTransition(a, "Doing", "Review")); e != nil {
		t.Fatal(e)
	}
	// Simulate the external GitHub plugin completing its issue/PR lifecycle;
	// these are fixture changes, not live GitHub plugin calls.
	workflowClosedWithEvidence(a)
	in := GitHubWorkflowReconcileInput{GitHubWorkflowScope: workflowScope()}
	before := s.mutations
	preview, e := githubProjectReconcile(ctx, c, in)
	if e != nil || !preview.DryRun || preview.WouldChange != 1 || s.mutations != before {
		t.Fatalf("preview: %+v %v", preview, e)
	}
	in.Apply = true
	out, e := githubProjectReconcile(ctx, c, in)
	if e != nil || out.Changed != 1 || s.mutations != before+1 {
		t.Fatalf("reconcile first task: %+v %v", out, e)
	}
	next, e = githubProjectNextTasks(ctx, c, GitHubWorkflowNextInput{GitHubWorkflowScope: workflowScope()})
	if e != nil || len(next.Tasks) != 1 || next.Tasks[0].Issue.Number != b.Number {
		t.Fatalf("second eligible: %+v %v", next, e)
	}
	if _, e = githubProjectTransition(ctx, c, workflowTransition(b, "Ready", "Doing")); e != nil {
		t.Fatal(e)
	}
	if _, e = githubProjectTransition(ctx, c, workflowTransition(b, "Doing", "Review")); e != nil {
		t.Fatal(e)
	}
	workflowClosedWithEvidence(b)
	workflowClosedWithEvidence(parent)
	// A parent is not previewed as ready before the child's project status is Done.
	in.Apply = false
	before = s.mutations
	preview, e = githubProjectReconcile(ctx, c, in)
	if e != nil || preview.WouldChange != 1 || preview.Refused != 1 || s.mutations != before {
		t.Fatalf("parent preview: %+v %v", preview, e)
	}
	in.Apply = true
	out, e = githubProjectReconcile(ctx, c, in)
	if e != nil || out.Changed != 2 || out.Items[0].Issue.Number != b.Number || out.Items[1].Issue.Number != parent.Number || s.mutations != before+2 {
		t.Fatalf("child-before-parent: %+v %v", out, e)
	}
	summary, e := githubProjectWorkflowSummary(ctx, c, workflowScope())
	if e != nil || !summary.Complete || summary.TotalTasks != 2 || summary.CompletedTasks != 2 || summary.CompletionPercent == nil || *summary.CompletionPercent != 100 || summary.InconsistentItems != 0 {
		t.Fatalf("final summary: %+v %v", summary, e)
	}
	before = s.mutations
	out, e = githubProjectReconcile(ctx, c, in)
	if e != nil || out.Candidates != 0 || s.mutations != before {
		t.Fatal("reconcile replay mutated", e)
	}
	// Repeat sync without explicitly managed statuses, as lifecycle status is
	// owned by transitions once implementation starts.
	inv.Items[0].Status = nil
	for n := range inv.Items[0].Children {
		inv.Items[0].Children[n].Status = nil
	}
	sync, e = githubProjectSync(ctx, c, inv)
	if e != nil || sync.Unchanged != 3 || s.creates != 3 || s.mutations != before || other.Body != "unchanged" || other.ItemID != "" {
		t.Fatalf("idempotent inventory: %+v %v", sync, e)
	}
}
func TestGitHubWorkflowReconcileFailsClosed(t *testing.T) {
	c, s := workflowTestConfig(t)
	ctx := context.Background()
	a := workflowFixtureTask(s, "A", "opt_review", "p0")
	workflowClosedWithEvidence(a)
	b := workflowFixtureTask(s, "B", "opt_review", "p0")
	workflowClosedWithEvidence(b)
	in := GitHubWorkflowReconcileInput{GitHubWorkflowScope: workflowScope(), Apply: true}
	in.MaxItems = 1
	if out, e := githubProjectReconcile(ctx, c, in); e == nil || out.Complete || s.mutations != 0 {
		t.Fatal("incomplete scan applied", e)
	}
	in.MaxItems = 100
	in.Repository = ""
	if _, e := githubProjectReconcile(ctx, c, in); e == nil || s.mutations != 0 {
		t.Fatal("unscoped apply accepted")
	}
	in.Repository = "LeafAI/test"
	in.Limit = 1
	out, e := githubProjectReconcile(ctx, c, in)
	if e != nil || out.Changed != 1 || out.RemainingCandidates != 1 || s.mutations != 1 {
		t.Fatalf("bounded reconciliation: %+v %v", out, e)
	}
	in.Limit = 10
	out, e = githubProjectReconcile(ctx, c, in)
	if e != nil || out.Changed != 1 || s.mutations != 2 {
		t.Fatalf("retry remaining: %+v %v", out, e)
	}
}

func TestGitHubWorkflowQualifiedParentProgress(t *testing.T) {
	c, s := workflowTestConfig(t)
	workflowStrict(&c)
	ctx := context.Background()
	parent := workflowFixtureTask(s, "Epic", "opt_progress", "p0")
	good := workflowFixtureTask(s, "Verified", "opt_done", "p0")
	good.Parent = parent.Number
	workflowClosedWithEvidence(good)
	bad := workflowFixtureTask(s, "Unverified checks", "opt_done", "p0")
	bad.Parent = parent.Number
	workflowClosedWithEvidence(bad)
	bad.PRs = []map[string]any{workflowCheckedPR(99, "MERGED", "FAILURE", "APPROVED")}
	absent := s.add("Not in project", "")
	absent.Parent = parent.Number
	workflowClosedWithEvidence(absent)
	out, e := githubProjectWorkflowSummary(ctx, c, workflowScope())
	if e != nil || !out.Complete || len(out.ByParent) != 1 || out.ByParent[0].Progress.CompletedLeaves != 3 {
		t.Fatalf("native rollup: %+v %v", out, e)
	}
	q := out.ByParent[0].Qualified
	if q.Complete || q.LeafTasks != 3 || q.CompletedLeaves != 1 || q.VerifiedLeaves != 2 || q.UnverifiedLeaves != 1 || q.CompletionPercent != nil {
		t.Fatalf("qualified rollup: %+v", q)
	}
	absent.ItemID = "PVTI_absent"
	absent.Fields["F_status"] = map[string]any{"singleSelectOptionId": "opt_done"}
	out, e = githubProjectWorkflowSummary(ctx, c, workflowScope())
	q = out.ByParent[0].Qualified
	if e != nil || !q.Complete || q.CompletedLeaves != 2 || q.CompletionPercent == nil || *q.CompletionPercent != float64(2)*100/3 {
		t.Fatalf("qualified rollup: %+v %v", q, e)
	}
}

func TestGitHubWorkflowReconcilePartialAndAmbiguous(t *testing.T) {
	c, s := workflowTestConfig(t)
	workflowStrict(&c)
	ctx := context.Background()
	first := workflowFixtureTask(s, "Missing evidence", "opt_review", "p0")
	workflowClosedWithEvidence(first)
	delete(first.Fields, "F_accept")
	other := workflowFixtureTask(s, "Complete", "opt_review", "p0")
	workflowClosedWithEvidence(other)
	cancelled := workflowFixtureTask(s, "Cancelled", "opt_review", "p0")
	cancelled.State = "closed"
	cancelled.StateReason = "not_planned"
	in := GitHubWorkflowReconcileInput{GitHubWorkflowScope: workflowScope(), Apply: true}
	out, e := githubProjectReconcile(ctx, c, in)
	if e == nil || out.Refused != 1 || out.Changed != 1 || out.Candidates != 2 || s.mutations != 1 || cancelled.Fields["F_status"]["singleSelectOptionId"] != "opt_review" {
		t.Fatalf("partial: %+v %v", out, e)
	}
	// Ambiguous policy target never picks an arbitrary option.
	p := resolvedWorkflow{category: map[string]string{"a": "done", "b": "done"}, rules: map[string]GitHubWorkflowRule{"review\x00a": {}, "review\x00b": {}}}
	if _, e = workflowDoneTarget(p, GitHubWorkflowTask{StatusID: "review"}); e == nil || githubErrorDetails(e, "").Code != "ambiguous_transition" {
		t.Fatal("ambiguous target accepted")
	}
	first.Fields["F_accept"] = map[string]any{"text": "Reviewed"}
	out, e = githubProjectReconcile(ctx, c, in)
	if e != nil || out.Changed != 1 || s.mutations != 2 {
		t.Fatalf("retry failed subset: %+v %v", out, e)
	}
}
