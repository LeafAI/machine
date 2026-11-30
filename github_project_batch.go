package main

import (
	"context"
)

type GitHubProjectBatchInput struct {
	GitHubProjectRef
	DryRun     bool                          `json:"dry_run,omitempty"`
	Operations []GitHubProjectBatchOperation `json:"operations"`
}
type GitHubProjectBatchOperation struct {
	ID        string           `json:"id"`
	DependsOn []string         `json:"depends_on,omitempty"`
	Issue     GitHubIssueRef   `json:"issue"`
	Action    string           `json:"action" jsonschema:"attach, field, archive, restore or remove"`
	Field     *GitHubSyncField `json:"field,omitempty" jsonschema:"Required only for action field"`
}
type GitHubProjectBatchResult struct {
	ID            string          `json:"id"`
	Status        string          `json:"status"`
	Action        string          `json:"action"`
	IssueNumber   int             `json:"issue_number,omitempty"`
	Repository    string          `json:"repository,omitempty"`
	ProjectItemID string          `json:"project_item_id,omitempty"`
	Changed       bool            `json:"changed"`
	WouldChange   bool            `json:"would_change"`
	Error         *GitHubAPIError `json:"error,omitempty"`
}
type GitHubProjectBatchOutput struct {
	DryRun      bool                       `json:"dry_run"`
	Results     []GitHubProjectBatchResult `json:"results"`
	Succeeded   int                        `json:"succeeded"`
	Failed      int                        `json:"failed"`
	Skipped     int                        `json:"skipped"`
	Changed     int                        `json:"changed"`
	WouldChange int                        `json:"would_change"`
}

func batchOrder(ops []GitHubProjectBatchOperation) ([]int, error) {
	if len(ops) < 1 || len(ops) > 50 {
		return nil, githubFailure("invalid_argument", "batch requires 1-50 operations")
	}
	byID := map[string]int{}
	for n, op := range ops {
		if !syncValidExternalID(op.ID) {
			return nil, githubFailure("invalid_argument", "invalid batch operation ID")
		}
		if _, ok := byID[op.ID]; ok {
			return nil, githubFailure("invalid_argument", "duplicate operation ID")
		}
		byID[op.ID] = n
		switch op.Action {
		case "attach", "field", "archive", "restore", "remove":
		default:
			return nil, githubFailure("invalid_argument", "unsupported batch action")
		}
		if (op.Action == "field") != (op.Field != nil) {
			return nil, githubFailure("invalid_argument", "field is required only for field action")
		}
	}
	indegree := make([]int, len(ops))
	children := make([][]int, len(ops))
	for n, op := range ops {
		seen := map[string]bool{}
		for _, dep := range op.DependsOn {
			d, ok := byID[dep]
			if !ok || d == n || seen[dep] {
				return nil, githubFailure("invalid_argument", "invalid or duplicate operation dependency")
			}
			seen[dep] = true
			indegree[n]++
			children[d] = append(children[d], n)
		}
	}
	// Stable topological order. Serial execution bounds concurrency to one
	// and avoids independent field writes racing within this batch.
	order := []int{}
	done := make([]bool, len(ops))
	for len(order) < len(ops) {
		next := -1
		for n := range ops {
			if !done[n] && indegree[n] == 0 {
				next = n
				break
			}
		}
		if next < 0 {
			return nil, githubFailure("conflict", "cycle in batch operation dependencies")
		}
		done[next] = true
		order = append(order, next)
		for _, n := range children[next] {
			indegree[n]--
		}
	}
	return order, nil
}

type batchPreviewItem struct {
	issue   GitHubIssueIdentity
	item    *syncProjectItem
	values  map[string]map[string]any
	planned bool
}

func (g githubProjectClient) previewBatchItem(ctx context.Context, projectID string, ref GitHubIssueRef, cache map[string]*batchPreviewItem) (*batchPreviewItem, error) {
	if p := cache[ref.key()]; p != nil {
		return p, nil
	}
	i, e := g.getIssueIdentity(ctx, ref, false)
	if e != nil {
		return nil, e
	}
	item, e := g.syncMembership(ctx, i, projectID)
	if e != nil {
		return nil, e
	}
	p := &batchPreviewItem{issue: i, item: item}
	cache[ref.key()] = p
	return p, nil
}
func (g githubProjectClient) previewProjectBatchOperation(ctx context.Context, projectID string, op GitHubProjectBatchOperation, p *batchPreviewItem, field *syncResolvedField) (bool, error) {
	switch op.Action {
	case "attach":
		if p.item != nil {
			if p.item.Archived {
				return false, githubFailure("conflict", "item is archived; restore explicitly")
			}
			return false, nil
		}
		p.item = &syncProjectItem{}
		p.item.Project.ID = projectID
		p.planned = true
		p.values = map[string]map[string]any{}
		return true, nil
	case "field":
		if p.item == nil || p.item.Archived {
			return false, githubFailure("conflict", "field operation requires an active project item")
		}
		if p.values == nil {
			values, e := g.syncFieldValues(ctx, projectID, p.issue, p.item.ID)
			if e != nil {
				return false, e
			}
			p.values = values
		}
		if syncFieldMatches(p.values, *field) {
			// New project items may have server-assigned defaults not known in preview.
			if !(p.planned && field.Clear) {
				return false, nil
			}
		}
		if field.Clear {
			delete(p.values, field.ID)
		} else {
			p.values[field.ID] = field.Value
		}
		return true, nil
	case "archive", "restore", "remove":
		if p.item == nil {
			if op.Action == "remove" {
				return false, nil
			}
			return false, githubFailure("conflict", "project membership not found")
		}
		if op.Action == "remove" {
			p.item = nil
			p.values = nil
			p.planned = false
			return true, nil
		}
		want := op.Action == "archive"
		if p.item.Archived == want {
			return false, nil
		}
		p.item.Archived = want
		// A restored item may need values fetched while actually active;
		// preview cannot retrieve values of an archived item via the strict
		// helper, so mark future field values as unknown until execution.
		if !want && p.values == nil {
			p.values = map[string]map[string]any{}
			p.planned = true
		}
		return true, nil
	default:
		return false, githubFailure("invalid_argument", "invalid batch action")
	}
}
func (g githubProjectClient) manageBatchMembership(ctx context.Context, projectID string, i GitHubIssueIdentity, action string) (string, bool, error) {
	if e := g.config.authorizeRepository(i.Repository, true); e != nil {
		return "", false, e
	}
	if action == "remove" && !g.config.AllowDestructive {
		return "", false, githubFailure("permission_denied", "project item removal requires github_projects.allow_destructive")
	}
	item, e := g.syncMembership(ctx, i, projectID)
	if e != nil {
		return "", false, e
	}
	if item == nil {
		if action == "remove" {
			return "", false, nil
		}
		return "", false, githubFailure("conflict", "project membership not found")
	}
	name, typ := "archiveProjectV2Item", "ArchiveProjectV2ItemInput"
	if action == "restore" {
		name, typ = "unarchiveProjectV2Item", "UnarchiveProjectV2ItemInput"
	}
	if action == "remove" {
		name, typ = "deleteProjectV2Item", "DeleteProjectV2ItemInput"
	}
	if action != "remove" && item.Archived == (action == "archive") {
		return item.ID, false, nil
	}
	_, mutationErr := g.mutate(ctx, name, typ, "clientMutationId", map[string]any{"projectId": projectID, "itemId": item.ID, "clientMutationId": newToolCallID()})
	actual, e := g.syncMembership(ctx, i, projectID)
	if e == nil {
		if action == "remove" && actual == nil {
			return item.ID, true, nil
		}
		if action != "remove" && actual != nil && actual.ID == item.ID && actual.Archived == (action == "archive") {
			return item.ID, true, nil
		}
		if mutationErr != nil && githubErrorDetails(mutationErr, "").Outcome == "confirmed_failure" {
			return item.ID, false, mutationErr
		}
	}
	return item.ID, false, syncUncertain("project membership mutation could not be verified; inspect actual state before retry")
}
func githubProjectBatchUpdate(ctx context.Context, c Config, in GitHubProjectBatchInput) (GitHubProjectBatchOutput, error) {
	out := GitHubProjectBatchOutput{DryRun: in.DryRun, Results: make([]GitHubProjectBatchResult, len(in.Operations))}
	order, e := batchOrder(in.Operations)
	if e != nil {
		out.Results = nil
		return out, e
	}
	g := newGitHubProjectClient(c.GitHubProjects)
	project, e := g.project(ctx, in.GitHubProjectRef, !in.DryRun)
	if e != nil {
		return out, e
	}
	if project["closed"] == true {
		return out, githubFailure("conflict", "target project is closed")
	}
	projectID := githubString(project["id"])
	var defs []syncFieldDefinition
	for _, op := range in.Operations {
		if op.Field != nil {
			defs, e = g.syncFields(ctx, in.GitHubProjectRef, projectID)
			if e != nil {
				return out, e
			}
			break
		}
	}
	// Resolve every field and authorize every target before executing any
	// operations. An invalid operation fails independently; its dependants
	// are skipped, while independent valid operations can still proceed.
	resolved := make([]*syncResolvedField, len(in.Operations))
	byID := map[string]int{}
	for n, op := range in.Operations {
		r := &out.Results[n]
		r.ID = op.ID
		r.Action = op.Action
		r.Status = "pending"
		byID[op.ID] = n
		_, err := op.Issue.path(g.config, !in.DryRun)
		if err == nil && op.Action == "remove" && !in.DryRun && !g.config.AllowDestructive {
			err = githubFailure("permission_denied", "project item removal requires github_projects.allow_destructive")
		}
		if err == nil && op.Field != nil {
			var fs []syncResolvedField
			fs, err = syncResolveFields(defs, GitHubSyncTask{Fields: []GitHubSyncField{*op.Field}})
			if err == nil {
				resolved[n] = &fs[0]
			}
		}
		if err != nil {
			r.Status = "failed"
			r.Error = githubErrorDetails(err, "github_project_batch_update:"+op.ID)
		}
	}
	preview := map[string]*batchPreviewItem{}
	for _, n := range order {
		op := in.Operations[n]
		r := &out.Results[n]
		if r.Status != "pending" {
			continue
		}
		blocked := false
		for _, dep := range op.DependsOn {
			if out.Results[byID[dep]].Status != "success" {
				blocked = true
				break
			}
		}
		if blocked {
			r.Status = "skipped"
			r.Error = githubErrorDetails(githubFailure("dependency_unavailable", "a required batch operation did not succeed"), "github_project_batch_update:"+op.ID)
			continue
		}
		if ctx.Err() != nil {
			r.Status = "skipped"
			r.Error = githubErrorDetails(githubFailure("cancelled", "batch cancelled before operation"), "github_project_batch_update:"+op.ID)
			continue
		}
		var err error
		if in.DryRun {
			var p *batchPreviewItem
			p, err = g.previewBatchItem(ctx, projectID, op.Issue, preview)
			if err == nil {
				r.IssueNumber = p.issue.Number
				r.Repository = p.issue.Repository
				if p.item != nil {
					r.ProjectItemID = p.item.ID
				}
				r.WouldChange, err = g.previewProjectBatchOperation(ctx, projectID, op, p, resolved[n])
			}
		} else {
			var i GitHubIssueIdentity
			i, err = g.getIssueIdentity(ctx, op.Issue, true)
			if err == nil {
				r.IssueNumber = i.Number
				r.Repository = i.Repository
				switch op.Action {
				case "attach":
					var item *syncProjectItem
					item, r.Changed, err = g.ensureSyncMembership(ctx, projectID, i, nil)
					if item != nil {
						r.ProjectItemID = item.ID
					}
				case "field":
					var item *syncProjectItem
					item, err = g.syncMembership(ctx, i, projectID)
					if err == nil {
						if item == nil || item.Archived {
							err = githubFailure("conflict", "field operation requires an active project item")
						} else {
							r.ProjectItemID = item.ID
							r.Changed, err = g.ensureSyncField(ctx, projectID, i, item.ID, *resolved[n], nil)
						}
					}
				case "archive", "restore", "remove":
					r.ProjectItemID, r.Changed, err = g.manageBatchMembership(ctx, projectID, i, op.Action)
				}
			}
		}
		if err != nil {
			r.Status = "failed"
			r.Error = githubErrorDetails(err, "github_project_batch_update:"+op.ID)
		} else {
			r.Status = "success"
		}
	}
	uncertain := false
	for _, r := range out.Results {
		switch r.Status {
		case "success":
			out.Succeeded++
		case "failed":
			out.Failed++
		default:
			out.Skipped++
		}
		if r.Changed {
			out.Changed++
		}
		if r.WouldChange {
			out.WouldChange++
		}
		if r.Error != nil && r.Error.Outcome == "uncertain" {
			uncertain = true
		}
	}
	if out.Failed+out.Skipped > 0 {
		outcome := "confirmed_failure"
		if uncertain {
			outcome = "uncertain"
		}
		if out.Changed > 0 {
			outcome = "partial_success"
		}
		return out, &GitHubAPIError{Code: "partial_failure", Message: "one or more batch operations failed or were skipped; inspect per-operation outcomes before retrying", Outcome: outcome}
	}
	return out, nil
}
