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

type syncFixtureIssue struct {
	Number      int
	State       string
	StateReason string
	Assignees   []string
	Milestone   *GitHubWorkflowMilestone
	PRs         []map[string]any
	Title       string
	Body        string
	Labels      []string
	UpdatedAt   string
	Parent      int
	Blockers    []int
	ItemID      string
	Archived    bool
	Fields      map[string]map[string]any
}
type syncFixture struct {
	t               *testing.T
	mu              sync.Mutex
	issues          map[int]*syncFixtureIssue
	next            int
	creates         int
	patches         int
	mutations       int
	attaches        int
	failAttach      bool
	failField       bool
	uncertainCreate string
	changeIssue     int
	changeField     int
	fieldReads      int
	graphql         map[string]bool
	workflow        bool
	invalidPR       bool
	foreignItem     bool
}

func syncFixtureConfig(t *testing.T) (Config, *syncFixture, string) {
	t.Helper()
	c := wbsConfig(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	s := &syncFixture{t: t, issues: map[int]*syncFixtureIssue{}, next: 10, graphql: map[string]bool{}}
	server := httptest.NewServer(http.HandlerFunc(s.handler))
	target, e := url.Parse(server.URL)
	if e != nil {
		t.Fatal(e)
	}
	old := http.DefaultTransport
	http.DefaultTransport = wbsTestTransport{mu: &s.mu, target: target, transport: server.Client().Transport}
	t.Cleanup(func() { http.DefaultTransport = old; server.Close() })
	return c, s, home
}
func (s *syncFixture) add(title, body string) *syncFixtureIssue {
	n := s.next
	s.next++
	i := &syncFixtureIssue{Number: n, Title: title, Body: body, UpdatedAt: "2026-11-30T00:00:00Z", Fields: map[string]map[string]any{}}
	s.issues[n] = i
	return i
}
func (s *syncFixture) wire(i *syncFixtureIssue) map[string]any {
	labels := []map[string]any{}
	for _, name := range i.Labels {
		labels = append(labels, map[string]any{"name": name})
	}
	state := i.State
	if state == "" {
		state = "open"
	}
	assignees := []map[string]any{}
	for _, login := range i.Assignees {
		assignees = append(assignees, map[string]any{"login": login})
	}
	out := map[string]any{"id": 1000 + i.Number, "node_id": fmt.Sprintf("I_%d", i.Number), "number": i.Number, "repository_url": "https://api.github.com/repos/LeafAI/test", "title": i.Title, "state": state, "body": i.Body, "labels": labels, "updated_at": i.UpdatedAt, "assignees": assignees, "milestone": i.Milestone}
	if i.StateReason != "" {
		out["state_reason"] = i.StateReason
	}
	return out
}
func (s *syncFixture) byNode(id string) *syncFixtureIssue {
	for _, i := range s.issues {
		if id == fmt.Sprintf("I_%d", i.Number) || id == i.ItemID && id != "" {
			return i
		}
	}
	return nil
}
func (s *syncFixture) list(nums []int) []map[string]any {
	rows := []map[string]any{}
	for _, n := range nums {
		if i := s.issues[n]; i != nil {
			rows = append(rows, s.wire(i))
		}
	}
	return rows
}
func (s *syncFixture) writeFields(i *syncFixtureIssue, m map[string]any) {
	if v, ok := m["title"].(string); ok {
		i.Title = v
	}
	if v, ok := m["body"].(string); ok {
		i.Body = v
	}
	if v, ok := m["labels"].([]any); ok {
		i.Labels = []string{}
		for _, x := range v {
			i.Labels = append(i.Labels, x.(string))
		}
	}
}
func (s *syncFixture) handler(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+fakeProjectPAT {
		s.t.Error("wrong token")
		w.WriteHeader(401)
		return
	}
	if r.URL.Path == "/graphql" {
		s.graph(w, r)
		return
	}
	const base = "/repos/LeafAI/test/issues"
	if !strings.HasPrefix(r.URL.Path, base) {
		s.t.Errorf("unexpected REST endpoint: %s", r.URL.Path)
		w.WriteHeader(404)
		return
	}
	var m map[string]any
	if r.Method != "GET" && r.ContentLength != 0 {
		if e := json.NewDecoder(r.Body).Decode(&m); e != nil {
			s.t.Error(e)
			w.WriteHeader(400)
			return
		}
	}
	if r.URL.Path == base {
		switch r.Method {
		case "GET":
			if r.URL.Query().Get("state") != "all" {
				s.t.Error("issue inventory must include closed issues")
			}
			nums := []int{}
			for n := range s.issues {
				nums = append(nums, n)
			}
			sort.Ints(nums)
			wbsJSON(w, 200, s.list(nums))
			return
		case "POST":
			s.creates++
			if s.uncertainCreate == "no_commit" {
				s.uncertainCreate = ""
				wbsJSON(w, 503, map[string]string{"message": "unavailable"})
				return
			}
			i := s.add("", "")
			s.writeFields(i, m)
			if s.uncertainCreate == "committed" {
				s.uncertainCreate = ""
				wbsJSON(w, 503, map[string]string{"message": "unavailable"})
				return
			}
			wbsJSON(w, 201, s.wire(i))
			return
		}
	}
	num, suffix, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, base+"/"), "/")
	n, _ := strconv.Atoi(num)
	i := s.issues[n]
	if i == nil {
		wbsJSON(w, 404, map[string]string{"message": "Not Found"})
		return
	}
	if r.Method == "GET" {
		switch suffix {
		case "":
			if s.changeIssue == n {
				s.changeIssue = 0
				i.Title = "concurrent edit"
				i.UpdatedAt = "2026-11-30T01:00:00Z"
			}
			wbsJSON(w, 200, s.wire(i))
		case "parent":
			if i.Parent == 0 {
				wbsJSON(w, 404, map[string]string{"message": "No parent issue found"})
			} else {
				wbsJSON(w, 200, s.wire(s.issues[i.Parent]))
			}
		case "sub_issues":
			nums := []int{}
			for _, v := range s.issues {
				if v.Parent == n {
					nums = append(nums, v.Number)
				}
			}
			sort.Ints(nums)
			wbsJSON(w, 200, s.list(nums))
		case "dependencies/blocked_by":
			wbsJSON(w, 200, s.list(i.Blockers))
		default:
			s.t.Errorf("unexpected GET %s", suffix)
			w.WriteHeader(404)
		}
		return
	}
	switch {
	case r.Method == "PATCH" && suffix == "":
		s.patches++
		s.writeFields(i, m)
		wbsJSON(w, 200, s.wire(i))
	case r.Method == "POST" && suffix == "sub_issues":
		s.mutations++
		child := s.issues[int(m["sub_issue_id"].(float64))-1000]
		child.Parent = n
		wbsJSON(w, 201, s.wire(i))
	case r.Method == "POST" && suffix == "dependencies/blocked_by":
		s.mutations++
		i.Blockers = append(i.Blockers, int(m["issue_id"].(float64))-1000)
		wbsJSON(w, 201, s.wire(i))
	default:
		s.t.Errorf("unexpected mutation %s %s", r.Method, suffix)
		w.WriteHeader(400)
	}
}
func syncFixturePage(nodes any) map[string]any {
	return map[string]any{"nodes": nodes, "pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil}, "totalCount": 1}
}
func (s *syncFixture) graph(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Query     string
		Variables map[string]any
	}
	if e := json.NewDecoder(r.Body).Decode(&in); e != nil {
		s.t.Error(e)
		w.WriteHeader(400)
		return
	}
	s.graphql[in.Query] = true
	send := func(data any) { wbsJSON(w, 200, map[string]any{"data": data}) }
	project := func(p map[string]any) {
		p["id"] = "PVT_1"
		send(map[string]any{"organization": map[string]any{"projectV2": p}})
	}
	if strings.HasPrefix(in.Query, "mutation") {
		s.mutations++
		input := in.Variables["input"].(map[string]any)
		if input["projectId"] != "PVT_1" {
			s.t.Error("wrong project ID")
		}
		switch {
		case strings.Contains(in.Query, "addProjectV2ItemById"):
			s.attaches++
			if s.failAttach {
				s.failAttach = false
				wbsJSON(w, 503, map[string]string{"message": "unavailable"})
				return
			}
			i := s.byNode(input["contentId"].(string))
			i.ItemID = fmt.Sprintf("PVTI_%d", i.Number)
			send(map[string]any{"addProjectV2ItemById": map[string]any{"item": map[string]any{"id": i.ItemID}}})
		case strings.Contains(in.Query, "updateProjectV2ItemFieldValue"):
			if s.failField {
				s.failField = false
				wbsJSON(w, 503, map[string]string{"message": "unavailable"})
				return
			}
			i := s.byNode(input["itemId"].(string))
			i.Fields[input["fieldId"].(string)] = input["value"].(map[string]any)
			send(map[string]any{"updateProjectV2ItemFieldValue": map[string]any{"projectV2Item": map[string]any{"id": i.ItemID}}})
		case strings.Contains(in.Query, "clearProjectV2ItemFieldValue"):
			i := s.byNode(input["itemId"].(string))
			delete(i.Fields, input["fieldId"].(string))
			send(map[string]any{"clearProjectV2ItemFieldValue": map[string]any{"projectV2Item": map[string]any{"id": i.ItemID}}})
		case strings.Contains(in.Query, "unarchiveProjectV2Item"):
			i := s.byNode(input["itemId"].(string))
			i.Archived = false
			send(map[string]any{"unarchiveProjectV2Item": map[string]any{"clientMutationId": input["clientMutationId"]}})
		case strings.Contains(in.Query, "archiveProjectV2Item"):
			i := s.byNode(input["itemId"].(string))
			i.Archived = true
			send(map[string]any{"archiveProjectV2Item": map[string]any{"clientMutationId": input["clientMutationId"]}})
		case strings.Contains(in.Query, "deleteProjectV2Item"):
			i := s.byNode(input["itemId"].(string))
			i.ItemID = ""
			i.Archived = false
			i.Fields = map[string]map[string]any{}
			send(map[string]any{"deleteProjectV2Item": map[string]any{"clientMutationId": input["clientMutationId"]}})
		default:
			s.t.Errorf("unexpected GraphQL mutation")
			w.WriteHeader(400)
		}
		return
	}
	if strings.Contains(in.Query, "organization(login:") {
		if strings.Contains(in.Query, "fields(first:") {
			defs := []any{
				map[string]any{"id": "F_status", "name": "Status", "dataType": "SINGLE_SELECT", "options": []syncOption{{ID: "opt_ready", Name: "Ready"}, {ID: "opt_done", Name: "Done"}, {ID: "opt_progress", Name: "Doing"}, {ID: "opt_blocked", Name: "Blocked"}, {ID: "opt_backlog", Name: "Backlog"}, {ID: "opt_review", Name: "Review"}}},
				map[string]any{"id": "F_priority", "name": "Priority", "dataType": "SINGLE_SELECT", "options": []syncOption{{ID: "p0", Name: "P0"}, {ID: "p1", Name: "P1"}}},
				map[string]any{"id": "F_text", "name": "Notes", "dataType": "TEXT"},
				map[string]any{"id": "F_tags", "name": "Tags", "dataType": "MULTI_SELECT", "multiSelectOptions": []syncOption{{ID: "tag_a", Name: "Alpha"}, {ID: "tag_b", Name: "Beta"}}},
			}
			if s.workflow {
				defs = append(defs, map[string]any{"id": "F_block", "name": "External blocker", "dataType": "TEXT"}, map[string]any{"id": "F_accept", "name": "Acceptance", "dataType": "TEXT"}, map[string]any{"id": "F_iteration", "name": "Sprint", "dataType": "ITERATION", "configuration": map[string]any{"iterations": []syncIteration{{ID: "it1", Title: "Sprint 1"}, {ID: "it2", Title: "Sprint 2"}}, "completedIterations": []syncIteration{}}})
			}
			project(map[string]any{"fields": syncFixturePage(defs)})
		} else if strings.Contains(in.Query, "items(first:") {
			nums := []int{}
			for _, i := range s.issues {
				if i.ItemID != "" {
					nums = append(nums, i.Number)
				}
			}
			sort.Ints(nums)
			nodes := []any{}
			for _, num := range nums {
				i := s.issues[num]
				nodes = append(nodes, map[string]any{"id": i.ItemID, "type": "ISSUE", "isArchived": i.Archived, "content": map[string]any{"__typename": "Issue", "id": fmt.Sprintf("I_%d", num), "number": num, "repository": map[string]any{"nameWithOwner": "LeafAI/test"}}})
			}
			if s.foreignItem {
				nodes = append(nodes, map[string]any{"id": "PVTI_foreign", "type": "ISSUE", "isArchived": false, "content": map[string]any{"__typename": "Issue", "id": "I_foreign", "number": 999, "repository": map[string]any{"nameWithOwner": "LeafAI/private"}}})
			}
			total := len(nodes)
			offset := 0
			if a, ok := in.Variables["after"].(string); ok {
				offset, _ = strconv.Atoi(a)
			}
			limit := int(in.Variables["first"].(float64))
			end := min(offset+limit, total)
			page := syncFixturePage(nodes[offset:end])
			page["totalCount"] = total
			page["pageInfo"] = map[string]any{"hasNextPage": end < total, "endCursor": strconv.Itoa(end)}
			project(map[string]any{"items": page})
		} else {
			project(map[string]any{"number": 1, "closed": false})
		}
		return
	}
	id, _ := in.Variables["id"].(string)
	i := s.byNode(id)
	if i == nil {
		send(map[string]any{"node": nil})
		return
	}
	repo := map[string]any{"nameWithOwner": "LeafAI/test"}
	if strings.Contains(in.Query, "closedByPullRequestsReferences(") {
		prs := i.PRs
		if prs == nil {
			prs = []map[string]any{}
		}
		page := syncFixturePage(prs)
		page["totalCount"] = len(prs)
		if s.invalidPR {
			page["totalCount"] = len(prs) + 1
		}
		send(map[string]any{"node": map[string]any{"id": fmt.Sprintf("I_%d", i.Number), "repository": repo, "closedByPullRequestsReferences": page}})
		return
	}
	if strings.Contains(in.Query, "projectItems(") {
		items := []any{}
		if i.ItemID != "" {
			items = append(items, map[string]any{"id": i.ItemID, "isArchived": i.Archived, "project": map[string]any{"id": "PVT_1"}})
		}
		send(map[string]any{"node": map[string]any{"id": fmt.Sprintf("I_%d", i.Number), "repository": repo, "projectItems": syncFixturePage(items)}})
		return
	}
	if strings.Contains(in.Query, "fieldValues(") {
		s.fieldReads++
		if s.changeField == i.Number && s.fieldReads >= 2 {
			s.changeField = 0
			i.Fields["F_status"] = map[string]any{"singleSelectOptionId": "opt_concurrent"}
		}
		nodes := []any{}
		for field, value := range i.Fields {
			v := map[string]any{"field": map[string]any{"id": field}}
			for k, x := range value {
				switch k {
				case "singleSelectOptionId":
					v["optionId"] = x
				case "multiSelectOptionIds":
					opts := []map[string]any{}
					for _, id := range x.([]any) {
						opts = append(opts, map[string]any{"id": id})
					}
					v["options"] = opts
					v["__typename"] = "ProjectV2ItemFieldMultiSelectValue"
				default:
					v[k] = x
				}
			}
			nodes = append(nodes, v)
		}
		send(map[string]any{"node": map[string]any{"id": i.ItemID, "isArchived": i.Archived, "project": map[string]any{"id": "PVT_1"}, "content": map[string]any{"id": fmt.Sprintf("I_%d", i.Number), "repository": repo}, "fieldValues": syncFixturePage(nodes)}})
		return
	}
	s.t.Error("unexpected GraphQL query")
	w.WriteHeader(400)
}
func syncPtr[T any](v T) *T { return &v }
func syncInput(tasks ...GitHubSyncTask) GitHubSyncInput {
	return GitHubSyncInput{Organization: "LeafAI", ProjectNumber: 1, Repository: "LeafAI/test", Items: tasks}
}
func TestGitHubSyncDryRunAndRepeat(t *testing.T) {
	c, s, home := syncFixtureConfig(t)
	ctx := context.Background()
	other := s.add("unrelated", "unrelated body")
	in := syncInput(GitHubSyncTask{ExternalID: "F1", Title: "Feature", Status: syncPtr("Ready"), Priority: syncPtr("P0"), Children: []GitHubSyncTask{
		{ExternalID: "F1.1", Title: "Implement", Body: syncPtr("Acceptance criteria"), Labels: syncPtr([]string{"recovery"})},
		{ExternalID: "F1.2", Title: "Review", BlockedBy: []string{"F1.1"}, Fields: []GitHubSyncField{{Field: "Notes", Text: syncPtr("Independent review")}}},
	}})
	in.DryRun = true
	out, e := githubProjectSync(ctx, c, in)
	if e != nil || out.WouldCreate != 3 || s.creates != 0 || s.mutations != 0 {
		t.Fatalf("dry run: %+v %v", out, e)
	}
	if _, e = os.Stat(filepath.Join(home, ".config", "machine-github-sync")); !os.IsNotExist(e) {
		t.Fatal("dry run created journal")
	}
	in.DryRun = false
	out, e = githubProjectSync(ctx, c, in)
	if e != nil || out.Created != 3 || out.Failed != 0 || s.creates != 3 || s.attaches != 3 {
		t.Fatalf("create: %+v %v", out, e)
	}
	parent, a, b := s.issues[out.Items[0].IssueNumber], s.issues[out.Items[1].IssueNumber], s.issues[out.Items[2].IssueNumber]
	if a.Parent != parent.Number || b.Parent != parent.Number || len(b.Blockers) != 1 || b.Blockers[0] != a.Number || parent.Fields["F_status"]["singleSelectOptionId"] != "opt_ready" || parent.Fields["F_priority"]["singleSelectOptionId"] != "p0" || b.Fields["F_text"]["text"] != "Independent review" {
		t.Fatal("hierarchy, dependencies or fields missing")
	}
	if other.Body != "unrelated body" || other.ItemID != "" {
		t.Fatal("unrelated issue modified")
	}
	before := s.mutations
	out, e = githubProjectSync(ctx, c, in)
	if e != nil || out.Unchanged != 3 || s.creates != 3 || s.mutations != before || s.patches != 0 {
		t.Fatalf("repeat: %+v %v", out, e)
	}
	in.Items[0].Title = "Updated feature"
	out, e = githubProjectSync(ctx, c, in)
	if e != nil || out.Updated != 1 || out.Unchanged != 2 || s.patches != 1 || parent.Title != "Updated feature" {
		t.Fatalf("update: %+v %v", out, e)
	}
	in.Items[0].Title = "Do not replace"
	out, e = githubProjectCreateTasks(ctx, c, in)
	if e != nil || out.Unchanged != 3 || parent.Title != "Updated feature" || s.patches != 1 {
		t.Fatalf("create missing: %+v %v", out, e)
	}
	for q := range s.graphql {
		t.Logf("graphql: %q", q)
	}
}
func TestGitHubSyncPartialRecovery(t *testing.T) {
	c, s, _ := syncFixtureConfig(t)
	ctx := context.Background()
	in := syncInput(GitHubSyncTask{ExternalID: "F1", Title: "Task", Status: syncPtr("Ready")})
	s.failAttach = true
	out, e := githubProjectSync(ctx, c, in)
	if e == nil || out.Created != 1 || out.Failed != 1 || out.Items[0].IssueNumber == 0 || s.creates != 1 {
		t.Fatalf("partial attachment: %+v %v", out, e)
	}
	s.failField = true
	out, e = githubProjectSync(ctx, c, in)
	if e == nil || out.Failed != 1 || out.Items[0].ProjectItemID == "" || s.creates != 1 || s.attaches != 2 {
		t.Fatalf("partial fields: %+v %v", out, e)
	}
	out, e = githubProjectSync(ctx, c, in)
	if e != nil || out.Updated != 1 || s.creates != 1 || s.attaches != 2 {
		t.Fatalf("retry: %+v %v", out, e)
	}
	in.Items[0].Fields = []GitHubSyncField{{Field: "Status", Clear: true}}
	in.Items[0].Status = nil
	out, e = githubProjectSync(ctx, c, in)
	if e != nil || out.Updated != 1 {
		t.Fatalf("clear field: %+v %v", out, e)
	}
	for q := range s.graphql {
		t.Logf("graphql: %q", q)
	}
}
func TestGitHubSyncUncertainCreationJournal(t *testing.T) {
	c, s, _ := syncFixtureConfig(t)
	ctx := context.Background()
	in := syncInput(GitHubSyncTask{ExternalID: "F1", Title: "Task"})
	s.uncertainCreate = "committed"
	out, e := githubProjectSync(ctx, c, in)
	if e != nil || out.Created != 1 || s.creates != 1 {
		t.Fatalf("reconcile committed POST: %+v %v", out, e)
	}
	in.Items[0].ExternalID = "F2"
	s.uncertainCreate = "no_commit"
	out, e = githubProjectSync(ctx, c, in)
	if e == nil || out.Failed != 1 || s.creates != 2 {
		t.Fatalf("uncertain POST: %+v %v", out, e)
	}
	// A subsequent call opens the persistent journal; a missing marker is
	// not proof that the previous request was never committed.
	out, e = githubProjectSync(ctx, c, in)
	if e == nil || out.Conflicts != 1 || s.creates != 2 {
		t.Fatalf("must not replay POST: %+v %v", out, e)
	}
	in.DryRun = true
	out, e = githubProjectSync(ctx, c, in)
	if e == nil || out.Conflicts != 1 || out.WouldCreate != 0 {
		t.Fatalf("dry-run pending record: %+v %v", out, e)
	}
	in.DryRun = false
	s.add("Task", syncBody("", "F2"))
	out, e = githubProjectSync(ctx, c, in)
	if e != nil || out.Updated != 1 || s.creates != 2 {
		t.Fatalf("reconcile delayed remote marker: %+v %v", out, e)
	}
}
func TestGitHubSyncConflictsAndAuthorization(t *testing.T) {
	c, s, _ := syncFixtureConfig(t)
	ctx := context.Background()
	s.add("same title", syncBody("", "F1"))
	s.add("different title", syncBody("", "F1"))
	in := syncInput(GitHubSyncTask{ExternalID: "F1", Title: "Task"})
	out, e := githubProjectSync(ctx, c, in)
	if e == nil || out.Conflicts != 1 || s.creates != 0 || s.mutations != 0 {
		t.Fatal("duplicate external ID accepted")
	}
	in.Items[0].ExternalID = "F2"
	in.Items[0].Status = syncPtr("Missing")
	out, e = githubProjectSync(ctx, c, in)
	if e == nil || out.Conflicts != 1 || s.creates != 0 {
		t.Fatal("unknown option accepted")
	}
	in.Items[0].Status = nil
	in.Items[0].BlockedBy = []string{"F3"}
	in.Items = append(in.Items, GitHubSyncTask{ExternalID: "F3", Title: "Other", BlockedBy: []string{"F2"}})
	if _, e = githubProjectSync(ctx, c, in); e == nil || s.creates != 0 {
		t.Fatal("inventory cycle accepted")
	}
	in = syncInput(GitHubSyncTask{ExternalID: "F4", Title: "Task"})
	in.Repository = "LeafAI/private"
	if _, e = githubProjectSync(ctx, c, in); e == nil || s.creates != 0 {
		t.Fatal("repository restriction bypass")
	}
	in.Repository = "LeafAI/test"
	c.GitHubProjects.AllowWrite = false
	if _, e = githubProjectSync(ctx, c, in); e == nil || s.creates != 0 {
		t.Fatal("write restriction bypass")
	}
	in.DryRun = true
	out, e = githubProjectSync(ctx, c, in)
	if e != nil || out.WouldCreate != 1 {
		t.Fatal("read-only dry-run rejected", e)
	}
}
func TestGitHubSyncConcurrentChange(t *testing.T) {
	c, s, _ := syncFixtureConfig(t)
	ctx := context.Background()
	i := s.add("Old", syncBody("keep body", "F1"))
	i.ItemID = "PVTI_10"
	in := syncInput(GitHubSyncTask{ExternalID: "F1", Title: "New"})
	s.changeIssue = i.Number
	out, e := githubProjectSync(ctx, c, in)
	if e == nil || out.Failed != 1 || s.patches != 0 || i.Title != "concurrent edit" {
		t.Fatalf("concurrent issue edit overwritten: %+v %v", out, e)
	}
	in.Items[0].Title = i.Title
	in.Items[0].Status = syncPtr("Ready")
	s.changeField = i.Number
	s.fieldReads = 0
	out, e = githubProjectSync(ctx, c, in)
	if e == nil || out.Failed != 1 || i.Fields["F_status"]["singleSelectOptionId"] != "opt_concurrent" || s.mutations != 0 {
		t.Fatalf("concurrent field edit overwritten: %+v %v", out, e)
	}
}
func TestGitHubSyncRegistration(t *testing.T) {
	c, s, home := syncFixtureConfig(t)
	path := filepath.Join(home, "machine.yaml")
	cfg := "auth_required: false\ntools:\n  enabled: [github_project_sync, github_project_create_tasks, github_project_batch_update]\ngithub_projects:\n  organizations: [LeafAI]\n  repositories: [LeafAI/test]\n  pat: " + fakeProjectPAT + "\n"
	if e := os.WriteFile(path, []byte(cfg), 0600); e != nil {
		t.Fatal(e)
	}
	c, e := loadConfig(path)
	if e != nil {
		t.Fatal(e)
	}
	srv := newMachineServer(c, path)
	st, ct := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() { _ = srv.Run(ctx, st) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, e := client.Connect(ctx, ct, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer session.Close()
	list, e := session.ListTools(ctx, nil)
	if e != nil || len(list.Tools) != 3 {
		t.Fatalf("registration: %v", e)
	}
	result, e := session.CallTool(ctx, &mcp.CallToolParams{Name: "github_project_sync", Arguments: map[string]any{"owner": "LeafAI", "project_number": 1, "repository": "LeafAI/test", "dry_run": true, "items": []any{map[string]any{"external_id": "P", "title": "Parent", "children": []any{map[string]any{"external_id": "C", "title": "Child"}}}}}})
	if e != nil || result == nil || result.IsError {
		t.Fatalf("MCP call: %v %+v", e, result)
	}
	raw, _ := json.Marshal(result.StructuredContent)
	var out ToolResponse[GitHubSyncOutput]
	if e = json.Unmarshal(raw, &out); e != nil || out.Error != "" || out.Result.WouldCreate != 2 || s.creates != 0 {
		t.Fatalf("MCP sync result: %s %v", raw, e)
	}
}

func TestGitHubSyncConcurrentCreation(t *testing.T) {
	c, s, _ := syncFixtureConfig(t)
	in := syncInput(GitHubSyncTask{ExternalID: "F1", Title: "Task"})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type result struct {
		out GitHubSyncOutput
		err error
	}
	results := make(chan result, 2)
	for n := 0; n < 2; n++ {
		go func() { out, e := githubProjectSync(ctx, c, in); results <- result{out, e} }()
	}
	a, b := <-results, <-results
	if a.err != nil || b.err != nil || a.out.Created+b.out.Created != 1 || a.out.Unchanged+b.out.Unchanged != 1 || s.creates != 1 || s.attaches != 1 {
		t.Fatalf("concurrent sync: first=%+v error=%v; second=%+v error=%v", a.out, a.err, b.out, b.err)
	}
}

func TestGitHubSyncMissingMarkerFailsClosed(t *testing.T) {
	c, s, _ := syncFixtureConfig(t)
	ctx := context.Background()
	in := syncInput(GitHubSyncTask{ExternalID: "F1", Title: "Task"})
	out, e := githubProjectSync(ctx, c, in)
	if e != nil {
		t.Fatal(e)
	}
	i := s.issues[out.Items[0].IssueNumber]
	i.Body = "external editor removed marker"
	out, e = githubProjectSync(ctx, c, in)
	if e == nil || out.Conflicts != 1 || s.creates != 1 {
		t.Fatalf("missing marker recreated issue: %+v %v", out, e)
	}
}

func TestGitHubSyncMultiSelect(t *testing.T) {
	c, s, _ := syncFixtureConfig(t)
	ctx := context.Background()
	opts := []string{"Beta", "Alpha"}
	in := syncInput(GitHubSyncTask{ExternalID: "multi", Title: "Multi select", Fields: []GitHubSyncField{{Field: "Tags", Options: &opts}}})
	out, e := githubProjectSync(ctx, c, in)
	if e != nil || out.Created != 1 {
		t.Fatalf("multi-select sync: %+v %v", out, e)
	}
	issue := s.issues[out.Items[0].IssueNumber]
	got := issue.Fields["F_tags"]["multiSelectOptionIds"].([]any)
	if len(got) != 2 || got[0] != "tag_a" || got[1] != "tag_b" {
		t.Fatalf("wrong resolved multi-select IDs: %+v", got)
	}
	before := s.mutations
	opts = []string{"tag_a", "Beta"}
	out, e = githubProjectSync(ctx, c, in)
	if e != nil || out.Unchanged != 1 || s.mutations != before {
		t.Fatalf("multi-select repeat: %+v %v", out, e)
	}
	opts = []string{"Alpha", "tag_a"}
	if _, e = githubProjectSync(ctx, c, in); e == nil || s.mutations != before {
		t.Fatal("duplicate multi-select option accepted")
	}
	in.Items[0].Fields = []GitHubSyncField{{Field: "Tags", Clear: true}}
	out, e = githubProjectSync(ctx, c, in)
	if e != nil || out.Updated != 1 || s.mutations != before+1 {
		t.Fatalf("clear multi-select: %+v %v", out, e)
	}
	for q := range s.graphql {
		t.Logf("graphql: %q", q)
	}
}
