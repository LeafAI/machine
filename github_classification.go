package main

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var githubClassificationTools = []string{"github_label_manage", "github_milestone_manage", "github_issue_type_manage"}

func isGitHubClassificationTool(n string) bool {
	for _, s := range githubClassificationTools {
		if n == s {
			return true
		}
	}
	return false
}
func isGitHubClassificationRepoTool(n string) bool {
	return n == "github_label_manage" || n == "github_milestone_manage"
}

type GitHubClassificationPage struct {
	Page    int `json:"page,omitempty"`
	PerPage int `json:"per_page,omitempty"`
}
type GitHubClassificationResult[T any] struct {
	Confirmed  bool `json:"confirmed"`
	Changed    bool `json:"changed"`
	Reconciled bool `json:"reconciled"`
	Resource   *T   `json:"resource,omitempty"`
	Items      *[]T `json:"items,omitempty"`
	TotalCount *int `json:"total_count,omitempty"`
	NextPage   *int `json:"next_page,omitempty"`
}

func classPage[T any](all []T, p GitHubClassificationPage) (GitHubClassificationResult[T], error) {
	out := GitHubClassificationResult[T]{}
	if p.Page == 0 {
		p.Page = 1
	}
	if p.PerPage == 0 {
		p.PerPage = 30
	}
	if p.Page < 1 || p.Page > 1000 || p.PerPage < 1 || p.PerPage > 100 {
		return out, adminInvalid("page must be 1-1000 and per_page 1-100")
	}
	start := min(len(all), (p.Page-1)*p.PerPage)
	end := min(len(all), start+p.PerPage)
	rows := append([]T{}, all[start:end]...)
	total := len(all)
	out.Items = &rows
	out.TotalCount = &total
	out.Confirmed = true
	if end < len(all) {
		next := p.Page + 1
		out.NextPage = &next
	}
	return out, nil
}
func classRESTList[T any](ctx context.Context, g githubProjectClient, path string, query url.Values, id func(T) string, valid func(T) bool) ([]T, error) {
	all := []T{}
	seen := map[string]bool{}
	if query == nil {
		query = url.Values{}
	}
	query.Set("per_page", "100")
	for p := 1; p <= 20; p++ {
		query.Set("page", strconv.Itoa(p))
		var rows []T
		next, e := g.rest(ctx, http.MethodGet, path, query, nil, &rows)
		if e != nil {
			return nil, e
		}
		if rows == nil || len(rows) > 100 {
			return nil, githubFailure("invalid_response", "invalid classification collection")
		}
		for _, r := range rows {
			k := id(r)
			if k == "" || seen[k] || !valid(r) {
				return nil, githubFailure("conflict", "invalid or duplicate classification identity")
			}
			seen[k] = true
			all = append(all, r)
		}
		if !next {
			return all, nil
		}
		if len(rows) == 0 {
			return nil, githubFailure("scan_incomplete", "empty classification page has next link")
		}
	}
	return nil, githubFailure("scan_incomplete", "classification collection exceeds 2000 entries")
}
func classUniqueName[T any](rows []T, name, except string, id, nameOf func(T) string) error {
	for _, v := range rows {
		if id(v) != except && strings.EqualFold(nameOf(v), name) {
			return githubFailure("conflict", "classification name already exists")
		}
	}
	return nil
}
func classFind[T any](rows []T, key string, id, name func(T) string) (T, error) {
	if !adminName(key) {
		var zero T
		return zero, adminInvalid("invalid classification reference")
	}
	var found T
	count := 0
	for _, v := range rows {
		if id(v) == key || strings.EqualFold(name(v), key) {
			found = v
			count++
		}
	}
	if count != 1 {
		return found, githubFailure("invalid_argument", "classification reference must resolve uniquely")
	}
	if !githubID(id(found)) {
		return found, githubFailure("invalid_response", "invalid classification identity")
	}
	return found, nil
}
func classByID[T any](rows []T, key string, id func(T) string) *T {
	for _, v := range rows {
		if id(v) == key {
			return &v
		}
	}
	return nil
}

// Desired-state updates verify the original definition immediately before
// mutation and read the actual state afterward, including after lost responses.
// Counts and unrelated metadata are excluded from the concurrency comparison.
func classChange[T any](ctx context.Context, old T, load func() ([]T, error), id func(T) string, same func(T, T) bool, validate func([]T) error, match func(T) bool, remove bool, mutate func() error) (GitHubClassificationResult[T], error) {
	out := GitHubClassificationResult[T]{}
	if !remove && match(old) {
		out.Resource = &old
		out.Confirmed = true
		return out, nil
	}
	live, e := load()
	if e != nil {
		return out, e
	}
	current := classByID(live, id(old), id)
	if current == nil || !same(*current, old) {
		return out, githubFailure("conflict", "classification changed after inspection")
	}
	if validate != nil {
		if e = validate(live); e != nil {
			return out, e
		}
	}
	if e = ctx.Err(); e != nil {
		return out, githubFailure("cancelled", "classification mutation cancelled")
	}
	mutationErr := mutate()
	after, readErr := load()
	if readErr == nil {
		v := classByID(after, id(old), id)
		if remove && v == nil {
			out.Resource = &old
			out.Confirmed = true
			out.Changed = true
			out.Reconciled = mutationErr != nil
			return out, nil
		}
		if !remove && v != nil && match(*v) {
			out.Resource = v
			out.Confirmed = true
			out.Changed = true
			out.Reconciled = mutationErr != nil
			return out, nil
		}
	}
	return out, adminMutationError(mutationErr, readErr, "classification mutation not verified; inspect current definition before retrying")
}
func classCreate[T any](ctx context.Context, org, kind, scope, name string, load func() ([]T, error), id, nameOf func(T) string, match func(T) bool, mutate func() (T, error)) (GitHubClassificationResult[T], error) {
	out := GitHubClassificationResult[T]{}
	// Reuse the durable creation guard. Scope and name are independent of
	// optional metadata, so changing a color or description cannot replay a POST.
	e := adminCreateGuard(ctx, org, kind, "", map[string]any{"scope": strings.ToLower(scope), "name": name}, func() error {
		rows, e := load()
		if e != nil {
			return e
		}
		if e = classUniqueName(rows, name, "", id, nameOf); e != nil {
			return e
		}
		created, mutationErr := mutate()
		if mutationErr != nil && githubErrorDetails(mutationErr, "").Outcome == "confirmed_failure" {
			return mutationErr
		}
		after, readErr := load()
		if readErr != nil {
			return syncUncertain("creation not verified; inspect actual definition before retrying")
		}
		var found *T
		for _, v := range after {
			if strings.EqualFold(nameOf(v), name) {
				if found != nil {
					return syncUncertain("ambiguous creation result; inspect actual definitions")
				}
				found = &v
			}
		}
		if found == nil || !match(*found) || mutationErr == nil && (id(created) == "" || id(created) != id(*found)) {
			return syncUncertain("creation not verified; inspect actual definition before retrying")
		}
		out.Resource = found
		out.Confirmed = true
		out.Changed = true
		out.Reconciled = mutationErr != nil
		return nil
	})
	return out, e
}

type GitHubLabelDefinition struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Color       string  `json:"color"`
	Description *string `json:"description"`
	Default     bool    `json:"isDefault"`
	UpdatedAt   *string `json:"updatedAt"`
	Repository  struct {
		ID   string `json:"id"`
		Name string `json:"nameWithOwner"`
	} `json:"repository"`
}
type GitHubLabelManageInput struct {
	GitHubRepositoryRef
	GitHubClassificationPage
	Action      string  `json:"action" jsonschema:"list, get, create, edit or delete; does not assign labels to issues"`
	Label       string  `json:"label,omitempty" jsonschema:"Existing label name or GraphQL ID"`
	Name        *string `json:"name,omitempty"`
	Color       *string `json:"color,omitempty" jsonschema:"Six hexadecimal digits without #"`
	Description *string `json:"description,omitempty"`
	Confirm     bool    `json:"confirm,omitempty"`
}

var classHexColor = regexp.MustCompile("^[0-9a-fA-F]{6}$")

const classLabelSelection = "id name color description isDefault updatedAt repository{id nameWithOwner}"

func labelID(v GitHubLabelDefinition) string   { return v.ID }
func labelName(v GitHubLabelDefinition) string { return v.Name }
func classString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
func (g githubProjectClient) classLabels(ctx context.Context, r GitHubAdminRepository) ([]GitHubLabelDefinition, error) {
	return adminCollect(ctx, func(cursor string) (adminConnection[GitHubLabelDefinition], error) {
		var page adminConnection[GitHubLabelDefinition]
		var after any
		if cursor != "" {
			after = cursor
		}
		q := "query($id:ID!,$after:String){node(id:$id){... on Repository{id nameWithOwner labels(first:50,after:$after){" + githubPageInfo + " nodes{" + classLabelSelection + "}}}}}"
		d, e := g.call(ctx, q, map[string]any{"id": r.ID, "after": after})
		if e != nil {
			return page, e
		}
		node := githubObject(d["node"])
		if githubString(node["id"]) != r.ID || !strings.EqualFold(githubString(node["nameWithOwner"]), r.Name) {
			return page, githubFailure("conflict", "repository identity changed")
		}
		if e = syncDecode(node["labels"], &page); e != nil {
			return page, e
		}
		for _, l := range page.Nodes {
			if l.Repository.ID != r.ID || !strings.EqualFold(l.Repository.Name, r.Name) || !adminName(l.Name) || !classHexColor.MatchString(l.Color) {
				return page, githubFailure("invalid_response", "invalid label definition identity")
			}
		}
		return page, nil
	}, labelID)
}
func githubLabelManage(ctx context.Context, c Config, in GitHubLabelManageInput) (GitHubClassificationResult[GitHubLabelDefinition], error) {
	out := GitHubClassificationResult[GitHubLabelDefinition]{}
	g := newGitHubProjectClient(c.GitHubProjects)
	changes := in.Name != nil || in.Color != nil || in.Description != nil
	if in.Name != nil && !adminName(*in.Name) || in.Color != nil && !classHexColor.MatchString(*in.Color) || in.Description != nil && !adminText(*in.Description, 100) {
		return out, adminInvalid("invalid label name, hex color or description")
	}
	switch in.Action {
	case "list":
		if in.Label != "" || changes || in.Confirm {
			return out, adminInvalid("list accepts pagination only")
		}
	case "get":
		if !adminName(in.Label) || changes || in.Confirm {
			return out, adminInvalid("get requires only label")
		}
	case "create":
		if in.Label != "" || in.Name == nil || in.Color == nil || in.Confirm {
			return out, adminInvalid("create requires name and color")
		}
	case "edit":
		if !adminName(in.Label) || !changes || in.Confirm {
			return out, adminInvalid("edit requires label and changes")
		}
	case "delete":
		if !adminName(in.Label) || changes {
			return out, adminInvalid("delete requires label and confirm")
		}
		if e := adminDestructive(g.config, in.Confirm); e != nil {
			return out, e
		}
	default:
		return out, adminInvalid("invalid label action")
	}
	if in.Action == "list" && (in.Page < 0 || in.Page > 1000 || in.PerPage < 0 || in.PerPage > 100) {
		return out, adminInvalid("invalid classification pagination")
	}
	if in.Action != "list" && (in.Page != 0 || in.PerPage != 0) {
		return out, adminInvalid("pagination is only for list")
	}
	org, _, e := githubRepoParts(in.Repository)
	if e != nil {
		return out, e
	}
	r, e := g.adminRepository(ctx, org, in.Repository, in.Action != "list" && in.Action != "get")
	if e != nil {
		return out, e
	}
	load := func() ([]GitHubLabelDefinition, error) { return g.classLabels(ctx, r) }
	match := func(v GitHubLabelDefinition) bool {
		return (in.Name == nil || v.Name == *in.Name) && (in.Color == nil || strings.EqualFold(v.Color, *in.Color)) && (in.Description == nil || classString(v.Description) == *in.Description)
	}
	input := map[string]any{}
	if in.Name != nil {
		input["name"] = *in.Name
	}
	if in.Color != nil {
		input["color"] = strings.ToLower(*in.Color)
	}
	if in.Description != nil {
		input["description"] = *in.Description
	}
	if in.Action == "create" {
		input["repositoryId"] = r.ID
		return classCreate(ctx, org, "createLabel", r.ID, *in.Name, load, labelID, labelName, match, func() (GitHubLabelDefinition, error) {
			var v GitHubLabelDefinition
			m, e := g.mutate(ctx, "createLabel", "CreateLabelInput", "label{"+classLabelSelection+"}", input)
			if e != nil {
				return v, e
			}
			if e = syncDecode(m.Data["label"], &v); e != nil {
				return v, syncUncertain("label creation identity unavailable")
			}
			return v, nil
		})
	}
	rows, e := load()
	if e != nil {
		return out, e
	}
	if in.Action == "list" {
		return classPage(rows, in.GitHubClassificationPage)
	}
	old, e := classFind(rows, in.Label, labelID, labelName)
	if e != nil {
		return out, e
	}
	if in.Action == "get" {
		out.Resource = &old
		out.Confirmed = true
		return out, nil
	}
	input["id"] = old.ID
	validate := func(vs []GitHubLabelDefinition) error {
		if in.Name != nil {
			return classUniqueName(vs, *in.Name, old.ID, labelID, labelName)
		}
		return nil
	}
	return classChange(ctx, old, load, labelID, func(a, b GitHubLabelDefinition) bool { return reflect.DeepEqual(a, b) }, validate, match, in.Action == "delete", func() error {
		if in.Action == "delete" {
			_, e := g.mutate(ctx, "deleteLabel", "DeleteLabelInput", "clientMutationId", input)
			return e
		}
		_, e := g.mutate(ctx, "updateLabel", "UpdateLabelInput", "label{id}", input)
		return e
	})
}

type GitHubMilestoneDefinition struct {
	ID           int64   `json:"id"`
	NodeID       string  `json:"node_id"`
	Number       int     `json:"number"`
	Title        string  `json:"title"`
	State        string  `json:"state"`
	Description  *string `json:"description"`
	DueOn        *string `json:"due_on"`
	UpdatedAt    string  `json:"updated_at"`
	OpenIssues   int     `json:"open_issues"`
	ClosedIssues int     `json:"closed_issues"`
}
type GitHubMilestoneManageInput struct {
	GitHubRepositoryRef
	GitHubClassificationPage
	Action      string  `json:"action" jsonschema:"list, get, create, edit, close, reopen or delete"`
	Number      int     `json:"number,omitempty" jsonschema:"Repository milestone number, not global ID"`
	Milestone   string  `json:"milestone,omitempty" jsonschema:"Existing milestone title or node ID; alternative to number"`
	Title       *string `json:"title,omitempty"`
	Description *string `json:"description,omitempty"`
	DueOn       *string `json:"due_on,omitempty" jsonschema:"RFC3339 timestamp, normalized to UTC"`
	Confirm     bool    `json:"confirm,omitempty"`
}

func milestoneID(v GitHubMilestoneDefinition) string   { return v.NodeID }
func milestoneName(v GitHubMilestoneDefinition) string { return v.Title }
func classMilestoneSame(a, b GitHubMilestoneDefinition) bool {
	a.OpenIssues = 0
	a.ClosedIssues = 0
	b.OpenIssues = 0
	b.ClosedIssues = 0
	return reflect.DeepEqual(a, b)
}
func classDueMatches(want string, got *string) bool {
	if want == "" {
		return got == nil || *got == ""
	}
	if got == nil {
		return false
	}
	a, e := time.Parse(time.RFC3339, want)
	b, x := time.Parse(time.RFC3339, *got)
	return e == nil && x == nil && a.Equal(b)
}
func githubMilestoneManage(ctx context.Context, c Config, in GitHubMilestoneManageInput) (GitHubClassificationResult[GitHubMilestoneDefinition], error) {
	out := GitHubClassificationResult[GitHubMilestoneDefinition]{}
	g := newGitHubProjectClient(c.GitHubProjects)
	changes := in.Title != nil || in.Description != nil || in.DueOn != nil
	refValid := in.Number > 0 && in.Number <= 2147483647 && in.Milestone == "" || in.Number == 0 && adminName(in.Milestone)
	noRef := in.Number == 0 && in.Milestone == ""
	if in.Title != nil && !adminName(*in.Title) || in.Description != nil && !adminText(*in.Description, 65536) {
		return out, adminInvalid("invalid milestone title or description")
	}
	if in.DueOn != nil {
		t, e := time.Parse(time.RFC3339, *in.DueOn)
		if e != nil {
			return out, adminInvalid("due_on must be RFC3339; clearing is not in the documented REST contract")
		}
		v := t.UTC().Format(time.RFC3339)
		in.DueOn = &v
	}
	switch in.Action {
	case "list":
		if !noRef || changes || in.Confirm {
			return out, adminInvalid("list accepts pagination only")
		}
	case "create":
		if !noRef || in.Title == nil || in.Confirm {
			return out, adminInvalid("create requires title, no existing milestone")
		}
	case "get", "close", "reopen", "delete":
		if !refValid || changes || in.Action != "delete" && in.Confirm {
			return out, adminInvalid("action requires a single milestone reference")
		}
		if in.Action == "delete" {
			if e := adminDestructive(g.config, in.Confirm); e != nil {
				return out, e
			}
		}
	case "edit":
		if !refValid || !changes || in.Confirm {
			return out, adminInvalid("edit requires reference and changes")
		}
	default:
		return out, adminInvalid("invalid milestone action")
	}
	if in.Action == "list" && (in.Page < 0 || in.Page > 1000 || in.PerPage < 0 || in.PerPage > 100) {
		return out, adminInvalid("invalid classification pagination")
	}
	if in.Action != "list" && (in.Page != 0 || in.PerPage != 0) {
		return out, adminInvalid("pagination is only for list")
	}
	if e := g.config.authorizeRepository(in.Repository, in.Action != "get" && in.Action != "list"); e != nil {
		return out, e
	}
	org, _, _ := githubRepoParts(in.Repository)
	path := "/repos/" + in.Repository + "/milestones"
	load := func() ([]GitHubMilestoneDefinition, error) {
		rows, e := classRESTList(ctx, g, path, url.Values{"state": {"all"}}, milestoneID, func(v GitHubMilestoneDefinition) bool {
			return v.ID > 0 && githubID(v.NodeID) && v.Number > 0 && adminName(v.Title) && (v.State == "open" || v.State == "closed")
		})
		if e != nil {
			return nil, e
		}
		seen := map[int]bool{}
		for _, v := range rows {
			if seen[v.Number] {
				return nil, githubFailure("conflict", "duplicate milestone number")
			}
			seen[v.Number] = true
		}
		return rows, nil
	}
	input := map[string]any{}
	if in.Title != nil {
		input["title"] = *in.Title
	}
	if in.Description != nil {
		input["description"] = *in.Description
	}
	if in.DueOn != nil {
		input["due_on"] = *in.DueOn
	}
	state := ""
	switch in.Action {
	case "create", "reopen":
		state = "open"
	case "close":
		state = "closed"
	}
	if state != "" {
		input["state"] = state
	}
	match := func(v GitHubMilestoneDefinition) bool {
		return (in.Title == nil || v.Title == *in.Title) && (in.Description == nil || classString(v.Description) == *in.Description) && (in.DueOn == nil || classDueMatches(*in.DueOn, v.DueOn)) && (state == "" || v.State == state)
	}
	if in.Action == "create" {
		return classCreate(ctx, org, "createMilestone", in.Repository, *in.Title, load, milestoneID, milestoneName, match, func() (GitHubMilestoneDefinition, error) {
			var v GitHubMilestoneDefinition
			_, e := g.rest(ctx, http.MethodPost, path, nil, input, &v)
			return v, e
		})
	}
	rows, e := load()
	if e != nil {
		return out, e
	}
	if in.Action == "list" {
		return classPage(rows, in.GitHubClassificationPage)
	}
	var old GitHubMilestoneDefinition
	if in.Number != 0 {
		for _, v := range rows {
			if v.Number == in.Number {
				old = v
				break
			}
		}
		if old.Number == 0 {
			return out, githubFailure("not_found_or_inaccessible", "milestone not found")
		}
	} else {
		old, e = classFind(rows, in.Milestone, milestoneID, milestoneName)
		if e != nil {
			return out, e
		}
	}
	if in.Action == "get" {
		out.Resource = &old
		out.Confirmed = true
		return out, nil
	}
	validate := func(vs []GitHubMilestoneDefinition) error {
		if in.Title != nil {
			return classUniqueName(vs, *in.Title, old.NodeID, milestoneID, milestoneName)
		}
		return nil
	}
	return classChange(ctx, old, load, milestoneID, classMilestoneSame, validate, match, in.Action == "delete", func() error {
		method := http.MethodPatch
		var body any = input
		if in.Action == "delete" {
			method = http.MethodDelete
			body = nil
		}
		_, e := g.rest(ctx, method, path+"/"+strconv.Itoa(old.Number), nil, body, nil)
		return e
	})
}

type GitHubIssueTypeManageInput struct {
	Organization string  `json:"organization"`
	Action       string  `json:"action" jsonschema:"create, edit, enable, disable or delete; use github_issue_types for reads"`
	Type         string  `json:"type,omitempty" jsonschema:"Existing type name or numeric ID"`
	Name         *string `json:"name,omitempty"`
	Description  *string `json:"description,omitempty"`
	Color        *string `json:"color,omitempty" jsonschema:"gray, blue, green, yellow, orange, red, pink, purple; empty clears"`
	Enabled      *bool   `json:"is_enabled,omitempty"`
	Confirm      bool    `json:"confirm,omitempty"`
}

func classTypeID(v GitHubIssueType) string   { return strconv.FormatInt(v.ID, 10) }
func classTypeName(v GitHubIssueType) string { return v.Name }
func githubIssueTypeManage(ctx context.Context, c Config, in GitHubIssueTypeManageInput) (GitHubClassificationResult[GitHubIssueType], error) {
	out := GitHubClassificationResult[GitHubIssueType]{}
	g := newGitHubProjectClient(c.GitHubProjects)
	changes := in.Name != nil || in.Description != nil || in.Color != nil || in.Enabled != nil
	if in.Name != nil && !adminName(*in.Name) || in.Description != nil && !adminText(*in.Description, 1024) || in.Color != nil && *in.Color != "" && !adminColor(strings.ToUpper(*in.Color)) {
		return out, adminInvalid("invalid issue type name, description or color")
	}
	switch in.Action {
	case "create":
		if in.Type != "" || in.Name == nil || in.Enabled == nil || in.Confirm {
			return out, adminInvalid("create requires name and is_enabled")
		}
	case "edit":
		if !adminName(in.Type) || !changes {
			return out, adminInvalid("edit requires type and changes")
		}
	case "enable", "disable", "delete":
		if !adminName(in.Type) || changes {
			return out, adminInvalid("action requires existing type")
		}
		if in.Action == "enable" && in.Confirm {
			return out, adminInvalid("enable does not require confirmation")
		}
	default:
		return out, adminInvalid("invalid issue type action")
	}
	if in.Action == "delete" || in.Action == "disable" || in.Action == "edit" && in.Enabled != nil && !*in.Enabled {
		if e := adminDestructive(g.config, in.Confirm); e != nil {
			return out, e
		}
	}
	if e := g.config.authorize(in.Organization, true); e != nil {
		return out, githubFailure("permission_denied", e.Error())
	}
	path := "/orgs/" + in.Organization + "/issue-types"
	load := func() ([]GitHubIssueType, error) { return g.issueTypes(ctx, in.Organization) }
	if in.Action == "enable" || in.Action == "disable" {
		v := in.Action == "enable"
		in.Enabled = &v
	}
	match := func(v GitHubIssueType) bool {
		return (in.Name == nil || v.Name == *in.Name) && (in.Description == nil || classString(v.Description) == *in.Description) && (in.Color == nil || strings.EqualFold(classString(v.Color), *in.Color)) && (in.Enabled == nil || v.Enabled != nil && *v.Enabled == *in.Enabled)
	}
	input := map[string]any{}
	if in.Name != nil {
		input["name"] = *in.Name
	}
	if in.Description != nil {
		input["description"] = *in.Description
	}
	if in.Color != nil {
		if *in.Color == "" {
			input["color"] = nil
		} else {
			input["color"] = strings.ToLower(*in.Color)
		}
	}
	if in.Enabled != nil {
		input["is_enabled"] = *in.Enabled
	}
	if in.Action == "create" {
		return classCreate(ctx, in.Organization, "createIssueType", in.Organization, *in.Name, load, classTypeID, classTypeName, match, func() (GitHubIssueType, error) {
			var v GitHubIssueType
			_, e := g.rest(ctx, http.MethodPost, path, nil, input, &v)
			return v, e
		})
	}
	rows, e := load()
	if e != nil {
		return out, e
	}
	old, e := classFind(rows, in.Type, classTypeID, classTypeName)
	if e != nil {
		return out, e
	}
	if in.Action != "delete" {
		// PUT requires name and enabled. Send the full observed definition,
		// preserving optional values when the caller omitted them.
		if old.Enabled == nil {
			return out, githubFailure("invalid_response", "issue type enabled state unavailable")
		}
		if in.Name == nil {
			input["name"] = old.Name
		}
		if in.Enabled == nil {
			input["is_enabled"] = *old.Enabled
		}
		if in.Description == nil {
			input["description"] = old.Description
		}
		if in.Color == nil {
			input["color"] = old.Color
		}
		requestedMatch := match
		match = func(v GitHubIssueType) bool {
			return requestedMatch(v) &&
				(in.Name != nil || v.Name == old.Name) &&
				(in.Enabled != nil || v.Enabled != nil && *v.Enabled == *old.Enabled) &&
				(in.Description != nil || reflect.DeepEqual(v.Description, old.Description)) &&
				(in.Color != nil || reflect.DeepEqual(v.Color, old.Color))
		}
	}
	validate := func(vs []GitHubIssueType) error {
		if in.Name != nil {
			return classUniqueName(vs, *in.Name, classTypeID(old), classTypeID, classTypeName)
		}
		return nil
	}
	return classChange(ctx, old, load, classTypeID, func(a, b GitHubIssueType) bool { return reflect.DeepEqual(a, b) }, validate, match, in.Action == "delete", func() error {
		method := http.MethodPut
		var body any = input
		if in.Action == "delete" {
			method = http.MethodDelete
			body = nil
		}
		_, e := g.rest(ctx, method, path+"/"+classTypeID(old), nil, body, nil)
		return e
	})
}
