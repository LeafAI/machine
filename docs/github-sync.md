# Project synchronization and mutation batches

Runner complements the GitHub plugin: normal issue CRUD, PRs, reviews, and CI
remain the plugin's responsibility. The following three tools are native
compound project operations, not standalone issue-management wrappers.

## Configuration

Extend the existing private mode-0600 machine.yaml. Keep the existing
MCP API key and other enabled tools if needed; MCP authentication remains
optional, and the server-side PAT is mandatory.

```yaml
tools:
  enabled:
    - github_project_sync
    - github_project_create_tasks
    - github_project_batch_update
github_projects:
  pat: "github_pat_REPLACE_WITH_REAL_TOKEN"
  organizations: [LeafAI]
  repositories: [LeafAI/apexes]
  allow_write: true
  allow_destructive: false
```

MACHINE_GITHUB_PAT overrides the YAML PAT. Fine-grained tokens need
organization Projects and repository Issues read/write permissions;
read-only permissions suffice for previews. The new tools always require
an exact repository allowlist. The sync target repository must belong to
the project organization. The existing project tools additionally check
repository identity when repositories is configured: mixed-scope item
pages or inaccessible content fail closed, and remove requires explicit
allow_destructive. Drafts have no repository and retain the organization
scope. Existing project-only configurations without repositories retain
their previous behavior; do not assume a broad PAT is a credential sandbox.

## Synchronize an inventory

Call github_project_sync with the organization, project_number, repository,
mode (upsert by default), dry_run and nested items:

```json
{
  "owner": "LeafAI",
  "project_number": 1,
  "repository": "LeafAI/apexes",
  "mode": "upsert",
  "dry_run": true,
  "items": [
    {
      "external_id": "F04.05",
      "title": "Persistent state/warm-up",
      "body": "Remaining scope and acceptance criteria",
      "status": "In progress",
      "priority": "P0",
      "children": [
        {
          "external_id": "F04.05.01",
          "title": "Qualify EMS migration cancellation"
        },
        {
          "external_id": "F04.05.02",
          "title": "Independent recovery review",
          "blocked_by": ["F04.05.01"]
        }
      ]
    }
  ]
}
```

organization is the canonical organization argument; owner is an alias.
Nested children imply their parent_external_id. Flat tasks can specify
parent_external_id explicitly. Dependencies use blocked_by external IDs.
References may point to other tasks in the same request or uniquely
identified existing issues in the same repository. All tasks require a
stable external_id and title. IDs are case-sensitive and restricted to
1–128 ASCII letters/digits and the characters . _ : / - (first character
alphanumeric). The engine rejects duplicate IDs, intended parent and
dependency cycles, ambiguous field/option matches, archived memberships,
conflicting existing parents and inaccessible related repositories.

The issue body holds a reserved HTML comment, for example:

```text
<!-- machine-external-id:RjA0LjA1 -->
```

This is the base64url encoding of F04.05. Preserve the marker if editing
the issue body with the GitHub plugin. It is scoped to the repository,
not the mutable issue title or project number. Runner scans the
authoritative repository issue listing (open and closed, excluding PRs)
rather than relying on the eventually indexed search API. More than one
matching marker is a conflict, never an arbitrary selection. A malformed
reserved marker or multiple markers on an issue causes the scan to fail
closed. To adopt an existing issue, intentionally add the exact unique
marker using the GitHub plugin and preview the inventory first. Never
assign one external ID to multiple issues.

Only explicit title, body and labels are managed in upsert mode. Omitted
body/labels are preserved. Supplied labels replace the issue's label set;
an empty array clears it. Comments, issue state, assignees and milestones
are untouched. Existing parent/dependency relationships are never removed
or replaced implicitly. Unmatched issues/items are not closed, archived
or deleted. An archived target item requires explicit restoration.

Use status/priority shorthand for fields named Status and Priority, or
supply arbitrary supported fields by exact name or ID:

```json
{
  "external_id": "F04.05",
  "title": "Persistent state/warm-up",
  "fields": [
    {"field": "Status", "option": "Ready"},
    {"field": "Priority", "option": "P0"},
    {"field": "Estimate", "number": 3},
    {"field": "Target date", "date": "2026-12-15"},
    {"field": "Iteration", "iteration": "Sprint 12"},
    {"field": "Notes", "text": "Review required"}
  ]
}
```

Supported values: option, text, number, date (YYYY-MM-DD), iteration,
or clear:true. Exactly one value or clear is required. Field, option and
iteration names resolve case-insensitively against project definitions.
An ID may also be provided. Ambiguity and unsupported field types are
rejected. Never combine a shorthand and fields entry targeting the same
field. Built-in issue-owned fields (assignees, labels, etc.) are not
project field mutations.

Dry-run performs reads and reports per-task planned actions without
creating a journal or changing GitHub. Example result fragment:

```json
{
  "dry_run": true,
  "would_create": 2,
  "would_update": 1,
  "unchanged": 0,
  "conflicts": 0,
  "failed": 0,
  "items": [
    {
      "external_id": "F04.05",
      "issue_number": 255,
      "action": "would_update",
      "status": "success",
      "steps": [
        {"operation": "field:Status", "status": "would_update"}
      ]
    }
  ]
}
```

Repeat with dry_run false to apply. Each issue is created/reconciled before
parent/dependency edges and field updates are applied. Existing GitHub
graph constraints are checked again immediately before relationship writes.
Issue and field updates compare the observed state with the preflight
snapshot when possible. No transaction or atomic remote compare-and-swap
is claimed: GitHub does not expose one across these operations.

The output includes created/updated/unchanged counts and per-item identity,
project item ID, action, status and steps. Counts of created/updated
include confirmed changes even if a later step failed; failed/conflicts
are separate counters, not mutually exclusive with mutation counts.
If a project attachment or field update fails after issue creation,
the issue identity is retained, not deleted or recreated. Repeat the
same inventory or retry a failed subset using the same external IDs.
Relationships referencing an omitted task resolve it from the repository.
An unresolved relationship defers the task's field updates. A partial
result has the existing error string and structured error_details.
No mutation is automatically replayed.

### Compound task creation

github_project_create_tasks uses the same request, plan, authorization,
and recovery engine with create_missing mode. It creates missing issues
and ensures project membership, relationships and custom fields, but does
not replace existing issue titles, bodies or labels. It is not a second
standalone issue creation API.

### Durable creation reconciliation

Each Runner home stores a private, append-only repository journal in
~/.config/machine-github-sync/. A repository-specific file lock serializes
sync/creation across processes sharing that home. A pending record is
fsynced before the POST; confirmed issue number is persisted after the
API response or marker reconciliation. If the response is uncertain,
Runner scans for the exact marker instead of replaying POST. A subsequent
call reconciles a matching issue; an absent marker with a pending record
is an explicit conflict and no duplicate is created. A confirmed number
with a missing/changed marker also fails closed.

Recovery: inspect GitHub's actual issue inventory and preserve/restore the
correct marker. If an operator can establish that no issue was created,
they may repair the relevant journal record to clear only after stopping
all synchronizers and backing up the journal. Do not delete the whole
journal or clear a pending record merely because a request timed out.
Journal files contain external IDs and states/numbers, not tokens.
A corrupt or full journal fails closed. The lock is local to the shared
Runner home/filesystem, not a distributed lock: independent hosts or
outside writers must coordinate stable-ID creation. A bounded scan cannot
prove absence of resources hidden by permissions. Use a PAT with full
visibility of the intended repository's issues.

## Explicit project mutation batch

github_project_batch_update handles up to 50 typed operations. The
existing generic batch tool remains read-only. Each operation has a
unique id, optional depends_on, issue reference and action. Actions:
attach, field, archive, restore, remove. A field action takes one field
definition as above. This batch does not execute arbitrary tools, GraphQL
documents, shell commands, or standard issue mutations.

```json
{
  "organization": "LeafAI",
  "project_number": 1,
  "dry_run": true,
  "operations": [
    {
      "id": "attach-255",
      "issue": {"repository": "LeafAI/apexes", "number": 255},
      "action": "attach"
    },
    {
      "id": "set-status",
      "depends_on": ["attach-255"],
      "issue": {"repository": "LeafAI/apexes", "number": 255},
      "action": "field",
      "field": {"field": "Status", "option": "Ready"}
    }
  ]
}
```

The dependency graph is validated before writes. Operations execute in
stable topological order, serially (concurrency one); every target is
individually authorized. Failure or uncertainty skips dependent operations
but independent operations continue. Results are returned in input order
with id, status, action, issue identity, project item ID when known,
changed/would_change, and structured error. For example:

```json
{
  "dry_run": false,
  "succeeded": 1,
  "failed": 1,
  "skipped": 0,
  "changed": 1,
  "results": [
    {"id":"attach-255","status":"success","action":"attach","changed":true},
    {"id":"set-status","status":"failed","action":"field","changed":false,
     "error":{"code":"uncertain_mutation","message":"project field mutation could not be verified; inspect actual state before retrying","retryable":false,"outcome":"uncertain"}}
  ]
}
```

Attach/field/archive/restore/remove reconcile actual membership or field
state before and after a mutation. Remove requires allow_destructive and
only removes project membership, never the repository issue. Dry-run
simulates ordered operations; defaults assigned by GitHub to a newly
attached or restored item cannot be known exactly until execution.
There is no persistent batch execution ledger. Retry failed/skipped
operations after checking state, retaining dependencies that still need
execution and omitting already satisfied operation IDs. Do not replay a
sequence of opposing mutations (e.g. archive then restore) blindly.

## Bounds and known limitations

- Maximum 25 tasks, eight nested levels, 50 intended edges and ten
  explicitly listed fields per task (plus status/priority shorthand).
- Repository issue scan: 100 pages of 50 entries (including PRs).
  Incomplete pagination, duplicate page identities or unreadable records
  fail closed. Project field, membership and value connections are limited
  to 10 pages of 50 each. Lower the scope or split the inventory when
  necessary; the authoritative repository scan limit still applies.
- Sync uses bounded serial execution with the existing overall MCP timeout.
  REST requests may retry transient reads once; writes never blindly retry.
  GraphQL partial/transport failures are reconciled by read-back.
- Issue property updates have optimistic preflight/read-back checks, not a
  server-side transactional lock. Dry-run is a preview, not a reservation.
- Project-level progress, eligible-task selection and validated workflow
  transitions remain the next Phase 2 increment; these tools do not yet
  enforce configurable lifecycle transitions or PR evidence.
- No automated test modifies a real repository/project. Live writes require
  a dedicated, explicitly opted-in test repository/project.

### Multi-select fields (Phase 3)

Specify {"field":"Tags","options":["Backend","Critical"]} in a task or batch
field action. Names or IDs must resolve uniquely; selections are compared as
a set and clear=true removes the value. See [project administration](github-project-admin.md).
