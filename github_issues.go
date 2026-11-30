package main

import (
	"context"
	"net/http"
	"strconv"
	"strings"
)

var githubWBSTools = []string{
	"github_issue_subissues", "github_issue_manage_subissue",
	"github_issue_dependencies", "github_issue_manage_dependency",
	"github_issue_types", "github_issue_set_type",
}

func isGitHubWBSTool(name string) bool {
	for _, n := range githubWBSTools {
		if n == name {
			return true
		}
	}
	return false
}
func isGitHubTool(name string) bool {
	return isGitHubProjectTool(name) || isGitHubWBSTool(name) || isGitHubSyncTool(name) || isGitHubWorkflowTool(name) || isGitHubAdminTool(name) || isGitHubClassificationTool(name)
}

// Internal issue identity and minimal metadata. Standard issue CRUD is owned
// by the GitHub plugin; no standalone CRUD handler is registered here.
type GitHubRepositoryRef struct {
	Repository string `json:"repository" jsonschema:"Explicitly allowlisted owner/repo"`
}
type GitHubIssueRef struct {
	GitHubRepositoryRef
	Number int `json:"number"`
}

func (r GitHubIssueRef) path(c GitHubProjectConfig, write bool) (string, error) {
	if err := c.authorizeRepository(r.Repository, write); err != nil {
		return "", err
	}
	if r.Number < 1 || r.Number > 2147483647 {
		return "", githubFailure("invalid_argument", "invalid issue number")
	}
	return "/repos/" + r.Repository + "/issues/" + strconv.Itoa(r.Number), nil
}
func (r GitHubIssueRef) key() string {
	return strings.ToLower(r.Repository) + "/" + strconv.Itoa(r.Number)
}

type GitHubIssueType struct {
	ID          int64   `json:"id"`
	NodeID      string  `json:"node_id,omitempty"`
	Name        string  `json:"name"`
	Description *string `json:"description,omitempty"`
	Enabled     *bool   `json:"is_enabled,omitempty"`
	Color       *string `json:"color,omitempty"`
	UpdatedAt   string  `json:"updated_at,omitempty"`
}
type GitHubIssueIdentity struct {
	ID          int64            `json:"id"`
	NodeID      string           `json:"node_id"`
	Number      int              `json:"number"`
	Repository  string           `json:"repository"`
	Title       string           `json:"title"`
	State       string           `json:"state"`
	StateReason *string          `json:"state_reason,omitempty"`
	Type        *GitHubIssueType `json:"type,omitempty"`
}
type githubIssueWire struct {
	GitHubIssueIdentity
	RepositoryURL string    `json:"repository_url"`
	PullRequest   *struct{} `json:"pull_request,omitempty"`
}

func (i GitHubIssueIdentity) ref() GitHubIssueRef {
	return GitHubIssueRef{GitHubRepositoryRef: GitHubRepositoryRef{Repository: i.Repository}, Number: i.Number}
}
func (i GitHubIssueIdentity) completed() bool {
	return i.State == "closed" && i.StateReason != nil && *i.StateReason == "completed"
}
func (g githubProjectClient) issueIdentity(w githubIssueWire) (GitHubIssueIdentity, error) {
	const prefix = "https://api.github.com/repos/"
	i := w.GitHubIssueIdentity
	if !strings.HasPrefix(w.RepositoryURL, prefix) || i.ID <= 0 || i.Number < 1 || i.Number > 2147483647 || !githubID(i.NodeID) || (i.State != "open" && i.State != "closed") || w.PullRequest != nil {
		return GitHubIssueIdentity{}, githubFailure("invalid_response", "invalid issue identity or resource is a pull request")
	}
	i.Repository = strings.TrimPrefix(w.RepositoryURL, prefix)
	if err := g.config.authorizeRepository(i.Repository, false); err != nil {
		return GitHubIssueIdentity{}, err
	}
	return i, nil
}
func (g githubProjectClient) getIssueIdentity(ctx context.Context, r GitHubIssueRef, write bool) (GitHubIssueIdentity, error) {
	p, err := r.path(g.config, write)
	if err != nil {
		return GitHubIssueIdentity{}, err
	}
	var raw githubIssueWire
	if _, err = g.rest(ctx, http.MethodGet, p, nil, nil, &raw); err != nil {
		return GitHubIssueIdentity{}, err
	}
	i, err := g.issueIdentity(raw)
	if err == nil && i.ref().key() != r.key() {
		return GitHubIssueIdentity{}, githubFailure("invalid_response", "GitHub returned a different issue")
	}
	return i, err
}
func (g githubProjectClient) parentIssue(ctx context.Context, r GitHubIssueRef) (*GitHubIssueIdentity, error) {
	p, err := r.path(g.config, false)
	if err != nil {
		return nil, err
	}
	var raw githubIssueWire
	_, err = g.rest(ctx, http.MethodGet, p+"/parent", nil, nil, &raw)
	if err != nil {
		if githubErrorDetails(err, "").Code == "no_parent" {
			return nil, nil
		}
		return nil, err
	}
	i, err := g.issueIdentity(raw)
	if err != nil {
		return nil, err
	}
	return &i, nil
}
func (g githubProjectClient) relatedPage(ctx context.Context, r GitHubIssueRef, suffix string, page GitHubRESTPage) (GitHubPageResult[GitHubIssueIdentity], error) {
	var out GitHubPageResult[GitHubIssueIdentity]
	if suffix != "/sub_issues" && suffix != "/dependencies/blocked_by" && suffix != "/dependencies/blocking" {
		return out, githubFailure("invalid_argument", "invalid relationship")
	}
	p, err := r.path(g.config, false)
	if err != nil {
		return out, err
	}
	q, pag, err := page.params()
	if err != nil {
		return out, err
	}
	var raw []githubIssueWire
	next, err := g.rest(ctx, http.MethodGet, p+suffix, q, nil, &raw)
	if err != nil {
		return out, err
	}
	if raw == nil {
		return out, githubFailure("invalid_response", "missing relationship list")
	}
	items := make([]GitHubIssueIdentity, 0, len(raw))
	seen := map[int64]bool{}
	for _, w := range raw {
		i, e := g.issueIdentity(w)
		if e != nil {
			return out, e
		}
		if seen[i.ID] || i.ref().key() == r.key() {
			return out, githubFailure("conflict", "duplicate or self-referential relationship")
		}
		seen[i.ID] = true
		items = append(items, i)
	}
	return githubPage(items, pag, next), nil
}
func (g githubProjectClient) allRelated(ctx context.Context, r GitHubIssueRef, suffix string) ([]GitHubIssueIdentity, error) {
	items := []GitHubIssueIdentity{}
	seen := map[int64]bool{}
	for p := 1; p <= 10; p++ {
		page, err := g.relatedPage(ctx, r, suffix, GitHubRESTPage{Page: p, PerPage: 100})
		if err != nil {
			return nil, err
		}
		for _, i := range page.Items {
			if seen[i.ID] {
				return nil, githubFailure("conflict", "relationship changed during pagination")
			}
			seen[i.ID] = true
			items = append(items, i)
		}
		if !page.HasNext {
			return items, nil
		}
	}
	return nil, githubFailure("scan_incomplete", "relationship exceeds 1000 entries; cannot safely inspect complete graph")
}
func githubIssueIndex(items []GitHubIssueIdentity, id int64) int {
	for n, i := range items {
		if i.ID == id {
			return n
		}
	}
	return -1
}

type GitHubWBSInput struct {
	GitHubIssueRef
	MaxDepth int `json:"max_depth,omitempty" jsonschema:"Maximum child depth, 1-8; default 4"`
	MaxNodes int `json:"max_nodes,omitempty" jsonschema:"Maximum nodes including root, 1-500; default 100"`
}
type GitHubWBSNode struct {
	Issue    GitHubIssueIdentity `json:"issue"`
	ParentID int64               `json:"parent_id,omitempty"`
	Depth    int                 `json:"depth"`
	Leaf     bool                `json:"leaf"`
}
type GitHubWBSOutput struct {
	Root               *GitHubIssueIdentity `json:"root,omitempty"`
	Parent             *GitHubIssueIdentity `json:"parent,omitempty"`
	Nodes              []GitHubWBSNode      `json:"nodes"`
	Complete           bool                 `json:"complete"`
	LeafTasks          int                  `json:"leaf_tasks"`
	CompletedLeafTasks int                  `json:"completed_leaf_tasks"`
}

func githubIssueSubissues(ctx context.Context, c Config, in GitHubWBSInput) (GitHubWBSOutput, error) {
	out := GitHubWBSOutput{Nodes: []GitHubWBSNode{}}
	if in.MaxDepth == 0 {
		in.MaxDepth = 4
	}
	if in.MaxNodes == 0 {
		in.MaxNodes = 100
	}
	if in.MaxDepth < 1 || in.MaxDepth > 8 || in.MaxNodes < 1 || in.MaxNodes > 500 {
		return out, githubFailure("invalid_argument", "invalid WBS limits")
	}
	g := newGitHubProjectClient(c.GitHubProjects)
	root, err := g.getIssueIdentity(ctx, in.GitHubIssueRef, false)
	if err != nil {
		return out, err
	}
	out.Root = &root
	out.Parent, err = g.parentIssue(ctx, in.GitHubIssueRef)
	if err != nil {
		return out, err
	}
	if out.Parent != nil && out.Parent.ID == root.ID {
		return out, githubFailure("conflict", "root is its own parent")
	}
	seen := map[int64]bool{}
	truncated := false
	var walk func(GitHubIssueIdentity, int64, int) error
	walk = func(i GitHubIssueIdentity, parent int64, depth int) error {
		if seen[i.ID] {
			return githubFailure("conflict", "cycle or repeated node in sub-issue hierarchy")
		}
		if len(out.Nodes) >= in.MaxNodes {
			truncated = true
			return nil
		}
		seen[i.ID] = true
		children, e := g.allRelated(ctx, i.ref(), "/sub_issues")
		if e != nil {
			return e
		}
		leaf := len(children) == 0
		out.Nodes = append(out.Nodes, GitHubWBSNode{Issue: i, ParentID: parent, Depth: depth, Leaf: leaf})
		if leaf {
			out.LeafTasks++
			if i.completed() {
				out.CompletedLeafTasks++
			}
			return nil
		}
		if depth == in.MaxDepth {
			truncated = true
			return nil
		}
		for _, child := range children {
			if out.Parent != nil && child.ID == out.Parent.ID {
				return githubFailure("conflict", "cycle involving root parent")
			}
			if len(out.Nodes) >= in.MaxNodes {
				truncated = true
				break
			}
			if e = walk(child, i.ID, depth+1); e != nil {
				return e
			}
		}
		return nil
	}
	if err = walk(root, 0, 0); err != nil {
		return out, err
	}
	out.Complete = !truncated
	return out, nil
}

type GitHubDependencyInput struct {
	GitHubIssueRef
	GitHubRESTPage
}
type GitHubDependencyOutput struct {
	Issue            *GitHubIssueIdentity                  `json:"issue,omitempty"`
	BlockedBy        GitHubPageResult[GitHubIssueIdentity] `json:"blocked_by"`
	Blocking         GitHubPageResult[GitHubIssueIdentity] `json:"blocking"`
	UnresolvedOnPage int                                   `json:"unresolved_on_page"`
	DependencyState  string                                `json:"dependency_state" jsonschema:"blocked, clear or unknown; clear only when all blockers inspected"`
}

func githubIssueDependencies(ctx context.Context, c Config, in GitHubDependencyInput) (GitHubDependencyOutput, error) {
	out := GitHubDependencyOutput{DependencyState: "unknown"}
	g := newGitHubProjectClient(c.GitHubProjects)
	i, err := g.getIssueIdentity(ctx, in.GitHubIssueRef, false)
	if err != nil {
		return out, err
	}
	out.Issue = &i
	out.BlockedBy, err = g.relatedPage(ctx, in.GitHubIssueRef, "/dependencies/blocked_by", in.GitHubRESTPage)
	if err != nil {
		return out, err
	}
	out.Blocking, err = g.relatedPage(ctx, in.GitHubIssueRef, "/dependencies/blocking", in.GitHubRESTPage)
	if err != nil {
		return out, err
	}
	for _, b := range out.BlockedBy.Items {
		if !b.completed() {
			out.UnresolvedOnPage++
		}
	}
	if out.UnresolvedOnPage > 0 {
		out.DependencyState = "blocked"
	} else if out.BlockedBy.Page == 1 && !out.BlockedBy.HasNext {
		out.DependencyState = "clear"
	}
	return out, nil
}

// Serialize relationship mutations within this process to reduce conflicting
// graph changes. GitHub remains authoritative; no cross-client transaction.
var githubRelationshipGate = make(chan struct{}, 1)

func githubLockRelationships(ctx context.Context) (func(), error) {
	select {
	case githubRelationshipGate <- struct{}{}:
		return func() { <-githubRelationshipGate }, nil
	case <-ctx.Done():
		return nil, githubFailure("cancelled", "cancelled waiting for relationship lock")
	}
}

type GitHubRelationshipOutput struct {
	Action     string               `json:"action"`
	Source     *GitHubIssueIdentity `json:"source,omitempty"`
	Target     *GitHubIssueIdentity `json:"target,omitempty"`
	Changed    bool                 `json:"changed"`
	Reconciled bool                 `json:"reconciled"`
	Confirmed  bool                 `json:"confirmed"`
}

func githubCheckDestructive(c GitHubProjectConfig, action string) error {
	if action == "remove" && !c.AllowDestructive {
		return githubFailure("permission_denied", "relationship removal requires github_projects.allow_destructive")
	}
	return nil
}
func githubVerifyRelationship(out GitHubRelationshipOutput, mutationErr error, check func() (bool, error)) (GitHubRelationshipOutput, error) {
	if mutationErr != nil && githubErrorDetails(mutationErr, "").Outcome != "uncertain" {
		return out, mutationErr
	}
	ok, err := check()
	if err != nil || !ok {
		if mutationErr != nil {
			return out, mutationErr
		}
		return out, &GitHubAPIError{Code: "uncertain_mutation", Message: "GitHub accepted mutation but desired relationship could not be verified; inspect state before retry", Outcome: "uncertain"}
	}
	out.Confirmed = true
	out.Changed = true
	out.Reconciled = mutationErr != nil
	return out, nil
}

type GitHubSubissueManageInput struct {
	GitHubIssueRef
	Child  GitHubIssueRef  `json:"child"`
	Action string          `json:"action" jsonschema:"add, remove or move"`
	Before *GitHubIssueRef `json:"before,omitempty"`
	After  *GitHubIssueRef `json:"after,omitempty"`
}

func githubIssueManageSubissue(ctx context.Context, c Config, in GitHubSubissueManageInput) (GitHubRelationshipOutput, error) {
	out := GitHubRelationshipOutput{Action: in.Action}
	if in.Action != "add" && in.Action != "remove" && in.Action != "move" {
		return out, githubFailure("invalid_argument", "invalid sub-issue action")
	}
	if in.Action == "move" {
		if (in.Before == nil) == (in.After == nil) {
			return out, githubFailure("invalid_argument", "move requires exactly one before or after sibling")
		}
	} else if in.Before != nil || in.After != nil {
		return out, githubFailure("invalid_argument", "before/after apply only to move")
	}
	if err := githubCheckDestructive(c.GitHubProjects, in.Action); err != nil {
		return out, err
	}
	g := newGitHubProjectClient(c.GitHubProjects)
	p, err := in.GitHubIssueRef.path(g.config, true)
	if err != nil {
		return out, err
	}
	if _, err = in.Child.path(g.config, true); err != nil {
		return out, err
	}
	if in.GitHubIssueRef.key() == in.Child.key() {
		return out, githubFailure("invalid_argument", "issue cannot be its own child")
	}
	owner, _, _ := githubRepoParts(in.Repository)
	childOwner, _, _ := githubRepoParts(in.Child.Repository)
	if !strings.EqualFold(owner, childOwner) {
		return out, githubFailure("invalid_argument", "sub-issues must have the same repository owner")
	}
	unlock, err := githubLockRelationships(ctx)
	if err != nil {
		return out, err
	}
	defer unlock()
	parent, err := g.getIssueIdentity(ctx, in.GitHubIssueRef, true)
	if err != nil {
		return out, err
	}
	out.Source = &parent
	child, err := g.getIssueIdentity(ctx, in.Child, true)
	if err != nil {
		return out, err
	}
	out.Target = &child
	old, err := g.parentIssue(ctx, in.Child)
	if err != nil {
		return out, err
	}
	hasParent := old != nil && old.ID == parent.ID
	if in.Action == "add" {
		if hasParent {
			out.Confirmed = true
			return out, nil
		}
		if old != nil {
			return out, githubFailure("conflict", "child already has another parent; replacement is not implicit")
		}
		ancestor := parent
		seen := map[int64]bool{}
		for depth := 0; ; depth++ {
			if depth >= 8 {
				return out, githubFailure("scan_incomplete", "parent ancestry exceeds supported depth")
			}
			if ancestor.ID == child.ID || seen[ancestor.ID] {
				return out, githubFailure("conflict", "sub-issue would create a parent cycle")
			}
			seen[ancestor.ID] = true
			next, e := g.parentIssue(ctx, ancestor.ref())
			if e != nil {
				return out, e
			}
			if next == nil {
				break
			}
			ancestor = *next
		}
		_, err = g.rest(ctx, http.MethodPost, p+"/sub_issues", nil, map[string]any{"sub_issue_id": child.ID, "replace_parent": false}, nil)
		return githubVerifyRelationship(out, err, func() (bool, error) { v, e := g.parentIssue(ctx, in.Child); return v != nil && v.ID == parent.ID, e })
	}
	if in.Action == "remove" {
		if !hasParent {
			out.Confirmed = true
			return out, nil
		}
		_, err = g.rest(ctx, http.MethodDelete, p+"/sub_issue", nil, map[string]any{"sub_issue_id": child.ID}, nil)
		return githubVerifyRelationship(out, err, func() (bool, error) { v, e := g.parentIssue(ctx, in.Child); return v == nil || v.ID != parent.ID, e })
	}
	if !hasParent {
		return out, githubFailure("conflict", "child is not in the specified parent")
	}
	sibling := in.Before
	key := "before_id"
	if sibling == nil {
		sibling = in.After
		key = "after_id"
	}
	if _, err = sibling.path(g.config, true); err != nil {
		return out, err
	}
	other, err := g.getIssueIdentity(ctx, *sibling, true)
	if err != nil {
		return out, err
	}
	if other.ID == child.ID {
		return out, githubFailure("invalid_argument", "cannot move an item relative to itself")
	}
	isOrdered := func() (bool, error) {
		items, e := g.allRelated(ctx, in.GitHubIssueRef, "/sub_issues")
		if e != nil {
			return false, e
		}
		a, b := githubIssueIndex(items, child.ID), githubIssueIndex(items, other.ID)
		if a < 0 || b < 0 {
			return false, githubFailure("conflict", "child or sibling is not in selected parent")
		}
		if key == "before_id" {
			return a+1 == b, nil
		}
		return b+1 == a, nil
	}
	ok, err := isOrdered()
	if err != nil {
		return out, err
	}
	if ok {
		out.Confirmed = true
		return out, nil
	}
	_, err = g.rest(ctx, http.MethodPatch, p+"/sub_issues/priority", nil, map[string]any{"sub_issue_id": child.ID, key: other.ID}, nil)
	return githubVerifyRelationship(out, err, isOrdered)
}

type GitHubDependencyManageInput struct {
	GitHubIssueRef
	Target    GitHubIssueRef `json:"target"`
	Direction string         `json:"direction" jsonschema:"blocked_by or blocking, relative to the source issue"`
	Action    string         `json:"action" jsonschema:"add or remove"`
}

func (g githubProjectClient) checkDependencyCycle(ctx context.Context, dependent, blocker GitHubIssueIdentity) error {
	// Follow existing prerequisites of the proposed blocker. If they reach
	// the dependent, adding dependent -> blocker creates a directed cycle.
	seen := map[int64]bool{}
	queue := []GitHubIssueIdentity{blocker}
	for len(queue) > 0 {
		i := queue[0]
		queue = queue[1:]
		if i.ID == dependent.ID {
			return githubFailure("conflict", "dependency would create a cycle")
		}
		if seen[i.ID] {
			continue
		}
		if len(seen) >= 500 {
			return githubFailure("scan_incomplete", "dependency graph exceeds 500 nodes")
		}
		seen[i.ID] = true
		items, err := g.allRelated(ctx, i.ref(), "/dependencies/blocked_by")
		if err != nil {
			return err
		}
		for _, v := range items {
			if v.ID == dependent.ID {
				return githubFailure("conflict", "dependency would create a cycle")
			}
			if !seen[v.ID] {
				queue = append(queue, v)
			}
		}
		if len(queue) > 1000 {
			return githubFailure("scan_incomplete", "dependency graph queue exceeds limit")
		}
	}
	return nil
}
func githubIssueManageDependency(ctx context.Context, c Config, in GitHubDependencyManageInput) (GitHubRelationshipOutput, error) {
	out := GitHubRelationshipOutput{Action: in.Action}
	if in.Action != "add" && in.Action != "remove" {
		return out, githubFailure("invalid_argument", "invalid dependency action")
	}
	if in.Direction != "blocked_by" && in.Direction != "blocking" {
		return out, githubFailure("invalid_argument", "invalid dependency direction")
	}
	if err := githubCheckDestructive(c.GitHubProjects, in.Action); err != nil {
		return out, err
	}
	g := newGitHubProjectClient(c.GitHubProjects)
	if _, err := in.GitHubIssueRef.path(g.config, true); err != nil {
		return out, err
	}
	if _, err := in.Target.path(g.config, true); err != nil {
		return out, err
	}
	if in.GitHubIssueRef.key() == in.Target.key() {
		return out, githubFailure("invalid_argument", "issue cannot depend on itself")
	}
	unlock, err := githubLockRelationships(ctx)
	if err != nil {
		return out, err
	}
	defer unlock()
	source, err := g.getIssueIdentity(ctx, in.GitHubIssueRef, true)
	if err != nil {
		return out, err
	}
	out.Source = &source
	target, err := g.getIssueIdentity(ctx, in.Target, true)
	if err != nil {
		return out, err
	}
	out.Target = &target
	dependent, blocker := source, target
	if in.Direction == "blocking" {
		dependent, blocker = target, source
	}
	p, err := dependent.ref().path(g.config, true)
	if err != nil {
		return out, err
	}
	present := func() (bool, error) {
		items, e := g.allRelated(ctx, dependent.ref(), "/dependencies/blocked_by")
		return githubIssueIndex(items, blocker.ID) >= 0, e
	}
	exists, err := present()
	if err != nil {
		return out, err
	}
	want := in.Action == "add"
	if exists == want {
		out.Confirmed = true
		return out, nil
	}
	if want {
		if err = g.checkDependencyCycle(ctx, dependent, blocker); err != nil {
			return out, err
		}
		_, err = g.rest(ctx, http.MethodPost, p+"/dependencies/blocked_by", nil, map[string]any{"issue_id": blocker.ID}, nil)
	} else {
		_, err = g.rest(ctx, http.MethodDelete, p+"/dependencies/blocked_by/"+strconv.FormatInt(blocker.ID, 10), nil, nil, nil)
	}
	return githubVerifyRelationship(out, err, func() (bool, error) { v, e := present(); return v == want, e })
}

type GitHubIssueTypesInput struct {
	Organization string `json:"organization"`
}
type GitHubIssueTypesOutput struct {
	Types []GitHubIssueType `json:"types"`
}

func (g githubProjectClient) issueTypes(ctx context.Context, org string) ([]GitHubIssueType, error) {
	if err := g.config.authorize(org, false); err != nil {
		return nil, githubFailure("permission_denied", err.Error())
	}
	var types []GitHubIssueType
	next, err := g.rest(ctx, http.MethodGet, "/orgs/"+org+"/issue-types", nil, nil, &types)
	if err != nil {
		return nil, err
	}
	if next || types == nil {
		return nil, githubFailure("invalid_response", "incomplete issue type inventory")
	}
	seen := map[int64]bool{}
	for _, t := range types {
		if seen[t.ID] || t.ID <= 0 || strings.TrimSpace(t.Name) == "" {
			return nil, githubFailure("invalid_response", "invalid issue type identity")
		}
		seen[t.ID] = true
	}
	return types, nil
}
func githubIssueTypes(ctx context.Context, c Config, in GitHubIssueTypesInput) (GitHubIssueTypesOutput, error) {
	types, err := newGitHubProjectClient(c.GitHubProjects).issueTypes(ctx, in.Organization)
	return GitHubIssueTypesOutput{Types: types}, err
}

type GitHubIssueSetTypeInput struct {
	GitHubIssueRef
	TypeName string `json:"type_name,omitempty"`
	Clear    bool   `json:"clear,omitempty"`
}
type GitHubIssueSetTypeOutput struct {
	Issue      *GitHubIssueIdentity `json:"issue,omitempty"`
	Confirmed  bool                 `json:"confirmed"`
	Changed    bool                 `json:"changed"`
	Reconciled bool                 `json:"reconciled"`
}

func githubIssueSetType(ctx context.Context, c Config, in GitHubIssueSetTypeInput) (GitHubIssueSetTypeOutput, error) {
	out := GitHubIssueSetTypeOutput{}
	if in.Clear == (in.TypeName != "") || len(in.TypeName) > 100 || strings.TrimSpace(in.TypeName) != in.TypeName {
		return out, githubFailure("invalid_argument", "provide a type name or clear=true")
	}
	g := newGitHubProjectClient(c.GitHubProjects)
	p, err := in.GitHubIssueRef.path(g.config, true)
	if err != nil {
		return out, err
	}
	unlock, err := githubLockRelationships(ctx)
	if err != nil {
		return out, err
	}
	defer unlock()
	i, err := g.getIssueIdentity(ctx, in.GitHubIssueRef, true)
	if err != nil {
		return out, err
	}
	out.Issue = &i
	var name any
	var typeID int64
	if !in.Clear {
		org, _, _ := githubRepoParts(in.Repository)
		types, e := g.issueTypes(ctx, org)
		if e != nil {
			return out, e
		}
		for _, t := range types {
			if strings.EqualFold(t.Name, in.TypeName) {
				if typeID != 0 {
					return out, githubFailure("conflict", "ambiguous issue type")
				}
				if t.Enabled != nil && !*t.Enabled {
					return out, githubFailure("invalid_argument", "issue type is disabled")
				}
				typeID = t.ID
				name = t.Name
			}
		}
		if typeID == 0 {
			return out, githubFailure("invalid_argument", "issue type not found")
		}
	}
	matches := func(i GitHubIssueIdentity) bool {
		return (in.Clear && i.Type == nil) || (!in.Clear && i.Type != nil && i.Type.ID == typeID)
	}
	if matches(i) {
		out.Confirmed = true
		return out, nil
	}
	_, err = g.rest(ctx, http.MethodPatch, p, nil, map[string]any{"type": name}, nil)
	verified, e := githubVerifyRelationship(GitHubRelationshipOutput{}, err, func() (bool, error) {
		v, e := g.getIssueIdentity(ctx, in.GitHubIssueRef, false)
		if e != nil {
			return false, e
		}
		out.Issue = &v
		return matches(v), nil
	})
	out.Confirmed = verified.Confirmed
	out.Changed = verified.Changed
	out.Reconciled = verified.Reconciled
	return out, e
}
