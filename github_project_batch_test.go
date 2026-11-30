package main

import (
	"context"
	"strings"
	"testing"
)

func TestGitHubProjectBatchOrderAndRetry(t *testing.T) {
	c, s, _ := syncFixtureConfig(t)
	ctx := context.Background()
	i := s.add("Task", "")
	ref := GitHubIssueRef{GitHubRepositoryRef: GitHubRepositoryRef{Repository: "LeafAI/test"}, Number: i.Number}
	in := GitHubProjectBatchInput{GitHubProjectRef: GitHubProjectRef{Organization: "LeafAI", ProjectNumber: 1}, DryRun: true, Operations: []GitHubProjectBatchOperation{
		{ID: "set", DependsOn: []string{"attach"}, Issue: ref, Action: "field", Field: &GitHubSyncField{Field: "Status", Option: syncPtr("Ready")}},
		{ID: "attach", Issue: ref, Action: "attach"},
	}}
	out, err := githubProjectBatchUpdate(ctx, c, in)
	if err != nil || out.WouldChange != 2 || out.Changed != 0 || s.mutations != 0 {
		t.Fatalf("preview: %+v %v", out, err)
	}
	in.DryRun = false
	s.failAttach = true
	out, err = githubProjectBatchUpdate(ctx, c, in)
	if err == nil || out.Failed != 1 || out.Skipped != 1 || out.Results[0].Status != "skipped" || i.ItemID != "" {
		t.Fatalf("dependency failure: %+v %v", out, err)
	}
	out, err = githubProjectBatchUpdate(ctx, c, in)
	if err != nil || out.Changed != 2 || i.ItemID == "" || i.Fields["F_status"]["singleSelectOptionId"] != "opt_ready" {
		t.Fatalf("retry: %+v %v", out, err)
	}
	before := s.mutations
	out, err = githubProjectBatchUpdate(ctx, c, in)
	if err != nil || out.Changed != 0 || s.mutations != before {
		t.Fatalf("repeat: %+v %v", out, err)
	}
	in.Operations[1].DependsOn = []string{"set"}
	if _, err = githubProjectBatchUpdate(ctx, c, in); err == nil || s.mutations != before {
		t.Fatal("cyclic batch accepted")
	}
}
func TestGitHubProjectBatchDestructiveAndScope(t *testing.T) {
	c, s, _ := syncFixtureConfig(t)
	ctx := context.Background()
	i := s.add("Task", "")
	i.ItemID = "PVTI_10"
	ref := GitHubIssueRef{GitHubRepositoryRef: GitHubRepositoryRef{Repository: "LeafAI/test"}, Number: i.Number}
	denied := ref
	denied.Repository = "LeafAI/private"
	in := GitHubProjectBatchInput{GitHubProjectRef: GitHubProjectRef{Organization: "LeafAI", ProjectNumber: 1}, Operations: []GitHubProjectBatchOperation{
		{ID: "denied", Issue: denied, Action: "attach"},
		{ID: "archive", Issue: ref, Action: "archive"},
		{ID: "restore", Issue: ref, Action: "restore", DependsOn: []string{"archive"}},
		{ID: "remove", Issue: ref, Action: "remove", DependsOn: []string{"restore"}},
	}}
	c.GitHubProjects.AllowDestructive = false
	out, err := githubProjectBatchUpdate(ctx, c, in)
	if err == nil || out.Failed != 2 || out.Changed != 2 || i.Archived || i.ItemID == "" || s.mutations != 2 {
		t.Fatalf("scope/destructive: %+v %v", out, err)
	}
	c.GitHubProjects.AllowDestructive = true
	in.Operations = in.Operations[3:]
	in.Operations[0].DependsOn = nil
	out, err = githubProjectBatchUpdate(ctx, c, in)
	if err != nil || out.Changed != 1 || i.ItemID != "" || s.issues[i.Number] == nil {
		t.Fatalf("remove membership only: %+v %v", out, err)
	}
	out, err = githubProjectBatchUpdate(ctx, c, in)
	if err != nil || out.Changed != 0 {
		t.Fatalf("repeat remove: %+v %v", out, err)
	}
	for q := range s.graphql {
		t.Logf("graphql: %q", q)
	}
}
func TestGitHubScopedLegacyProjectTools(t *testing.T) {
	c := projectTestConfig(t)
	c.GitHubProjects.Repositories = []string{"LeafAI/test"}
	ctx := context.Background()
	ref := GitHubProjectRef{Organization: "LeafAI", ProjectNumber: 1}
	foreign := true
	mutations := 0
	requests := 0
	projectMock(t, func(q string, v map[string]any) (int, string) {
		requests++
		repo := "LeafAI/test"
		if foreign {
			repo = "LeafAI/private"
		}
		content := `{"__typename":"Issue","id":"I_1","repository":{"nameWithOwner":"` + repo + `"}}`
		switch {
		case strings.HasPrefix(q, "mutation"):
			mutations++
			return 200, `{"data":{"addProjectV2ItemById":{"item":{"id":"PVTI_1"}},"updateProjectV2ItemFieldValue":{"projectV2Item":{"id":"PVTI_1"}}}}`
		case strings.Contains(q, "items(first:"):
			return 200, `{"data":{"organization":{"projectV2":{"id":"PVT_1","items":{"nodes":[{"id":"PVTI_1","content":` + content + `}]}}}}}`
		case strings.Contains(q, "... on ProjectV2Item"):
			return 200, `{"data":{"node":{"id":"PVTI_1","project":{"id":"PVT_1"},"content":` + content + `}}}`
		case strings.Contains(q, "resource(url:"):
			return 200, `{"data":{"resource":` + content + `}}`
		case strings.Contains(q, "node(id:"):
			return 200, `{"data":{"node":` + content + `}}`
		default:
			return 200, `{"data":{"organization":{"projectV2":{"id":"PVT_1"}}}}`
		}
	})
	if out, err := githubProjectItems(ctx, c, GitHubProjectPageInput{GitHubProjectRef: ref}); err == nil || out.Data != nil {
		t.Fatal("foreign item page leaked")
	}
	if _, err := githubProjectItemGet(ctx, c, GitHubProjectItemInput{GitHubProjectRef: ref, ItemID: "PVTI_1"}); err == nil {
		t.Fatal("foreign item get allowed")
	}
	if _, err := githubProjectAddItem(ctx, c, GitHubProjectAddInput{GitHubProjectRef: ref, ContentID: "I_1"}); err == nil || mutations != 0 {
		t.Fatal("foreign content attach allowed")
	}
	if _, err := githubProjectUpdateField(ctx, c, GitHubProjectFieldUpdateInput{GitHubProjectRef: ref, ItemID: "PVTI_1", FieldID: "F_1", Text: syncPtr("x")}); err == nil || mutations != 0 {
		t.Fatal("foreign field mutation allowed")
	}
	before := requests
	if _, err := githubProjectManageItem(ctx, c, GitHubProjectManageItemInput{GitHubProjectRef: ref, ItemID: "PVTI_1", Action: "remove"}); err == nil || requests != before {
		t.Fatal("destructive permission bypass")
	}
	foreign = false
	if _, err := githubProjectItems(ctx, c, GitHubProjectPageInput{GitHubProjectRef: ref}); err != nil {
		t.Fatal(err)
	}
	if _, err := githubProjectAddItem(ctx, c, GitHubProjectAddInput{GitHubProjectRef: ref, ContentID: "I_1"}); err != nil || mutations != 1 {
		t.Fatal("authorized attach rejected", err)
	}
	if _, err := githubProjectAddItem(ctx, c, GitHubProjectAddInput{GitHubProjectRef: ref, URL: "https://github.com/LeafAI/test/issues/1"}); err != nil || mutations != 2 {
		t.Fatal("authorized URL attach rejected", err)
	}
	before = requests
	if _, err := githubProjectAddItem(ctx, c, GitHubProjectAddInput{GitHubProjectRef: ref, URL: "https://github.com/LeafAI/private/issues/1"}); err == nil || mutations != 2 || requests != before+1 {
		t.Fatal("unauthorized URL resolution reached API")
	}
}
