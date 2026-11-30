package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"time"
)

var githubAdminTools = []string{
	"github_project_create", "github_project_copy", "github_project_create_field",
	"github_project_edit_field", "github_project_delete_field", "github_project_convert_draft",
	"github_project_views", "github_project_manage_view", "github_project_status_update",
	"github_project_manage_repository", "github_project_manage_iteration",
}

func isGitHubAdminTool(name string) bool {
	for _, n := range githubAdminTools {
		if n == name {
			return true
		}
	}
	return false
}
func adminName(s string) bool {
	return strings.TrimSpace(s) == s && len(s) > 0 && len(s) <= 256 && !strings.ContainsAny(s, "\r\n\x00") && !githubSecretPattern.MatchString(s)
}
func adminText(s string, max int) bool {
	return len(s) <= max && !strings.ContainsRune(s, 0) && !githubSecretPattern.MatchString(s)
}
func adminDate(s string) bool       { _, e := time.Parse("2006-01-02", s); return e == nil }
func adminInvalid(msg string) error { return githubFailure("invalid_argument", msg) }
func adminDestructive(c GitHubProjectConfig, confirm bool) error {
	if !c.AllowDestructive || !confirm {
		return githubFailure("permission_denied", "destructive operation requires allow_destructive and confirm=true")
	}
	return nil
}

type GitHubAdminProject struct {
	ID     string `json:"id"`
	Number int    `json:"number"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	Closed bool   `json:"closed"`
	Owner  struct {
		ID    string `json:"id"`
		Login string `json:"login"`
	} `json:"owner"`
}
type GitHubAdminRepository struct {
	ID   string `json:"id"`
	Name string `json:"nameWithOwner"`
}
type GitHubAdminOption struct {
	ID          string `json:"id,omitempty"`
	Name        string `json:"name"`
	Color       string `json:"color"`
	Description string `json:"description"`
}
type GitHubAdminIteration struct {
	ID        string `json:"id,omitempty"`
	Title     string `json:"title"`
	StartDate string `json:"start_date"`
	Duration  int    `json:"duration"`
}
type GitHubAdminIterationConfig struct {
	StartDate  string                 `json:"start_date"`
	Duration   int                    `json:"duration"`
	Iterations []GitHubAdminIteration `json:"iterations"`
}
type adminIterationWire struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	StartDate string `json:"startDate"`
	Duration  int    `json:"duration"`
}
type GitHubAdminField struct {
	ID            string              `json:"id"`
	Name          string              `json:"name"`
	DataType      string              `json:"dataType"`
	IsIssueField  *bool               `json:"isIssueField"`
	UpdatedAt     string              `json:"updatedAt"`
	Options       []GitHubAdminOption `json:"options,omitempty"`
	MultiOptions  []GitHubAdminOption `json:"multiSelectOptions,omitempty"`
	Configuration *struct {
		Duration   int                  `json:"duration"`
		StartDay   int                  `json:"startDay"`
		Iterations []adminIterationWire `json:"iterations"`
		Completed  []adminIterationWire `json:"completedIterations"`
	} `json:"configuration,omitempty"`
}
type GitHubAdminView struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	Number        int     `json:"number"`
	Layout        string  `json:"layout"`
	Filter        *string `json:"filter"`
	UpdatedAt     string  `json:"updatedAt"`
	Configuration struct {
		VisibleFields adminConnection[GitHubAdminField] `json:"visibleFields"`
	} `json:"configuration"`
}
type GitHubAdminStatus struct {
	ID         string  `json:"id"`
	Body       *string `json:"body"`
	Status     *string `json:"status"`
	StartDate  *string `json:"startDate"`
	TargetDate *string `json:"targetDate"`
	CreatedAt  string  `json:"createdAt"`
	Project    struct {
		ID string `json:"id"`
	} `json:"project"`
}
type GitHubAdminDraftItem struct {
	ID       string `json:"id"`
	Archived bool   `json:"isArchived"`
	Project  struct {
		ID string `json:"id"`
	} `json:"project"`
	Content *struct {
		Type       string `json:"__typename"`
		ID         string `json:"id"`
		Number     int    `json:"number,omitempty"`
		Title      string `json:"title"`
		Repository struct {
			Name string `json:"nameWithOwner"`
		} `json:"repository"`
	} `json:"content"`
}
type GitHubAdminOutput struct {
	Changed      bool                   `json:"changed"`
	Confirmed    bool                   `json:"confirmed"`
	Project      *GitHubAdminProject    `json:"project,omitempty"`
	Field        *GitHubAdminField      `json:"field,omitempty"`
	View         *GitHubAdminView       `json:"view,omitempty"`
	StatusUpdate *GitHubAdminStatus     `json:"status_update,omitempty"`
	Repository   *GitHubAdminRepository `json:"repository,omitempty"`
	Item         *GitHubAdminDraftItem  `json:"item,omitempty"`
}
type adminConnection[T any] struct {
	Nodes      []T          `json:"nodes"`
	PageInfo   syncPageInfo `json:"pageInfo"`
	TotalCount *int         `json:"totalCount"`
}

func adminCollect[T any](ctx context.Context, load func(string) (adminConnection[T], error), id func(T) string) ([]T, error) {
	all := []T{}
	seen, cursors := map[string]bool{}, map[string]bool{}
	cursor := ""
	total := -1
	for n := 0; n < 20; n++ {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		page, e := load(cursor)
		if e != nil {
			return nil, e
		}
		if page.Nodes == nil || page.TotalCount == nil || *page.TotalCount < 0 || *page.TotalCount > 1000 {
			return nil, githubFailure("scan_incomplete", "invalid or oversized project configuration collection")
		}
		if total < 0 {
			total = *page.TotalCount
		}
		if total != *page.TotalCount {
			return nil, githubFailure("conflict", "configuration collection changed during pagination")
		}
		for _, v := range page.Nodes {
			k := id(v)
			if !githubID(k) || seen[k] {
				return nil, githubFailure("conflict", "invalid or duplicate configuration identity")
			}
			seen[k] = true
			all = append(all, v)
		}
		var next bool
		cursor, next, e = syncNext(page.PageInfo, cursors)
		if e != nil {
			return nil, e
		}
		if !next {
			if len(all) != total {
				return nil, githubFailure("scan_incomplete", "configuration collection is incomplete")
			}
			return all, nil
		}
		if len(page.Nodes) == 0 {
			return nil, githubFailure("scan_incomplete", "empty configuration page has next cursor")
		}
	}
	return nil, githubFailure("scan_incomplete", "configuration exceeds pagination limit")
}
func adminProjectCollection[T any](ctx context.Context, g githubProjectClient, ref GitHubProjectRef, pid, connection, selection string, id func(T) string) ([]T, error) {
	return adminCollect(ctx, func(cursor string) (adminConnection[T], error) {
		var c adminConnection[T]
		d, e := g.page(ctx, GitHubProjectPageInput{GitHubProjectRef: ref, GitHubProjectPage: GitHubProjectPage{Limit: 50, Cursor: cursor}}, connection, selection)
		if e != nil {
			return c, e
		}
		if githubString(d.Data["id"]) != pid {
			return c, githubFailure("conflict", "project identity changed")
		}
		e = syncDecode(d.Data[connection], &c)
		return c, e
	}, id)
}

const adminProjectSelection = githubProjectSummary + " owner{... on Organization{id login}}"
const adminFieldSelection = "__typename ... on ProjectV2FieldCommon{id name dataType isIssueField updatedAt} ... on ProjectV2SingleSelectField{options{id name color description}} ... on ProjectV2MultiSelectField{multiSelectOptions{id name color description}} ... on ProjectV2IterationField{configuration{duration startDay iterations{id title startDate duration} completedIterations{id title startDate duration}}}"
const adminViewSelection = "id number name layout filter updatedAt configuration{visibleFields(first:100){" + githubPageInfo + " nodes{" + githubFieldIdentity + "}}}"
const adminStatusSelection = "id body status startDate targetDate createdAt project{id}"
const adminDraftSelection = "id isArchived project{id} content{__typename ... on DraftIssue{id title} ... on Issue{id number title repository{nameWithOwner}}}"

func (g githubProjectClient) adminProject(ctx context.Context, ref GitHubProjectRef, write bool) (string, error) {
	p, e := g.project(ctx, ref, write)
	if e != nil {
		return "", e
	}
	if write {
		closed, ok := p["closed"].(bool)
		if !ok || closed {
			return "", githubFailure("conflict", "project is closed or state unavailable")
		}
	}
	return githubString(p["id"]), nil
}
func (g githubProjectClient) adminRepository(ctx context.Context, org, repo string, write bool) (GitHubAdminRepository, error) {
	var out GitHubAdminRepository
	if e := g.config.authorizeRepository(repo, write); e != nil {
		return out, e
	}
	o, n, e := githubRepoParts(repo)
	if e != nil {
		return out, e
	}
	if !strings.EqualFold(o, org) {
		return out, githubFailure("permission_denied", "repository must belong to project organization")
	}
	d, e := g.call(ctx, "query($owner:String!,$name:String!){repository(owner:$owner,name:$name){id nameWithOwner}}", map[string]any{"owner": o, "name": n})
	if e != nil {
		return out, e
	}
	if e = syncDecode(d["repository"], &out); e != nil {
		return out, e
	}
	if !githubID(out.ID) || !strings.EqualFold(out.Name, repo) {
		return out, githubFailure("conflict", "repository identity mismatch")
	}
	return out, nil
}
func (g githubProjectClient) adminOrgProjects(ctx context.Context, org string, write bool) (string, []GitHubAdminProject, error) {
	if e := g.config.authorize(org, write); e != nil {
		return "", nil, githubFailure("permission_denied", e.Error())
	}
	ownerID := ""
	projects, e := adminCollect(ctx, func(cursor string) (adminConnection[GitHubAdminProject], error) {
		var c adminConnection[GitHubAdminProject]
		var after any
		if cursor != "" {
			after = cursor
		}
		q := "query($org:String!,$after:String){organization(login:$org){id login projectsV2(first:50,after:$after){" + githubPageInfo + " nodes{" + adminProjectSelection + "}}}}"
		d, e := g.call(ctx, q, map[string]any{"org": org, "after": after})
		if e != nil {
			return c, e
		}
		o := githubObject(d["organization"])
		id := githubString(o["id"])
		if !githubID(id) || !strings.EqualFold(githubString(o["login"]), org) || (ownerID != "" && ownerID != id) {
			return c, githubFailure("conflict", "organization identity mismatch")
		}
		ownerID = id
		if e = syncDecode(o["projectsV2"], &c); e != nil {
			return c, e
		}
		for _, p := range c.Nodes {
			if p.Owner.ID != id || !strings.EqualFold(p.Owner.Login, org) || p.Number < 1 {
				return c, githubFailure("invalid_response", "project owner identity mismatch")
			}
		}
		return c, nil
	}, func(p GitHubAdminProject) string { return p.ID })
	return ownerID, projects, e
}
func (g githubProjectClient) adminFields(ctx context.Context, ref GitHubProjectRef, pid string) ([]GitHubAdminField, error) {
	return adminProjectCollection(ctx, g, ref, pid, "fields", adminFieldSelection, func(f GitHubAdminField) string { return f.ID })
}
func (g githubProjectClient) adminViews(ctx context.Context, ref GitHubProjectRef, pid string) ([]GitHubAdminView, error) {
	return adminProjectCollection(ctx, g, ref, pid, "views", adminViewSelection, func(v GitHubAdminView) string { return v.ID })
}
func (g githubProjectClient) adminRepos(ctx context.Context, ref GitHubProjectRef, pid string) ([]GitHubAdminRepository, error) {
	return adminProjectCollection(ctx, g, ref, pid, "repositories", "id nameWithOwner", func(r GitHubAdminRepository) string { return r.ID })
}
func (g githubProjectClient) adminDraft(ctx context.Context, pid, itemID string) (GitHubAdminDraftItem, error) {
	var out GitHubAdminDraftItem
	if !githubID(itemID) {
		return out, adminInvalid("invalid item_id")
	}
	d, e := g.call(ctx, "query($id:ID!){node(id:$id){... on ProjectV2Item{"+adminDraftSelection+"}}}", map[string]any{"id": itemID})
	if e != nil {
		return out, e
	}
	if e = syncDecode(d["node"], &out); e != nil {
		return out, e
	}
	if out.ID != itemID || out.Project.ID != pid || out.Content == nil || !githubID(out.Content.ID) {
		return out, githubFailure("permission_denied", "item is not accessible in selected project")
	}
	return out, nil
}

// Guard non-idempotent creation with the same durable private journal
// implementation as sync, in a separate organization-scoped namespace.
// A lost response never results in an automatic repeat. Explicit operation IDs
// distinguish deliberately identical creations; they are not GitHub API keys.
func adminCreateGuard(ctx context.Context, org, op, operationID string, input map[string]any, run func() error) error {
	if operationID != "" && !syncValidExternalID(operationID) {
		return adminInvalid("invalid operation_id")
	}
	// Key named resources by their destination identity, even if a caller
	// changes ancillary inputs after an ambiguous result. Project create
	// and copy share the same key. Status reports are append-only and may
	// legitimately have identical content, so use an optional explicit ID.
	var key []any
	switch op {
	case "createProjectV2", "copyProjectV2":
		key = []any{"project", input["ownerId"], strings.ToLower(githubString(input["title"]))}
	case "createProjectV2Field", "createProjectV2View":
		key = []any{op, input["projectId"], strings.ToLower(githubString(input["name"]))}
	case "convertProjectV2DraftIssueItemToIssue":
		key = []any{op, input["itemId"]}
	case "createLabel", "createMilestone", "createIssueType":
		key = []any{op, input["scope"], strings.ToLower(githubString(input["name"]))}
	case "createProjectV2StatusUpdate":
		if operationID != "" {
			key = []any{op, input["projectId"], operationID}
		} else {
			key = []any{op, input}
		}
	default:
		return adminInvalid("unsupported guarded creation")
	}
	raw, e := json.Marshal(key)
	if e != nil {
		return adminInvalid("invalid creation input")
	}
	sum := sha256.Sum256(raw)
	id := hex.EncodeToString(sum[:])
	j, e := openSyncJournal(ctx, "project-admin:"+strings.ToLower(org), false)
	if e != nil {
		return e
	}
	defer j.close()
	if j.states[id] == "pending" {
		return syncUncertain("previous creation outcome is unresolved; inspect project state and reconcile the admin journal before retrying")
	}
	if j.states[id] != "" && j.states[id] != "clear" {
		return githubFailure("conflict", "creation operation already confirmed; inspect the resource rather than repeating it")
	}
	if e = j.set(id, "pending"); e != nil {
		return e
	}
	e = run()
	if e != nil {
		if githubErrorDetails(e, "").Outcome == "confirmed_failure" {
			if x := j.set(id, "clear"); x != nil {
				return x
			}
		}
		return e
	}
	if e = j.set(id, "1"); e != nil {
		return syncUncertain("creation confirmed by GitHub but local journal update failed; inspect actual resource")
	}
	return nil
}
func adminMutationError(e, readErr error, msg string) error {
	if e != nil && readErr == nil && githubErrorDetails(e, "").Outcome == "confirmed_failure" {
		return e
	}
	return syncUncertain(msg)
}

type GitHubAdminCreateProjectInput struct {
	Organization string `json:"organization"`
	Title        string `json:"title"`
	Repository   string `json:"repository,omitempty"`
}
type GitHubAdminCopyProjectInput struct {
	GitHubProjectRef
	TargetOrganization string `json:"target_organization,omitempty"`
	Title              string `json:"title"`
	IncludeDraftIssues bool   `json:"include_draft_issues,omitempty"`
}

func (g githubProjectClient) adminCreateProject(ctx context.Context, org, title, source, repository string, drafts bool) (GitHubAdminOutput, error) {
	out := GitHubAdminOutput{}
	if !adminName(title) {
		return out, adminInvalid("invalid project title")
	}
	// Initial read only; repeat the name scan while holding the journal lock.
	owner, projects, e := g.adminOrgProjects(ctx, org, true)
	if e != nil {
		return out, e
	}
	for _, p := range projects {
		if strings.EqualFold(p.Title, title) {
			return out, githubFailure("conflict", "a project with this title already exists; inspect it before creating")
		}
	}
	input := map[string]any{"ownerId": owner, "title": title}
	op, typ := "createProjectV2", "CreateProjectV2Input"
	if source != "" {
		op, typ = "copyProjectV2", "CopyProjectV2Input"
		input["projectId"] = source
		input["includeDraftIssues"] = drafts
	}
	if repository != "" {
		r, e := g.adminRepository(ctx, org, repository, true)
		if e != nil {
			return out, e
		}
		input["repositoryId"] = r.ID
	}
	e = adminCreateGuard(ctx, org, op, "", input, func() error {
		// Recheck uniqueness while the local journal lock is held.
		actual, ps, e := g.adminOrgProjects(ctx, org, true)
		if e != nil {
			return e
		}
		if actual != owner {
			return githubFailure("conflict", "organization identity changed")
		}
		for _, p := range ps {
			if strings.EqualFold(p.Title, title) {
				return githubFailure("conflict", "project title already exists")
			}
		}
		m, e := g.mutate(ctx, op, typ, "projectV2{"+adminProjectSelection+"}", input)
		if e != nil {
			return e
		}
		var created GitHubAdminProject
		if syncDecode(m.Data["projectV2"], &created) != nil || !githubID(created.ID) || created.Number < 1 || created.Owner.ID != owner || !strings.EqualFold(created.Owner.Login, org) || created.Title != title {
			return syncUncertain("project creation response did not confirm identity")
		}
		out.Project = &created
		out.Changed = true
		out.Confirmed = true
		if repository != "" {
			rs, e := g.adminRepos(ctx, GitHubProjectRef{Organization: org, ProjectNumber: created.Number}, created.ID)
			if e != nil {
				return &GitHubAPIError{Code: "partial_failure", Message: "project created; repository link could not be verified", Outcome: "partial_success"}
			}
			found := false
			for _, r := range rs {
				if r.ID == input["repositoryId"] && strings.EqualFold(r.Name, repository) {
					found = true
				}
			}
			if !found {
				return &GitHubAPIError{Code: "partial_failure", Message: "project created; requested repository link was not confirmed", Outcome: "partial_success"}
			}
		}
		return nil
	})
	return out, e
}
func githubProjectCreate(ctx context.Context, c Config, in GitHubAdminCreateProjectInput) (GitHubAdminOutput, error) {
	return newGitHubProjectClient(c.GitHubProjects).adminCreateProject(ctx, in.Organization, in.Title, "", in.Repository, false)
}
func githubProjectCopy(ctx context.Context, c Config, in GitHubAdminCopyProjectInput) (GitHubAdminOutput, error) {
	g := newGitHubProjectClient(c.GitHubProjects)
	target := in.TargetOrganization
	if target == "" {
		target = in.Organization
	}
	if e := g.config.authorize(target, true); e != nil {
		return GitHubAdminOutput{}, githubFailure("permission_denied", e.Error())
	}
	if in.IncludeDraftIssues && !strings.EqualFold(target, in.Organization) {
		return GitHubAdminOutput{}, githubFailure("permission_denied", "copying draft contents across organizations is disabled")
	}
	source, e := g.adminProject(ctx, in.GitHubProjectRef, false)
	if e != nil {
		return GitHubAdminOutput{}, e
	}
	return g.adminCreateProject(ctx, target, in.Title, source, "", in.IncludeDraftIssues)
}
func adminFieldType(s string) bool {
	switch s {
	case "TEXT", "NUMBER", "DATE", "SINGLE_SELECT", "MULTI_SELECT", "ITERATION":
		return true
	}
	return false
}
func adminColor(s string) bool {
	switch s {
	case "BLUE", "GRAY", "GREEN", "ORANGE", "PINK", "PURPLE", "RED", "YELLOW":
		return true
	}
	return false
}
func adminFieldFind(fields []GitHubAdminField, key string) (GitHubAdminField, error) {
	if !adminName(key) {
		return GitHubAdminField{}, adminInvalid("invalid field reference")
	}
	return syncResolveNamed(fields, key, func(f GitHubAdminField) string { return f.ID }, func(f GitHubAdminField) string { return f.Name })
}
func adminFieldID(fields []GitHubAdminField, id string) *GitHubAdminField {
	for _, f := range fields {
		if f.ID == id {
			return &f
		}
	}
	return nil
}
func adminFieldNameAvailable(fields []GitHubAdminField, name, except string) error {
	for _, f := range fields {
		if f.ID != except && strings.EqualFold(f.Name, name) {
			return githubFailure("conflict", "field name already exists")
		}
	}
	return nil
}
func adminCustomField(f GitHubAdminField) error {
	if !adminFieldType(f.DataType) || f.IsIssueField == nil || *f.IsIssueField {
		return githubFailure("unsupported_field", "not an editable project custom field")
	}
	return nil
}
func adminExistingOptions(f *GitHubAdminField) []GitHubAdminOption {
	if f == nil {
		return nil
	}
	if f.DataType == "MULTI_SELECT" {
		return f.MultiOptions
	}
	return f.Options
}
func adminNormalizeOptions(requested []GitHubAdminOption, existing []GitHubAdminOption) ([]GitHubAdminOption, bool, error) {
	if len(requested) < 1 || len(requested) > 100 {
		return nil, false, adminInvalid("options require 1-100 entries")
	}
	byID := map[string]GitHubAdminOption{}
	byName := map[string][]GitHubAdminOption{}
	for _, v := range existing {
		if !githubID(v.ID) || byID[v.ID].ID != "" {
			return nil, false, githubFailure("invalid_response", "invalid existing option identities")
		}
		byID[v.ID] = v
		key := strings.ToLower(v.Name)
		byName[key] = append(byName[key], v)
	}
	names, used := map[string]bool{}, map[string]bool{}
	out := append([]GitHubAdminOption{}, requested...)
	for n := range out {
		v := &out[n]
		key := strings.ToLower(v.Name)
		if !adminName(v.Name) || !adminText(v.Description, 1024) || !adminColor(v.Color) || names[key] {
			return nil, false, adminInvalid("invalid or duplicate project field option")
		}
		names[key] = true
		if v.ID == "" {
			matches := byName[key]
			if len(matches) > 1 {
				return nil, false, githubFailure("conflict", "ambiguous existing option name")
			}
			if len(matches) == 1 {
				v.ID = matches[0].ID
			}
		}
		if v.ID != "" {
			if byID[v.ID].ID == "" || used[v.ID] {
				return nil, false, adminInvalid("unknown or duplicate existing option ID")
			}
			used[v.ID] = true
		}
	}
	return out, len(used) < len(existing), nil
}
func adminOptionsMatch(want, got []GitHubAdminOption) bool {
	if len(want) != len(got) {
		return false
	}
	for n, v := range want {
		g := got[n]
		if !githubID(g.ID) || (v.ID != "" && v.ID != g.ID) || v.Name != g.Name || v.Color != g.Color || v.Description != g.Description {
			return false
		}
	}
	return true
}
func adminExistingIterations(f *GitHubAdminField) []adminIterationWire {
	if f == nil || f.Configuration == nil {
		return nil
	}
	return append(append([]adminIterationWire{}, f.Configuration.Completed...), f.Configuration.Iterations...)
}
func adminNormalizeIterations(in GitHubAdminIterationConfig, existing []adminIterationWire) (GitHubAdminIterationConfig, bool, error) {
	out := in
	out.Iterations = append([]GitHubAdminIteration{}, in.Iterations...)
	if !adminDate(in.StartDate) || in.Duration < 1 || in.Duration > 365 || len(in.Iterations) < 1 || len(in.Iterations) > 100 {
		return out, false, adminInvalid("iteration configuration requires start_date, duration 1-365 and 1-100 iterations")
	}
	byID := map[string]adminIterationWire{}
	byKey := map[string][]adminIterationWire{}
	for _, v := range existing {
		if !githubID(v.ID) || byID[v.ID].ID != "" {
			return out, false, githubFailure("invalid_response", "invalid existing iteration identities")
		}
		byID[v.ID] = v
		k := strings.ToLower(v.Title) + "\x00" + v.StartDate
		byKey[k] = append(byKey[k], v)
	}
	used := map[string]bool{}
	names := map[string]bool{}
	previousEnd := time.Time{}
	sort.Slice(out.Iterations, func(i, j int) bool { return out.Iterations[i].StartDate < out.Iterations[j].StartDate })
	for n := range out.Iterations {
		v := &out.Iterations[n]
		start, e := time.Parse("2006-01-02", v.StartDate)
		k := strings.ToLower(v.Title)
		if e != nil || !adminName(v.Title) || v.Duration < 1 || v.Duration > 365 || names[k] || start.Before(previousEnd) {
			return out, false, adminInvalid("invalid, duplicate or overlapping iterations")
		}
		if n == 0 && v.StartDate != in.StartDate {
			return out, false, adminInvalid("start_date must match first iteration")
		}
		names[k] = true
		previousEnd = start.AddDate(0, 0, v.Duration)
		if v.ID == "" {
			matches := byKey[k+"\x00"+v.StartDate]
			if len(matches) > 1 {
				return out, false, githubFailure("conflict", "ambiguous existing iteration")
			}
			if len(matches) == 1 {
				v.ID = matches[0].ID
			}
		}
		if v.ID != "" {
			if byID[v.ID].ID == "" || used[v.ID] {
				return out, false, adminInvalid("unknown or duplicate iteration ID")
			}
			used[v.ID] = true
		}
	}
	return out, len(used) < len(existing), nil
}
func adminIterationInput(c GitHubAdminIterationConfig) map[string]any {
	values := []map[string]any{}
	for _, v := range c.Iterations {
		m := map[string]any{"title": v.Title, "startDate": v.StartDate, "duration": v.Duration}
		if v.ID != "" {
			m["id"] = v.ID
		}
		values = append(values, m)
	}
	return map[string]any{"startDate": c.StartDate, "duration": c.Duration, "iterations": values}
}
func adminIterationsMatch(want GitHubAdminIterationConfig, got GitHubAdminField) bool {
	if got.Configuration == nil || want.Duration != got.Configuration.Duration {
		return false
	}
	vs := adminExistingIterations(&got)
	sort.Slice(vs, func(i, j int) bool { return vs[i].StartDate < vs[j].StartDate })
	if len(vs) != len(want.Iterations) {
		return false
	}
	for n, v := range want.Iterations {
		g := vs[n]
		if !githubID(g.ID) || (v.ID != "" && v.ID != g.ID) || v.Title != g.Title || v.StartDate != g.StartDate || v.Duration != g.Duration {
			return false
		}
	}
	return true
}

type GitHubAdminCreateFieldInput struct {
	GitHubProjectRef
	Name      string                      `json:"name"`
	DataType  string                      `json:"data_type"`
	Options   []GitHubAdminOption         `json:"options,omitempty"`
	Iteration *GitHubAdminIterationConfig `json:"iteration,omitempty"`
}
type GitHubAdminEditFieldInput struct {
	GitHubProjectRef
	Field   string              `json:"field"`
	Name    *string             `json:"name,omitempty"`
	Options []GitHubAdminOption `json:"options,omitempty"`
	Confirm bool                `json:"confirm,omitempty"`
}
type GitHubAdminDeleteFieldInput struct {
	GitHubProjectRef
	Field   string `json:"field"`
	Confirm bool   `json:"confirm"`
}
type GitHubAdminManageIterationInput struct {
	GitHubProjectRef
	Field         string                     `json:"field"`
	Configuration GitHubAdminIterationConfig `json:"configuration"`
	Confirm       bool                       `json:"confirm,omitempty"`
}

func githubProjectCreateField(ctx context.Context, c Config, in GitHubAdminCreateFieldInput) (GitHubAdminOutput, error) {
	out := GitHubAdminOutput{}
	g := newGitHubProjectClient(c.GitHubProjects)
	if !adminName(in.Name) || !adminFieldType(in.DataType) {
		return out, adminInvalid("invalid field name or data_type")
	}
	input := map[string]any{"name": in.Name, "dataType": in.DataType}
	var options []GitHubAdminOption
	var iteration GitHubAdminIterationConfig
	switch in.DataType {
	case "SINGLE_SELECT", "MULTI_SELECT":
		if in.Iteration != nil {
			return out, adminInvalid("iteration configuration is only for ITERATION fields")
		}
		var e error
		options, _, e = adminNormalizeOptions(in.Options, nil)
		if e != nil {
			return out, e
		}
		key := "singleSelectOptions"
		if in.DataType == "MULTI_SELECT" {
			key = "multiSelectOptions"
		}
		input[key] = options
	case "ITERATION":
		if in.Iteration == nil || in.Options != nil {
			return out, adminInvalid("ITERATION field requires only iteration configuration")
		}
		var e error
		iteration, _, e = adminNormalizeIterations(*in.Iteration, nil)
		if e != nil {
			return out, e
		}
		input["iterationConfiguration"] = adminIterationInput(iteration)
	default:
		if in.Options != nil || in.Iteration != nil {
			return out, adminInvalid("options/configuration do not match field type")
		}
	}
	pid, e := g.adminProject(ctx, in.GitHubProjectRef, true)
	if e != nil {
		return out, e
	}
	input["projectId"] = pid
	e = adminCreateGuard(ctx, in.Organization, "createProjectV2Field", "", input, func() error {
		defs, e := g.adminFields(ctx, in.GitHubProjectRef, pid)
		if e != nil {
			return e
		}
		if e = adminFieldNameAvailable(defs, in.Name, ""); e != nil {
			return e
		}
		m, e := g.mutate(ctx, "createProjectV2Field", "CreateProjectV2FieldInput", "projectV2Field{"+adminFieldSelection+"}", input)
		if e != nil {
			return e
		}
		var f GitHubAdminField
		if syncDecode(m.Data["projectV2Field"], &f) != nil || !githubID(f.ID) || f.Name != in.Name || f.DataType != in.DataType || adminCustomField(f) != nil {
			return syncUncertain("field creation response did not confirm identity")
		}
		if options != nil && !adminOptionsMatch(options, adminExistingOptions(&f)) || in.Iteration != nil && !adminIterationsMatch(iteration, f) {
			return syncUncertain("created field configuration could not be verified")
		}
		out.Field = &f
		out.Changed = true
		out.Confirmed = true
		return nil
	})
	return out, e
}
func (g githubProjectClient) adminEditField(ctx context.Context, ref GitHubProjectRef, field string, name *string, options []GitHubAdminOption, iteration *GitHubAdminIterationConfig, confirm bool) (GitHubAdminOutput, error) {
	out := GitHubAdminOutput{}
	if name == nil && options == nil && iteration == nil {
		return out, adminInvalid("no field changes supplied")
	}
	if name != nil && !adminName(*name) {
		return out, adminInvalid("invalid new field name")
	}
	pid, e := g.adminProject(ctx, ref, true)
	if e != nil {
		return out, e
	}
	defs, e := g.adminFields(ctx, ref, pid)
	if e != nil {
		return out, e
	}
	f, e := adminFieldFind(defs, field)
	if e != nil {
		return out, e
	}
	if e = adminCustomField(f); e != nil {
		return out, e
	}
	input := map[string]any{"fieldId": f.ID}
	targetName := f.Name
	if name != nil {
		if e = adminFieldNameAvailable(defs, *name, f.ID); e != nil {
			return out, e
		}
		targetName = *name
		if f.Name != targetName {
			input["name"] = targetName
		}
	}
	var wantOptions []GitHubAdminOption
	var wantIteration GitHubAdminIterationConfig
	if options != nil {
		if f.DataType != "SINGLE_SELECT" && f.DataType != "MULTI_SELECT" {
			return out, adminInvalid("options require select field")
		}
		var removes bool
		wantOptions, removes, e = adminNormalizeOptions(options, adminExistingOptions(&f))
		if e != nil {
			return out, e
		}
		if removes {
			if e = adminDestructive(g.config, confirm); e != nil {
				return out, e
			}
		}
		if !adminOptionsMatch(wantOptions, adminExistingOptions(&f)) {
			key := "singleSelectOptions"
			if f.DataType == "MULTI_SELECT" {
				key = "multiSelectOptions"
			}
			input[key] = wantOptions
		}
	}
	if iteration != nil {
		if f.DataType != "ITERATION" || f.Configuration == nil {
			return out, adminInvalid("iteration configuration requires ITERATION field")
		}
		var removes bool
		wantIteration, removes, e = adminNormalizeIterations(*iteration, adminExistingIterations(&f))
		if e != nil {
			return out, e
		}
		if removes {
			if e = adminDestructive(g.config, confirm); e != nil {
				return out, e
			}
		}
		if !adminIterationsMatch(wantIteration, f) {
			input["iterationConfiguration"] = adminIterationInput(wantIteration)
		}
	}
	matches := func(v GitHubAdminField) bool {
		return v.ID == f.ID && v.Name == targetName && v.DataType == f.DataType && (options == nil || adminOptionsMatch(wantOptions, adminExistingOptions(&v))) && (iteration == nil || adminIterationsMatch(wantIteration, v))
	}
	if len(input) == 1 {
		out.Field = &f
		out.Confirmed = true
		return out, nil
	}
	// Re-read the complete definition before replacing options/iterations.
	current, e := g.adminFields(ctx, ref, pid)
	if e != nil {
		return out, e
	}
	live := adminFieldID(current, f.ID)
	if live == nil || !reflect.DeepEqual(*live, f) {
		return out, githubFailure("conflict", "field changed after inspection")
	}
	if e = adminFieldNameAvailable(current, targetName, f.ID); e != nil {
		return out, e
	}
	_, mutationErr := g.mutate(ctx, "updateProjectV2Field", "UpdateProjectV2FieldInput", "projectV2Field{"+adminFieldSelection+"}", input)
	after, readErr := g.adminFields(ctx, ref, pid)
	if readErr == nil {
		if v := adminFieldID(after, f.ID); v != nil && matches(*v) {
			out.Field = v
			out.Changed = true
			out.Confirmed = true
			return out, nil
		}
	}
	return out, adminMutationError(mutationErr, readErr, "field update could not be verified; inspect field before retrying")
}
func githubProjectEditField(ctx context.Context, c Config, in GitHubAdminEditFieldInput) (GitHubAdminOutput, error) {
	return newGitHubProjectClient(c.GitHubProjects).adminEditField(ctx, in.GitHubProjectRef, in.Field, in.Name, in.Options, nil, in.Confirm)
}
func githubProjectManageIteration(ctx context.Context, c Config, in GitHubAdminManageIterationInput) (GitHubAdminOutput, error) {
	return newGitHubProjectClient(c.GitHubProjects).adminEditField(ctx, in.GitHubProjectRef, in.Field, nil, nil, &in.Configuration, in.Confirm)
}
func githubProjectDeleteField(ctx context.Context, c Config, in GitHubAdminDeleteFieldInput) (GitHubAdminOutput, error) {
	out := GitHubAdminOutput{}
	g := newGitHubProjectClient(c.GitHubProjects)
	if e := adminDestructive(g.config, in.Confirm); e != nil {
		return out, e
	}
	pid, e := g.adminProject(ctx, in.GitHubProjectRef, true)
	if e != nil {
		return out, e
	}
	defs, e := g.adminFields(ctx, in.GitHubProjectRef, pid)
	if e != nil {
		return out, e
	}
	f, e := adminFieldFind(defs, in.Field)
	if e != nil {
		return out, e
	}
	if e = adminCustomField(f); e != nil {
		return out, e
	}
	_, mutationErr := g.mutate(ctx, "deleteProjectV2Field", "DeleteProjectV2FieldInput", "projectV2Field{"+githubFieldIdentity+"}", map[string]any{"fieldId": f.ID})
	after, readErr := g.adminFields(ctx, in.GitHubProjectRef, pid)
	if readErr == nil && adminFieldID(after, f.ID) == nil {
		out.Field = &f
		out.Changed = true
		out.Confirmed = true
		return out, nil
	}
	return out, adminMutationError(mutationErr, readErr, "field deletion not verified; inspect project fields before retrying")
}

type GitHubAdminViewsInput struct {
	GitHubProjectRef
	GitHubProjectPage
}
type GitHubAdminViewsOutput struct {
	Views      []GitHubAdminView `json:"views"`
	PageInfo   syncPageInfo      `json:"page_info"`
	TotalCount int               `json:"total_count"`
}

func githubProjectViews(ctx context.Context, c Config, in GitHubAdminViewsInput) (GitHubAdminViewsOutput, error) {
	out := GitHubAdminViewsOutput{Views: []GitHubAdminView{}}
	g := newGitHubProjectClient(c.GitHubProjects)
	pid, e := g.adminProject(ctx, in.GitHubProjectRef, false)
	if e != nil {
		return out, e
	}
	data, e := g.page(ctx, GitHubProjectPageInput{GitHubProjectRef: in.GitHubProjectRef, GitHubProjectPage: in.GitHubProjectPage}, "views", adminViewSelection)
	if e != nil {
		return out, e
	}
	if githubString(data.Data["id"]) != pid {
		return out, githubFailure("conflict", "project identity changed")
	}
	var conn adminConnection[GitHubAdminView]
	if e = syncDecode(data.Data["views"], &conn); e != nil || conn.Nodes == nil || conn.TotalCount == nil || conn.PageInfo.HasNext == nil {
		return out, githubFailure("invalid_response", "invalid views page")
	}
	seen := map[string]bool{}
	for _, v := range conn.Nodes {
		if !githubID(v.ID) || seen[v.ID] {
			return out, githubFailure("invalid_response", "invalid or duplicate view identity")
		}
		seen[v.ID] = true
	}
	if _, _, e = syncNext(conn.PageInfo, map[string]bool{}); e != nil {
		return out, e
	}
	out.Views = conn.Nodes
	out.PageInfo = conn.PageInfo
	out.TotalCount = *conn.TotalCount
	return out, nil
}

type GitHubAdminManageViewInput struct {
	GitHubProjectRef
	Action        string    `json:"action" jsonschema:"create, edit or delete"`
	View          string    `json:"view,omitempty" jsonschema:"Existing view name or stable ID"`
	Name          *string   `json:"name,omitempty"`
	Layout        *string   `json:"layout,omitempty" jsonschema:"BOARD_LAYOUT, TABLE_LAYOUT, ROADMAP_LAYOUT"`
	Filter        *string   `json:"filter,omitempty"`
	VisibleFields *[]string `json:"visible_fields,omitempty" jsonschema:"Ordered field names or IDs; replaces visible field list"`
	Confirm       bool      `json:"confirm,omitempty"`
}

func adminViewLayout(s string) bool {
	switch s {
	case "BOARD_LAYOUT", "TABLE_LAYOUT", "ROADMAP_LAYOUT":
		return true
	}
	return false
}
func adminViewID(vs []GitHubAdminView, id string) *GitHubAdminView {
	for _, v := range vs {
		if v.ID == id {
			return &v
		}
	}
	return nil
}
func adminViewNameAvailable(vs []GitHubAdminView, name, except string) error {
	for _, v := range vs {
		if v.ID != except && strings.EqualFold(name, v.Name) {
			return githubFailure("conflict", "view name already exists")
		}
	}
	return nil
}
func adminViewFieldIDs(v GitHubAdminView) ([]string, error) {
	page := v.Configuration.VisibleFields
	if page.TotalCount == nil || page.Nodes == nil || page.PageInfo.HasNext == nil || *page.PageInfo.HasNext || *page.TotalCount != len(page.Nodes) {
		return nil, githubFailure("scan_incomplete", "view visible field list is incomplete")
	}
	ids := []string{}
	seen := map[string]bool{}
	for _, f := range page.Nodes {
		if !githubID(f.ID) || seen[f.ID] {
			return nil, githubFailure("invalid_response", "invalid visible field identity")
		}
		seen[f.ID] = true
		ids = append(ids, f.ID)
	}
	return ids, nil
}
func githubProjectManageView(ctx context.Context, c Config, in GitHubAdminManageViewInput) (GitHubAdminOutput, error) {
	out := GitHubAdminOutput{}
	g := newGitHubProjectClient(c.GitHubProjects)
	if in.Name != nil && !adminName(*in.Name) || in.Layout != nil && !adminViewLayout(*in.Layout) || in.Filter != nil && !adminText(*in.Filter, 4096) {
		return out, adminInvalid("invalid view name, layout or filter")
	}
	switch in.Action {
	case "create":
		if in.View != "" || in.Name == nil || in.Layout == nil || in.Filter != nil {
			return out, adminInvalid("create requires name and layout, no view or filter; edit filter afterwards")
		}
	case "edit":
		if !adminName(in.View) || in.Name == nil && in.Layout == nil && in.Filter == nil && in.VisibleFields == nil {
			return out, adminInvalid("edit requires existing view and changes")
		}
	case "delete":
		if !adminName(in.View) || in.Name != nil || in.Layout != nil || in.Filter != nil || in.VisibleFields != nil {
			return out, adminInvalid("delete requires only existing view and confirmation")
		}
		if e := adminDestructive(g.config, in.Confirm); e != nil {
			return out, e
		}
	default:
		return out, adminInvalid("unsupported view action")
	}
	pid, e := g.adminProject(ctx, in.GitHubProjectRef, true)
	if e != nil {
		return out, e
	}
	input := map[string]any{}
	var ids []string
	if in.VisibleFields != nil {
		if len(*in.VisibleFields) > 100 {
			return out, adminInvalid("at most 100 visible fields")
		}
		defs, e := g.adminFields(ctx, in.GitHubProjectRef, pid)
		if e != nil {
			return out, e
		}
		seen := map[string]bool{}
		ids = []string{}
		for _, key := range *in.VisibleFields {
			f, e := adminFieldFind(defs, key)
			if e != nil {
				return out, e
			}
			if seen[f.ID] {
				return out, adminInvalid("duplicate visible field")
			}
			seen[f.ID] = true
			ids = append(ids, f.ID)
		}
		input["configuration"] = map[string]any{"visibleFieldIds": ids}
	}
	if in.Name != nil {
		input["name"] = *in.Name
	}
	if in.Layout != nil {
		input["layout"] = *in.Layout
	}
	if in.Filter != nil {
		input["filter"] = *in.Filter
	}
	matches := func(v GitHubAdminView) bool {
		if in.Name != nil && v.Name != *in.Name || in.Layout != nil && v.Layout != *in.Layout {
			return false
		}
		if in.Filter != nil {
			actual := ""
			if v.Filter != nil {
				actual = *v.Filter
			}
			if actual != *in.Filter {
				return false
			}
		}
		if in.VisibleFields != nil {
			actual, e := adminViewFieldIDs(v)
			if e != nil || !reflect.DeepEqual(ids, actual) {
				return false
			}
		}
		return true
	}
	if in.Action == "create" {
		input["projectId"] = pid
		e = adminCreateGuard(ctx, in.Organization, "createProjectV2View", "", input, func() error {
			views, e := g.adminViews(ctx, in.GitHubProjectRef, pid)
			if e != nil {
				return e
			}
			if e = adminViewNameAvailable(views, *in.Name, ""); e != nil {
				return e
			}
			m, e := g.mutate(ctx, "createProjectV2View", "CreateProjectV2ViewInput", "projectV2View{"+adminViewSelection+"}", input)
			if e != nil {
				return e
			}
			var v GitHubAdminView
			if syncDecode(m.Data["projectV2View"], &v) != nil || !githubID(v.ID) || !matches(v) {
				return syncUncertain("created view configuration could not be verified")
			}
			out.View = &v
			out.Changed = true
			out.Confirmed = true
			return nil
		})
		return out, e
	}
	views, e := g.adminViews(ctx, in.GitHubProjectRef, pid)
	if e != nil {
		return out, e
	}
	view, e := syncResolveNamed(views, in.View, func(v GitHubAdminView) string { return v.ID }, func(v GitHubAdminView) string { return v.Name })
	if e != nil {
		return out, e
	}
	if in.Action == "edit" && in.Name != nil {
		if e = adminViewNameAvailable(views, *in.Name, view.ID); e != nil {
			return out, e
		}
	}
	if in.Action == "edit" && matches(view) {
		out.View = &view
		out.Confirmed = true
		return out, nil
	}
	// Check for concurrent configuration changes before mutation.
	now, e := g.adminViews(ctx, in.GitHubProjectRef, pid)
	if e != nil {
		return out, e
	}
	current := adminViewID(now, view.ID)
	if current == nil || !reflect.DeepEqual(*current, view) {
		return out, githubFailure("conflict", "view changed since inspection")
	}
	if in.Name != nil {
		if e = adminViewNameAvailable(now, *in.Name, view.ID); e != nil {
			return out, e
		}
	}
	input["viewId"] = view.ID
	op, typ := "updateProjectV2View", "UpdateProjectV2ViewInput"
	if in.Action == "delete" {
		op, typ = "deleteProjectV2View", "DeleteProjectV2ViewInput"
	}
	_, mutationErr := g.mutate(ctx, op, typ, "projectV2View{id}", input)
	after, readErr := g.adminViews(ctx, in.GitHubProjectRef, pid)
	if readErr == nil {
		v := adminViewID(after, view.ID)
		if in.Action == "delete" && v == nil {
			out.View = &view
			out.Changed = true
			out.Confirmed = true
			return out, nil
		}
		if in.Action == "edit" && v != nil && matches(*v) {
			out.View = v
			out.Changed = true
			out.Confirmed = true
			return out, nil
		}
	}
	return out, adminMutationError(mutationErr, readErr, "view mutation not verified; inspect project views before retrying")
}

type GitHubAdminConvertDraftInput struct {
	GitHubProjectRef
	ItemID     string `json:"item_id"`
	Repository string `json:"repository"`
}

func githubProjectConvertDraft(ctx context.Context, c Config, in GitHubAdminConvertDraftInput) (GitHubAdminOutput, error) {
	out := GitHubAdminOutput{}
	g := newGitHubProjectClient(c.GitHubProjects)
	if !githubID(in.ItemID) {
		return out, adminInvalid("invalid item_id")
	}
	if e := g.config.authorizeRepository(in.Repository, true); e != nil {
		return out, e
	}
	pid, e := g.adminProject(ctx, in.GitHubProjectRef, true)
	if e != nil {
		return out, e
	}
	repo, e := g.adminRepository(ctx, in.Organization, in.Repository, true)
	if e != nil {
		return out, e
	}
	check := func() (GitHubAdminDraftItem, bool, error) {
		i, e := g.adminDraft(ctx, pid, in.ItemID)
		if e != nil {
			return i, false, e
		}
		if i.Archived {
			return i, false, githubFailure("conflict", "archived item must be restored before conversion")
		}
		switch i.Content.Type {
		case "Issue":
			if !strings.EqualFold(i.Content.Repository.Name, repo.Name) || i.Content.Number < 1 {
				return i, false, githubFailure("conflict", "item is already an issue in a different repository")
			}
			return i, true, nil
		case "DraftIssue":
			return i, false, nil
		default:
			return i, false, adminInvalid("item must be a draft issue")
		}
	}
	old, converted, e := check()
	if e != nil {
		return out, e
	}
	if converted {
		out.Item = &old
		out.Confirmed = true
		return out, nil
	}
	input := map[string]any{"itemId": in.ItemID, "repositoryId": repo.ID}
	e = adminCreateGuard(ctx, in.Organization, "convertProjectV2DraftIssueItemToIssue", "", input, func() error {
		latest, already, e := check()
		if e != nil {
			return e
		}
		if already {
			out.Item = &latest
			out.Confirmed = true
			return nil
		}
		if latest.Content.ID != old.Content.ID {
			return githubFailure("conflict", "draft changed before conversion")
		}
		_, mutationErr := g.mutate(ctx, "convertProjectV2DraftIssueItemToIssue", "ConvertProjectV2DraftIssueItemToIssueInput", "item{"+adminDraftSelection+"}", input)
		v, converted, readErr := check()
		if readErr == nil && converted {
			out.Item = &v
			out.Changed = true
			out.Confirmed = true
			return nil
		}
		return adminMutationError(mutationErr, readErr, "draft conversion could not be verified; inspect project item before retrying")
	})
	return out, e
}

type GitHubAdminManageRepositoryInput struct {
	GitHubProjectRef
	Action     string `json:"action" jsonschema:"link, unlink or list"`
	Repository string `json:"repository,omitempty"`
	Confirm    bool   `json:"confirm,omitempty"`
}
type GitHubAdminRepositoryOutput struct {
	Changed      bool                    `json:"changed"`
	Confirmed    bool                    `json:"confirmed"`
	Repository   *GitHubAdminRepository  `json:"repository,omitempty"`
	Repositories []GitHubAdminRepository `json:"repositories,omitempty"`
}

func githubProjectManageRepository(ctx context.Context, c Config, in GitHubAdminManageRepositoryInput) (GitHubAdminRepositoryOutput, error) {
	out := GitHubAdminRepositoryOutput{}
	g := newGitHubProjectClient(c.GitHubProjects)
	if in.Action != "list" && in.Action != "link" && in.Action != "unlink" {
		return out, adminInvalid("invalid repository action")
	}
	if (in.Action == "list") != (in.Repository == "") {
		return out, adminInvalid("repository required for link/unlink only")
	}
	if in.Action == "unlink" {
		if e := adminDestructive(g.config, in.Confirm); e != nil {
			return out, e
		}
	}
	if len(g.config.Repositories) == 0 {
		return out, githubFailure("permission_denied", "repository linking requires explicit repository allowlist")
	}
	pid, e := g.adminProject(ctx, in.GitHubProjectRef, in.Action != "list")
	if e != nil {
		return out, e
	}
	if in.Action == "list" {
		rs, e := g.adminRepos(ctx, in.GitHubProjectRef, pid)
		if e != nil {
			return out, e
		}
		out.Repositories = []GitHubAdminRepository{}
		for _, r := range rs {
			o, _, e := githubRepoParts(r.Name)
			if e != nil || !strings.EqualFold(o, in.Organization) || g.config.authorizeRepository(r.Name, false) != nil {
				return GitHubAdminRepositoryOutput{}, githubFailure("permission_denied", "linked repository collection includes unauthorized repository")
			}
			out.Repositories = append(out.Repositories, r)
		}
		out.Confirmed = true
		return out, nil
	}
	repo, e := g.adminRepository(ctx, in.Organization, in.Repository, true)
	if e != nil {
		return out, e
	}
	linked := func() (bool, error) {
		rs, e := g.adminRepos(ctx, in.GitHubProjectRef, pid)
		if e != nil {
			return false, e
		}
		for _, r := range rs {
			if r.ID == repo.ID {
				if !strings.EqualFold(r.Name, repo.Name) {
					return false, githubFailure("conflict", "linked repository identity mismatch")
				}
				return true, nil
			}
		}
		return false, nil
	}
	before, e := linked()
	if e != nil {
		return out, e
	}
	desired := in.Action == "link"
	if before == desired {
		out.Repository = &repo
		out.Confirmed = true
		return out, nil
	}
	op, typ := "linkProjectV2ToRepository", "LinkProjectV2ToRepositoryInput"
	if !desired {
		op, typ = "unlinkProjectV2FromRepository", "UnlinkProjectV2FromRepositoryInput"
	}
	_, mutationErr := g.mutate(ctx, op, typ, "repository{id nameWithOwner}", map[string]any{"projectId": pid, "repositoryId": repo.ID})
	after, readErr := linked()
	if readErr == nil && after == desired {
		out.Repository = &repo
		out.Changed = true
		out.Confirmed = true
		return out, nil
	}
	return out, adminMutationError(mutationErr, readErr, "repository link mutation not verified; inspect linked repositories before retrying")
}

type GitHubAdminStatusInput struct {
	GitHubProjectRef
	Action      string `json:"action,omitempty" jsonschema:"publish (default) or list"`
	Body        string `json:"body,omitempty"`
	Status      string `json:"status,omitempty" jsonschema:"ON_TRACK, AT_RISK, OFF_TRACK, COMPLETE, INACTIVE"`
	StartDate   string `json:"start_date,omitempty"`
	TargetDate  string `json:"target_date,omitempty"`
	OperationID string `json:"operation_id,omitempty"`
	GitHubProjectPage
}
type GitHubAdminStatusOutput struct {
	Changed       bool                `json:"changed"`
	Confirmed     bool                `json:"confirmed"`
	StatusUpdate  *GitHubAdminStatus  `json:"status_update,omitempty"`
	StatusUpdates []GitHubAdminStatus `json:"status_updates,omitempty"`
	PageInfo      *syncPageInfo       `json:"page_info,omitempty"`
	TotalCount    *int                `json:"total_count,omitempty"`
}

func adminStatusValue(s string) bool {
	switch s {
	case "ON_TRACK", "AT_RISK", "OFF_TRACK", "COMPLETE", "INACTIVE":
		return true
	}
	return false
}
func githubProjectStatusUpdate(ctx context.Context, c Config, in GitHubAdminStatusInput) (GitHubAdminStatusOutput, error) {
	out := GitHubAdminStatusOutput{}
	g := newGitHubProjectClient(c.GitHubProjects)
	if in.Action == "" {
		in.Action = "publish"
	}
	if in.Action == "list" {
		if in.Body != "" || in.Status != "" || in.StartDate != "" || in.TargetDate != "" || in.OperationID != "" {
			return out, adminInvalid("list accepts pagination only")
		}
		pid, e := g.adminProject(ctx, in.GitHubProjectRef, false)
		if e != nil {
			return out, e
		}
		data, e := g.page(ctx, GitHubProjectPageInput{GitHubProjectRef: in.GitHubProjectRef, GitHubProjectPage: in.GitHubProjectPage}, "statusUpdates", adminStatusSelection)
		if e != nil {
			return out, e
		}
		if githubString(data.Data["id"]) != pid {
			return out, githubFailure("conflict", "project identity changed")
		}
		var conn adminConnection[GitHubAdminStatus]
		if e = syncDecode(data.Data["statusUpdates"], &conn); e != nil || conn.Nodes == nil || conn.TotalCount == nil || conn.PageInfo.HasNext == nil {
			return out, githubFailure("invalid_response", "invalid status update page")
		}
		seen := map[string]bool{}
		for _, v := range conn.Nodes {
			if !githubID(v.ID) || v.Project.ID != pid || seen[v.ID] {
				return out, githubFailure("invalid_response", "invalid status update identity")
			}
			seen[v.ID] = true
		}
		if _, _, e = syncNext(conn.PageInfo, map[string]bool{}); e != nil {
			return out, e
		}
		out.StatusUpdates = conn.Nodes
		out.PageInfo = &conn.PageInfo
		out.TotalCount = conn.TotalCount
		out.Confirmed = true
		return out, nil
	}
	if in.Action != "publish" || !adminStatusValue(in.Status) || !adminText(in.Body, 65536) || in.Limit != 0 || in.Cursor != "" {
		return out, adminInvalid("publish requires valid status and optional body, not pagination")
	}
	if in.StartDate != "" && !adminDate(in.StartDate) || in.TargetDate != "" && !adminDate(in.TargetDate) || in.StartDate != "" && in.TargetDate != "" && in.StartDate > in.TargetDate {
		return out, adminInvalid("invalid status date range")
	}
	pid, e := g.adminProject(ctx, in.GitHubProjectRef, true)
	if e != nil {
		return out, e
	}
	input := map[string]any{"projectId": pid, "status": in.Status, "body": in.Body}
	if in.StartDate != "" {
		input["startDate"] = in.StartDate
	}
	if in.TargetDate != "" {
		input["targetDate"] = in.TargetDate
	}
	e = adminCreateGuard(ctx, in.Organization, "createProjectV2StatusUpdate", in.OperationID, input, func() error {
		m, e := g.mutate(ctx, "createProjectV2StatusUpdate", "CreateProjectV2StatusUpdateInput", "statusUpdate{"+adminStatusSelection+"}", input)
		if e != nil {
			return e
		}
		var u GitHubAdminStatus
		if syncDecode(m.Data["statusUpdate"], &u) != nil || !githubID(u.ID) || u.Project.ID != pid || u.Status == nil || *u.Status != in.Status || in.Body != "" && (u.Body == nil || *u.Body != in.Body) || in.StartDate != "" && (u.StartDate == nil || *u.StartDate != in.StartDate) || in.TargetDate != "" && (u.TargetDate == nil || *u.TargetDate != in.TargetDate) {
			return syncUncertain("status update response did not confirm requested publication")
		}
		out.StatusUpdate = &u
		out.Changed = true
		out.Confirmed = true
		return nil
	})
	return out, e
}
