package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

var githubSyncTools = []string{"github_project_sync", "github_project_create_tasks", "github_project_batch_update"}

func isGitHubSyncTool(name string) bool {
	for _, n := range githubSyncTools {
		if n == name {
			return true
		}
	}
	return false
}

const syncMarkerPrefix = "<!-- machine-external-id:"

var syncMarkerPattern = regexp.MustCompile(`(?m)^<!-- machine-external-id:([A-Za-z0-9_-]+) -->\r?$`)
var syncExternalIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)

func syncValidExternalID(s string) bool {
	return syncExternalIDPattern.MatchString(s) && !githubSecretPattern.MatchString(s)
}
func syncMarker(id string) string {
	return syncMarkerPrefix + base64.RawURLEncoding.EncodeToString([]byte(id)) + " -->"
}
func syncIDs(body string) ([]string, error) {
	var ids []string
	for _, match := range syncMarkerPattern.FindAllStringSubmatch(body, -1) {
		raw, err := base64.RawURLEncoding.DecodeString(match[1])
		if err != nil || !syncValidExternalID(string(raw)) {
			return nil, githubFailure("conflict", "malformed stable external identifier in repository issue")
		}
		ids = append(ids, string(raw))
	}
	if strings.Count(body, syncMarkerPrefix) != len(ids) {
		return nil, githubFailure("conflict", "malformed stable external identifier marker in repository issue")
	}
	return ids, nil
}
func syncBody(body, id string) string {
	if body == "" {
		return syncMarker(id)
	}
	return strings.TrimRight(body, "\n") + "\n\n" + syncMarker(id)
}

type syncLabel struct {
	Name string `json:"name"`
}
type syncIssueWire struct {
	githubIssueWire
	Body      *string     `json:"body"`
	UpdatedAt string      `json:"updated_at"`
	Labels    []syncLabel `json:"labels"`
}
type syncIssue struct {
	Identity  GitHubIssueIdentity
	Body      string
	UpdatedAt string
	Labels    []string
}

func (g githubProjectClient) decodeSyncIssue(w syncIssueWire, repo string) (syncIssue, error) {
	i, e := g.issueIdentity(w.githubIssueWire)
	if e != nil {
		return syncIssue{}, e
	}
	if !strings.EqualFold(i.Repository, repo) {
		return syncIssue{}, githubFailure("invalid_response", "issue repository identity mismatch")
	}
	s := syncIssue{Identity: i, UpdatedAt: w.UpdatedAt, Labels: []string{}}
	if w.Body != nil {
		s.Body = *w.Body
	}
	for _, l := range w.Labels {
		s.Labels = append(s.Labels, l.Name)
	}
	return s, nil
}

type syncIssueIndex map[string][]syncIssue

func (g githubProjectClient) syncIssueIndex(ctx context.Context, repo string) (syncIssueIndex, error) {
	if e := g.config.authorizeRepository(repo, false); e != nil {
		return nil, e
	}
	index := syncIssueIndex{}
	seen := map[int64]bool{}
	for p := 1; p <= 100; p++ {
		q, _, _ := (GitHubRESTPage{Page: p, PerPage: 50}).params()
		q.Set("state", "all")
		q.Set("sort", "created")
		q.Set("direction", "asc")
		var rows []syncIssueWire
		next, e := g.rest(ctx, http.MethodGet, "/repos/"+repo+"/issues", q, nil, &rows)
		if e != nil {
			return nil, e
		}
		if rows == nil {
			return nil, githubFailure("invalid_response", "missing repository issue list")
		}
		for _, w := range rows {
			if w.PullRequest != nil {
				continue
			}
			i, e := g.decodeSyncIssue(w, repo)
			if e != nil {
				return nil, e
			}
			if seen[i.Identity.ID] {
				return nil, githubFailure("conflict", "repository issue listing changed during pagination")
			}
			seen[i.Identity.ID] = true
			ids, e := syncIDs(i.Body)
			if e != nil {
				return nil, e
			}
			if len(ids) > 1 {
				return nil, githubFailure("conflict", "an issue has multiple external ID markers; resolve before synchronization")
			}
			for _, id := range ids {
				index[id] = append(index[id], i)
			}
		}
		if !next {
			return index, nil
		}
	}
	return nil, githubFailure("scan_incomplete", "repository exceeds 5000 issue/PR entries; no synchronization mutation attempted")
}
func (i syncIssueIndex) match(id string) (*syncIssue, error) {
	rows := i[id]
	if len(rows) > 1 {
		return nil, githubFailure("conflict", "multiple issues have the same external_id")
	}
	if len(rows) == 0 {
		return nil, nil
	}
	v := rows[0]
	return &v, nil
}
func (g githubProjectClient) syncGetIssue(ctx context.Context, ref GitHubIssueRef) (syncIssue, error) {
	p, e := ref.path(g.config, false)
	if e != nil {
		return syncIssue{}, e
	}
	var w syncIssueWire
	if _, e = g.rest(ctx, http.MethodGet, p, nil, nil, &w); e != nil {
		return syncIssue{}, e
	}
	i, e := g.decodeSyncIssue(w, ref.Repository)
	if e == nil && i.Identity.Number != ref.Number {
		return syncIssue{}, githubFailure("invalid_response", "issue number mismatch")
	}
	return i, e
}
func syncSameStrings(a, b []string) bool {
	set := func(v []string) map[string]bool {
		m := map[string]bool{}
		for _, s := range v {
			m[strings.ToLower(s)] = true
		}
		return m
	}
	x, y := set(a), set(b)
	if len(x) != len(y) {
		return false
	}
	for k := range x {
		if !y[k] {
			return false
		}
	}
	return true
}

type GitHubSyncField struct {
	Field     string    `json:"field" jsonschema:"Field ID or exact case-insensitive name"`
	Option    *string   `json:"option,omitempty" jsonschema:"Single select option ID or name"`
	Options   *[]string `json:"options,omitempty" jsonschema:"Multi-select option names or IDs; use clear to remove all"`
	Text      *string   `json:"text,omitempty"`
	Number    *float64  `json:"number,omitempty"`
	Date      *string   `json:"date,omitempty"`
	Iteration *string   `json:"iteration,omitempty" jsonschema:"Iteration ID or title"`
	Clear     bool      `json:"clear,omitempty"`
}
type GitHubSyncTask struct {
	ExternalID       string            `json:"external_id"`
	Title            string            `json:"title"`
	Body             *string           `json:"body,omitempty"`
	Labels           *[]string         `json:"labels,omitempty"`
	Status           *string           `json:"status,omitempty"`
	Priority         *string           `json:"priority,omitempty"`
	Fields           []GitHubSyncField `json:"fields,omitempty"`
	ParentExternalID string            `json:"parent_external_id,omitempty"`
	BlockedBy        []string          `json:"blocked_by,omitempty"`
	Children         []GitHubSyncTask  `json:"children,omitempty"`
}
type GitHubSyncInput struct {
	Organization  string           `json:"organization,omitempty"`
	Owner         string           `json:"owner,omitempty" jsonschema:"Alias for organization"`
	ProjectNumber int              `json:"project_number"`
	Repository    string           `json:"repository"`
	Mode          string           `json:"mode,omitempty" jsonschema:"upsert (default) or create_missing"`
	DryRun        bool             `json:"dry_run,omitempty"`
	Items         []GitHubSyncTask `json:"items"`
}
type GitHubSyncStep struct {
	Operation string          `json:"operation"`
	Status    string          `json:"status"`
	Error     *GitHubAPIError `json:"error,omitempty"`
}
type GitHubSyncItemResult struct {
	ExternalID    string           `json:"external_id"`
	IssueNumber   int              `json:"issue_number,omitempty"`
	IssueNodeID   string           `json:"issue_node_id,omitempty"`
	ProjectItemID string           `json:"project_item_id,omitempty"`
	Action        string           `json:"action"`
	Status        string           `json:"status"`
	Steps         []GitHubSyncStep `json:"steps"`
}
type GitHubSyncOutput struct {
	DryRun      bool                   `json:"dry_run"`
	Created     int                    `json:"created"`
	Updated     int                    `json:"updated"`
	WouldCreate int                    `json:"would_create"`
	WouldUpdate int                    `json:"would_update"`
	Unchanged   int                    `json:"unchanged"`
	Conflicts   int                    `json:"conflicts"`
	Failed      int                    `json:"failed"`
	Items       []GitHubSyncItemResult `json:"items"`
}

func (r *GitHubSyncItemResult) step(name, status string, err error) {
	if err != nil {
		status = "failed"
		if githubErrorDetails(err, name).Outcome == "uncertain" {
			status = "uncertain"
		}
	}
	r.Steps = append(r.Steps, GitHubSyncStep{Operation: name, Status: status, Error: githubErrorDetails(err, name)})
}
func (r *GitHubSyncItemResult) fail(name string, e error) { r.step(name, "", e); r.Status = "failed" }
func (r *GitHubSyncItemResult) identity(i syncIssue) {
	r.IssueNumber = i.Identity.Number
	r.IssueNodeID = i.Identity.NodeID
}

type syncTaskPlan struct {
	task            GitHubSyncTask
	fields          []syncResolvedField
	issue           *syncIssue
	item            *syncProjectItem
	result          GitHubSyncItemResult
	issuePatch      map[string]any
	parentMissing   bool
	missingBlockers []string
	fieldChanges    []syncResolvedField
	expectedValues  map[string]map[string]any
}

func syncFlatten(items []GitHubSyncTask) ([]*syncTaskPlan, error) {
	plans := []*syncTaskPlan{}
	byID := map[string]*syncTaskPlan{}
	edges := 0
	var walk func([]GitHubSyncTask, string, int) error
	walk = func(tasks []GitHubSyncTask, parent string, depth int) error {
		if depth > 8 {
			return githubFailure("invalid_argument", "task hierarchy exceeds 8 levels")
		}
		for _, task := range tasks {
			if len(plans) >= 25 {
				return githubFailure("invalid_argument", "maximum 25 tasks per synchronization")
			}
			if !syncValidExternalID(task.ExternalID) || byID[task.ExternalID] != nil {
				return githubFailure("invalid_argument", "invalid or duplicate external_id in inventory")
			}
			if strings.TrimSpace(task.Title) == "" || len(task.Title) > 256 || githubSecretPattern.MatchString(task.Title) {
				return githubFailure("invalid_argument", "invalid task title")
			}
			if task.Body != nil && (len(*task.Body) > 64000 || strings.Contains(*task.Body, syncMarkerPrefix) || githubSecretPattern.MatchString(*task.Body)) {
				return githubFailure("invalid_argument", "invalid task body or reserved marker")
			}
			if parent != "" && task.ParentExternalID != "" && task.ParentExternalID != parent {
				return githubFailure("invalid_argument", "nested child conflicts with parent_external_id")
			}
			if parent != "" {
				task.ParentExternalID = parent
			}
			if task.ParentExternalID != "" {
				edges++
				if !syncValidExternalID(task.ParentExternalID) || task.ParentExternalID == task.ExternalID {
					return githubFailure("invalid_argument", "invalid parent_external_id")
				}
			}
			if task.Labels != nil {
				if len(*task.Labels) > 100 {
					return githubFailure("invalid_argument", "too many labels")
				}
				seen := map[string]bool{}
				for _, v := range *task.Labels {
					k := strings.ToLower(v)
					if strings.TrimSpace(v) == "" || len(v) > 100 || strings.ContainsAny(v, "\r\n\x00") || githubSecretPattern.MatchString(v) || seen[k] {
						return githubFailure("invalid_argument", "invalid or duplicate label")
					}
					seen[k] = true
				}
			}
			seen := map[string]bool{}
			for _, id := range task.BlockedBy {
				edges++
				if !syncValidExternalID(id) || id == task.ExternalID || seen[id] {
					return githubFailure("invalid_argument", "invalid or duplicate dependency external_id")
				}
				seen[id] = true
			}
			if edges > 50 {
				return githubFailure("invalid_argument", "maximum 50 parent/dependency edges")
			}
			if len(task.Fields) > 10 {
				return githubFailure("invalid_argument", "maximum 10 explicit fields per task")
			}
			p := &syncTaskPlan{task: task, result: GitHubSyncItemResult{ExternalID: task.ExternalID, Steps: []GitHubSyncStep{}, Status: "pending"}}
			byID[task.ExternalID] = p
			plans = append(plans, p)
			if len(task.Children) > 0 {
				if err := walk(task.Children, task.ExternalID, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if len(items) == 0 {
		return nil, githubFailure("invalid_argument", "inventory must contain tasks")
	}
	if e := walk(items, "", 1); e != nil {
		return nil, e
	}
	// Reject cycles in either intended graph before any remote mutation.
	for _, parentGraph := range []bool{true, false} {
		visiting, done := map[string]bool{}, map[string]bool{}
		var visit func(string) bool
		visit = func(id string) bool {
			if visiting[id] {
				return false
			}
			if done[id] || byID[id] == nil {
				return true
			}
			visiting[id] = true
			p := byID[id]
			refs := p.task.BlockedBy
			if parentGraph {
				refs = nil
				if p.task.ParentExternalID != "" {
					refs = []string{p.task.ParentExternalID}
				}
			}
			for _, r := range refs {
				if !visit(r) {
					return false
				}
			}
			delete(visiting, id)
			done[id] = true
			return true
		}
		for _, p := range plans {
			if !visit(p.task.ExternalID) {
				return nil, githubFailure("conflict", "cycle in intended parent/dependency graph")
			}
		}
	}
	return plans, nil
}
func syncIssuePatch(p *syncTaskPlan, mode string) map[string]any {
	m := map[string]any{}
	t := p.task
	if p.issue == nil {
		m["title"] = t.Title
		body := ""
		if t.Body != nil {
			body = *t.Body
		}
		m["body"] = syncBody(body, t.ExternalID)
		if t.Labels != nil {
			m["labels"] = *t.Labels
		}
		return m
	}
	if mode == "create_missing" {
		return m
	}
	if p.issue.Identity.Title != t.Title {
		m["title"] = t.Title
	}
	if t.Body != nil && p.issue.Body != syncBody(*t.Body, t.ExternalID) {
		m["body"] = syncBody(*t.Body, t.ExternalID)
	}
	if t.Labels != nil && !syncSameStrings(p.issue.Labels, *t.Labels) {
		m["labels"] = *t.Labels
	}
	return m
}
func syncPatchMatches(i syncIssue, m map[string]any) bool {
	for k, v := range m {
		switch k {
		case "title":
			if i.Identity.Title != v.(string) {
				return false
			}
		case "body":
			if i.Body != v.(string) {
				return false
			}
		case "labels":
			if !syncSameStrings(i.Labels, v.([]string)) {
				return false
			}
		}
	}
	return true
}
func syncUncertain(msg string) error {
	return &GitHubAPIError{Code: "uncertain_mutation", Message: msg, Outcome: "uncertain"}
}
func (g githubProjectClient) createSyncIssue(ctx context.Context, repo string, p *syncTaskPlan, j *syncJournal) (*syncIssue, error) {
	id := p.task.ExternalID
	// Check authoritative list again immediately before POST; do not trust an
	// earlier dry-run or a cached search index to prove absence.
	index, e := g.syncIssueIndex(ctx, repo)
	if e != nil {
		return nil, e
	}
	existing, e := index.match(id)
	if e != nil {
		return nil, e
	}
	if existing != nil {
		return nil, githubFailure("conflict", "external_id appeared after preview; retry synchronization")
	}
	if s := j.states[id]; s != "" && s != "clear" {
		return nil, syncUncertain("journal records an existing or pending issue; reconcile before creating")
	}
	if e = j.set(id, "pending"); e != nil {
		return nil, e
	}
	var w syncIssueWire
	_, e = g.rest(ctx, http.MethodPost, "/repos/"+repo+"/issues", nil, p.issuePatch, &w)
	if e != nil {
		if githubErrorDetails(e, "").Outcome != "uncertain" {
			if je := j.set(id, "clear"); je != nil {
				return nil, je
			}
			return nil, e
		}
		// Exactly one POST. Recover by exact marker, not title.
		index, re := g.syncIssueIndex(ctx, repo)
		if re == nil {
			existing, re = index.match(id)
			if re == nil && existing != nil {
				if je := j.set(id, strconv.Itoa(existing.Identity.Number)); je != nil {
					return existing, je
				}
				if !syncPatchMatches(*existing, p.issuePatch) {
					return existing, githubFailure("partial_mutation", "recovered issue exists but requested properties differ")
				}
				return existing, nil
			}
		}
		return nil, e
	}
	created, e := g.decodeSyncIssue(w, repo)
	if e != nil {
		return nil, syncUncertain("issue creation returned an invalid identity; reconcile marker before retry")
	}
	ids, e := syncIDs(created.Body)
	if e != nil || len(ids) != 1 || ids[0] != id {
		return &created, syncUncertain("created issue did not preserve external_id marker")
	}
	if e = j.set(id, strconv.Itoa(created.Identity.Number)); e != nil {
		return &created, e
	}
	if !syncPatchMatches(created, p.issuePatch) {
		return &created, githubFailure("partial_mutation", "issue exists but GitHub did not confirm all requested properties")
	}
	return &created, nil
}
func (g githubProjectClient) updateSyncIssue(ctx context.Context, p *syncTaskPlan) (*syncIssue, error) {
	old := p.issue
	current, e := g.syncGetIssue(ctx, old.Identity.ref())
	if e != nil {
		return old, e
	}
	if current.Identity.ID != old.Identity.ID || current.Identity.Title != old.Identity.Title || current.Body != old.Body || !syncSameStrings(current.Labels, old.Labels) || current.UpdatedAt != old.UpdatedAt {
		return &current, githubFailure("conflict", "issue changed since synchronization preview; replan before updating")
	}
	path, e := old.Identity.ref().path(g.config, true)
	if e != nil {
		return old, e
	}
	_, e = g.rest(ctx, http.MethodPatch, path, nil, p.issuePatch, nil)
	if e != nil && githubErrorDetails(e, "").Outcome != "uncertain" {
		return old, e
	}
	actual, re := g.syncGetIssue(ctx, old.Identity.ref())
	if re != nil || actual.Identity.ID != old.Identity.ID || !syncPatchMatches(actual, p.issuePatch) {
		if e != nil {
			return old, e
		}
		return old, syncUncertain("issue update accepted but desired state could not be verified")
	}
	return &actual, nil
}
func syncPartialError(out GitHubSyncOutput) error {
	outcome := "confirmed_failure"
	for _, r := range out.Items {
		for _, s := range r.Steps {
			if s.Error != nil && s.Error.Outcome == "uncertain" {
				outcome = "uncertain"
			}
		}
	}
	if !out.DryRun && (out.Created+out.Updated > 0) {
		outcome = "partial_success"
	}
	return &GitHubAPIError{Code: "partial_failure", Message: "one or more tasks could not be synchronized; inspect per-task steps and retry with the same external IDs", Outcome: outcome}
}
func syncResolveProjectRef(in GitHubSyncInput) (GitHubProjectRef, error) {
	org := in.Organization
	if org == "" {
		org = in.Owner
	}
	if in.Owner != "" && in.Organization != "" && !strings.EqualFold(in.Owner, in.Organization) {
		return GitHubProjectRef{}, githubFailure("invalid_argument", "owner and organization disagree")
	}
	if !githubOrgPattern.MatchString(org) || in.ProjectNumber < 1 || in.ProjectNumber > 2147483647 {
		return GitHubProjectRef{}, githubFailure("invalid_argument", "invalid organization or project_number")
	}
	return GitHubProjectRef{Organization: org, ProjectNumber: in.ProjectNumber}, nil
}
func githubProjectCreateTasks(ctx context.Context, c Config, in GitHubSyncInput) (GitHubSyncOutput, error) {
	if in.Mode != "" && in.Mode != "create_missing" {
		return GitHubSyncOutput{}, githubFailure("invalid_argument", "create_tasks uses create_missing mode; use sync to update issue properties")
	}
	in.Mode = "create_missing"
	return githubProjectSync(ctx, c, in)
}

// The only public issue creation path is this compound project workflow.
// Standard issue CRUD remains owned by the GitHub plugin.
func githubProjectSync(ctx context.Context, c Config, in GitHubSyncInput) (GitHubSyncOutput, error) {
	out := GitHubSyncOutput{DryRun: in.DryRun, Items: []GitHubSyncItemResult{}}
	ref, e := syncResolveProjectRef(in)
	if e != nil {
		return out, e
	}
	if in.Mode == "" {
		in.Mode = "upsert"
	}
	if in.Mode != "upsert" && in.Mode != "create_missing" {
		return out, githubFailure("invalid_argument", "mode must be upsert or create_missing")
	}
	g := newGitHubProjectClient(c.GitHubProjects)
	if e = g.config.authorizeRepository(in.Repository, !in.DryRun); e != nil {
		return out, e
	}
	if e = g.config.authorize(ref.Organization, !in.DryRun); e != nil {
		return out, githubFailure("permission_denied", e.Error())
	}
	owner, _, _ := githubRepoParts(in.Repository)
	if !strings.EqualFold(owner, ref.Organization) {
		return out, githubFailure("invalid_argument", "repository must belong to the project organization")
	}
	plans, e := syncFlatten(in.Items)
	if e != nil {
		return out, e
	}
	project, e := g.project(ctx, ref, !in.DryRun)
	if e != nil {
		return out, e
	}
	if project["closed"] == true {
		return out, githubFailure("conflict", "target project is closed")
	}
	projectID := githubString(project["id"])
	j, e := openSyncJournal(ctx, in.Repository, in.DryRun)
	if e != nil {
		return out, e
	}
	defer j.close()
	index, e := g.syncIssueIndex(ctx, in.Repository)
	if e != nil {
		return out, e
	}
	fields, e := g.syncFields(ctx, ref, projectID)
	if e != nil {
		return out, e
	}
	byID := map[string]*syncTaskPlan{}
	for _, p := range plans {
		byID[p.task.ExternalID] = p
	}
	resolve := func(id string) (*syncIssue, error) {
		if p := byID[id]; p != nil {
			if p.result.Status == "failed" || p.result.Status == "conflict" {
				return nil, githubFailure("dependency_unavailable", "referenced inventory task failed validation")
			}
			return p.issue, nil
		}
		i, e := index.match(id)
		if e != nil {
			return nil, e
		}
		if i == nil {
			return nil, githubFailure("invalid_argument", "referenced external_id is not present in inventory or repository")
		}
		state := j.states[id]
		if state != "" && state != "pending" && state != "clear" && state != strconv.Itoa(i.Identity.Number) {
			return nil, githubFailure("conflict", "referenced external_id journal points to a different issue")
		}
		return i, nil
	}
	// Preflight every task before the first remote write.
	for _, p := range plans {
		id := p.task.ExternalID
		p.issue, e = index.match(id)
		if e != nil {
			p.result.fail("identity", e)
			p.result.Status = "conflict"
			continue
		}
		if p.issue != nil {
			p.result.identity(*p.issue)
		}
		state := j.states[id]
		if p.issue == nil && state != "" && state != "clear" {
			p.result.fail("identity", syncUncertain("journal records a prior issue creation without a matching remote marker"))
			p.result.Status = "conflict"
			continue
		}
		if p.issue != nil && state != "" && state != "clear" && state != "pending" && state != strconv.Itoa(p.issue.Identity.Number) {
			p.result.fail("identity", githubFailure("conflict", "journal points to a different issue number"))
			p.result.Status = "conflict"
			continue
		}
		p.fields, e = syncResolveFields(fields, p.task)
		if e != nil {
			p.result.fail("fields", e)
			p.result.Status = "conflict"
			continue
		}
		p.issuePatch = syncIssuePatch(p, in.Mode)
		if p.issue != nil {
			p.item, e = g.syncMembership(ctx, p.issue.Identity, projectID)
			if e != nil {
				p.result.fail("membership", e)
				continue
			}
			if p.item != nil {
				p.result.ProjectItemID = p.item.ID
				if p.item.Archived {
					p.result.fail("membership", githubFailure("conflict", "existing project item is archived; restore explicitly before synchronization"))
					p.result.Status = "conflict"
					continue
				}
				if len(p.fields) > 0 {
					p.expectedValues, e = g.syncFieldValues(ctx, projectID, p.issue.Identity, p.item.ID)
					if e == nil {
						for _, f := range p.fields {
							if !syncFieldMatches(p.expectedValues, f) {
								p.fieldChanges = append(p.fieldChanges, f)
							}
						}
					}
				}
				if e != nil {
					p.result.fail("fields", e)
					continue
				}
			} else {
				p.fieldChanges = p.fields
			}
		} else {
			p.fieldChanges = p.fields
		}
	}
	for _, p := range plans {
		if p.result.Status != "pending" {
			continue
		}
		if p.task.ParentExternalID != "" {
			parent, err := resolve(p.task.ParentExternalID)
			if err != nil {
				p.result.fail("parent", err)
				p.result.Status = "conflict"
				continue
			}
			p.parentMissing = true
			if p.issue != nil {
				old, err := g.parentIssue(ctx, p.issue.Identity.ref())
				if err != nil {
					p.result.fail("parent", err)
					continue
				}
				if old != nil {
					if parent == nil || old.ID != parent.Identity.ID {
						p.result.fail("parent", githubFailure("conflict", "existing issue has a different parent"))
						p.result.Status = "conflict"
						continue
					}
					p.parentMissing = false
				} else if parent != nil {
					if err = g.syncCheckParentCycle(ctx, p.issue.Identity, parent.Identity); err != nil {
						p.result.fail("parent", err)
						p.result.Status = "conflict"
						continue
					}
				}
			}
		}
		var blockers []GitHubIssueIdentity
		if p.issue != nil && len(p.task.BlockedBy) > 0 {
			blockers, e = g.allRelated(ctx, p.issue.Identity.ref(), "/dependencies/blocked_by")
			if e != nil {
				p.result.fail("dependencies", e)
				continue
			}
		}
		for _, id := range p.task.BlockedBy {
			target, err := resolve(id)
			if err != nil {
				p.result.fail("dependency", err)
				p.result.Status = "conflict"
				break
			}
			if target != nil && p.issue != nil && target.Identity.ID == p.issue.Identity.ID {
				p.result.fail("dependency", githubFailure("conflict", "self dependency"))
				p.result.Status = "conflict"
				break
			}
			if target != nil && githubIssueIndex(blockers, target.Identity.ID) >= 0 {
				continue
			}
			if target != nil && p.issue != nil {
				if err = g.checkDependencyCycle(ctx, p.issue.Identity, target.Identity); err != nil {
					p.result.fail("dependency", err)
					p.result.Status = "conflict"
					break
				}
			}
			p.missingBlockers = append(p.missingBlockers, id)
		}
	}
	// Propagate preflight conflicts to tasks referencing a rejected task.
	for pass := 0; pass < len(plans); pass++ {
		changed := false
		for _, p := range plans {
			if p.result.Status != "pending" {
				continue
			}
			refs := append([]string{}, p.task.BlockedBy...)
			if p.task.ParentExternalID != "" {
				refs = append(refs, p.task.ParentExternalID)
			}
			for _, id := range refs {
				if q := byID[id]; q != nil && q.result.Status != "pending" {
					p.result.fail("references", githubFailure("dependency_unavailable", "referenced task failed preflight"))
					p.result.Status = "conflict"
					changed = true
					break
				}
			}
		}
		if !changed {
			break
		}
	}
	if in.DryRun {
		for _, p := range plans {
			if p.result.Status == "pending" {
				p.result.Status = "success"
				switch {
				case p.issue == nil:
					p.result.Action = "would_create"
					p.result.step("issue", "would_create", nil)
				case len(p.issuePatch) > 0 || p.item == nil || p.parentMissing || len(p.missingBlockers) > 0 || len(p.fieldChanges) > 0:
					p.result.Action = "would_update"
				default:
					p.result.Action = "unchanged"
				}
				if p.issue != nil && len(p.issuePatch) > 0 {
					p.result.step("issue", "would_update", nil)
				}
				if p.item == nil {
					p.result.step("project_membership", "would_add", nil)
				}
				if p.parentMissing {
					p.result.step("parent", "would_add", nil)
				}
				for _, id := range p.missingBlockers {
					p.result.step("dependency:"+id, "would_add", nil)
				}
				for _, f := range p.fieldChanges {
					p.result.step("field:"+f.Name, "would_update", nil)
				}
			}
		}
	} else {
		// First establish durable issue identities. Relationships run only after
		// all issue identities exist, permitting references to later tasks.
		for _, p := range plans {
			if p.result.Status != "pending" {
				continue
			}
			if ctx.Err() != nil {
				p.result.fail("issue", githubFailure("cancelled", "synchronization cancelled"))
				continue
			}
			if p.issue == nil {
				p.issue, e = g.createSyncIssue(ctx, in.Repository, p, j)
				if p.issue != nil {
					p.result.identity(*p.issue)
					p.result.Action = "created"
				}
				if e != nil {
					p.result.fail("issue", e)
					continue
				}
				p.result.step("issue", "created", nil)
			} else {
				if e = j.set(p.task.ExternalID, strconv.Itoa(p.issue.Identity.Number)); e != nil {
					p.result.fail("identity", e)
					continue
				}
				p.result.Action = "unchanged"
				if len(p.issuePatch) > 0 {
					p.issue, e = g.updateSyncIssue(ctx, p)
					if e != nil {
						p.result.fail("issue", e)
						continue
					}
					p.result.Action = "updated"
					p.result.step("issue", "updated", nil)
				}
			}
		}
		for _, p := range plans {
			if p.result.Status != "pending" || p.issue == nil {
				continue
			}
			if ctx.Err() != nil {
				p.result.fail("project_membership", githubFailure("cancelled", "synchronization cancelled"))
				continue
			}
			item, changed, err := g.ensureSyncMembership(ctx, projectID, p.issue.Identity, p.item)
			if err != nil {
				p.result.fail("project_membership", err)
				continue
			}
			if p.item != nil && p.item.ID != item.ID {
				p.result.fail("project_membership", githubFailure("conflict", "project item changed since preview"))
				continue
			}
			p.item = item
			p.result.ProjectItemID = item.ID
			if changed {
				if p.result.Action == "unchanged" {
					p.result.Action = "updated"
				}
				p.result.step("project_membership", "added", nil)
			}
			if p.task.ParentExternalID != "" {
				parent, err := resolve(p.task.ParentExternalID)
				if err == nil && parent == nil {
					err = githubFailure("dependency_unavailable", "parent task has no confirmed issue")
				}
				if err == nil {
					var r GitHubRelationshipOutput
					r, err = githubIssueManageSubissue(ctx, c, GitHubSubissueManageInput{GitHubIssueRef: parent.Identity.ref(), Child: p.issue.Identity.ref(), Action: "add"})
					if err == nil && r.Changed {
						if p.result.Action == "unchanged" {
							p.result.Action = "updated"
						}
						p.result.step("parent", "added", nil)
					}
				}
				if err != nil {
					p.result.fail("parent", err)
				}
			}
			for _, id := range p.task.BlockedBy {
				target, err := resolve(id)
				if err == nil && target == nil {
					err = githubFailure("dependency_unavailable", "blocking task has no confirmed issue")
				}
				if err == nil {
					var r GitHubRelationshipOutput
					r, err = githubIssueManageDependency(ctx, c, GitHubDependencyManageInput{GitHubIssueRef: p.issue.Identity.ref(), Target: target.Identity.ref(), Direction: "blocked_by", Action: "add"})
					if err == nil && r.Changed {
						if p.result.Action == "unchanged" {
							p.result.Action = "updated"
						}
						p.result.step("dependency:"+id, "added", nil)
					}
				}
				if err != nil {
					p.result.fail("dependency:"+id, err)
				}
			}
			if p.result.Status == "failed" {
				p.result.step("fields", "deferred", nil)
				continue
			}
			for _, field := range p.fields {
				changed, err := g.ensureSyncField(ctx, projectID, p.issue.Identity, item.ID, field, p.expectedValues)
				if err != nil {
					p.result.fail("field:"+field.Name, err)
					continue
				}
				if changed {
					if p.result.Action == "unchanged" {
						p.result.Action = "updated"
					}
					p.result.step("field:"+field.Name, "updated", nil)
				}
			}
			if p.result.Status == "pending" {
				p.result.Status = "success"
			}
		}
	}
	for _, p := range plans {
		r := p.result
		if r.Action == "" {
			r.Action = "none"
		}
		switch r.Action {
		case "created":
			out.Created++
		case "updated":
			out.Updated++
		case "would_create":
			out.WouldCreate++
		case "would_update":
			out.WouldUpdate++
		case "unchanged":
			if r.Status == "success" {
				out.Unchanged++
			}
		}
		if r.Status == "conflict" {
			out.Conflicts++
		} else if r.Status != "success" {
			out.Failed++
		}
		out.Items = append(out.Items, r)
	}
	if out.Failed+out.Conflicts > 0 {
		return out, syncPartialError(out)
	}
	return out, nil
}

// Strictly decode typed GraphQL fragments without treating missing values as
// empty collections. This is shared by the project-specific helpers.
func syncDecode(v any, out any) error {
	if v == nil {
		return githubFailure("invalid_response", "missing GraphQL data")
	}
	b, e := json.Marshal(v)
	if e != nil || json.Unmarshal(b, out) != nil {
		return githubFailure("invalid_response", "invalid GraphQL data")
	}
	return nil
}

func (g githubProjectClient) syncCheckParentCycle(ctx context.Context, child, parent GitHubIssueIdentity) error {
	seen := map[int64]bool{}
	for depth := 0; depth < 8; depth++ {
		if parent.ID == child.ID || seen[parent.ID] {
			return githubFailure("conflict", "parent relationship would create a cycle")
		}
		seen[parent.ID] = true
		next, e := g.parentIssue(ctx, parent.ref())
		if e != nil {
			return e
		}
		if next == nil {
			return nil
		}
		parent = *next
	}
	return githubFailure("scan_incomplete", "parent ancestry exceeds supported depth")
}

// The SDK cannot infer recursive Go types. Publish a bounded, strict schema
// for nested children, while retaining typed decoding and server validation.
func githubSyncInputSchema() map[string]any {
	stringType := func() map[string]any { return map[string]any{"type": "string"} }
	array := func(item any, max int) map[string]any {
		return map[string]any{"type": "array", "items": item, "maxItems": max}
	}
	object := func(props map[string]any, required ...string) map[string]any {
		m := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		if len(required) > 0 {
			m["required"] = required
		}
		return m
	}
	field := object(map[string]any{
		"field": stringType(), "option": stringType(), "options": array(stringType(), 100), "text": stringType(),
		"number": map[string]any{"type": "number"}, "date": stringType(), "iteration": stringType(),
		"clear": map[string]any{"type": "boolean"},
	}, "field")
	var task func(int) map[string]any
	task = func(depth int) map[string]any {
		props := map[string]any{
			"external_id": stringType(), "title": stringType(), "body": stringType(),
			"labels": array(stringType(), 100), "status": stringType(), "priority": stringType(),
			"fields": array(field, 10), "parent_external_id": stringType(), "blocked_by": array(stringType(), 50),
		}
		if depth < 8 {
			props["children"] = array(task(depth+1), 25)
		} else {
			props["children"] = array(map[string]any{"type": "object"}, 0)
		}
		return object(props, "external_id", "title")
	}
	return object(map[string]any{
		"organization": stringType(), "owner": stringType(), "project_number": map[string]any{"type": "integer", "minimum": 1},
		"repository": stringType(), "mode": map[string]any{"type": "string", "enum": []string{"upsert", "create_missing"}},
		"dry_run": map[string]any{"type": "boolean"}, "items": array(task(1), 25),
	}, "repository", "project_number", "items")
}
