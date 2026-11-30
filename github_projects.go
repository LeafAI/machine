package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
)

type GitHubProjectConfig struct {
	PAT              string                 `yaml:"pat"`
	Organizations    []string               `yaml:"organizations"`
	AllowWrite       bool                   `yaml:"allow_write"`
	Repositories     []string               `yaml:"repositories"`
	AllowDestructive bool                   `yaml:"allow_destructive"`
	Workflows        []GitHubWorkflowConfig `yaml:"workflows"`
}

var githubPATPattern = regexp.MustCompile("^(ghp_|github_pat_)[A-Za-z0-9_]+$")
var githubOrgPattern = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9-]{0,38}$")
var githubProjectTools = []string{
	"github_project_list", "github_project_get", "github_project_fields",
	"github_project_items", "github_project_item_get", "github_project_add_item",
	"github_project_create_draft", "github_project_update_field",
	"github_project_manage_item", "github_project_update",
}

func isGitHubProjectTool(name string) bool {
	for _, n := range githubProjectTools {
		if n == name {
			return true
		}
	}
	return false
}
func (c GitHubProjectConfig) token() string {
	if t := os.Getenv("MACHINE_GITHUB_PAT"); t != "" {
		return t
	}
	return c.PAT
}
func (c GitHubProjectConfig) validate() error {
	t := c.token()
	if len(t) < 20 || len(t) > 1024 || !githubPATPattern.MatchString(t) {
		return errors.New("github_projects requires a classic or fine-grained PAT in pat or MACHINE_GITHUB_PAT")
	}
	if len(c.Organizations) == 0 || len(c.Organizations) > 100 {
		return errors.New("github_projects requires an explicit organizations allowlist")
	}
	for _, org := range c.Organizations {
		if !githubOrgPattern.MatchString(org) {
			return errors.New("invalid github_projects organization")
		}
	}
	if e := c.validateRepositories(); e != nil {
		return e
	}
	return c.validateWorkflows()
}
func (c GitHubProjectConfig) authorize(org string, write bool) error {
	if err := c.validate(); err != nil {
		return err
	}
	if !githubOrgPattern.MatchString(org) {
		return errors.New("invalid GitHub organization")
	}
	for _, allowed := range c.Organizations {
		if strings.EqualFold(org, allowed) {
			if write && !c.AllowWrite {
				return errors.New("GitHub project writes disabled by github_projects.allow_write")
			}
			return nil
		}
	}
	return errors.New("GitHub organization not allowed")
}

// Fixed GitHub endpoint and fixed GraphQL documents. The client never accepts
// an API URL, GraphQL document or credential from an MCP caller.
const githubProjectEndpoint = "https://api.github.com/graphql"

type githubProjectClient struct {
	config GitHubProjectConfig
	http   *http.Client
}

func newGitHubProjectClient(c GitHubProjectConfig) githubProjectClient {
	c.PAT = c.token()
	return githubProjectClient{config: c, http: &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type GitHubProjectOutput struct {
	Data map[string]any `json:"data,omitempty"`
}

func (g githubProjectClient) call(ctx context.Context, query string, vars map[string]any) (map[string]any, error) {
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return nil, errors.New("invalid GitHub project request")
	}
	write := strings.HasPrefix(strings.TrimSpace(query), "mutation")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, githubProjectEndpoint, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("cannot construct GitHub request")
	}
	token := g.config.PAT
	if len(token) < 20 || len(token) > 1024 || !githubPATPattern.MatchString(token) {
		return nil, errors.New("GitHub project PAT required")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "LeafAI-machine")
	res, err := g.http.Do(req)
	if err != nil {
		return nil, githubTransportFailure(write, "transport_error")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, githubHTTPFailure(res, write)
	}
	const limit = 4 << 20
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(raw) > limit {
		return nil, githubTransportFailure(write, "response_unavailable")
	}
	// Never propagate raw error bodies, headers or credentials. Even if GitHub
	// echoes the token in JSON content, remove it before decoding.
	raw = githubRedact(raw, token)
	var result struct {
		Data   map[string]any `json:"data"`
		Errors []struct {
			Type string `json:"type"`
		} `json:"errors"`
	}
	if err = json.Unmarshal(raw, &result); err != nil {
		return nil, githubTransportFailure(write, "invalid_response")
	}
	if len(result.Errors) > 0 {
		// GraphQL may return partial data after committing a mutation.
		e := githubFailure("graphql_error", "GitHub GraphQL request rejected; check access, IDs and field types")
		switch result.Errors[0].Type {
		case "FORBIDDEN", "INSUFFICIENT_SCOPES":
			e.Code = "permission_denied"
		case "UNAUTHORIZED":
			e.Code = "authentication_failed"
		case "NOT_FOUND":
			e.Code = "not_found_or_inaccessible"
		case "RATE_LIMITED":
			e.Code = "rate_limited"
			e.Retryable = !write
		}
		if write {
			e.Outcome = "uncertain"
			e.Retryable = false
		}
		return nil, e
	}
	if result.Data == nil {
		return nil, githubTransportFailure(write, "invalid_response")
	}
	return result.Data, nil
}
func githubObject(v any) map[string]any { m, _ := v.(map[string]any); return m }
func githubString(v any) string         { s, _ := v.(string); return s }
func githubID(s string) bool            { return s != "" && len(s) <= 256 && !strings.ContainsAny(s, " \t\r\n") }

type GitHubProjectRef struct {
	Organization  string `json:"organization" jsonschema:"GitHub organization login, must be configured in the server allowlist"`
	ProjectNumber int    `json:"project_number" jsonschema:"Organization Project v2 number from its URL"`
}
type GitHubProjectPage struct {
	Limit  int    `json:"limit,omitempty" jsonschema:"Page size, 1-100; defaults to 20"`
	Cursor string `json:"cursor,omitempty" jsonschema:"Opaque endCursor from the previous page"`
}

func (p GitHubProjectPage) vars() (map[string]any, error) {
	if p.Limit == 0 {
		p.Limit = 20
	}
	if p.Limit < 1 || p.Limit > 100 || len(p.Cursor) > 2048 {
		return nil, errors.New("invalid GitHub project pagination")
	}
	v := map[string]any{"first": p.Limit, "after": nil}
	if p.Cursor != "" {
		v["after"] = p.Cursor
	}
	return v, nil
}

const githubProjectSummary = "id number title url closed public shortDescription"
const githubPageInfo = "pageInfo { hasNextPage endCursor } totalCount"
const githubFieldIdentity = "... on ProjectV2FieldCommon { id name dataType }"
const githubProjectFieldSelection = adminFieldSelection
const githubItemSelection = `id type isArchived content {
	__typename
	... on DraftIssue { id title }
	... on Issue { id number title url issueState: state repository{nameWithOwner} }
	... on PullRequest { id number title url pullRequestState: state repository{nameWithOwner} }
}`
const githubFieldValueSelection = `__typename
	... on ProjectV2ItemFieldTextValue { text field { ` + githubFieldIdentity + ` } }
	... on ProjectV2ItemFieldNumberValue { number field { ` + githubFieldIdentity + ` } }
	... on ProjectV2ItemFieldDateValue { date field { ` + githubFieldIdentity + ` } }
	... on ProjectV2ItemFieldSingleSelectValue { name optionId field { ` + githubFieldIdentity + ` } }
 ... on ProjectV2ItemFieldMultiSelectValue { options { id name } field { ` + githubFieldIdentity + ` } }
	... on ProjectV2ItemFieldIterationValue { title iterationId startDate duration field { ` + githubFieldIdentity + ` } }`

func (g githubProjectClient) project(ctx context.Context, ref GitHubProjectRef, write bool) (map[string]any, error) {
	if err := g.config.authorize(ref.Organization, write); err != nil {
		return nil, err
	}
	if ref.ProjectNumber < 1 || ref.ProjectNumber > 2147483647 {
		return nil, errors.New("invalid project_number")
	}
	d, err := g.call(ctx, "query($org:String!,$number:Int!){organization(login:$org){projectV2(number:$number){"+githubProjectSummary+"}}}", map[string]any{"org": ref.Organization, "number": ref.ProjectNumber})
	if err != nil {
		return nil, err
	}
	p := githubObject(githubObject(d["organization"])["projectV2"])
	if !githubID(githubString(p["id"])) {
		return nil, errors.New("organization project not found or not accessible")
	}
	return p, nil
}
func (g githubProjectClient) projectID(ctx context.Context, ref GitHubProjectRef, write bool) (string, error) {
	p, err := g.project(ctx, ref, write)
	return githubString(p["id"]), err
}

type GitHubProjectListInput struct {
	Organization string `json:"organization"`
	GitHubProjectPage
}

func githubProjectList(ctx context.Context, c Config, in GitHubProjectListInput) (GitHubProjectOutput, error) {
	g := newGitHubProjectClient(c.GitHubProjects)
	if err := g.config.authorize(in.Organization, false); err != nil {
		return GitHubProjectOutput{}, err
	}
	v, err := in.GitHubProjectPage.vars()
	if err != nil {
		return GitHubProjectOutput{}, err
	}
	v["org"] = in.Organization
	d, err := g.call(ctx, "query($org:String!,$first:Int!,$after:String){organization(login:$org){projectsV2(first:$first,after:$after){"+githubPageInfo+" nodes {"+githubProjectSummary+"}}}}", v)
	return GitHubProjectOutput{Data: d}, err
}
func githubProjectGet(ctx context.Context, c Config, in GitHubProjectRef) (GitHubProjectOutput, error) {
	d, err := newGitHubProjectClient(c.GitHubProjects).project(ctx, in, false)
	return GitHubProjectOutput{Data: d}, err
}

type GitHubProjectPageInput struct {
	GitHubProjectRef
	GitHubProjectPage
}

func (g githubProjectClient) page(ctx context.Context, in GitHubProjectPageInput, connection, selection string) (GitHubProjectOutput, error) {
	if err := g.config.authorize(in.Organization, false); err != nil {
		return GitHubProjectOutput{}, err
	}
	if in.ProjectNumber < 1 || in.ProjectNumber > 2147483647 {
		return GitHubProjectOutput{}, errors.New("invalid project_number")
	}
	v, err := in.GitHubProjectPage.vars()
	if err != nil {
		return GitHubProjectOutput{}, err
	}
	v["org"] = in.Organization
	v["number"] = in.ProjectNumber
	d, err := g.call(ctx, "query($org:String!,$number:Int!,$first:Int!,$after:String){organization(login:$org){projectV2(number:$number){id "+connection+"(first:$first,after:$after){"+githubPageInfo+" nodes {"+selection+"}}}}}", v)
	if err != nil {
		return GitHubProjectOutput{}, err
	}
	p := githubObject(githubObject(d["organization"])["projectV2"])
	if p == nil {
		return GitHubProjectOutput{}, errors.New("organization project not found or not accessible")
	}
	return GitHubProjectOutput{Data: p}, nil
}
func githubProjectFields(ctx context.Context, c Config, in GitHubProjectPageInput) (GitHubProjectOutput, error) {
	return newGitHubProjectClient(c.GitHubProjects).page(ctx, in, "fields", githubProjectFieldSelection)
}
func githubProjectItems(ctx context.Context, c Config, in GitHubProjectPageInput) (GitHubProjectOutput, error) {
	g := newGitHubProjectClient(c.GitHubProjects)
	out, err := g.page(ctx, in, "items", githubItemSelection+` fieldValues(first:10){ `+githubPageInfo+` nodes { `+githubFieldValueSelection+` } }`)
	if err != nil || len(g.config.Repositories) == 0 {
		return out, err
	}
	nodes, ok := githubObject(out.Data["items"])["nodes"].([]any)
	if !ok {
		return GitHubProjectOutput{}, githubFailure("invalid_response", "missing project item list")
	}
	// Reject a mixed-scope page rather than leaking foreign repository data
	// or silently returning an incomplete list as a full page.
	for _, node := range nodes {
		if err = g.authorizeProjectContent(githubObject(githubObject(node)["content"]), false, true); err != nil {
			return GitHubProjectOutput{}, err
		}
	}
	return out, nil
}

type GitHubProjectItemInput struct {
	GitHubProjectRef
	ItemID string `json:"item_id"`
	GitHubProjectPage
}

func (g githubProjectClient) item(ctx context.Context, projectID, itemID string, page GitHubProjectPage, details bool) (map[string]any, error) {
	if !githubID(itemID) {
		return nil, errors.New("invalid item_id")
	}
	v, err := page.vars()
	if err != nil {
		return nil, err
	}
	v["id"] = itemID
	query := "query($id:ID!){node(id:$id){... on ProjectV2Item {id project{id}}}}"
	if len(g.config.Repositories) > 0 {
		query = "query($id:ID!){node(id:$id){... on ProjectV2Item {id project{id} content{" + githubProjectContentIdentity + "}}}}"
	}
	if details {
		query = "query($id:ID!,$first:Int!,$after:String){node(id:$id){... on ProjectV2Item {project{id} " + githubItemSelection + " fieldValues(first:$first,after:$after){" + githubPageInfo + " nodes{" + githubFieldValueSelection + "}}}}}"
	} else {
		delete(v, "first")
		delete(v, "after")
	}
	d, err := g.call(ctx, query, v)
	if err != nil {
		return nil, err
	}
	item := githubObject(d["node"])
	if githubString(githubObject(item["project"])["id"]) != projectID {
		return nil, errors.New("item does not belong to selected organization project")
	}
	if len(g.config.Repositories) > 0 {
		if err = g.authorizeProjectContent(githubObject(item["content"]), !details, true); err != nil {
			return nil, err
		}
	}
	return item, nil
}
func githubProjectItemGet(ctx context.Context, c Config, in GitHubProjectItemInput) (GitHubProjectOutput, error) {
	g := newGitHubProjectClient(c.GitHubProjects)
	id, err := g.projectID(ctx, in.GitHubProjectRef, false)
	if err != nil {
		return GitHubProjectOutput{}, err
	}
	d, err := g.item(ctx, id, in.ItemID, in.GitHubProjectPage, true)
	return GitHubProjectOutput{Data: d}, err
}
func (g githubProjectClient) mutate(ctx context.Context, name, inputType, selection string, input map[string]any) (GitHubProjectOutput, error) {
	d, err := g.call(ctx, "mutation($input:"+inputType+"!){"+name+"(input:$input){"+selection+"}}", map[string]any{"input": input})
	if err != nil {
		return GitHubProjectOutput{}, err
	}
	m := githubObject(d[name])
	if m == nil {
		return GitHubProjectOutput{}, syncUncertain("GitHub did not confirm project mutation")
	}
	return GitHubProjectOutput{Data: m}, nil
}

type GitHubProjectAddInput struct {
	GitHubProjectRef
	ContentID string `json:"content_id,omitempty" jsonschema:"Issue or pull request node ID; supply either content_id or url"`
	URL       string `json:"url,omitempty" jsonschema:"GitHub.com issue or pull request URL"`
}

var githubIssuePath = regexp.MustCompile("^/[^/]+/[^/]+/(issues|pull)/[1-9][0-9]*$")

func (g githubProjectClient) contentID(ctx context.Context, in GitHubProjectAddInput) (string, error) {
	if (in.ContentID == "") == (in.URL == "") {
		return "", errors.New("provide exactly one of content_id or url")
	}
	if in.ContentID != "" {
		if !githubID(in.ContentID) {
			return "", errors.New("invalid content_id")
		}
		if len(g.config.Repositories) > 0 {
			d, e := g.call(ctx, "query($id:ID!){node(id:$id){"+githubProjectContentIdentity+"}}", map[string]any{"id": in.ContentID})
			if e != nil {
				return "", e
			}
			node := githubObject(d["node"])
			if githubString(node["id"]) != in.ContentID {
				return "", githubFailure("invalid_response", "content node identity mismatch")
			}
			if e = g.authorizeProjectContent(node, true, false); e != nil {
				return "", e
			}
		}
		return in.ContentID, nil
	}
	u, err := url.Parse(in.URL)
	if err != nil || u.Scheme != "https" || u.Host != "github.com" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !githubIssuePath.MatchString(u.Path) {
		return "", errors.New("expected a canonical https://github.com issue or pull request URL")
	}
	query := "query($url:URI!){resource(url:$url){__typename ... on Issue{id} ... on PullRequest{id}}}"
	if len(g.config.Repositories) > 0 {
		parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
		if err = g.config.authorizeRepository(parts[0]+"/"+parts[1], true); err != nil {
			return "", err
		}
		query = "query($url:URI!){resource(url:$url){" + githubProjectRepositoryContentIdentity + "}}"
	}
	d, err := g.call(ctx, query, map[string]any{"url": in.URL})
	if err != nil {
		return "", err
	}
	node := githubObject(d["resource"])
	if len(g.config.Repositories) > 0 {
		if err = g.authorizeProjectContent(node, true, false); err != nil {
			return "", err
		}
	}
	id := githubString(node["id"])
	if !githubID(id) {
		return "", errors.New("issue or pull request not found or accessible")
	}
	return id, nil
}
func githubProjectAddItem(ctx context.Context, c Config, in GitHubProjectAddInput) (GitHubProjectOutput, error) {
	g := newGitHubProjectClient(c.GitHubProjects)
	id, err := g.projectID(ctx, in.GitHubProjectRef, true)
	if err != nil {
		return GitHubProjectOutput{}, err
	}
	content, err := g.contentID(ctx, in)
	if err != nil {
		return GitHubProjectOutput{}, err
	}
	return g.mutate(ctx, "addProjectV2ItemById", "AddProjectV2ItemByIdInput", "item{id}", map[string]any{"projectId": id, "contentId": content})
}

type GitHubProjectDraftInput struct {
	GitHubProjectRef
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
}

func githubProjectCreateDraft(ctx context.Context, c Config, in GitHubProjectDraftInput) (GitHubProjectOutput, error) {
	if strings.TrimSpace(in.Title) == "" || len(in.Title) > 1024 || len(in.Body) > 65536 {
		return GitHubProjectOutput{}, errors.New("invalid draft title or body")
	}
	g := newGitHubProjectClient(c.GitHubProjects)
	id, err := g.projectID(ctx, in.GitHubProjectRef, true)
	if err != nil {
		return GitHubProjectOutput{}, err
	}
	return g.mutate(ctx, "addProjectV2DraftIssue", "AddProjectV2DraftIssueInput", "projectItem{id}", map[string]any{"projectId": id, "title": in.Title, "body": in.Body})
}

type GitHubProjectFieldUpdateInput struct {
	GitHubProjectRef
	ItemID               string    `json:"item_id"`
	FieldID              string    `json:"field_id"`
	Text                 *string   `json:"text,omitempty"`
	Number               *float64  `json:"number,omitempty"`
	Date                 *string   `json:"date,omitempty" jsonschema:"YYYY-MM-DD"`
	SingleSelectOptionID *string   `json:"single_select_option_id,omitempty"`
	MultiSelectOptionIDs *[]string `json:"multi_select_option_ids,omitempty"`
	IterationID          *string   `json:"iteration_id,omitempty"`
	Clear                bool      `json:"clear,omitempty"`
}

func (in GitHubProjectFieldUpdateInput) value() (map[string]any, error) {
	v := map[string]any{}
	if in.Text != nil {
		if len(*in.Text) > 65536 {
			return nil, errors.New("field text too long")
		}
		v["text"] = *in.Text
	}
	if in.Number != nil {
		v["number"] = *in.Number
	}
	if in.Date != nil {
		if _, e := time.Parse("2006-01-02", *in.Date); e != nil {
			return nil, errors.New("date must be YYYY-MM-DD")
		}
		v["date"] = *in.Date
	}
	if in.SingleSelectOptionID != nil {
		if !githubID(*in.SingleSelectOptionID) {
			return nil, errors.New("invalid option ID")
		}
		v["singleSelectOptionId"] = *in.SingleSelectOptionID
	}
	if in.MultiSelectOptionIDs != nil {
		ids := append([]string{}, (*in.MultiSelectOptionIDs)...)
		if len(ids) < 1 || len(ids) > 100 {
			return nil, errors.New("multi-select requires 1-100 option IDs; use clear=true to clear")
		}
		seen := map[string]bool{}
		for _, id := range ids {
			if !githubID(id) || seen[id] {
				return nil, errors.New("invalid or duplicate multi-select option ID")
			}
			seen[id] = true
		}
		sort.Strings(ids)
		v["multiSelectOptionIds"] = ids
	}
	if in.IterationID != nil {
		if !githubID(*in.IterationID) {
			return nil, errors.New("invalid iteration ID")
		}
		v["iterationId"] = *in.IterationID
	}
	if (in.Clear && len(v) != 0) || (!in.Clear && len(v) != 1) {
		return nil, errors.New("provide exactly one field value, or clear=true")
	}
	return v, nil
}
func githubProjectUpdateField(ctx context.Context, c Config, in GitHubProjectFieldUpdateInput) (GitHubProjectOutput, error) {
	v, err := in.value()
	if err != nil {
		return GitHubProjectOutput{}, err
	}
	if !githubID(in.FieldID) {
		return GitHubProjectOutput{}, errors.New("invalid field_id")
	}
	g := newGitHubProjectClient(c.GitHubProjects)
	id, err := g.projectID(ctx, in.GitHubProjectRef, true)
	if err != nil {
		return GitHubProjectOutput{}, err
	}
	if _, err = g.item(ctx, id, in.ItemID, GitHubProjectPage{}, false); err != nil {
		return GitHubProjectOutput{}, err
	}
	if in.MultiSelectOptionIDs != nil {
		defs, e := g.adminFields(ctx, in.GitHubProjectRef, id)
		if e != nil {
			return GitHubProjectOutput{}, e
		}
		f := adminFieldID(defs, in.FieldID)
		if f == nil || f.DataType != "MULTI_SELECT" {
			return GitHubProjectOutput{}, errors.New("multi-select field is not in selected project")
		}
		valid := map[string]bool{}
		for _, o := range f.MultiOptions {
			valid[o.ID] = true
		}
		for _, oid := range *in.MultiSelectOptionIDs {
			if !valid[oid] {
				return GitHubProjectOutput{}, errors.New("multi-select option is not in selected field")
			}
		}
	}
	input := map[string]any{"projectId": id, "itemId": in.ItemID, "fieldId": in.FieldID}
	if in.Clear {
		return g.mutate(ctx, "clearProjectV2ItemFieldValue", "ClearProjectV2ItemFieldValueInput", "projectV2Item{id}", input)
	}
	input["value"] = v
	return g.mutate(ctx, "updateProjectV2ItemFieldValue", "UpdateProjectV2ItemFieldValueInput", "projectV2Item{id}", input)
}

type GitHubProjectManageItemInput struct {
	GitHubProjectRef
	ItemID  string `json:"item_id"`
	Action  string `json:"action" jsonschema:"archive, restore, remove or move"`
	AfterID string `json:"after_id,omitempty" jsonschema:"Move after this project item ID; omit to move to top"`
}

func githubProjectManageItem(ctx context.Context, c Config, in GitHubProjectManageItemInput) (GitHubProjectOutput, error) {
	var name, typ string
	switch in.Action {
	case "archive":
		name, typ = "archiveProjectV2Item", "ArchiveProjectV2ItemInput"
	case "restore":
		name, typ = "unarchiveProjectV2Item", "UnarchiveProjectV2ItemInput"
	case "remove":
		if len(c.GitHubProjects.Repositories) > 0 && !c.GitHubProjects.AllowDestructive {
			return GitHubProjectOutput{}, githubFailure("permission_denied", "project item removal requires github_projects.allow_destructive when repository policy is configured")
		}
		name, typ = "deleteProjectV2Item", "DeleteProjectV2ItemInput"
	case "move":
		name, typ = "updateProjectV2ItemPosition", "UpdateProjectV2ItemPositionInput"
	default:
		return GitHubProjectOutput{}, errors.New("invalid project item action")
	}
	if in.AfterID != "" && (in.Action != "move" || in.AfterID == in.ItemID) {
		return GitHubProjectOutput{}, errors.New("invalid after_id")
	}
	g := newGitHubProjectClient(c.GitHubProjects)
	id, err := g.projectID(ctx, in.GitHubProjectRef, true)
	if err != nil {
		return GitHubProjectOutput{}, err
	}
	if _, err = g.item(ctx, id, in.ItemID, GitHubProjectPage{}, false); err != nil {
		return GitHubProjectOutput{}, err
	}
	input := map[string]any{"projectId": id, "itemId": in.ItemID}
	if in.Action == "move" && in.AfterID != "" {
		if _, err = g.item(ctx, id, in.AfterID, GitHubProjectPage{}, false); err != nil {
			return GitHubProjectOutput{}, err
		}
		input["afterId"] = in.AfterID
	}
	input["clientMutationId"] = newToolCallID()
	return g.mutate(ctx, name, typ, "clientMutationId", input)
}

type GitHubProjectUpdateInput struct {
	GitHubProjectRef
	Title            *string `json:"title,omitempty"`
	ShortDescription *string `json:"short_description,omitempty"`
	Readme           *string `json:"readme,omitempty"`
	Closed           *bool   `json:"closed,omitempty"`
}

func githubProjectUpdate(ctx context.Context, c Config, in GitHubProjectUpdateInput) (GitHubProjectOutput, error) {
	input := map[string]any{}
	if in.Title != nil {
		if strings.TrimSpace(*in.Title) == "" || len(*in.Title) > 1024 {
			return GitHubProjectOutput{}, errors.New("invalid project title")
		}
		input["title"] = *in.Title
	}
	if in.ShortDescription != nil {
		if len(*in.ShortDescription) > 4096 {
			return GitHubProjectOutput{}, errors.New("project description too long")
		}
		input["shortDescription"] = *in.ShortDescription
	}
	if in.Readme != nil {
		if len(*in.Readme) > 65536 {
			return GitHubProjectOutput{}, errors.New("project readme too long")
		}
		input["readme"] = *in.Readme
	}
	if in.Closed != nil {
		input["closed"] = *in.Closed
	}
	if len(input) == 0 {
		return GitHubProjectOutput{}, errors.New("provide at least one project property")
	}
	g := newGitHubProjectClient(c.GitHubProjects)
	id, err := g.projectID(ctx, in.GitHubProjectRef, true)
	if err != nil {
		return GitHubProjectOutput{}, err
	}
	input["projectId"] = id
	return g.mutate(ctx, "updateProjectV2", "UpdateProjectV2Input", "projectV2{"+githubProjectSummary+"}", input)
}

// A configured repository policy additionally constrains legacy project tools.
// An empty repository list preserves the original project-only contract.
const githubProjectRepositoryContentIdentity = "__typename ... on Issue{id repository{nameWithOwner}} ... on PullRequest{id repository{nameWithOwner}}"
const githubProjectContentIdentity = githubProjectRepositoryContentIdentity + " ... on DraftIssue{id}"

func (g githubProjectClient) authorizeProjectContent(content map[string]any, write, allowDraft bool) error {
	switch githubString(content["__typename"]) {
	case "DraftIssue":
		if allowDraft && githubID(githubString(content["id"])) {
			return nil
		}
	case "Issue", "PullRequest":
		if githubID(githubString(content["id"])) {
			return g.config.authorizeRepository(githubString(githubObject(content["repository"])["nameWithOwner"]), write)
		}
	}
	return githubFailure("permission_denied", "project content is inaccessible or is not an authorized resource")
}
