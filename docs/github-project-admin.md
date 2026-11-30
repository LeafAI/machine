# Projects V2 administration

Runner owns project administration and compound project workflows; the
GitHub plugin owns standard repository, issue, PR, review and CI operations.
This increment adds eleven opt-in tools using documented GitHub GraphQL
operations. No GitHub CLI, browser automation or arbitrary GraphQL is exposed.

## Authentication and authorization

Enable only the tools needed in the existing private machine.yaml:

```yaml
tools:
  enabled:
    - github_project_create
    - github_project_copy
    - github_project_create_field
    - github_project_edit_field
    - github_project_delete_field
    - github_project_convert_draft
    - github_project_views
    - github_project_manage_view
    - github_project_status_update
    - github_project_manage_repository
    - github_project_manage_iteration
github_projects:
  pat: "github_pat_REPLACE_WITH_REAL_TOKEN"
  organizations: [LeafAI]
  repositories: [LeafAI/apexes]
  allow_write: true
  allow_destructive: false
```

The PAT is mandatory, can also come from MACHINE_GITHUB_PAT, and is not
a tool argument. MCP authentication remains independent and optional.
Configuration is reloaded per call; restart to change registered tools.
Use organization Projects read/write permissions as appropriate and
repository Issues write for draft conversion, plus the selected repository
access required by GitHub. GitHub remains authoritative for permission
checks. Runner never switches to another credential after a denial.

Project-level configuration uses the explicit organization allowlist.
Operations addressing repositories (including optional initial links and
draft conversion) additionally require an exact repository allowlist and
the same owner as the project. Both source and target organizations must
be authorized for copying; copying draft contents across organizations
is disabled. Repository list fails closed if a linked repository is
outside the allowlist. Project-wide field/view changes may affect the
organization's entire project; allow_write grants those project-scoped
operations. It does not grant permission to mutate repository issues.
Field/view deletion, repository unlink, and replacement of option or
iteration lists that removes existing IDs require both allow_destructive
and explicit confirm=true. Built-in non-custom fields and organization
issue fields cannot be edited or deleted with these tools.

## Project creation and copy

github_project_create:

```json
{"organization":"LeafAI","title":"Release roadmap","repository":"LeafAI/apexes"}
```

The optional repository is resolved by its exact authorized full name.
Creation confirms the returned project owner, title, number and ID.
If initial linking cannot be confirmed, the result still includes the
created project and reports partial_success; use manage_repository to
reconcile the link rather than create another project.

github_project_copy:

```json
{"organization":"LeafAI","project_number":1,"title":"Release roadmap template","include_draft_issues":false}
```

target_organization defaults to the source organization. Configuration
copy uses GitHub's native copyProjectV2 mutation, not a second issue CRUD
API. GitHub copies supported configuration, including fields/views and
workflows (excluding auto-add workflows); existing issue/PR memberships
and repository/team links are not copied. Drafts are excluded by default.
The project title must be unique (case-insensitive) within the accessible
target organization projects; ambiguous/duplicate destinations are rejected.
Example result, abbreviated:

```json
{"changed":true,"confirmed":true,"project":{"id":"PVT_example","number":2,"title":"Release roadmap","url":"https://github.com/orgs/LeafAI/projects/2"}}
```

## Field definitions

Existing github_project_fields now includes option IDs, colors,
descriptions, multi-select options, iteration duration and both active
and completed iterations, and issue-field/updated-at metadata. Use that
tool to inspect the full current definition before editing.

github_project_create_field supports TEXT, NUMBER, DATE, SINGLE_SELECT,
MULTI_SELECT and ITERATION. Example:

```json
{
  "organization":"LeafAI","project_number":1,"name":"Risk",
  "data_type":"SINGLE_SELECT",
  "options":[
    {"name":"Low","color":"GREEN","description":"Low risk"},
    {"name":"High","color":"RED","description":"Requires mitigation"}
  ]
}
```

Options must have unique names, explicit colors (BLUE, GRAY, GREEN,
ORANGE, PINK, PURPLE, RED or YELLOW) and descriptions (empty is allowed).
New fields/options have no caller-supplied IDs. A select field must have
1–100 options; unsupported types/parameters are rejected.

github_project_edit_field:

```json
{
  "organization":"LeafAI","project_number":1,"field":"Risk",
  "name":"Severity",
  "options":[
    {"id":"OPTION_LOW","name":"Low","color":"GREEN","description":"Low risk"},
    {"id":"OPTION_HIGH","name":"Critical","color":"RED","description":"Requires mitigation"},
    {"name":"Medium","color":"YELLOW","description":"Review"}
  ]
}
```

field resolves by name or stable ID, rejecting ambiguous matches. name
and options are optional; supply at least one. options is a full ordered
replacement, not a patch. Existing IDs are retained explicitly or
matched by unique case-insensitive name; provide the old ID when
renaming an option. Unknown IDs and duplicate names/IDs are rejected.
Dropping existing IDs requires destructive authorization and confirmation;
this can clear existing item values. The field type is not changed.
Runner re-reads the definition before replacement and verifies after
mutation. A lost response is reconciled by read-back instead of replay.

github_project_delete_field:

```json
{"organization":"LeafAI","project_number":1,"field":"Severity","confirm":true}
```

This deletes the field definition and can remove its item values.
No issue or project is deleted. Confirm the impact and use allow_destructive
only when needed. Built-in and organization issue fields are rejected.

### Multi-select item values

Existing github_project_update_field additionally accepts
multi_select_option_ids (a nonempty unique list of IDs belonging to that
project field). For sync/create_tasks/batch field actions, use:

```json
{"field":"Tags","options":["Backend","Critical"]}
```

The same unique resolution works with stable option IDs. Multi-select
assignment is a set; order is canonicalized, making repeated sync
idempotent. Use clear=true rather than an empty array to clear all
options. All other field value schemas and tool names remain compatible.

## Iterations

Create an ITERATION field via github_project_create_field:

```json
{
  "organization":"LeafAI","project_number":1,"name":"Sprint",
  "data_type":"ITERATION",
  "iteration":{
    "start_date":"2026-12-01","duration":14,
    "iterations":[
      {"title":"Sprint 1","start_date":"2026-12-01","duration":14},
      {"title":"Sprint 2","start_date":"2026-12-15","duration":14}
    ]
  }
}
```

github_project_manage_iteration replaces the configuration of an existing
ITERATION field; its configuration has the same shape:

```json
{
  "organization":"LeafAI","project_number":1,"field":"Sprint",
  "configuration":{
    "start_date":"2026-12-01","duration":14,
    "iterations":[
      {"id":"ITERATION_1","title":"Release Sprint","start_date":"2026-12-01","duration":14},
      {"id":"ITERATION_2","title":"Sprint 2","start_date":"2026-12-15","duration":14},
      {"title":"Sprint 3","start_date":"2026-12-29","duration":14}
    ]
  }
}
```

Include active and completed iterations to retain them. IDs are preserved
by explicit ID or unique title/start-date match. The list must contain
1–100 non-overlapping iterations, unique titles and valid ISO dates.
start_date is the earliest iteration start; duration is 1–365 days.
Omitting an existing iteration is destructive. Runner checks the full
definition and reads back the resulting configuration. GitHub can reject
changes under its own scheduling or permission rules.

## Draft conversion

github_project_convert_draft:

```json
{"organization":"LeafAI","project_number":1,"item_id":"PVTI_draft","repository":"LeafAI/apexes"}
```

Resolves the repository ID, verifies the active item belongs to the
specified project, and converts a native draft to a repository-backed
issue using GitHub's documented mutation. Returns the updated item and
issue identity. If the item is already an issue in the selected repo,
returns confirmed=true and changed=false. A different repo, archived
item or inaccessible membership fails closed. Standalone issue
creation remains with the GitHub plugin.

## Views

github_project_views:

```json
{"organization":"LeafAI","project_number":1,"limit":20}
```

Returns views, total_count and page_info (hasNextPage/endCursor).
Each view includes name, number, ID, layout, filter and visible-field
configuration with nested page info. Use cursor for the next page.

github_project_manage_view:

```json
{
  "organization":"LeafAI","project_number":1,"action":"create",
  "name":"Delivery board","layout":"BOARD_LAYOUT",
  "visible_fields":["Title","Status","Priority"]
}
```

Layouts: BOARD_LAYOUT, TABLE_LAYOUT, ROADMAP_LAYOUT. visible_fields
contains ordered names or IDs of fields in this project. To change
an existing view, pass action edit and view (name or ID) and desired
name, layout, filter and/or visible_fields. Filter is available on
the documented update mutation, not creation:

```json
{"organization":"LeafAI","project_number":1,"action":"edit","view":"Delivery board","filter":"status:Ready"}
```

Delete with action delete, view and confirm=true (destructive permission
required). Creating/editing does not change repository issues. There
is no documented mutation input for arbitrary grouping, sort order,
slice configuration or saved UI-only settings, so those operations
are not exposed. Runner will not use undocumented endpoints.

## Repository links

github_project_manage_repository accepts list, link or unlink.

```json
{"organization":"LeafAI","project_number":1,"action":"link","repository":"LeafAI/apexes"}
```

For list, omit repository; result contains authorized links. For unlink,
provide repository and confirm=true. A complete link collection is
inspected before and after mutation; already-achieved state is a
confirmed no-op. Unlinking a repository from a project is different
from removing a project item, and does not close or delete issues.

## Status reports

github_project_status_update publishes a project-level report, not an
issue comment or a PR update:

```json
{
  "organization":"LeafAI","project_number":1,
  "action":"publish","status":"ON_TRACK",
  "body":"Iteration 1 delivered; integration testing underway.",
  "start_date":"2026-12-01","target_date":"2026-12-31",
  "operation_id":"release-2026-12-week-1"
}
```

Status: ON_TRACK, AT_RISK, OFF_TRACK, COMPLETE, INACTIVE. Body and
start/target dates are optional; date order must be valid. action
defaults to publish. For history use action list with limit/cursor
and no publication arguments. Returns status_updates, total_count and
page_info. A status report of COMPLETE does not complete tasks or
close the project. Publication is append-only; editing/deleting old
reports is not part of this tool.

## Reliability, recovery and limitations

All tools use the existing PAT client, fixed GraphQL origin, bounded
HTTP responses/timeouts and structured error_details. Name references
are resolved to unique stable IDs within the selected project. Mutations
that have a desired state check/reconcile that state after an ambiguous
response when possible. GitHub's successful creation payload must
confirm the resource identity and requested definition; failures to
confirm are not presented as success.

Non-idempotent creation uses the existing private fsynced synchronization
journal in ~/.config/machine-github-sync, with a distinct
project-admin:<lowercase organization> namespace. Named project create
and copy share the organization/title key; field and view creates key
by project/name, and conversion keys by item. Changing other inputs
cannot bypass a pending creation key. Status publications key by
project and operation_id, or by a hash of the complete request if no ID
is supplied. The journal stores only hashed keys and pending/confirmed
states, not credentials or report bodies. A confirmed duplicate is
rejected; an uncertain creation is blocked from replay until inspected.
To deliberately publish identical reports, use distinct stable
operation IDs. Do not change an ID to retry an uncertain publication.

For an uncertain creation, inspect the actual project/field/view/item or
status history with existing tools. If it exists, use it rather than
retry. If a qualified administrator verifies no mutation occurred,
reconcile the exact journal record before retry. Named resources
intentionally deleted or renamed may require manual journal
reconciliation before recreating the same original name. Keep the
journal private and backed up; do not delete the whole journal to
force a retry. Separate servers with unrelated journal directories and
other API clients are not globally serialized.

Complete internal configuration scans are bounded to 1,000 entries
(20 pages of 50). Truncated/duplicate/inconsistent pages fail closed.
View visible-field verification is limited to 100 entries. Updates
perform optimistic re-reads where supported, not a distributed
compare-and-swap; other clients may modify state concurrently. No
transactional atomicity is claimed. No production repositories/projects
are mutated in automated tests. Live writes require explicit opt-in and
a dedicated test project.

Existing project update supports closing a project; no project deletion
tool is added. Repository issue/PR CRUD, labels assigned to issues,
review and CI remain with the GitHub plugin. Project administrators
must coordinate schema changes (especially deleting fields/options or
renaming mapped statuses) with the configured Runner workflow policy.

API verification: see [GitHub Projects GraphQL reference](https://docs.github.com/en/graphql/reference/projects),
[copying a project](https://docs.github.com/en/issues/planning-and-tracking-with-projects/creating-projects/copying-an-existing-project),
and the [published GraphQL schema](https://docs.github.com/public/fpt/schema.docs.graphql).
The current schema includes create/update/delete view, select option IDs,
multi-select values, and identity-preserving iteration inputs. Older
GitHub Enterprise Server deployments may not offer these features;
unsupported API errors are surfaced without fallback.
