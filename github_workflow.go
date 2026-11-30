package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

var githubWorkflowTools = []string{"github_project_summary", "github_project_next_tasks", "github_project_transition", "github_project_reconcile"}

func isGitHubWorkflowTool(name string) bool {
	for _, n := range githubWorkflowTools {
		if n == name {
			return true
		}
	}
	return false
}

// Workflow policy is owned by the server administrator, not by a tool caller.
type GitHubWorkflowStatus struct {
	Option   string `yaml:"option"`
	Category string `yaml:"category"`
}
type GitHubWorkflowRule struct {
	From                    string `yaml:"from"`
	To                      string `yaml:"to"`
	RequireAcceptance       bool   `yaml:"require_acceptance"`
	RequireMergedPR         bool   `yaml:"require_merged_pr"`
	RequireSuccessfulChecks bool   `yaml:"require_successful_checks"`
	RequireApprovedReview   bool   `yaml:"require_approved_review"`
}
type GitHubWorkflowConfig struct {
	Organization         string                 `yaml:"organization"`
	ProjectNumber        int                    `yaml:"project_number"`
	StatusField          string                 `yaml:"status_field"`
	Statuses             []GitHubWorkflowStatus `yaml:"statuses"`
	PriorityField        string                 `yaml:"priority_field"`
	PriorityOrder        []string               `yaml:"priority_order"`
	IterationField       string                 `yaml:"iteration_field"`
	ExternalBlockerField string                 `yaml:"external_blocker_field"`
	AcceptanceField      string                 `yaml:"acceptance_field"`
	NotesField           string                 `yaml:"notes_field"`
	StaleAfterDays       int                    `yaml:"stale_after_days"`
	Transitions          []GitHubWorkflowRule   `yaml:"transitions"`
}

func workflowString(s string) bool {
	return strings.TrimSpace(s) == s && len(s) > 0 && len(s) <= 256 && !githubSecretPattern.MatchString(s) && !strings.ContainsAny(s, "\r\n\x00")
}
func workflowCategory(s string) bool {
	switch s {
	case "backlog", "ready", "in_progress", "blocked", "in_review", "done":
		return true
	}
	return false
}
func (c GitHubProjectConfig) validateWorkflows() error {
	if len(c.Workflows) > 50 {
		return githubFailure("invalid_argument", "too many GitHub workflow policies")
	}
	seen := map[string]bool{}
	for _, w := range c.Workflows {
		allowed := false
		for _, org := range c.Organizations {
			if strings.EqualFold(org, w.Organization) {
				allowed = true
				break
			}
		}
		if w.StaleAfterDays < 0 || w.StaleAfterDays > 3650 {
			return githubFailure("invalid_argument", "stale_after_days must be 0-3650")
		}
		if !allowed || w.ProjectNumber < 1 || w.ProjectNumber > 2147483647 || !workflowString(w.StatusField) || len(w.Statuses) == 0 || len(w.Statuses) > 50 || len(w.Transitions) > 200 || len(w.PriorityOrder) > 50 {
			return githubFailure("invalid_argument", "invalid GitHub project workflow policy")
		}
		key := strings.ToLower(w.Organization) + fmt.Sprint("/", w.ProjectNumber)
		if seen[key] {
			return githubFailure("conflict", "duplicate project workflow policy")
		}
		seen[key] = true
		labels := map[string]bool{}
		for _, s := range w.Statuses {
			if !workflowString(s.Option) || !workflowCategory(s.Category) || labels[strings.ToLower(s.Option)] {
				return githubFailure("invalid_argument", "invalid or duplicate workflow status mapping")
			}
			labels[strings.ToLower(s.Option)] = true
		}
		for _, v := range []string{w.PriorityField, w.IterationField, w.ExternalBlockerField, w.AcceptanceField, w.NotesField} {
			if v != "" && !workflowString(v) {
				return githubFailure("invalid_argument", "invalid workflow field reference")
			}
		}
		if len(w.PriorityOrder) > 0 && w.PriorityField == "" {
			return githubFailure("invalid_argument", "priority order requires priority field")
		}
		priorities := map[string]bool{}
		for _, v := range w.PriorityOrder {
			if !workflowString(v) || priorities[strings.ToLower(v)] {
				return githubFailure("invalid_argument", "invalid priority order")
			}
			priorities[strings.ToLower(v)] = true
		}
		rules := map[string]bool{}
		for _, r := range w.Transitions {
			from, to := strings.ToLower(r.From), strings.ToLower(r.To)
			k := from + "\x00" + to
			if !labels[from] || !labels[to] || from == to || rules[k] || (r.RequireAcceptance && w.AcceptanceField == "") {
				return githubFailure("invalid_argument", "invalid or duplicate workflow transition rule")
			}
			rules[k] = true
		}
	}
	return nil
}

type resolvedWorkflow struct {
	status                                          syncFieldDefinition
	category                                        map[string]string
	statusName                                      map[string]string
	rules                                           map[string]GitHubWorkflowRule
	doneAcceptance, donePR                          bool
	doneChecks, doneReview                          bool
	staleAfterDays                                  int
	priority, iteration, blocker, acceptance, notes *syncFieldDefinition
	priorityRank                                    map[string]int
}

func workflowField(defs []syncFieldDefinition, key, kind string) (*syncFieldDefinition, error) {
	if key == "" {
		return nil, nil
	}
	d, e := syncResolveNamed(defs, key, func(v syncFieldDefinition) string { return v.ID }, func(v syncFieldDefinition) string { return v.Name })
	if e != nil {
		return nil, e
	}
	if d.DataType != kind {
		return nil, githubFailure("invalid_argument", "configured workflow field has incorrect type")
	}
	return &d, nil
}
func workflowOption(f syncFieldDefinition, key string) (syncOption, error) {
	return syncResolveNamed(f.Options, key, func(v syncOption) string { return v.ID }, func(v syncOption) string { return v.Name })
}
func (g githubProjectClient) workflow(ctx context.Context, ref GitHubProjectRef, pid string) (resolvedWorkflow, error) {
	out := resolvedWorkflow{category: map[string]string{}, statusName: map[string]string{}, rules: map[string]GitHubWorkflowRule{}, priorityRank: map[string]int{}}
	var cfg *GitHubWorkflowConfig
	for _, w := range g.config.Workflows {
		if strings.EqualFold(w.Organization, ref.Organization) && w.ProjectNumber == ref.ProjectNumber {
			v := w
			cfg = &v
			break
		}
	}
	if cfg == nil {
		return out, githubFailure("workflow_not_configured", "no server-side workflow policy configured for project")
	}
	out.staleAfterDays = cfg.StaleAfterDays
	defs, e := g.syncFields(ctx, ref, pid)
	if e != nil {
		return out, e
	}
	status, e := workflowField(defs, cfg.StatusField, "SINGLE_SELECT")
	if e != nil || status == nil {
		return out, githubFailure("invalid_argument", "workflow status field must resolve to single select")
	}
	out.status = *status
	aliases := map[string]string{}
	for _, s := range cfg.Statuses {
		opt, e := workflowOption(*status, s.Option)
		if e != nil {
			return out, e
		}
		if _, ok := out.category[opt.ID]; ok {
			return out, githubFailure("conflict", "multiple workflow mappings resolve to the same status")
		}
		aliases[strings.ToLower(s.Option)] = opt.ID
		out.category[opt.ID] = s.Category
		out.statusName[opt.ID] = opt.Name
	}
	for _, r := range cfg.Transitions {
		from, to := aliases[strings.ToLower(r.From)], aliases[strings.ToLower(r.To)]
		if from == "" || to == "" || from == to {
			return out, githubFailure("invalid_argument", "workflow transition cannot resolve uniquely")
		}
		out.rules[from+"\x00"+to] = r
		if out.category[to] == "done" {
			out.doneAcceptance = out.doneAcceptance || r.RequireAcceptance
			out.donePR = out.donePR || r.RequireMergedPR || r.RequireSuccessfulChecks || r.RequireApprovedReview
			out.doneChecks = out.doneChecks || r.RequireSuccessfulChecks
			out.doneReview = out.doneReview || r.RequireApprovedReview
		}
	}
	for _, entry := range []struct {
		key, kind string
		target    **syncFieldDefinition
	}{
		{cfg.PriorityField, "SINGLE_SELECT", &out.priority}, {cfg.IterationField, "ITERATION", &out.iteration}, {cfg.ExternalBlockerField, "TEXT", &out.blocker}, {cfg.AcceptanceField, "TEXT", &out.acceptance}, {cfg.NotesField, "TEXT", &out.notes},
	} {
		d, e := workflowField(defs, entry.key, entry.kind)
		if e != nil {
			return out, e
		}
		*entry.target = d
	}
	used := map[string]bool{status.ID: true}
	for _, f := range []*syncFieldDefinition{out.priority, out.iteration, out.blocker, out.acceptance, out.notes} {
		if f != nil {
			if used[f.ID] {
				return out, githubFailure("conflict", "workflow fields must resolve to distinct project fields")
			}
			used[f.ID] = true
		}
	}
	if out.priority != nil {
		for n, v := range cfg.PriorityOrder {
			o, e := workflowOption(*out.priority, v)
			if e != nil {
				return out, e
			}
			if _, ok := out.priorityRank[o.ID]; ok {
				return out, githubFailure("conflict", "duplicate resolved priority")
			}
			out.priorityRank[o.ID] = n
		}
	}
	return out, nil
}

type GitHubWorkflowScope struct {
	GitHubProjectRef
	Repository string `json:"repository,omitempty" jsonschema:"Optional authorized repository scope; default all allowed repositories in organization"`
	MaxItems   int    `json:"max_items,omitempty" jsonschema:"Maximum project items inspected, default 100, maximum 500"`
}
type GitHubWorkflowNextInput struct {
	GitHubWorkflowScope
	Limit     int    `json:"limit,omitempty"`
	Assignee  string `json:"assignee,omitempty" jsonschema:"Default unassigned (none); * includes all assignments; otherwise GitHub login"`
	Milestone string `json:"milestone,omitempty" jsonschema:"Exact milestone title, case-insensitive"`
	Iteration string `json:"iteration,omitempty" jsonschema:"Iteration name or ID"`
}
type workflowItem struct {
	ID       string `json:"id"`
	Archived bool   `json:"isArchived"`
	Type     string `json:"type"`
	Content  *struct {
		Typename   string `json:"__typename"`
		ID         string `json:"id"`
		Number     int    `json:"number"`
		Repository struct {
			Name string `json:"nameWithOwner"`
		} `json:"repository"`
	} `json:"content"`
}

const workflowItemSelection = "id isArchived type content { __typename ... on Issue{id number repository{nameWithOwner}} ... on PullRequest{id number repository{nameWithOwner}} ... on DraftIssue{id} }"

func (g githubProjectClient) workflowItems(ctx context.Context, in GitHubWorkflowScope, pid string) ([]workflowItem, int, bool, error) {
	max := in.MaxItems
	if max == 0 {
		max = 100
	}
	if max < 1 || max > 500 {
		return nil, 0, false, githubFailure("invalid_argument", "max_items must be 1-500")
	}
	all := []workflowItem{}
	seen, seenContent, cursors := map[string]bool{}, map[string]bool{}, map[string]bool{}
	cursor := ""
	total := -1
	for p := 0; p < 10; p++ {
		limit := min(50, max-len(all))
		if limit <= 0 {
			return all, total, false, nil
		}
		result, e := g.page(ctx, GitHubProjectPageInput{GitHubProjectRef: in.GitHubProjectRef, GitHubProjectPage: GitHubProjectPage{Limit: limit, Cursor: cursor}}, "items", workflowItemSelection)
		if e != nil {
			return all, total, false, e
		}
		if githubString(result.Data["id"]) != pid {
			return all, total, false, githubFailure("conflict", "project identity changed")
		}
		var conn struct {
			Nodes      []workflowItem `json:"nodes"`
			PageInfo   syncPageInfo   `json:"pageInfo"`
			TotalCount *int           `json:"totalCount"`
		}
		if e = syncDecode(result.Data["items"], &conn); e != nil || conn.Nodes == nil || conn.TotalCount == nil || *conn.TotalCount < 0 || len(conn.Nodes) > limit {
			return all, total, false, githubFailure("invalid_response", "invalid project item page")
		}
		if total < 0 {
			total = *conn.TotalCount
		}
		if total != *conn.TotalCount {
			return all, total, false, githubFailure("conflict", "project membership changed during pagination")
		}
		for _, item := range conn.Nodes {
			if !githubID(item.ID) || seen[item.ID] {
				return all, total, false, githubFailure("conflict", "duplicate or invalid project item")
			}
			seen[item.ID] = true
			if item.Content != nil && githubID(item.Content.ID) {
				if seenContent[item.Content.ID] {
					return all, total, false, githubFailure("conflict", "duplicate project content")
				}
				seenContent[item.Content.ID] = true
			}
			all = append(all, item)
		}
		var next bool
		cursor, next, e = syncNext(conn.PageInfo, cursors)
		if e != nil {
			return all, total, false, e
		}
		if !next {
			if len(all) != total {
				return all, total, false, githubFailure("scan_incomplete", "project item count changed")
			}
			return all, total, true, nil
		}
		if len(conn.Nodes) == 0 {
			return all, total, false, githubFailure("invalid_response", "empty project page has a next cursor")
		}
	}
	return all, total, false, nil
}

type workflowIssue struct {
	GitHubIssueIdentity
	UpdatedAt string                   `json:"updated_at"`
	Assignees []string                 `json:"assignees"`
	Milestone *GitHubWorkflowMilestone `json:"milestone,omitempty"`
}
type GitHubWorkflowMilestone struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
}

func (g githubProjectClient) workflowIssue(ctx context.Context, ref GitHubIssueRef, write bool) (workflowIssue, error) {
	out := workflowIssue{Assignees: []string{}}
	path, e := ref.path(g.config, write)
	if e != nil {
		return out, e
	}
	var raw struct {
		githubIssueWire
		UpdatedAt string `json:"updated_at"`
		Assignees []struct {
			Login string `json:"login"`
		} `json:"assignees"`
		Milestone *GitHubWorkflowMilestone `json:"milestone"`
	}
	if _, e = g.rest(ctx, http.MethodGet, path, nil, nil, &raw); e != nil {
		return out, e
	}
	i, e := g.issueIdentity(raw.githubIssueWire)
	if e != nil {
		return out, e
	}
	if i.ref().key() != ref.key() {
		return out, githubFailure("invalid_response", "issue identity mismatch")
	}
	out.GitHubIssueIdentity = i
	out.Milestone = raw.Milestone
	out.UpdatedAt = raw.UpdatedAt
	for _, a := range raw.Assignees {
		if a.Login == "" {
			return out, githubFailure("invalid_response", "invalid issue assignee")
		}
		out.Assignees = append(out.Assignees, a.Login)
	}
	if raw.Assignees == nil {
		return out, githubFailure("invalid_response", "missing issue assignees")
	}
	return out, nil
}

type GitHubWorkflowPR struct {
	ID             string `json:"id"`
	Repository     string `json:"repository"`
	Number         int    `json:"number"`
	State          string `json:"state"`
	Merged         bool   `json:"merged"`
	ReviewDecision string `json:"review_decision,omitempty"`
	HeadOID        string `json:"head_oid,omitempty"`
	CheckState     string `json:"check_state,omitempty"`
}

func workflowValidOID(oid string) bool {
	if len(oid) != 40 && len(oid) != 64 {
		return false
	}
	_, e := hex.DecodeString(oid)
	return e == nil
}
func (g githubProjectClient) workflowPRs(ctx context.Context, i GitHubIssueIdentity) ([]GitHubWorkflowPR, error) {
	if e := g.config.authorizeRepository(i.Repository, false); e != nil {
		return nil, e
	}
	const query = "query($id:ID!,$after:String){node(id:$id){... on Issue{id repository{nameWithOwner} closedByPullRequestsReferences(first:50,after:$after,includeClosedPrs:true){" + githubPageInfo + " nodes{id number state merged reviewDecision headRefOid commits(last:1){nodes{commit{oid statusCheckRollup{state}}}} repository{nameWithOwner}}}}}}"
	out := []GitHubWorkflowPR{}
	seen, cursors := map[string]bool{}, map[string]bool{}
	cursor := ""
	total := -1
	for p := 0; p < 10; p++ {
		var after any
		if cursor != "" {
			after = cursor
		}
		d, e := g.call(ctx, query, map[string]any{"id": i.NodeID, "after": after})
		if e != nil {
			return nil, e
		}
		var n struct {
			ID         string `json:"id"`
			Repository struct {
				Name string `json:"nameWithOwner"`
			} `json:"repository"`
			PRs *struct {
				Nodes []struct {
					ID             string  `json:"id"`
					Number         int     `json:"number"`
					State          string  `json:"state"`
					Merged         *bool   `json:"merged"`
					ReviewDecision *string `json:"reviewDecision"`
					HeadOID        string  `json:"headRefOid"`
					Commits        struct {
						Nodes []struct {
							Commit struct {
								OID    string `json:"oid"`
								Rollup *struct {
									State string `json:"state"`
								} `json:"statusCheckRollup"`
							} `json:"commit"`
						} `json:"nodes"`
					} `json:"commits"`
					Repository struct {
						Name string `json:"nameWithOwner"`
					} `json:"repository"`
				} `json:"nodes"`
				PageInfo   syncPageInfo `json:"pageInfo"`
				TotalCount *int         `json:"totalCount"`
			} `json:"closedByPullRequestsReferences"`
		}
		if e = syncDecode(d["node"], &n); e != nil || n.ID != i.NodeID || !strings.EqualFold(n.Repository.Name, i.Repository) || n.PRs == nil || n.PRs.Nodes == nil || n.PRs.TotalCount == nil || *n.PRs.TotalCount < 0 {
			return nil, githubFailure("scan_incomplete", "linked pull request evidence is incomplete")
		}
		if total < 0 {
			total = *n.PRs.TotalCount
		}
		if total != *n.PRs.TotalCount {
			return nil, githubFailure("conflict", "linked pull requests changed during pagination")
		}
		for _, v := range n.PRs.Nodes {
			if !githubID(v.ID) || v.Number < 1 || seen[v.ID] || v.Merged == nil || (v.State != "OPEN" && v.State != "CLOSED" && v.State != "MERGED") || (*v.Merged != (v.State == "MERGED")) {
				return nil, githubFailure("invalid_response", "invalid linked pull request evidence")
			}
			if e = g.config.authorizeRepository(v.Repository.Name, false); e != nil {
				return nil, githubFailure("permission_denied", "linked pull request is outside authorized repositories")
			}
			seen[v.ID] = true
			decision := ""
			if v.ReviewDecision != nil {
				decision = *v.ReviewDecision
			}
			pr := GitHubWorkflowPR{ID: v.ID, Repository: v.Repository.Name, Number: v.Number, State: v.State, Merged: *v.Merged, ReviewDecision: decision, HeadOID: v.HeadOID}
			// Only accept the rollup for the actual PR head, not an earlier
			// successful commit or a merge commit from a different branch.
			if workflowValidOID(v.HeadOID) && len(v.Commits.Nodes) == 1 && v.Commits.Nodes[0].Commit.OID == v.HeadOID && v.Commits.Nodes[0].Commit.Rollup != nil {
				switch state := v.Commits.Nodes[0].Commit.Rollup.State; state {
				case "SUCCESS", "FAILURE", "ERROR", "EXPECTED", "PENDING":
					pr.CheckState = state
				}
			}
			out = append(out, pr)
		}
		var next bool
		cursor, next, e = syncNext(n.PRs.PageInfo, cursors)
		if e != nil {
			return nil, e
		}
		if !next {
			if len(out) != total {
				return nil, githubFailure("scan_incomplete", "linked pull request list incomplete")
			}
			return out, nil
		}
	}
	return nil, githubFailure("scan_incomplete", "linked pull request list exceeds limit")
}

type GitHubWorkflowReason struct {
	Code    string           `json:"code"`
	Message string           `json:"message"`
	Issues  []GitHubIssueRef `json:"issues,omitempty"`
}
type GitHubWorkflowTask struct {
	Issue             GitHubIssueIdentity      `json:"issue"`
	ItemID            string                   `json:"item_id"`
	Status            string                   `json:"status,omitempty"`
	StatusID          string                   `json:"status_id,omitempty"`
	Category          string                   `json:"category,omitempty"`
	Priority          string                   `json:"priority,omitempty"`
	PriorityID        string                   `json:"priority_id,omitempty"`
	Iteration         string                   `json:"iteration,omitempty"`
	IterationID       string                   `json:"iteration_id,omitempty"`
	Assignees         []string                 `json:"assignees"`
	Milestone         *GitHubWorkflowMilestone `json:"milestone,omitempty"`
	Children          []GitHubIssueRef         `json:"children"`
	BlockedBy         []GitHubIssueRef         `json:"blocked_by"`
	LinkedPRs         []GitHubWorkflowPR       `json:"linked_pull_requests"`
	EvidenceComplete  bool                     `json:"evidence_complete"`
	ExternalBlocked   bool                     `json:"external_blocked"`
	AcceptancePresent bool                     `json:"acceptance_present"`
	IssueUpdatedAt    string                   `json:"issue_updated_at,omitempty"`
	Stale             bool                     `json:"stale"`
	Inconsistencies   []GitHubWorkflowReason   `json:"inconsistencies,omitempty"`
	Leaf              bool                     `json:"leaf"`
	Completed         bool                     `json:"completed"`
	Eligible          bool                     `json:"eligible"`
	Reasons           []GitHubWorkflowReason   `json:"reasons"`
	Error             *GitHubAPIError          `json:"error,omitempty"`
	values            map[string]map[string]any
}

func (t *GitHubWorkflowTask) reason(code, msg string, refs ...GitHubIssueRef) {
	t.Reasons = append(t.Reasons, GitHubWorkflowReason{Code: code, Message: msg, Issues: refs})
}
func workflowValue(values map[string]map[string]any, f *syncFieldDefinition, key string) string {
	if f == nil {
		return ""
	}
	return githubString(values[f.ID][key])
}
func workflowOptionName(f *syncFieldDefinition, id string) string {
	if f != nil {
		for _, o := range f.Options {
			if o.ID == id {
				return o.Name
			}
		}
	}
	return ""
}
func workflowIterationName(f *syncFieldDefinition, id string) string {
	if f != nil {
		for _, v := range append(append([]syncIteration{}, f.Configuration.Iterations...), f.Configuration.CompletedIterations...) {
			if v.ID == id {
				return v.Title
			}
		}
	}
	return ""
}
func workflowRefs(items []GitHubIssueIdentity) []GitHubIssueRef {
	out := []GitHubIssueRef{}
	for _, i := range items {
		out = append(out, i.ref())
	}
	return out
}
func workflowOpenPR(t GitHubWorkflowTask) bool {
	for _, pr := range t.LinkedPRs {
		if pr.State == "OPEN" {
			return true
		}
	}
	return false
}
func workflowMergedPR(t GitHubWorkflowTask) bool {
	for _, pr := range t.LinkedPRs {
		if pr.Merged {
			return true
		}
	}
	return false
}

// Completion evidence is scoped to native linked PRs. Every merged PR
// must satisfy any configured check/review policy; one good PR cannot
// conceal another merged PR with missing or failing evidence.
func workflowPRQualified(t GitHubWorkflowTask, checks, review bool) bool {
	if !workflowMergedPR(t) || workflowOpenPR(t) {
		return false
	}
	for _, pr := range t.LinkedPRs {
		if !pr.Merged {
			continue
		}
		if checks && pr.CheckState != "SUCCESS" || review && pr.ReviewDecision != "APPROVED" {
			return false
		}
	}
	return true
}
func workflowDoneEvidence(t GitHubWorkflowTask, p resolvedWorkflow) bool {
	return t.Issue.completed() && len(t.BlockedBy) == 0 && !t.ExternalBlocked && !workflowOpenPR(t) && (!p.doneAcceptance || t.AcceptancePresent) && (!p.donePR || workflowPRQualified(t, p.doneChecks, p.doneReview))
}
func (t *GitHubWorkflowTask) inconsistent(code, msg string) {
	t.Inconsistencies = append(t.Inconsistencies, GitHubWorkflowReason{Code: code, Message: msg})
}

type workflowReader struct {
	g         githubProjectClient
	policy    resolvedWorkflow
	projectID string
	children  map[string][]GitHubIssueIdentity
	blockers  map[string][]GitHubIssueIdentity
	parents   map[string]*GitHubIssueIdentity
}

func newWorkflowReader(g githubProjectClient, p resolvedWorkflow, pid string) *workflowReader {
	return &workflowReader{g: g, policy: p, projectID: pid, children: map[string][]GitHubIssueIdentity{}, blockers: map[string][]GitHubIssueIdentity{}, parents: map[string]*GitHubIssueIdentity{}}
}
func (r *workflowReader) childIssues(ctx context.Context, ref GitHubIssueRef) ([]GitHubIssueIdentity, error) {
	if items, ok := r.children[ref.key()]; ok {
		return items, nil
	}
	if len(r.children) >= 500 {
		return nil, githubFailure("scan_incomplete", "hierarchy inspection exceeds 500 nodes")
	}
	children, e := r.g.allRelated(ctx, ref, "/sub_issues")
	if e != nil {
		return nil, e
	}
	r.children[ref.key()] = children
	return children, nil
}

func (r *workflowReader) blockingRefs(ctx context.Context, root GitHubIssueIdentity) ([]GitHubIssueRef, error) {
	out := []GitHubIssueRef{}
	done, active, reported := map[int64]bool{}, map[int64]bool{}, map[int64]bool{}
	var walk func(GitHubIssueIdentity) error
	walk = func(i GitHubIssueIdentity) error {
		if active[i.ID] {
			return githubFailure("conflict", "cycle in blocking dependency graph")
		}
		if done[i.ID] {
			return nil
		}
		if len(done)+len(active) >= 500 {
			return githubFailure("scan_incomplete", "dependency graph exceeds 500 nodes")
		}
		active[i.ID] = true
		children, ok := r.blockers[i.ref().key()]
		if !ok {
			if len(r.blockers) >= 500 {
				return githubFailure("scan_incomplete", "dependency inspection exceeds 500 nodes")
			}
			var e error
			children, e = r.g.allRelated(ctx, i.ref(), "/dependencies/blocked_by")
			if e != nil {
				return e
			}
			r.blockers[i.ref().key()] = children
		}
		for _, v := range children {
			if !v.completed() && !reported[v.ID] {
				out = append(out, v.ref())
				reported[v.ID] = true
			}
			if e := walk(v); e != nil {
				return e
			}
		}
		delete(active, i.ID)
		done[i.ID] = true
		return nil
	}
	if e := walk(root); e != nil {
		return out, e
	}
	return out, nil
}
func (r *workflowReader) ancestorBlockers(ctx context.Context, i GitHubIssueIdentity) ([]GitHubIssueRef, error) {
	out := []GitHubIssueRef{}
	seen := map[int64]bool{i.ID: true}
	for depth := 0; depth < 8; depth++ {
		parent, ok := r.parents[i.ref().key()]
		if !ok {
			var e error
			parent, e = r.g.parentIssue(ctx, i.ref())
			if e != nil {
				return nil, e
			}
			r.parents[i.ref().key()] = parent
		}
		if parent == nil {
			return out, nil
		}
		if seen[parent.ID] {
			return nil, githubFailure("conflict", "cycle in issue parent ancestry")
		}
		seen[parent.ID] = true
		blockers, e := r.blockingRefs(ctx, *parent)
		if e != nil {
			return nil, e
		}
		blocked := parent.State != "open" || len(blockers) > 0
		membership, e := r.g.syncMembership(ctx, *parent, r.projectID)
		if e != nil {
			return nil, e
		}
		if membership != nil {
			if membership.Archived {
				blocked = true
			} else {
				values, e := r.g.syncFieldValues(ctx, r.projectID, *parent, membership.ID)
				if e != nil {
					return nil, e
				}
				status := workflowValue(values, &r.policy.status, "singleSelectOptionId")
				if r.policy.category[status] == "blocked" || r.policy.category[status] == "done" || r.policy.category[status] == "" || strings.TrimSpace(workflowValue(values, r.policy.blocker, "text")) != "" {
					blocked = true
				}
			}
		}
		if blocked {
			out = append(out, parent.ref())
		}
		i = *parent
	}
	return nil, githubFailure("scan_incomplete", "parent ancestry exceeds eight levels")
}

type GitHubWorkflowProgress struct {
	LeafTasks       int  `json:"leaf_tasks"`
	CompletedLeaves int  `json:"completed_leaves"`
	Complete        bool `json:"complete"`
}

func (r *workflowReader) descendants(ctx context.Context, root GitHubIssueIdentity) (GitHubWorkflowProgress, []GitHubIssueRef, error) {
	out := GitHubWorkflowProgress{}
	unfinished := []GitHubIssueRef{}
	seen := map[int64]bool{}
	var walk func(GitHubIssueIdentity, int) error
	walk = func(i GitHubIssueIdentity, depth int) error {
		if depth > 8 || len(seen) >= 500 {
			return githubFailure("scan_incomplete", "hierarchy exceeds inspection bounds")
		}
		if seen[i.ID] {
			return githubFailure("conflict", "cycle or duplicate in issue hierarchy")
		}
		seen[i.ID] = true
		children, e := r.childIssues(ctx, i.ref())
		if e != nil {
			return e
		}
		if len(children) == 0 {
			if depth > 0 {
				out.LeafTasks++
				if i.completed() {
					out.CompletedLeaves++
				} else {
					unfinished = append(unfinished, i.ref())
				}
			}
			return nil
		}
		// A closed parent with incomplete descendants is never completion evidence.
		if depth > 0 && !i.completed() {
			unfinished = append(unfinished, i.ref())
		}
		for _, child := range children {
			if e = walk(child, depth+1); e != nil {
				return e
			}
		}
		return nil
	}
	if e := walk(root, 0); e != nil {
		return out, unfinished, e
	}
	out.Complete = true
	return out, unfinished, nil
}
func (r *workflowReader) task(ctx context.Context, ref GitHubIssueRef, itemID, nodeID string, write bool) (GitHubWorkflowTask, error) {
	t := GitHubWorkflowTask{ItemID: itemID, Assignees: []string{}, Children: []GitHubIssueRef{}, BlockedBy: []GitHubIssueRef{}, LinkedPRs: []GitHubWorkflowPR{}, Reasons: []GitHubWorkflowReason{}}
	i, e := r.g.workflowIssue(ctx, ref, write)
	if e != nil {
		return t, e
	}
	if nodeID != "" && i.NodeID != nodeID {
		return t, githubFailure("conflict", "project issue identity changed")
	}
	t.Issue = i.GitHubIssueIdentity
	t.Assignees = i.Assignees
	t.Milestone = i.Milestone
	t.IssueUpdatedAt = i.UpdatedAt
	if itemID == "" {
		m, e := r.g.syncMembership(ctx, i.GitHubIssueIdentity, r.projectID)
		if e != nil {
			return t, e
		}
		if m == nil || m.Archived {
			return t, githubFailure("conflict", "issue is not an active item in target project")
		}
		itemID = m.ID
		t.ItemID = itemID
	}
	values, e := r.g.syncFieldValues(ctx, r.projectID, i.GitHubIssueIdentity, itemID)
	if e != nil {
		return t, e
	}
	t.values = values
	p := r.policy
	t.StatusID = workflowValue(values, &p.status, "singleSelectOptionId")
	t.Status = p.statusName[t.StatusID]
	t.Category = p.category[t.StatusID]
	t.PriorityID = workflowValue(values, p.priority, "singleSelectOptionId")
	t.Priority = workflowOptionName(p.priority, t.PriorityID)
	t.IterationID = workflowValue(values, p.iteration, "iterationId")
	t.Iteration = workflowIterationName(p.iteration, t.IterationID)
	t.ExternalBlocked = strings.TrimSpace(workflowValue(values, p.blocker, "text")) != ""
	t.AcceptancePresent = strings.TrimSpace(workflowValue(values, p.acceptance, "text")) != ""
	children, e := r.childIssues(ctx, ref)
	if e != nil {
		return t, e
	}
	t.Children = workflowRefs(children)
	t.Leaf = len(children) == 0
	t.BlockedBy, e = r.blockingRefs(ctx, i.GitHubIssueIdentity)
	if e != nil {
		return t, e
	}
	if t.Issue.State == "open" {
		ancestors, x := r.ancestorBlockers(ctx, i.GitHubIssueIdentity)
		if x != nil {
			return t, x
		}
		if len(ancestors) > 0 {
			t.reason("ancestor_blocked", "an ancestor is closed, blocked, or has unresolved prerequisites", ancestors...)
		}
	}
	t.LinkedPRs, e = r.g.workflowPRs(ctx, i.GitHubIssueIdentity)
	if e != nil {
		return t, e
	}
	t.EvidenceComplete = true
	if t.Category == "" {
		t.reason("unmapped_status", "project status is missing or not mapped by workflow")
	}
	if t.Category != "ready" {
		t.reason("status_not_ready", "project status is not in the ready category")
	}
	if i.State != "open" {
		t.reason("issue_not_open", "repository issue is not open")
	}
	if !t.Leaf {
		t.reason("parent_task", "parent/feature is not an independently selectable leaf task", t.Children...)
	}
	if len(t.BlockedBy) > 0 {
		t.reason("dependency_blocked", "unresolved blocking issues", t.BlockedBy...)
	}
	if t.ExternalBlocked {
		t.reason("external_blocked", "configured external blocker field is nonempty")
	}
	if workflowOpenPR(t) {
		t.reason("work_in_progress", "an open linked pull request already exists")
	}
	t.Eligible = len(t.Reasons) == 0
	t.Completed = t.Leaf && t.Category == "done" && workflowDoneEvidence(t, p)
	if t.Category == "" {
		t.inconsistent("unmapped_status", "project status is absent or unmapped")
	}
	if t.Category == "done" && !workflowDoneEvidence(t, p) {
		t.inconsistent("inconsistent_done", "Done status lacks completed issue or required evidence")
		if t.Leaf {
			t.reason("inconsistent_done", "Done status lacks completed issue or required completion evidence")
		}
	}
	if i.State == "closed" && t.Category != "done" {
		t.inconsistent("closed_issue_not_done", "closed issue has a non-Done project status; closure reason must be verified")
	}
	if t.Category == "ready" && workflowOpenPR(t) {
		t.inconsistent("ready_with_open_pr", "ready task already has an open linked pull request")
	}
	if p.staleAfterDays > 0 && i.State == "open" && (t.Category == "in_progress" || t.Category == "in_review" || t.Category == "blocked") {
		updated, e := time.Parse(time.RFC3339, i.UpdatedAt)
		if e != nil || updated.After(time.Now().Add(time.Minute)) {
			t.EvidenceComplete = false
			return t, githubFailure("invalid_response", "issue activity timestamp unavailable or invalid")
		}
		t.Stale = time.Since(updated) >= time.Duration(p.staleAfterDays)*24*time.Hour
	}
	return t, nil
}

func workflowScopeOK(g githubProjectClient, in GitHubWorkflowScope) error {
	if len(g.config.Repositories) == 0 {
		return githubFailure("permission_denied", "workflow requires explicit repository allowlist")
	}
	if e := g.config.authorize(in.Organization, false); e != nil {
		return githubFailure("permission_denied", e.Error())
	}
	if in.ProjectNumber < 1 || in.ProjectNumber > 2147483647 {
		return githubFailure("invalid_argument", "invalid project number")
	}
	if in.Repository != "" {
		if e := g.config.authorizeRepository(in.Repository, false); e != nil {
			return e
		}
		o, _, _ := githubRepoParts(in.Repository)
		if !strings.EqualFold(o, in.Organization) {
			return githubFailure("permission_denied", "repository must belong to project organization")
		}
	}
	return nil
}

type GitHubWorkflowGroup struct {
	Key       string `json:"key"`
	Total     int    `json:"total"`
	Completed int    `json:"completed"`
}
type GitHubWorkflowQualifiedProgress struct {
	LeafTasks         int      `json:"leaf_tasks"`
	VerifiedLeaves    int      `json:"verified_leaves"`
	CompletedLeaves   int      `json:"completed_leaves"`
	UnverifiedLeaves  int      `json:"unverified_leaves"`
	Complete          bool     `json:"complete"`
	CompletionPercent *float64 `json:"completion_percent,omitempty"`
}

// Native hierarchy counts cover all descendants. Qualified counts only use
// identity-matched evidence from this project snapshot; an absent/archived/
// out-of-scope child is explicitly unverified, never counted as completed.
func (r *workflowReader) qualifiedProgress(ctx context.Context, root GitHubIssueIdentity, tasks map[string]GitHubWorkflowTask) (GitHubWorkflowQualifiedProgress, error) {
	out := GitHubWorkflowQualifiedProgress{}
	seen := map[int64]bool{}
	var walk func(GitHubIssueIdentity, int) error
	walk = func(i GitHubIssueIdentity, depth int) error {
		if depth > 8 || len(seen) >= 500 || seen[i.ID] {
			return githubFailure("scan_incomplete", "invalid or oversized descendant hierarchy")
		}
		seen[i.ID] = true
		children, e := r.childIssues(ctx, i.ref())
		if e != nil {
			return e
		}
		if len(children) == 0 && depth > 0 {
			out.LeafTasks++
			t, ok := tasks[i.ref().key()]
			if !ok || !t.EvidenceComplete || !t.Leaf || t.Issue.ID != i.ID || t.Issue.NodeID != i.NodeID || t.Issue.State != i.State || t.Issue.completed() != i.completed() {
				out.UnverifiedLeaves++
				return nil
			}
			out.VerifiedLeaves++
			if t.Completed {
				out.CompletedLeaves++
			}
			return nil
		}
		for _, child := range children {
			if e := walk(child, depth+1); e != nil {
				return e
			}
		}
		return nil
	}
	if e := walk(root, 0); e != nil {
		return out, e
	}
	out.Complete = out.UnverifiedLeaves == 0
	if out.Complete && out.LeafTasks > 0 {
		percent := float64(out.CompletedLeaves) * 100 / float64(out.LeafTasks)
		out.CompletionPercent = &percent
	}
	return out, nil
}

type GitHubWorkflowParentProgress struct {
	Issue       GitHubIssueIdentity             `json:"issue"`
	Progress    GitHubWorkflowProgress          `json:"native_descendant_progress"`
	Outstanding []GitHubIssueRef                `json:"outstanding_descendants"`
	Error       *GitHubAPIError                 `json:"error,omitempty"`
	Qualified   GitHubWorkflowQualifiedProgress `json:"qualified_project_leaf_progress"`
}
type GitHubWorkflowSummaryOutput struct {
	ProjectID                        string                         `json:"project_id,omitempty"`
	Repository                       string                         `json:"repository,omitempty"`
	Complete                         bool                           `json:"complete"`
	ProjectItemCount                 int                            `json:"project_item_count"`
	InspectedItems                   int                            `json:"inspected_items"`
	ExcludedItems                    int                            `json:"excluded_items"`
	UnverifiedItems                  int                            `json:"unverified_items"`
	TotalTasks                       int                            `json:"total_tasks"`
	CompletedTasks                   int                            `json:"completed_tasks"`
	RemainingTasks                   int                            `json:"remaining_tasks"`
	ReadyTasks                       int                            `json:"ready_tasks"`
	InProgressTasks                  int                            `json:"in_progress_tasks"`
	BlockedTasks                     int                            `json:"blocked_tasks"`
	PullRequestsAwaitingVerification int                            `json:"pull_requests_awaiting_verification"`
	InconsistentItems                int                            `json:"inconsistent_items"`
	StaleItems                       int                            `json:"stale_items"`
	CompletionPercent                *float64                       `json:"completion_percent,omitempty"`
	ByMilestone                      []GitHubWorkflowGroup          `json:"by_milestone"`
	ByIteration                      []GitHubWorkflowGroup          `json:"by_iteration"`
	ByParent                         []GitHubWorkflowParentProgress `json:"by_parent"`
	Tasks                            []GitHubWorkflowTask           `json:"tasks"`
	Error                            *GitHubAPIError                `json:"scan_error,omitempty"`
}

func workflowGroupAdd(groups map[string]*GitHubWorkflowGroup, key string, complete bool) {
	v := groups[key]
	if v == nil {
		v = &GitHubWorkflowGroup{Key: key}
		groups[key] = v
	}
	v.Total++
	if complete {
		v.Completed++
	}
}
func workflowGroups(m map[string]*GitHubWorkflowGroup) []GitHubWorkflowGroup {
	out := []GitHubWorkflowGroup{}
	for _, v := range m {
		out = append(out, *v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}
func workflowHasReason(t GitHubWorkflowTask, code string) bool {
	for _, r := range t.Reasons {
		if r.Code == code {
			return true
		}
	}
	return false
}
func workflowSnapshot(ctx context.Context, c Config, in GitHubWorkflowScope) (GitHubWorkflowSummaryOutput, resolvedWorkflow, error) {
	out := GitHubWorkflowSummaryOutput{Repository: in.Repository, Tasks: []GitHubWorkflowTask{}, ByParent: []GitHubWorkflowParentProgress{}, ByMilestone: []GitHubWorkflowGroup{}, ByIteration: []GitHubWorkflowGroup{}}
	g := newGitHubProjectClient(c.GitHubProjects)
	var p resolvedWorkflow
	if e := workflowScopeOK(g, in); e != nil {
		return out, p, e
	}
	project, e := g.project(ctx, in.GitHubProjectRef, false)
	if e != nil {
		return out, p, e
	}
	pid := githubString(project["id"])
	out.ProjectID = pid
	p, e = g.workflow(ctx, in.GitHubProjectRef, pid)
	if e != nil {
		return out, p, e
	}
	r := newWorkflowReader(g, p, pid)
	items, total, complete, scanErr := g.workflowItems(ctx, in, pid)
	out.ProjectItemCount = max(0, total)
	out.InspectedItems = len(items)
	out.Complete = complete && scanErr == nil
	if closed, _ := project["closed"].(bool); closed {
		out.Complete = false
		out.Error = githubErrorDetails(githubFailure("conflict", "project is closed"), "project")
	}
	if scanErr != nil {
		out.Error = githubErrorDetails(scanErr, "project_items")
	}
	if !complete && out.Error == nil {
		out.Error = githubErrorDetails(githubFailure("scan_incomplete", "project exceeds max_items or pagination bounds"), "project_items")
	}
	milestones, iterations := map[string]*GitHubWorkflowGroup{}, map[string]*GitHubWorkflowGroup{}
	for _, item := range items {
		if ctx.Err() != nil {
			out.Complete = false
			out.Error = githubErrorDetails(githubFailure("cancelled", "workflow scan cancelled"), "project_items")
			break
		}
		if item.Archived {
			out.ExcludedItems++
			continue
		}
		if item.Content == nil || !githubID(item.Content.ID) {
			out.UnverifiedItems++
			out.Complete = false
			continue
		}
		if item.Content.Typename != "Issue" {
			if item.Content.Typename == "PullRequest" || item.Content.Typename == "DraftIssue" {
				out.ExcludedItems++
			} else {
				out.UnverifiedItems++
				out.Complete = false
			}
			continue
		}
		repo := item.Content.Repository.Name
		if in.Repository != "" && !strings.EqualFold(in.Repository, repo) {
			out.ExcludedItems++
			continue
		}
		owner, _, err := githubRepoParts(repo)
		if err != nil || !strings.EqualFold(owner, in.Organization) || g.config.authorizeRepository(repo, false) != nil {
			out.UnverifiedItems++
			out.Complete = false
			continue
		}
		ref := GitHubIssueRef{GitHubRepositoryRef: GitHubRepositoryRef{Repository: repo}, Number: item.Content.Number}
		t, err := r.task(ctx, ref, item.ID, item.Content.ID, false)
		if err != nil {
			t.Error = githubErrorDetails(err, "inspect_task")
			t.Eligible = false
			t.EvidenceComplete = false
			out.UnverifiedItems++
			out.Complete = false
			// No unverified issue identities are exposed if identity validation failed.
			if t.Issue.ID == 0 {
				continue
			}
		}
		out.Tasks = append(out.Tasks, t)
		if !t.EvidenceComplete {
			continue
		}
		if t.Stale {
			out.StaleItems++
		}
		if len(t.Inconsistencies) > 0 {
			out.InconsistentItems++
		}
		if !t.Leaf {
			progress, unfinished, x := r.descendants(ctx, t.Issue)
			row := GitHubWorkflowParentProgress{Issue: t.Issue, Progress: progress, Outstanding: unfinished}
			if x != nil {
				row.Error = githubErrorDetails(x, "inspect_descendants")
				out.Complete = false
			}
			if t.Category == "done" && x == nil {
				pending, e := r.verifyDescendants(ctx, t.Issue)
				if e != nil {
					row.Error = githubErrorDetails(e, "verify_descendant_workflow")
					out.Complete = false
					x = e
				} else if len(pending) > 0 {
					row.Outstanding = pending
					unfinished = pending
				}
			}
			if t.Category == "done" && (x != nil || len(unfinished) > 0) {
				if len(t.Inconsistencies) == 0 {
					out.InconsistentItems++
				}
				t.inconsistent("children_incomplete", "Done parent has incomplete descendant evidence")
				out.Tasks[len(out.Tasks)-1] = t
			}
			out.ByParent = append(out.ByParent, row)
			continue
		}
		out.TotalTasks++
		if t.Completed {
			out.CompletedTasks++
		}
		if t.Eligible {
			out.ReadyTasks++
		}
		if t.Category == "in_progress" {
			out.InProgressTasks++
		}
		if t.Category == "blocked" || t.ExternalBlocked || len(t.BlockedBy) > 0 || workflowHasReason(t, "ancestor_blocked") {
			out.BlockedTasks++
		}
		if workflowOpenPR(t) || (t.Category == "in_review" && !workflowPRQualified(t, p.doneChecks, p.doneReview)) || (t.Category == "done" && p.donePR && !workflowPRQualified(t, p.doneChecks, p.doneReview)) {
			out.PullRequestsAwaitingVerification++
		}
		m := "unassigned"
		if t.Milestone != nil {
			m = t.Issue.Repository + fmt.Sprint("#", t.Milestone.Number, " ", t.Milestone.Title)
		}
		it := t.Iteration
		if it == "" {
			it = "unassigned"
		}
		workflowGroupAdd(milestones, m, t.Completed)
		workflowGroupAdd(iterations, it, t.Completed)
	}
	byIssue := map[string]GitHubWorkflowTask{}
	for _, t := range out.Tasks {
		byIssue[t.Issue.ref().key()] = t
	}
	for n := range out.ByParent {
		row := &out.ByParent[n]
		qualified, e := r.qualifiedProgress(ctx, row.Issue, byIssue)
		row.Qualified = qualified
		if e != nil {
			if row.Error == nil {
				row.Error = githubErrorDetails(e, "qualified_descendant_progress")
			}
			out.Complete = false
		}
	}
	out.RemainingTasks = out.TotalTasks - out.CompletedTasks
	out.ByMilestone = workflowGroups(milestones)
	out.ByIteration = workflowGroups(iterations)
	if out.Complete && out.TotalTasks > 0 {
		percent := float64(out.CompletedTasks) * 100 / float64(out.TotalTasks)
		out.CompletionPercent = &percent
	}
	if !out.Complete && out.Error == nil {
		out.Error = githubErrorDetails(githubFailure("scan_incomplete", "one or more project items or relationships could not be verified"), "project_summary")
	}
	return out, p, nil
}
func githubProjectWorkflowSummary(ctx context.Context, c Config, in GitHubWorkflowScope) (GitHubWorkflowSummaryOutput, error) {
	out, _, e := workflowSnapshot(ctx, c, in)
	return out, e
}

type GitHubWorkflowExclusion struct {
	Issue   GitHubIssueIdentity    `json:"issue"`
	Reasons []GitHubWorkflowReason `json:"reasons"`
	Error   *GitHubAPIError        `json:"error,omitempty"`
}
type GitHubWorkflowNextOutput struct {
	ProjectID       string                    `json:"project_id,omitempty"`
	Complete        bool                      `json:"complete"`
	Tasks           []GitHubWorkflowTask      `json:"tasks"`
	Excluded        []GitHubWorkflowExclusion `json:"excluded"`
	EligibleCount   int                       `json:"eligible_count"`
	UnverifiedItems int                       `json:"unverified_items"`
	Error           *GitHubAPIError           `json:"scan_error,omitempty"`
}

func githubProjectNextTasks(ctx context.Context, c Config, in GitHubWorkflowNextInput) (GitHubWorkflowNextOutput, error) {
	out := GitHubWorkflowNextOutput{Tasks: []GitHubWorkflowTask{}, Excluded: []GitHubWorkflowExclusion{}}
	if in.Limit == 0 {
		in.Limit = 10
	}
	if in.Limit < 1 || in.Limit > 50 {
		return out, githubFailure("invalid_argument", "limit must be 1-50")
	}
	if in.Assignee == "" {
		in.Assignee = "none"
	}
	for _, v := range []string{in.Assignee, in.Milestone, in.Iteration} {
		if v != "" && !workflowString(v) {
			return out, githubFailure("invalid_argument", "invalid task filter")
		}
	}
	summary, p, e := workflowSnapshot(ctx, c, in.GitHubWorkflowScope)
	if e != nil {
		return out, e
	}
	out.ProjectID = summary.ProjectID
	out.Complete = summary.Complete
	out.Error = summary.Error
	out.UnverifiedItems = summary.UnverifiedItems
	iterationID := ""
	if in.Iteration != "" {
		if p.iteration == nil {
			return out, githubFailure("invalid_argument", "iteration filter requires configured iteration field")
		}
		opts := append(append([]syncIteration{}, p.iteration.Configuration.Iterations...), p.iteration.Configuration.CompletedIterations...)
		v, e := syncResolveNamed(opts, in.Iteration, func(v syncIteration) string { return v.ID }, func(v syncIteration) string { return v.Title })
		if e != nil {
			return out, e
		}
		iterationID = v.ID
	}
	for _, t := range summary.Tasks {
		if !t.Eligible {
			out.Excluded = append(out.Excluded, GitHubWorkflowExclusion{Issue: t.Issue, Reasons: t.Reasons, Error: t.Error})
			continue
		}
		matched := in.Assignee == "*" || strings.EqualFold(in.Assignee, "none") && len(t.Assignees) == 0
		if !strings.EqualFold(in.Assignee, "none") && in.Assignee != "*" {
			for _, a := range t.Assignees {
				if strings.EqualFold(a, in.Assignee) {
					matched = true
				}
			}
		}
		if !matched {
			t.reason("assignee_filter", "task assignment does not match filter")
		}
		if in.Milestone != "" && (t.Milestone == nil || !strings.EqualFold(t.Milestone.Title, in.Milestone)) {
			t.reason("milestone_filter", "milestone does not match filter")
		}
		if iterationID != "" && t.IterationID != iterationID {
			t.reason("iteration_filter", "iteration does not match filter")
		}
		if !summary.Complete {
			t.reason("incomplete_project_scan", "project scope could not be completely verified; no task is selected")
		}
		if len(t.Reasons) > 0 {
			out.Excluded = append(out.Excluded, GitHubWorkflowExclusion{Issue: t.Issue, Reasons: t.Reasons})
			continue
		}
		out.Tasks = append(out.Tasks, t)
	}
	rank := func(t GitHubWorkflowTask) int {
		if n, ok := p.priorityRank[t.PriorityID]; ok {
			return n
		}
		return len(p.priorityRank)
	}
	sort.SliceStable(out.Tasks, func(i, j int) bool {
		a, b := out.Tasks[i], out.Tasks[j]
		if rank(a) != rank(b) {
			return rank(a) < rank(b)
		}
		if a.Issue.Repository != b.Issue.Repository {
			return a.Issue.Repository < b.Issue.Repository
		}
		return a.Issue.Number < b.Issue.Number
	})
	out.EligibleCount = len(out.Tasks)
	if len(out.Tasks) > in.Limit {
		out.Tasks = out.Tasks[:in.Limit]
	}
	return out, nil
}

type GitHubWorkflowTransitionInput struct {
	GitHubProjectRef
	Issue           GitHubIssueRef `json:"issue"`
	ExpectedStatus  string         `json:"expected_status" jsonschema:"Current project status name or ID, required for optimistic validation"`
	TargetStatus    string         `json:"target_status"`
	DryRun          bool           `json:"dry_run,omitempty"`
	CompletionNotes string         `json:"completion_notes,omitempty"`
}
type GitHubWorkflowTransitionOutput struct {
	Issue          *GitHubIssueIdentity   `json:"issue,omitempty"`
	ProjectItemID  string                 `json:"project_item_id,omitempty"`
	PreviousStatus string                 `json:"previous_status,omitempty"`
	TargetStatus   string                 `json:"target_status,omitempty"`
	DryRun         bool                   `json:"dry_run"`
	Allowed        bool                   `json:"allowed"`
	Confirmed      bool                   `json:"confirmed"`
	Changed        bool                   `json:"changed"`
	NotesConfirmed bool                   `json:"notes_confirmed"`
	Reasons        []GitHubWorkflowReason `json:"reasons"`
	LinkedPRs      []GitHubWorkflowPR     `json:"linked_pull_requests"`
}

func (r *workflowReader) verifyDescendants(ctx context.Context, root GitHubIssueIdentity) ([]GitHubIssueRef, error) {
	unfinished := []GitHubIssueRef{}
	seen := map[int64]bool{root.ID: true}
	var walk func(GitHubIssueIdentity, int) error
	walk = func(i GitHubIssueIdentity, depth int) error {
		if depth > 8 || len(seen) >= 500 {
			return githubFailure("scan_incomplete", "descendant completion check exceeds bounds")
		}
		if seen[i.ID] {
			return githubFailure("conflict", "cycle or duplicate descendant")
		}
		seen[i.ID] = true
		// Native issue closure alone is insufficient: inspect the child's own
		// project status, dependencies, external blockers and configured evidence.
		t, e := r.task(ctx, i.ref(), "", i.NodeID, false)
		if e != nil {
			return e
		}
		p := r.policy
		if t.Category != "done" || !workflowDoneEvidence(t, p) {
			unfinished = append(unfinished, i.ref())
		}
		children, e := r.childIssues(ctx, i.ref())
		if e != nil {
			return e
		}
		for _, child := range children {
			if e = walk(child, depth+1); e != nil {
				return e
			}
		}
		return nil
	}
	children, e := r.childIssues(ctx, root.ref())
	if e != nil {
		return nil, e
	}
	for _, child := range children {
		if e = walk(child, 1); e != nil {
			return unfinished, e
		}
	}
	return unfinished, nil
}
func githubProjectTransition(ctx context.Context, c Config, in GitHubWorkflowTransitionInput) (GitHubWorkflowTransitionOutput, error) {
	out := GitHubWorkflowTransitionOutput{DryRun: in.DryRun, Reasons: []GitHubWorkflowReason{}, LinkedPRs: []GitHubWorkflowPR{}}
	if !workflowString(in.ExpectedStatus) || !workflowString(in.TargetStatus) || len(in.CompletionNotes) > 16000 || githubSecretPattern.MatchString(in.CompletionNotes) {
		return out, githubFailure("invalid_argument", "invalid transition request")
	}
	g := newGitHubProjectClient(c.GitHubProjects)
	if e := workflowScopeOK(g, GitHubWorkflowScope{GitHubProjectRef: in.GitHubProjectRef, Repository: in.Issue.Repository}); e != nil {
		return out, e
	}
	if _, e := in.Issue.path(g.config, !in.DryRun); e != nil {
		return out, e
	}
	project, e := g.project(ctx, in.GitHubProjectRef, !in.DryRun)
	if e != nil {
		return out, e
	}
	if closed, _ := project["closed"].(bool); closed {
		return out, githubFailure("conflict", "project is closed")
	}
	pid := githubString(project["id"])
	p, e := g.workflow(ctx, in.GitHubProjectRef, pid)
	if e != nil {
		return out, e
	}
	expected, e := workflowOption(p.status, in.ExpectedStatus)
	if e != nil {
		return out, e
	}
	target, e := workflowOption(p.status, in.TargetStatus)
	if e != nil {
		return out, e
	}
	if p.category[expected.ID] == "" || p.category[target.ID] == "" {
		return out, githubFailure("invalid_argument", "expected and target statuses must be mapped")
	}
	out.TargetStatus = target.Name
	if in.CompletionNotes != "" && (p.notes == nil || p.category[target.ID] != "done") {
		return out, githubFailure("invalid_argument", "completion notes require configured notes field and Done target")
	}
	unlock, e := githubLockRelationships(ctx)
	if e != nil {
		return out, e
	}
	defer unlock()
	r := newWorkflowReader(g, p, pid)
	t, e := r.task(ctx, in.Issue, "", "", !in.DryRun)
	if e != nil {
		return out, e
	}
	out.Issue = &t.Issue
	out.ProjectItemID = t.ItemID
	out.PreviousStatus = t.Status
	out.LinkedPRs = t.LinkedPRs
	refuse := func(code, msg string, refs ...GitHubIssueRef) {
		out.Reasons = append(out.Reasons, GitHubWorkflowReason{Code: code, Message: msg, Issues: refs})
	}
	if t.StatusID != expected.ID {
		refuse("stale_status", "expected status does not match current project status")
	}
	rule, ok := p.rules[expected.ID+"\x00"+target.ID]
	if expected.ID != target.ID && !ok {
		refuse("transition_not_allowed", "transition is not configured by server workflow policy")
	}
	category := p.category[target.ID]
	if category == "ready" || category == "in_progress" || category == "in_review" || category == "done" {
		if len(t.BlockedBy) > 0 {
			refuse("dependency_blocked", "unresolved blocking dependencies", t.BlockedBy...)
		}
		if t.ExternalBlocked {
			refuse("external_blocked", "external blocker field is nonempty")
		}
	}
	if category == "ready" || category == "in_progress" || category == "in_review" {
		if t.Issue.State != "open" {
			refuse("issue_not_open", "repository issue must be open")
		}
		if category == "ready" && workflowOpenPR(t) {
			refuse("work_in_progress", "linked pull request already open")
		}
		if workflowHasReason(t, "ancestor_blocked") {
			refuse("ancestor_blocked", "ancestor issue or prerequisite is blocked")
		}
	}
	if category == "done" {
		if !t.Issue.completed() {
			refuse("issue_not_completed", "repository issue must be closed with completed state reason")
		}
		if workflowOpenPR(t) {
			refuse("pr_not_merged", "an open linked pull request remains")
		}
		if len(t.Children) > 0 {
			pending, x := r.verifyDescendants(ctx, t.Issue)
			if x != nil {
				return out, x
			}
			if len(pending) > 0 {
				refuse("children_incomplete", "descendant issues or their workflow evidence are incomplete", pending...)
			}
		}
	}
	if (rule.RequireAcceptance || category == "done" && p.doneAcceptance) && !t.AcceptancePresent {
		refuse("acceptance_missing", "configured acceptance evidence field is empty")
	}
	if (rule.RequireMergedPR || rule.RequireSuccessfulChecks || rule.RequireApprovedReview || category == "done" && p.donePR) && (!workflowMergedPR(t) || workflowOpenPR(t)) {
		refuse("pr_not_merged", "a merged linked pull request and no open linked PR are required")
	}
	if (rule.RequireSuccessfulChecks || category == "done" && p.doneChecks) && !workflowPRQualified(t, true, false) {
		refuse("checks_unverified", "all merged linked PRs must have successful current-head check rollups and no open linked PR")
	}
	if (rule.RequireApprovedReview || category == "done" && p.doneReview) && !workflowPRQualified(t, false, true) {
		refuse("review_unverified", "all merged linked PRs must have an approved review decision and no open linked PR")
	}

	if len(out.Reasons) > 0 {
		return out, githubFailure(out.Reasons[0].Code, out.Reasons[0].Message)
	}
	out.Allowed = true
	if in.DryRun {
		return out, nil
	}
	field := syncResolvedField{ID: p.status.ID, Name: p.status.Name, Value: map[string]any{"singleSelectOptionId": target.ID}}
	out.Changed, e = g.ensureSyncField(ctx, pid, t.Issue, t.ItemID, field, t.values)
	if e != nil {
		return out, e
	}
	out.Confirmed = true
	if in.CompletionNotes != "" {
		f := syncResolvedField{ID: p.notes.ID, Name: p.notes.Name, Value: map[string]any{"text": in.CompletionNotes}}
		_, e = g.ensureSyncField(ctx, pid, t.Issue, t.ItemID, f, t.values)
		if e != nil {
			return out, &GitHubAPIError{Code: "partial_failure", Message: "status confirmed; completion notes could not be verified", Outcome: "partial_success"}
		}
		out.NotesConfirmed = true
	}
	return out, nil
}
