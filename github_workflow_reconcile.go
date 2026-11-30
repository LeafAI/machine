package main

import (
	"context"
	"sort"
)

type GitHubWorkflowReconcileInput struct {
	GitHubWorkflowScope
	Apply bool `json:"apply,omitempty" jsonschema:"Explicitly apply eligible Done transitions; default false (preview only)"`
	Limit int  `json:"limit,omitempty" jsonschema:"Maximum candidates processed, default 10, maximum 20"`
}
type GitHubWorkflowReconcileItem struct {
	Issue          GitHubIssueIdentity    `json:"issue"`
	PreviousStatus string                 `json:"previous_status,omitempty"`
	TargetStatus   string                 `json:"target_status,omitempty"`
	Status         string                 `json:"status"`
	Reasons        []GitHubWorkflowReason `json:"reasons,omitempty"`
	Error          *GitHubAPIError        `json:"error,omitempty"`
}
type GitHubWorkflowReconcileOutput struct {
	ProjectID           string                        `json:"project_id,omitempty"`
	DryRun              bool                          `json:"dry_run"`
	Complete            bool                          `json:"complete"`
	Candidates          int                           `json:"candidates"`
	RemainingCandidates int                           `json:"remaining_candidates"`
	WouldChange         int                           `json:"would_change"`
	Changed             int                           `json:"changed"`
	Unchanged           int                           `json:"unchanged"`
	Refused             int                           `json:"refused"`
	Failed              int                           `json:"failed"`
	Items               []GitHubWorkflowReconcileItem `json:"items"`
	ScanError           *GitHubAPIError               `json:"scan_error,omitempty"`
}

// Reconciliation owns only project status. It neither closes issues nor
// changes PRs. The server's workflow edges determine the permitted target;
// a caller cannot provide a weaker completion policy or force a status.
func workflowDoneTarget(p resolvedWorkflow, t GitHubWorkflowTask) (string, error) {
	target := ""
	for id, category := range p.category {
		if category != "done" {
			continue
		}
		if _, ok := p.rules[t.StatusID+"\x00"+id]; !ok {
			continue
		}
		if target != "" {
			return "", githubFailure("ambiguous_transition", "multiple configured Done destinations; use an explicit validated transition")
		}
		target = id
	}
	if target == "" {
		return "", githubFailure("transition_not_allowed", "no configured direct Done transition; use the normal workflow")
	}
	return target, nil
}

// A stable postorder ensures project children are considered before parents,
// regardless of issue number or original project order. A missing descendant
// is not assumed complete: the transition engine independently checks it.
func workflowReconcileOrder(tasks []GitHubWorkflowTask) ([]GitHubWorkflowTask, error) {
	byKey := map[string]GitHubWorkflowTask{}
	keys := []string{}
	for _, t := range tasks {
		k := t.Issue.ref().key()
		if _, exists := byKey[k]; exists {
			return nil, githubFailure("conflict", "duplicate project task in reconciliation snapshot")
		}
		keys = append(keys, k)
		byKey[k] = t
	}
	sort.Strings(keys)
	active, done := map[string]bool{}, map[string]bool{}
	out := []GitHubWorkflowTask{}
	var visit func(string, int) error
	visit = func(k string, depth int) error {
		if active[k] || depth > 8 {
			return githubFailure("conflict", "invalid or excessively deep project hierarchy")
		}
		if done[k] {
			return nil
		}
		t, ok := byKey[k]
		if !ok {
			return nil
		}
		active[k] = true
		children := []string{}
		for _, v := range t.Children {
			children = append(children, v.key())
		}
		sort.Strings(children)
		for _, child := range children {
			if e := visit(child, depth+1); e != nil {
				return e
			}
		}
		delete(active, k)
		done[k] = true
		if t.Issue.completed() && t.Category != "done" {
			out = append(out, t)
		}
		return nil
	}
	for _, k := range keys {
		if e := visit(k, 0); e != nil {
			return nil, e
		}
	}
	return out, nil
}
func githubProjectReconcile(ctx context.Context, c Config, in GitHubWorkflowReconcileInput) (GitHubWorkflowReconcileOutput, error) {
	out := GitHubWorkflowReconcileOutput{DryRun: !in.Apply, Items: []GitHubWorkflowReconcileItem{}}
	if in.Limit == 0 {
		in.Limit = 10
	}
	if in.Limit < 1 || in.Limit > 20 {
		return out, githubFailure("invalid_argument", "reconciliation limit must be 1-20")
	}
	g := newGitHubProjectClient(c.GitHubProjects)
	if in.Apply {
		if e := g.config.authorize(in.Organization, true); e != nil {
			return out, githubFailure("permission_denied", e.Error())
		}
		// An explicit repository scope prevents an accidental organization-wide
		// write. Read-only preview can cover the full authorized project.
		if in.Repository == "" {
			return out, githubFailure("invalid_argument", "apply requires an explicit repository scope")
		}
		if e := g.config.authorizeRepository(in.Repository, true); e != nil {
			return out, e
		}
	}
	snapshot, p, e := workflowSnapshot(ctx, c, in.GitHubWorkflowScope)
	if e != nil {
		return out, e
	}
	out.ProjectID = snapshot.ProjectID
	out.Complete = snapshot.Complete
	out.ScanError = snapshot.Error
	if !snapshot.Complete {
		return out, githubFailure("scan_incomplete", "reconciliation requires complete project evidence")
	}
	tasks, e := workflowReconcileOrder(snapshot.Tasks)
	if e != nil {
		return out, e
	}
	out.Candidates = len(tasks)
	for _, t := range tasks {
		if len(out.Items) >= in.Limit {
			break
		}
		row := GitHubWorkflowReconcileItem{Issue: t.Issue, PreviousStatus: t.Status}
		target, e := workflowDoneTarget(p, t)
		if e != nil {
			row.Status = "refused"
			row.Error = githubErrorDetails(e, "reconcile_target")
			out.Refused++
			out.Items = append(out.Items, row)
			continue
		}
		row.TargetStatus = p.statusName[target]
		// Always re-read issue, membership, current status, prerequisites, PRs and
		// descendant evidence through the same validated transition path.
		result, e := githubProjectTransition(ctx, c, GitHubWorkflowTransitionInput{GitHubProjectRef: in.GitHubProjectRef, Issue: t.Issue.ref(), ExpectedStatus: t.StatusID, TargetStatus: target, DryRun: !in.Apply})
		row.Reasons = result.Reasons
		if e != nil {
			row.Error = githubErrorDetails(e, "reconcile_transition")
			if len(result.Reasons) > 0 {
				row.Status = "refused"
				out.Refused++
			} else {
				row.Status = "failed"
				out.Failed++
			}
		} else if !in.Apply {
			row.Status = "would_change"
			out.WouldChange++
		} else if result.Confirmed && result.Changed {
			row.Status = "changed"
			out.Changed++
		} else if result.Confirmed {
			row.Status = "unchanged"
			out.Unchanged++
		} else {
			row.Status = "failed"
			row.Error = githubErrorDetails(syncUncertain("transition did not confirm status"), "reconcile_transition")
			out.Failed++
		}
		out.Items = append(out.Items, row)
		if ctx.Err() != nil {
			break
		}
	}
	out.RemainingCandidates = len(tasks) - len(out.Items)
	if ctx.Err() != nil || out.Failed > 0 || in.Apply && out.Refused > 0 {
		return out, &GitHubAPIError{Code: "partial_failure", Message: "one or more reconciliation candidates could not be transitioned; inspect item results", Outcome: "partial_success"}
	}
	return out, nil
}
