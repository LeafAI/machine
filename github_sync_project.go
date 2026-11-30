package main

import (
	"context"
	"math"
	"reflect"
	"sort"
	"strings"
)

type syncPageInfo struct {
	HasNext   *bool  `json:"hasNextPage"`
	EndCursor string `json:"endCursor"`
}

func syncNext(page syncPageInfo, seen map[string]bool) (string, bool, error) {
	if page.HasNext == nil {
		return "", false, githubFailure("invalid_response", "missing GraphQL pageInfo")
	}
	if !*page.HasNext {
		return "", false, nil
	}
	if page.EndCursor == "" || len(page.EndCursor) > 2048 || seen[page.EndCursor] {
		return "", false, githubFailure("invalid_response", "invalid or repeated GraphQL cursor")
	}
	seen[page.EndCursor] = true
	return page.EndCursor, true, nil
}

type syncOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
type syncIteration struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}
type syncFieldDefinition struct {
	ID            string       `json:"id"`
	Name          string       `json:"name"`
	DataType      string       `json:"dataType"`
	Options       []syncOption `json:"options"`
	MultiOptions  []syncOption `json:"multiSelectOptions"`
	Configuration struct {
		Iterations          []syncIteration `json:"iterations"`
		CompletedIterations []syncIteration `json:"completedIterations"`
	} `json:"configuration"`
}

func (g githubProjectClient) syncFields(ctx context.Context, ref GitHubProjectRef, projectID string) ([]syncFieldDefinition, error) {
	all := []syncFieldDefinition{}
	seenCursor := map[string]bool{}
	seenID := map[string]bool{}
	cursor := ""
	for n := 0; n < 10; n++ {
		out, e := g.page(ctx, GitHubProjectPageInput{GitHubProjectRef: ref, GitHubProjectPage: GitHubProjectPage{Limit: 50, Cursor: cursor}}, "fields", githubProjectFieldSelection)
		if e != nil {
			return nil, e
		}
		if githubString(out.Data["id"]) != projectID {
			return nil, githubFailure("conflict", "project identity changed")
		}
		var c struct {
			Nodes    []syncFieldDefinition `json:"nodes"`
			PageInfo syncPageInfo          `json:"pageInfo"`
		}
		if e = syncDecode(out.Data["fields"], &c); e != nil || c.Nodes == nil {
			return nil, githubFailure("invalid_response", "missing project field definitions")
		}
		for _, f := range c.Nodes {
			if !githubID(f.ID) || f.Name == "" || seenID[f.ID] {
				return nil, githubFailure("invalid_response", "invalid or duplicate project field identity")
			}
			seenID[f.ID] = true
			all = append(all, f)
		}
		var next bool
		cursor, next, e = syncNext(c.PageInfo, seenCursor)
		if e != nil {
			return nil, e
		}
		if !next {
			return all, nil
		}
	}
	return nil, githubFailure("scan_incomplete", "project fields exceed synchronization limit")
}

type syncResolvedField struct {
	ID    string
	Name  string
	Value map[string]any
	Clear bool
}

func syncResolveNamed[T any](all []T, key string, id func(T) string, name func(T) string) (T, error) {
	var out T
	count := 0
	for _, v := range all {
		if id(v) == key || strings.EqualFold(name(v), key) {
			out = v
			count++
		}
	}
	if count != 1 {
		return out, githubFailure("invalid_argument", "field, option or iteration must resolve uniquely")
	}
	if !githubID(id(out)) {
		return out, githubFailure("invalid_response", "invalid resolved GitHub identity")
	}
	return out, nil
}
func syncResolveFields(defs []syncFieldDefinition, t GitHubSyncTask) ([]syncResolvedField, error) {
	input := append([]GitHubSyncField{}, t.Fields...)
	if t.Status != nil {
		input = append(input, GitHubSyncField{Field: "Status", Option: t.Status})
	}
	if t.Priority != nil {
		input = append(input, GitHubSyncField{Field: "Priority", Option: t.Priority})
	}
	out := []syncResolvedField{}
	seen := map[string]bool{}
	for _, f := range input {
		if f.Field == "" || len(f.Field) > 256 {
			return nil, githubFailure("invalid_argument", "invalid field reference")
		}
		d, e := syncResolveNamed(defs, f.Field, func(v syncFieldDefinition) string { return v.ID }, func(v syncFieldDefinition) string { return v.Name })
		if e != nil {
			return nil, e
		}
		if seen[d.ID] {
			return nil, githubFailure("invalid_argument", "same project field requested more than once")
		}
		seen[d.ID] = true
		v := GitHubProjectFieldUpdateInput{Text: f.Text, Number: f.Number, Date: f.Date, Clear: f.Clear}
		if f.Option != nil {
			opt, e := syncResolveNamed(d.Options, *f.Option, func(v syncOption) string { return v.ID }, func(v syncOption) string { return v.Name })
			if e != nil {
				return nil, e
			}
			v.SingleSelectOptionID = &opt.ID
		}
		if f.Options != nil {
			ids := []string{}
			if len(*f.Options) < 1 || len(*f.Options) > 100 {
				return nil, githubFailure("invalid_argument", "multi-select requires 1-100 options")
			}
			for _, key := range *f.Options {
				o, e := syncResolveNamed(d.MultiOptions, key, func(v syncOption) string { return v.ID }, func(v syncOption) string { return v.Name })
				if e != nil {
					return nil, e
				}
				ids = append(ids, o.ID)
			}
			v.MultiSelectOptionIDs = &ids
		}
		if f.Iteration != nil {
			its := append(append([]syncIteration{}, d.Configuration.Iterations...), d.Configuration.CompletedIterations...)
			it, e := syncResolveNamed(its, *f.Iteration, func(v syncIteration) string { return v.ID }, func(v syncIteration) string { return v.Title })
			if e != nil {
				return nil, e
			}
			v.IterationID = &it.ID
		}
		if f.Number != nil && (math.IsInf(*f.Number, 0) || math.IsNaN(*f.Number)) {
			return nil, githubFailure("invalid_argument", "field number must be finite")
		}
		if f.Text != nil && (len(*f.Text) > 16000 || githubSecretPattern.MatchString(*f.Text)) {
			return nil, githubFailure("invalid_argument", "invalid project field text")
		}
		m, e := v.value()
		if e != nil {
			return nil, githubFailure("invalid_argument", e.Error())
		}
		types := map[string]string{"TEXT": "text", "NUMBER": "number", "DATE": "date", "SINGLE_SELECT": "singleSelectOptionId", "MULTI_SELECT": "multiSelectOptionIds", "ITERATION": "iterationId"}
		k, ok := types[d.DataType]
		if !ok {
			return nil, githubFailure("unsupported_field", "project field type cannot be edited by synchronization")
		}
		if !f.Clear {
			if _, ok = m[k]; !ok {
				return nil, githubFailure("invalid_argument", "value does not match project field type")
			}
		}
		out = append(out, syncResolvedField{ID: d.ID, Name: d.Name, Value: m, Clear: f.Clear})
	}
	return out, nil
}

type syncProjectItem struct {
	ID       string `json:"id"`
	Archived bool   `json:"isArchived"`
	Project  struct {
		ID string `json:"id"`
	} `json:"project"`
}

func (g githubProjectClient) syncMembership(ctx context.Context, i GitHubIssueIdentity, projectID string) (*syncProjectItem, error) {
	if e := g.config.authorizeRepository(i.Repository, false); e != nil {
		return nil, e
	}
	if !githubID(i.NodeID) || !githubID(projectID) {
		return nil, githubFailure("invalid_argument", "invalid issue/project identity")
	}
	const query = "query($id:ID!,$after:String){node(id:$id){... on Issue{id repository{nameWithOwner} projectItems(first:50,after:$after,includeArchived:true){" + githubPageInfo + " nodes{id isArchived project{id}}}}}}"
	var found *syncProjectItem
	cursor := ""
	seenCursor := map[string]bool{}
	seen := map[string]bool{}
	for p := 0; p < 10; p++ {
		var after any
		if cursor != "" {
			after = cursor
		}
		d, e := g.call(ctx, query, map[string]any{"id": i.NodeID, "after": after})
		if e != nil {
			return nil, e
		}
		var node struct {
			ID         string `json:"id"`
			Repository struct {
				Name string `json:"nameWithOwner"`
			} `json:"repository"`
			Items struct {
				Nodes    []syncProjectItem `json:"nodes"`
				PageInfo syncPageInfo      `json:"pageInfo"`
			} `json:"projectItems"`
		}
		if e = syncDecode(d["node"], &node); e != nil {
			return nil, e
		}
		if node.ID != i.NodeID || !strings.EqualFold(node.Repository.Name, i.Repository) || node.Items.Nodes == nil {
			return nil, githubFailure("invalid_response", "issue project membership identity mismatch")
		}
		for _, item := range node.Items.Nodes {
			if !githubID(item.ID) || !githubID(item.Project.ID) || seen[item.ID] {
				return nil, githubFailure("invalid_response", "invalid or repeated project membership")
			}
			seen[item.ID] = true
			if item.Project.ID == projectID {
				if found != nil {
					return nil, githubFailure("conflict", "duplicate project memberships")
				}
				copy := item
				found = &copy
			}
		}
		var next bool
		cursor, next, e = syncNext(node.Items.PageInfo, seenCursor)
		if e != nil {
			return nil, e
		}
		if !next {
			return found, nil
		}
	}
	return nil, githubFailure("scan_incomplete", "issue has too many project memberships")
}
func (g githubProjectClient) ensureSyncMembership(ctx context.Context, projectID string, i GitHubIssueIdentity, expected *syncProjectItem) (*syncProjectItem, bool, error) {
	if e := g.config.authorizeRepository(i.Repository, true); e != nil {
		return nil, false, e
	}
	item, e := g.syncMembership(ctx, i, projectID)
	if e != nil {
		return nil, false, e
	}
	if expected != nil && (item == nil || item.ID != expected.ID) {
		return nil, false, githubFailure("conflict", "project membership changed since preview")
	}
	if item != nil {
		if item.Archived {
			return nil, false, githubFailure("conflict", "project item is archived; restore explicitly")
		}
		return item, false, nil
	}
	_, mutationErr := g.mutate(ctx, "addProjectV2ItemById", "AddProjectV2ItemByIdInput", "item{id}", map[string]any{"projectId": projectID, "contentId": i.NodeID})
	// A GraphQL error can include a committed partial mutation. Never replay.
	item, e = g.syncMembership(ctx, i, projectID)
	if e == nil && item != nil && !item.Archived {
		return item, true, nil
	}
	if mutationErr != nil && githubErrorDetails(mutationErr, "").Outcome == "confirmed_failure" && e == nil {
		return nil, false, mutationErr
	}
	return nil, false, syncUncertain("project membership could not be verified; retry synchronization after reconciliation")
}

type syncFieldWire struct {
	Typename string `json:"__typename"`
	Field    struct {
		ID string `json:"id"`
	} `json:"field"`
	Text         *string       `json:"text"`
	Number       *float64      `json:"number"`
	Date         *string       `json:"date"`
	OptionID     *string       `json:"optionId"`
	MultiOptions *[]syncOption `json:"options"`
	IterationID  *string       `json:"iterationId"`
}

func (v syncFieldWire) value() map[string]any {
	m := map[string]any{}
	if v.Text != nil {
		m["text"] = *v.Text
	}
	if v.Number != nil {
		m["number"] = *v.Number
	}
	if v.Date != nil {
		m["date"] = *v.Date
	}
	if v.OptionID != nil {
		m["singleSelectOptionId"] = *v.OptionID
	}
	if v.MultiOptions != nil {
		ids := []string{}
		for _, o := range *v.MultiOptions {
			ids = append(ids, o.ID)
		}
		sort.Strings(ids)
		m["multiSelectOptionIds"] = ids
	}
	if v.IterationID != nil {
		m["iterationId"] = *v.IterationID
	}
	return m
}
func (g githubProjectClient) syncFieldValues(ctx context.Context, projectID string, i GitHubIssueIdentity, itemID string) (map[string]map[string]any, error) {
	if e := g.config.authorizeRepository(i.Repository, false); e != nil {
		return nil, e
	}
	if !githubID(itemID) || !githubID(projectID) || !githubID(i.NodeID) {
		return nil, githubFailure("invalid_argument", "invalid project item identity")
	}
	const query = "query($id:ID!,$after:String){node(id:$id){... on ProjectV2Item{id isArchived project{id} content{... on Issue{id repository{nameWithOwner}}} fieldValues(first:50,after:$after){" + githubPageInfo + " nodes{" + githubFieldValueSelection + "}}}}}"
	all := map[string]map[string]any{}
	cursor := ""
	seen := map[string]bool{}
	for p := 0; p < 10; p++ {
		var after any
		if cursor != "" {
			after = cursor
		}
		d, e := g.call(ctx, query, map[string]any{"id": itemID, "after": after})
		if e != nil {
			return nil, e
		}
		var n struct {
			ID       string `json:"id"`
			Archived bool   `json:"isArchived"`
			Project  struct {
				ID string `json:"id"`
			} `json:"project"`
			Content struct {
				ID         string `json:"id"`
				Repository struct {
					Name string `json:"nameWithOwner"`
				} `json:"repository"`
			} `json:"content"`
			Values struct {
				Nodes    []syncFieldWire `json:"nodes"`
				PageInfo syncPageInfo    `json:"pageInfo"`
			} `json:"fieldValues"`
		}
		if e = syncDecode(d["node"], &n); e != nil {
			return nil, e
		}
		if n.ID != itemID || n.Project.ID != projectID || n.Content.ID != i.NodeID || !strings.EqualFold(n.Content.Repository.Name, i.Repository) || n.Values.Nodes == nil {
			return nil, githubFailure("permission_denied", "project item is not the authorized issue in the target project")
		}
		if n.Archived {
			return nil, githubFailure("conflict", "project item is archived")
		}
		for _, v := range n.Values.Nodes {
			// Unsupported field types are not explicitly managed.
			if v.Field.ID == "" {
				continue
			}
			if v.Typename == "ProjectV2ItemFieldMultiSelectValue" && v.MultiOptions == nil {
				return nil, githubFailure("invalid_response", "missing multi-select option evidence")
			}
			if v.MultiOptions != nil {
				seenOptions := map[string]bool{}
				for _, o := range *v.MultiOptions {
					if !githubID(o.ID) || seenOptions[o.ID] {
						return nil, githubFailure("invalid_response", "invalid multi-select option identity")
					}
					seenOptions[o.ID] = true
				}
			}
			if !githubID(v.Field.ID) || len(v.value()) > 1 {
				return nil, githubFailure("invalid_response", "invalid field value")
			}
			if _, exists := all[v.Field.ID]; exists {
				return nil, githubFailure("conflict", "duplicate item field value")
			}
			all[v.Field.ID] = v.value()
		}
		var next bool
		cursor, next, e = syncNext(n.Values.PageInfo, seen)
		if e != nil {
			return nil, e
		}
		if !next {
			return all, nil
		}
	}
	return nil, githubFailure("scan_incomplete", "project item field values exceed synchronization limit")
}
func syncFieldMatches(values map[string]map[string]any, f syncResolvedField) bool {
	v, exists := values[f.ID]
	if f.Clear {
		return !exists
	}
	return exists && reflect.DeepEqual(v, f.Value)
}
func (g githubProjectClient) ensureSyncField(ctx context.Context, projectID string, i GitHubIssueIdentity, itemID string, f syncResolvedField, expected map[string]map[string]any) (bool, error) {
	if e := g.config.authorizeRepository(i.Repository, true); e != nil {
		return false, e
	}
	values, e := g.syncFieldValues(ctx, projectID, i, itemID)
	if e != nil {
		return false, e
	}
	if syncFieldMatches(values, f) {
		return false, nil
	}
	if expected != nil && !reflect.DeepEqual(values[f.ID], expected[f.ID]) {
		return false, githubFailure("conflict", "project field changed since preview; replan before updating")
	}
	input := map[string]any{"projectId": projectID, "itemId": itemID, "fieldId": f.ID}
	name, typ := "updateProjectV2ItemFieldValue", "UpdateProjectV2ItemFieldValueInput"
	if f.Clear {
		name, typ = "clearProjectV2ItemFieldValue", "ClearProjectV2ItemFieldValueInput"
	} else {
		input["value"] = f.Value
	}
	_, mutationErr := g.mutate(ctx, name, typ, "projectV2Item{id}", input)
	values, e = g.syncFieldValues(ctx, projectID, i, itemID)
	if e == nil && syncFieldMatches(values, f) {
		return true, nil
	}
	if mutationErr != nil && githubErrorDetails(mutationErr, "").Outcome == "confirmed_failure" && e == nil {
		return false, mutationErr
	}
	return false, syncUncertain("project field mutation could not be verified; inspect actual state before retrying")
}
