package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type adminFixture struct {
	t               *testing.T
	mu              sync.Mutex
	projects        map[int]map[string]any
	fields          map[string]map[string]any
	views           map[string]map[string]any
	repos           map[string]map[string]any
	statuses        map[string]map[string]any
	draft           map[string]any
	queries         map[string]bool
	writes, next    int
	fail            string
	concurrentField bool
	fieldReads      int
}

func adminFixtureConfig(t *testing.T) (Config, *adminFixture) {
	t.Helper()
	c := wbsConfig(t)
	t.Setenv("HOME", t.TempDir())
	f := &adminFixture{t: t, projects: map[int]map[string]any{}, fields: map[string]map[string]any{}, views: map[string]map[string]any{}, repos: map[string]map[string]any{}, statuses: map[string]map[string]any{}, queries: map[string]bool{}, next: 100}
	f.projects[1] = adminFixtureProject(1, "Original")
	f.fields["F_status"] = map[string]any{"id": "F_status", "name": "Status", "dataType": "SINGLE_SELECT", "isIssueField": false, "updatedAt": "2026-11-30T00:00:00Z", "options": []any{
		map[string]any{"id": "opt_ready", "name": "Ready", "color": "GREEN", "description": ""},
		map[string]any{"id": "opt_done", "name": "Done", "color": "PURPLE", "description": "Finished"},
	}}
	f.fields["F_title"] = map[string]any{"id": "F_title", "name": "Title", "dataType": "TITLE", "isIssueField": false, "updatedAt": "2026-11-30T00:00:00Z"}
	f.fields["F_org"] = map[string]any{"id": "F_org", "name": "Org field", "dataType": "TEXT", "isIssueField": true, "updatedAt": "2026-11-30T00:00:00Z"}
	f.draft = map[string]any{"id": "PVTI_draft", "isArchived": false, "project": map[string]any{"id": "PVT_1"}, "content": map[string]any{"__typename": "DraftIssue", "id": "DI_1", "title": "Draft"}}
	server := httptest.NewServer(http.HandlerFunc(f.handler))
	target, e := url.Parse(server.URL)
	if e != nil {
		t.Fatal(e)
	}
	old := http.DefaultTransport
	http.DefaultTransport = wbsTestTransport{mu: &f.mu, target: target, transport: server.Client().Transport}
	t.Cleanup(func() { http.DefaultTransport = old; server.Close() })
	return c, f
}
func adminFixtureProject(n int, title string) map[string]any {
	return map[string]any{"id": fmt.Sprintf("PVT_%d", n), "number": n, "title": title, "url": fmt.Sprintf("https://github.com/orgs/LeafAI/projects/%d", n), "closed": false, "owner": map[string]any{"id": "O_leaf", "login": "LeafAI"}}
}
func adminFixtureRows(m map[string]map[string]any) []any {
	keys := []string{}
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := []any{}
	for _, k := range keys {
		out = append(out, m[k])
	}
	return out
}
func adminFixturePage(nodes []any, first int, after any) map[string]any {
	offset := 0
	if s, ok := after.(string); ok {
		offset, _ = strconv.Atoi(s)
	}
	end := min(len(nodes), offset+first)
	return map[string]any{"nodes": nodes[offset:end], "totalCount": len(nodes), "pageInfo": map[string]any{"hasNextPage": end < len(nodes), "endCursor": strconv.Itoa(end)}}
}
func (f *adminFixture) nextID(prefix string) string {
	f.next++
	return fmt.Sprintf("%s_%d", prefix, f.next)
}
func (f *adminFixture) visible(ids []any) map[string]any {
	rows := []any{}
	for _, id := range ids {
		rows = append(rows, f.fields[id.(string)])
	}
	return map[string]any{"visibleFields": adminFixturePage(rows, 100, nil)}
}
func (f *adminFixture) applyField(v, input map[string]any) {
	if name, ok := input["name"]; ok {
		v["name"] = name
	}
	for _, key := range []string{"singleSelectOptions", "multiSelectOptions"} {
		if options, ok := input[key].([]any); ok {
			rows := []any{}
			for _, x := range options {
				option := x.(map[string]any)
				if option["id"] == nil || option["id"] == "" {
					option["id"] = f.nextID("opt")
				}
				rows = append(rows, option)
			}
			outputKey := "options"
			if key == "multiSelectOptions" {
				outputKey = key
			}
			v[outputKey] = rows
		}
	}
	if conf, ok := input["iterationConfiguration"].(map[string]any); ok {
		rows := []any{}
		for _, x := range conf["iterations"].([]any) {
			it := x.(map[string]any)
			if it["id"] == nil {
				it["id"] = f.nextID("it")
			}
			rows = append(rows, it)
		}
		v["configuration"] = map[string]any{"duration": conf["duration"], "startDay": 1, "iterations": rows, "completedIterations": []any{}}
	}
}
func (f *adminFixture) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path != "/graphql" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+fakeProjectPAT {
		f.t.Error("unexpected API request")
		w.WriteHeader(401)
		return
	}
	var req struct {
		Query     string
		Variables map[string]any
	}
	if e := json.NewDecoder(r.Body).Decode(&req); e != nil {
		f.t.Error(e)
		w.WriteHeader(400)
		return
	}
	q, v := req.Query, req.Variables
	f.queries[q] = true
	send := func(d map[string]any) { wbsJSON(w, 200, map[string]any{"data": d}) }
	if strings.HasPrefix(q, "mutation") {
		f.writes++
		start := strings.Index(q, "){") + 2
		end := strings.Index(q[start:], "(") + start
		op := q[start:end]
		in := githubObject(v["input"])
		if f.fail == "before:"+op {
			f.fail = ""
			wbsJSON(w, 503, map[string]string{"message": "unavailable " + fakeProjectPAT})
			return
		}
		var key string
		var resource any
		switch op {
		case "createProjectV2", "copyProjectV2":
			if in["ownerId"] != "O_leaf" {
				f.t.Error("wrong owner identity")
			}
			if op == "copyProjectV2" && in["projectId"] != "PVT_1" {
				f.t.Error("wrong source identity")
			}
			n := len(f.projects) + 1
			p := adminFixtureProject(n, githubString(in["title"]))
			f.projects[n] = p
			if in["repositoryId"] != nil {
				f.repos["R_test"] = map[string]any{"id": "R_test", "nameWithOwner": "LeafAI/test"}
			}
			key, resource = "projectV2", p
		case "createProjectV2Field":
			if in["projectId"] != "PVT_1" {
				f.t.Error("wrong field project")
			}
			id := f.nextID("F")
			field := map[string]any{"id": id, "name": in["name"], "dataType": in["dataType"], "isIssueField": false, "updatedAt": "2026-11-30T00:00:00Z"}
			f.applyField(field, in)
			f.fields[id] = field
			key, resource = "projectV2Field", field
		case "updateProjectV2Field":
			field := f.fields[githubString(in["fieldId"])]
			if field == nil {
				f.t.Error("wrong field id")
				w.WriteHeader(400)
				return
			}
			f.applyField(field, in)
			field["updatedAt"] = "2026-11-30T01:00:00Z"
			key, resource = "projectV2Field", field
		case "deleteProjectV2Field":
			id := githubString(in["fieldId"])
			key, resource = "projectV2Field", f.fields[id]
			delete(f.fields, id)
		case "createProjectV2View", "updateProjectV2View":
			id := githubString(in["viewId"])
			view := f.views[id]
			if op == "createProjectV2View" {
				if in["projectId"] != "PVT_1" {
					f.t.Error("wrong view project")
				}
				id = f.nextID("V")
				view = map[string]any{"id": id, "number": len(f.views) + 1, "filter": nil, "updatedAt": "2026-11-30T00:00:00Z", "configuration": f.visible([]any{})}
				f.views[id] = view
			}
			for _, k := range []string{"name", "layout", "filter"} {
				if value, ok := in[k]; ok {
					view[k] = value
				}
			}
			if conf, ok := in["configuration"].(map[string]any); ok {
				view["configuration"] = f.visible(conf["visibleFieldIds"].([]any))
			}
			key, resource = "projectV2View", view
		case "deleteProjectV2View":
			id := githubString(in["viewId"])
			key, resource = "projectV2View", f.views[id]
			delete(f.views, id)
		case "convertProjectV2DraftIssueItemToIssue":
			if in["itemId"] != "PVTI_draft" || in["repositoryId"] != "R_test" {
				f.t.Error("wrong draft conversion IDs")
			}
			f.draft["content"] = map[string]any{"__typename": "Issue", "id": "I_10", "number": 10, "title": "Draft", "repository": map[string]any{"nameWithOwner": "LeafAI/test"}}
			key, resource = "item", f.draft
		case "linkProjectV2ToRepository", "unlinkProjectV2FromRepository":
			if in["projectId"] != "PVT_1" || in["repositoryId"] != "R_test" {
				f.t.Error("wrong link IDs")
			}
			row := map[string]any{"id": "R_test", "nameWithOwner": "LeafAI/test"}
			if op == "linkProjectV2ToRepository" {
				f.repos["R_test"] = row
			} else {
				delete(f.repos, "R_test")
			}
			key, resource = "repository", row
		case "createProjectV2StatusUpdate":
			id := f.nextID("SU")
			row := map[string]any{"id": id, "status": in["status"], "body": in["body"], "startDate": in["startDate"], "targetDate": in["targetDate"], "createdAt": "2026-11-30T00:00:00Z", "project": map[string]any{"id": in["projectId"]}}
			f.statuses[id] = row
			key, resource = "statusUpdate", row
		default:
			f.t.Errorf("unexpected mutation %s", op)
			w.WriteHeader(400)
			return
		}
		if f.fail == "after:"+op {
			f.fail = ""
			wbsJSON(w, 503, map[string]string{"message": "response lost"})
			return
		}
		send(map[string]any{op: map[string]any{key: resource}})
		return
	}
	if strings.Contains(q, "repository(owner:") {
		if v["owner"] != "LeafAI" || v["name"] != "test" {
			f.t.Error("unauthorized repo lookup")
			w.WriteHeader(404)
			return
		}
		send(map[string]any{"repository": map[string]any{"id": "R_test", "nameWithOwner": "LeafAI/test"}})
		return
	}
	if strings.Contains(q, "node(id:") {
		send(map[string]any{"node": f.draft})
		return
	}
	if strings.Contains(q, "projectsV2(") {
		if v["org"] != "LeafAI" {
			f.t.Error("unauthorized org")
			w.WriteHeader(403)
			return
		}
		nums := []int{}
		for n := range f.projects {
			nums = append(nums, n)
		}
		sort.Ints(nums)
		rows := []any{}
		for _, n := range nums {
			rows = append(rows, f.projects[n])
		}
		send(map[string]any{"organization": map[string]any{"id": "O_leaf", "login": "LeafAI", "projectsV2": adminFixturePage(rows, 50, v["after"])}})
		return
	}
	if strings.Contains(q, "projectV2(number:") {
		n := int(v["number"].(float64))
		p := f.projects[n]
		if p == nil {
			send(map[string]any{"organization": map[string]any{"projectV2": nil}})
			return
		}
		out := map[string]any{}
		for k, x := range p {
			out[k] = x
		}
		for _, key := range []string{"fields", "views", "repositories", "statusUpdates"} {
			if strings.Contains(q, key+"(first:") {
				rows := []any{}
				switch key {
				case "fields":
					f.fieldReads++
					if f.concurrentField && f.fieldReads == 2 {
						f.fields["F_status"]["updatedAt"] = "2026-11-30T02:00:00Z"
					}
					rows = adminFixtureRows(f.fields)
				case "views":
					rows = adminFixtureRows(f.views)
				case "repositories":
					rows = adminFixtureRows(f.repos)
				case "statusUpdates":
					rows = adminFixtureRows(f.statuses)
				}
				out[key] = adminFixturePage(rows, int(v["first"].(float64)), v["after"])
			}
		}
		send(map[string]any{"organization": map[string]any{"projectV2": out}})
		return
	}
	f.t.Errorf("unexpected GraphQL query %s", q)
	w.WriteHeader(400)
}
func adminRef() GitHubProjectRef { return GitHubProjectRef{Organization: "LeafAI", ProjectNumber: 1} }
func (f *adminFixture) logQueries() {
	for q := range f.queries {
		f.t.Logf("graphql: %q", q)
	}
}
func TestGitHubAdminCreateCopyAndJournal(t *testing.T) {
	c, f := adminFixtureConfig(t)
	ctx := context.Background()
	in := GitHubAdminCreateProjectInput{Organization: "LeafAI", Title: "Roadmap", Repository: "LeafAI/test"}
	out, e := githubProjectCreate(ctx, c, in)
	if e != nil || !out.Confirmed || out.Project == nil || out.Project.Title != "Roadmap" || f.writes != 1 {
		t.Fatalf("create: %+v %v", out, e)
	}
	if _, e = githubProjectCreate(ctx, c, in); e == nil || f.writes != 1 {
		t.Fatal("duplicate project created")
	}
	copyIn := GitHubAdminCopyProjectInput{GitHubProjectRef: adminRef(), Title: "Copy"}
	out, e = githubProjectCopy(ctx, c, copyIn)
	if e != nil || out.Project == nil || out.Project.Title != "Copy" || f.writes != 2 {
		t.Fatalf("copy: %+v %v", out, e)
	}
	copyIn.TargetOrganization = "Other"
	if _, e = githubProjectCopy(ctx, c, copyIn); e == nil || f.writes != 2 {
		t.Fatal("unauthorized target")
	}
	in.Title = "Lost response"
	in.Repository = ""
	f.fail = "before:createProjectV2"
	if _, e = githubProjectCreate(ctx, c, in); e == nil || githubErrorDetails(e, "").Outcome != "uncertain" || f.writes != 3 {
		t.Fatalf("uncertain create: %v", e)
	}
	// Altering optional repository parameters or switching to copy cannot replay a pending title.
	in.Repository = "LeafAI/test"
	if _, e = githubProjectCreate(ctx, c, in); e == nil || f.writes != 3 {
		t.Fatal("pending guard bypass")
	}
	copyIn.TargetOrganization = ""
	copyIn.Title = "Lost response"
	if _, e = githubProjectCopy(ctx, c, copyIn); e == nil || f.writes != 3 {
		t.Fatal("cross-operation title guard bypass")
	}
	f.logQueries()
}
func TestGitHubAdminFieldsAndIterations(t *testing.T) {
	c, f := adminFixtureConfig(t)
	ctx := context.Background()
	ref := adminRef()
	options := []GitHubAdminOption{{Name: "Low", Color: "GRAY"}, {Name: "High", Color: "RED", Description: "Urgent"}}
	in := GitHubAdminCreateFieldInput{GitHubProjectRef: ref, Name: "Risk", DataType: "SINGLE_SELECT", Options: options}
	out, e := githubProjectCreateField(ctx, c, in)
	if e != nil || !out.Confirmed || out.Field == nil || len(out.Field.Options) != 2 || f.writes != 1 {
		t.Fatalf("create field: %+v %v", out, e)
	}
	risk := out.Field
	renamed := "Severity"
	edit := GitHubAdminEditFieldInput{GitHubProjectRef: ref, Field: "Risk", Name: &renamed, Options: []GitHubAdminOption{{Name: "Low", Color: "GRAY"}, {ID: risk.Options[1].ID, Name: "Critical", Color: "RED", Description: "Urgent"}}}
	out, e = githubProjectEditField(ctx, c, edit)
	if e != nil || out.Field.Options[0].ID != risk.Options[0].ID || out.Field.Options[1].ID != risk.Options[1].ID || out.Field.Name != "Severity" || f.writes != 2 {
		t.Fatalf("edit field: %+v %v", out, e)
	}
	edit.Field = "Severity"
	out, e = githubProjectEditField(ctx, c, edit)
	if e != nil || out.Changed || f.writes != 2 {
		t.Fatal("repeat update should be no-op", e)
	}
	edit.Options = edit.Options[:1]
	if _, e = githubProjectEditField(ctx, c, edit); e == nil || f.writes != 2 {
		t.Fatal("option removal without explicit confirmation")
	}
	edit.Confirm = true
	c.GitHubProjects.AllowDestructive = false
	if _, e = githubProjectEditField(ctx, c, edit); e == nil || f.writes != 2 {
		t.Fatal("option removal permission bypass")
	}
	c.GitHubProjects.AllowDestructive = true
	if _, e = githubProjectEditField(ctx, c, edit); e != nil || f.writes != 3 {
		t.Fatal("confirmed option removal", e)
	}
	multi := GitHubAdminCreateFieldInput{GitHubProjectRef: ref, Name: "Tags", DataType: "MULTI_SELECT", Options: options}
	out, e = githubProjectCreateField(ctx, c, multi)
	if e != nil || out.Field == nil || len(out.Field.MultiOptions) != 2 {
		t.Fatal("multi select field", e)
	}
	it := GitHubAdminIterationConfig{StartDate: "2026-11-30", Duration: 14, Iterations: []GitHubAdminIteration{{Title: "Sprint A", StartDate: "2026-11-30", Duration: 14}, {Title: "Sprint B", StartDate: "2026-12-14", Duration: 14}}}
	out, e = githubProjectCreateField(ctx, c, GitHubAdminCreateFieldInput{GitHubProjectRef: ref, Name: "Sprint", DataType: "ITERATION", Iteration: &it})
	if e != nil || out.Field == nil || out.Field.Configuration == nil {
		t.Fatalf("iteration create: %+v %v", out, e)
	}
	old := out.Field.Configuration.Iterations[0].ID
	it.Iterations[0].ID = old
	it.Iterations[0].Title = "Renamed"
	out, e = githubProjectManageIteration(ctx, c, GitHubAdminManageIterationInput{GitHubProjectRef: ref, Field: "Sprint", Configuration: it})
	if e != nil || out.Field.Configuration.Iterations[0].ID != old || out.Field.Configuration.Iterations[0].Title != "Renamed" {
		t.Fatalf("iteration edit: %+v %v", out, e)
	}
	before := f.writes
	it.Iterations = it.Iterations[:1]
	if _, e = githubProjectManageIteration(ctx, c, GitHubAdminManageIterationInput{GitHubProjectRef: ref, Field: "Sprint", Configuration: it}); e == nil || f.writes != before {
		t.Fatal("iteration removal without confirmation")
	}
	if _, e = githubProjectDeleteField(ctx, c, GitHubAdminDeleteFieldInput{GitHubProjectRef: ref, Field: "Title", Confirm: true}); e == nil || f.writes != before {
		t.Fatal("built-in field deletion")
	}
	if _, e = githubProjectDeleteField(ctx, c, GitHubAdminDeleteFieldInput{GitHubProjectRef: ref, Field: "Org field", Confirm: true}); e == nil || f.writes != before {
		t.Fatal("issue field deletion")
	}
	if _, e = githubProjectDeleteField(ctx, c, GitHubAdminDeleteFieldInput{GitHubProjectRef: ref, Field: "Severity"}); e == nil || f.writes != before {
		t.Fatal("field deletion without confirmation")
	}
	if out, e = githubProjectDeleteField(ctx, c, GitHubAdminDeleteFieldInput{GitHubProjectRef: ref, Field: "Severity", Confirm: true}); e != nil || !out.Confirmed || f.writes != before+1 {
		t.Fatal("delete field", e)
	}
	f.logQueries()
}
func TestGitHubAdminViewAndRepository(t *testing.T) {
	c, f := adminFixtureConfig(t)
	ctx := context.Background()
	ref := adminRef()
	name, layout := "Board", "BOARD_LAYOUT"
	visible := []string{"Title", "Status"}
	in := GitHubAdminManageViewInput{GitHubProjectRef: ref, Action: "create", Name: &name, Layout: &layout, VisibleFields: &visible}
	out, e := githubProjectManageView(ctx, c, in)
	if e != nil || out.View == nil || !out.Confirmed || f.writes != 1 {
		t.Fatalf("create view: %+v %v", out, e)
	}
	id := out.View.ID
	filter := "status:Ready"
	name = "Ready"
	layout = "TABLE_LAYOUT"
	in = GitHubAdminManageViewInput{GitHubProjectRef: ref, Action: "edit", View: id, Name: &name, Layout: &layout, Filter: &filter}
	f.fail = "after:updateProjectV2View"
	out, e = githubProjectManageView(ctx, c, in)
	if e != nil || !out.Confirmed || out.View == nil || out.View.Name != "Ready" || f.writes != 2 {
		t.Fatalf("reconciled view edit: %+v %v", out, e)
	}
	listed, e := githubProjectViews(ctx, c, GitHubAdminViewsInput{GitHubProjectRef: ref})
	if e != nil || len(listed.Views) != 1 || listed.TotalCount != 1 || *listed.Views[0].Filter != filter {
		t.Fatal("list views", e)
	}
	in = GitHubAdminManageViewInput{GitHubProjectRef: ref, Action: "delete", View: "Ready"}
	if _, e = githubProjectManageView(ctx, c, in); e == nil || f.writes != 2 {
		t.Fatal("delete view confirmation bypass")
	}
	in.Confirm = true
	if _, e = githubProjectManageView(ctx, c, in); e != nil || f.writes != 3 || len(f.views) != 0 {
		t.Fatal("delete view", e)
	}
	repo := GitHubAdminManageRepositoryInput{GitHubProjectRef: ref, Action: "link", Repository: "LeafAI/test"}
	linked, e := githubProjectManageRepository(ctx, c, repo)
	if e != nil || !linked.Changed || !linked.Confirmed || f.writes != 4 {
		t.Fatal("link repo", e)
	}
	linked, e = githubProjectManageRepository(ctx, c, repo)
	if e != nil || linked.Changed || f.writes != 4 {
		t.Fatal("repeat link", e)
	}
	links, e := githubProjectManageRepository(ctx, c, GitHubAdminManageRepositoryInput{GitHubProjectRef: ref, Action: "list"})
	if e != nil || len(links.Repositories) != 1 {
		t.Fatal("list repositories", e)
	}
	repo.Action = "unlink"
	if _, e = githubProjectManageRepository(ctx, c, repo); e == nil || f.writes != 4 {
		t.Fatal("unlink without confirm")
	}
	repo.Confirm = true
	if _, e = githubProjectManageRepository(ctx, c, repo); e != nil || f.writes != 5 || len(f.repos) != 0 {
		t.Fatal("unlink", e)
	}
	repo.Action = "link"
	repo.Repository = "LeafAI/private"
	if _, e = githubProjectManageRepository(ctx, c, repo); e == nil || f.writes != 5 {
		t.Fatal("repo allowlist bypass")
	}
	f.logQueries()
}
func TestGitHubAdminDraftAndStatus(t *testing.T) {
	c, f := adminFixtureConfig(t)
	ctx := context.Background()
	ref := adminRef()
	in := GitHubAdminConvertDraftInput{GitHubProjectRef: ref, ItemID: "PVTI_draft", Repository: "LeafAI/test"}
	f.fail = "after:convertProjectV2DraftIssueItemToIssue"
	out, e := githubProjectConvertDraft(ctx, c, in)
	if e != nil || !out.Confirmed || out.Item == nil || out.Item.Content.Number != 10 || f.writes != 1 {
		t.Fatalf("draft conversion: %+v %v", out, e)
	}
	out, e = githubProjectConvertDraft(ctx, c, in)
	if e != nil || out.Changed || f.writes != 1 {
		t.Fatal("conversion replay", e)
	}
	status := GitHubAdminStatusInput{GitHubProjectRef: ref, Status: "ON_TRACK", Body: "Completed first sprint", StartDate: "2026-11-30", TargetDate: "2026-12-14", OperationID: "week-1"}
	published, e := githubProjectStatusUpdate(ctx, c, status)
	if e != nil || !published.Confirmed || published.StatusUpdate == nil || f.writes != 2 {
		t.Fatal("status publish", e)
	}
	if _, e = githubProjectStatusUpdate(ctx, c, status); e == nil || f.writes != 2 {
		t.Fatal("duplicate status publish")
	}
	status.OperationID = "week-2"
	f.fail = "after:createProjectV2StatusUpdate"
	if _, e = githubProjectStatusUpdate(ctx, c, status); e == nil || githubErrorDetails(e, "").Outcome != "uncertain" || f.writes != 3 {
		t.Fatal("lost status publication", e)
	}
	if _, e = githubProjectStatusUpdate(ctx, c, status); e == nil || f.writes != 3 {
		t.Fatal("pending publication replay")
	}
	listed, e := githubProjectStatusUpdate(ctx, c, GitHubAdminStatusInput{GitHubProjectRef: ref, Action: "list", GitHubProjectPage: GitHubProjectPage{Limit: 1}})
	if e != nil || len(listed.StatusUpdates) != 1 || listed.TotalCount == nil || *listed.TotalCount != 2 || listed.PageInfo == nil || !*listed.PageInfo.HasNext {
		t.Fatal("status pagination", e)
	}
	f.logQueries()
}
func TestGitHubAdminConcurrentAndMCP(t *testing.T) {
	c, f := adminFixtureConfig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	f.concurrentField = true
	rename := "Stage"
	if _, e := githubProjectEditField(ctx, c, GitHubAdminEditFieldInput{GitHubProjectRef: adminRef(), Field: "Status", Name: &rename}); e == nil || githubErrorDetails(e, "").Code != "conflict" || f.writes != 0 {
		t.Fatalf("concurrent field modification: %v", e)
	}
	f.concurrentField = false
	cfg := "auth_required: false\ntools:\n  enabled: [" + strings.Join(githubAdminTools, ", ") + "]\ngithub_projects:\n  organizations: [LeafAI]\n  repositories: [LeafAI/test]\n  pat: " + fakeProjectPAT + "\n  allow_write: true\n"
	path := filepath.Join(t.TempDir(), "machine.yaml")
	if e := os.WriteFile(path, []byte(cfg), 0600); e != nil {
		t.Fatal(e)
	}
	c, e := loadConfig(path)
	if e != nil {
		t.Fatal(e)
	}
	server := newMachineServer(c, path)
	st, ct := mcp.NewInMemoryTransports()
	go func() { _ = server.Run(ctx, st) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "admin-test", Version: "1"}, nil)
	session, e := client.Connect(ctx, ct, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer session.Close()
	list, e := session.ListTools(ctx, nil)
	if e != nil || len(list.Tools) != len(githubAdminTools) {
		t.Fatalf("tool inventory: %+v %v", list, e)
	}
	args := map[string]any{"organization": "LeafAI", "project_number": 1, "name": "MCP Risk", "data_type": "SINGLE_SELECT", "options": []any{map[string]any{"name": "Low", "color": "GRAY", "description": ""}}}
	result, e := session.CallTool(ctx, &mcp.CallToolParams{Name: "github_project_create_field", Arguments: args})
	if e != nil || result == nil || result.IsError {
		t.Fatalf("MCP field result: %+v %v", result, e)
	}
	b, _ := json.Marshal(result.StructuredContent)
	var out ToolResponse[GitHubAdminOutput]
	if e = json.Unmarshal(b, &out); e != nil || out.Error != "" || !out.Result.Confirmed {
		t.Fatalf("MCP field result: %s %v", b, e)
	}
	f.logQueries()
}
