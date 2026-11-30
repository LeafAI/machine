# Native GitHub WBS and dependencies

Runner complements the GitHub plugin. Use the plugin for issue CRUD, comments,
labels/assignees, PRs, reviews and CI. Use Runner for Projects v2 and the
structured hierarchy/dependency operations described here. See the
[capability matrix and roadmap](github-lifecycle-plan.md).

## Enable and authorize

Extend your existing private mode-0600 machine.yaml; keep your current API
key (if enabled) and other enabled tools. No change to optional MCP
authentication. The server-side PAT remains mandatory.

```yaml
auth_required: false # trusted local environment only; default is true
tools:
  enabled:
    - github_project_list
    - github_project_get
    - github_issue_subissues
    - github_issue_manage_subissue
    - github_issue_dependencies
    - github_issue_manage_dependency
    - github_issue_types
    - github_issue_set_type
github_projects:
  pat: "github_pat_REPLACE_WITH_REAL_TOKEN"
  organizations: [LeafAI]
  repositories: [LeafAI/apexes, LeafAI/another-repo]
  allow_write: true
  allow_destructive: false
```

MACHINE_GITHUB_PAT overrides the YAML PAT. Restart for tool registration;
permissions and credentials are reloaded per call. Exact owner/repo entries
are case-insensitive and must belong to an allowed organization. New
repository WBS tools fail closed with no configured repository allowlist.
Organization type listing only needs the organization allowlist. Set
allow_write false for read-only mode; relationship removals additionally
require allow_destructive true. This is an explicit opt-in to unlink edges,
not authorization to delete repository issues. Old project-only
configurations without repositories remain valid. When repositories is configured,
legacy project item reads and mutations also enforce repository scope; mixed-scope
pages are refused. The repository policy is not a sandbox for unrelated shell
or filesystem tools. Use a least-
privilege PAT and enable only the operations required.

For fine-grained PATs, select the repositories and grant Issues read/write
as appropriate. Organization Issue Types read is needed to list/resolve
types; Projects permissions are unchanged. Classic tokens need appropriate
repository scope and read:org for issue type listing. GitHub organization
approval and SSO may be required. See the official
[issue type](https://docs.github.com/en/rest/orgs/issue-types),
[sub-issue](https://docs.github.com/en/rest/issues/sub-issues) and
[dependency](https://docs.github.com/en/rest/issues/issue-dependencies) API
documentation. Permission-denied or unsupported endpoints are not bypassed.

## Tool examples

Every native tool returns the existing envelope with tool_call_id, result
and optional error. New WBS errors also include error_details.

### github_issue_subissues

```json
{"repository":"LeafAI/apexes","number":255,"max_depth":4,"max_nodes":100}
```

Returns a bounded recursive WBS, including parent context, root and flat
nodes containing issue identity, parent_id, depth, leaf. Example result
(fragment; IDs and titles are illustrative):

```json
{
  "root":{"id":100,"node_id":"I_example","repository":"LeafAI/apexes","number":255,"title":"Feature","state":"open"},
  "nodes":[
    {"issue":{"id":100,"node_id":"I_example","repository":"LeafAI/apexes","number":255,"title":"Feature","state":"open"},"depth":0,"leaf":false},
    {"issue":{"id":101,"node_id":"I_child","repository":"LeafAI/apexes","number":256,"title":"Implementation","state":"closed","state_reason":"completed"},"parent_id":100,"depth":1,"leaf":true}
  ],
  "complete":true,
  "leaf_tasks":1,
  "completed_leaf_tasks":1
}
```

Leaf progress counts only issues with no children, and completion requires
closed with state_reason completed. A closed parent or a merged PR does not
automatically complete descendants. A truncated result (complete false)
reports known leaves only; do not use it as a full progress percentage.
Default depth 4, node count 100; maximum depth 8 and 500 nodes. Internal
relationship pagination is bounded at 1,000 entries per node; hitting that
limit or an inaccessible related repository returns an explicit error.
Raw single-level child/parent reads are already available through the GitHub
plugin fetch; no separate parent tool is registered.

### github_issue_manage_subissue

Add a native sub-issue:

```json
{"repository":"LeafAI/apexes","number":255,"child":{"repository":"LeafAI/apexes","number":256},"action":"add"}
```

Reorder before a sibling:

```json
{"repository":"LeafAI/apexes","number":255,"child":{"repository":"LeafAI/apexes","number":256},"action":"move","before":{"repository":"LeafAI/apexes","number":257}}
```

Use exactly one before or after for move. Remove with action remove (requires
allow_destructive). Cross-repository sub-issues must share the same owner;
all involved repositories must be authorized. An existing different parent
is not replaced. A self-link, parent cycle, inaccessible ancestry or incomplete
scan is rejected before mutation.

### github_issue_dependencies

```json
{"repository":"LeafAI/apexes","number":256,"page":1,"per_page":20}
```

Returns both blocked_by and blocking pages, each containing items, page,
per_page, has_next and optional next_page. Also returns unresolved_on_page
and dependency_state. A known unresolved prerequisite is blocked. If no
unresolved prerequisites appear, state is clear only on the first page
without another blocker page; otherwise unknown. A closed but not_planned,
duplicate or missing-reason prerequisite is not considered completed.
Clear describes only visible dependency evidence, not overall task readiness
or proof of all external prerequisites. The same page applies to both
directions; per_page max 100. Use the GitHub plugin fetch for raw single-
direction reads.

### github_issue_manage_dependency

Make issue 257 blocked by issue 256:

```json
{"repository":"LeafAI/apexes","number":257,"target":{"repository":"LeafAI/apexes","number":256},"direction":"blocked_by","action":"add"}
```

Alternatively, source 256 with direction blocking and target 257 specifies
the same edge. Remove with action remove (requires allow_destructive).
Both issue references must be authorized. Runner resolves numeric issue IDs
internally rather than treating issue numbers as global IDs, scans transitive
prerequisites before add and rejects cycles or incomplete traversal (500
nodes). GitHub enforces its own relationship restrictions and final validity.

Both mutation tools return source/target issue identities, action, changed,
confirmed and reconciled. Example abbreviated result:

```json
{"action":"add","confirmed":true,"changed":true,"reconciled":false}
```

Repeated requests already in the requested state return changed false;
successful mutations are verified by reading the actual relationship.
If a mutation returns an uncertain network/5xx outcome, Runner inspects the
relationship instead of blindly replaying it. If the desired state cannot
be confirmed, the error outcome is uncertain; inspect state before retrying.

### github_issue_types / github_issue_set_type

```json
{"organization":"LeafAI"}
```

Type listing returns types with id, node_id (when available), name,
description and is_enabled when provided. GitHub's organization endpoint
returns the complete inventory, without pagination.

```json
{"repository":"LeafAI/apexes","number":255,"type_name":"Feature"}
```

Clear with clear true instead of type_name. Names are resolved uniquely
(case-insensitive); known disabled and ambiguous types are rejected.
Runner reads back the resulting type ID to detect silently ignored writes.
This is a narrow issue classification operation unavailable in the plugin's
update_issue schema, not a second issue update API.

## Errors, safety and recovery

```json
{
  "error":"GitHub repository not allowed",
  "error_details":{
    "code":"permission_denied",
    "message":"GitHub repository not allowed",
    "retryable":false,
    "operation":"github_issue_manage_dependency",
    "outcome":"confirmed_failure"
  }
}
```

API errors can include http_status and a sanitized request_id. Rate limits
are surfaced without hammering GitHub; transient reads may retry once,
mutations never automatically replay. Requests use a 30-second per-request
timeout and the existing overall MCP tool timeout. Response bodies are
bounded to 4 MiB. Tokens are not passed as tool arguments, and WBS tool
outputs are excluded from audit log previews. In-process relationship
mutations are serialized; GitHub is authoritative and other processes may
modify state concurrently. No transaction or proof of global graph
completeness is claimed. An inaccessible edge or generic 404 is not
interpreted as absence; only GitHub's explicit no-parent response is.
Unsupported endpoints fail with a structured API status instead of
undocumented workarounds.

Removing a relationship does not delete or close an issue. Removing a
project item unlinks project membership; archiving hides it while retaining
membership/history. Closing an issue changes repository work state; deleting
it is destructive and not provided here. Closing a project changes project
state; deletion is not provided. Standard issue state changes remain the
GitHub plugin's responsibility.

No automated test mutates real GitHub repositories or projects. Mock HTTP
servers exercise hierarchy, dependency direction/cycles, idempotent
relationships, authorization, pagination, type assignment and ambiguous
mutation recovery. Live integration requires an explicitly opted-in dedicated
test repository/project.
