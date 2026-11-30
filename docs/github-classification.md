# Repository classification and planning definitions

Phase 4 adds the missing definition-level tools. The GitHub plugin still
owns ordinary issue and pull request operations, including assigning or
removing labels, assigning milestones, and changing issue state. Runner
does not expose another issue CRUD API.

## Capability audit

On 2026-11-30 the connected GitHub plugin inventory was rechecked. There
are no label-definition, milestone-definition, or organization issue-type
definition mutation tools. Read-only probes of its restricted fetch
rejected the label list/detail, milestone list/detail and organization
issue-type list endpoints. The new label and milestone management tools
therefore include list/get actions rather than adding separate tools.
The existing github_issue_types tool remains the organization type
inventory; github_issue_set_type remains the narrow type assignment
operation. No new issue assignment endpoint is exposed.

## Configuration and security

Add the desired tools to the existing enabled list in private machine.yaml:

```yaml
tools:
  enabled:
    - github_label_manage
    - github_milestone_manage
    - github_issue_type_manage
    - github_issue_types
github_projects:
  pat: "github_pat_REPLACE_WITH_REAL_TOKEN"
  organizations: [LeafAI]
  repositories: [LeafAI/apexes]
  allow_write: true
  allow_destructive: false
```

PAT authentication is mandatory; MCP authentication remains optional.
MACHINE_GITHUB_PAT overrides the configured PAT. Existing configurations
are compatible. Permissions and credentials reload per call, while tool
registration requires restart. Repository label/milestone operations
require an exact repository allowlist and its allowed organization.
Organization type management requires the organization allowlist and
organization-level authorization on GitHub; a repository allowlist is
not required for this organization-wide action. Use least-privilege
credentials and only enable the tools needed. No fallback to another
plugin's credentials or unrestricted transport is performed.

Fine-grained PATs need access to the selected repositories with Issues
permissions (read for listing, write for mutations; see GitHub's
endpoint-specific permission documentation). Organization issue type
mutations require Issue Types organization write permission and an
organization administrator. Classic PATs need appropriate repository
scope and admin:org for organization issue type writes. Read-only
configuration permits label/milestone list/get and existing type listing.
Writes require allow_write. Deleting any definition and disabling an
issue type require allow_destructive plus explicit confirm=true.
Closing a milestone is an ordinary reversible metadata transition, not
closing the issues in it. GitHub may impose additional permission checks.

## github_label_manage

List definitions (not labels assigned to an issue):

```json
{"repository":"LeafAI/apexes","action":"list","page":1,"per_page":30}
```

Get a unique name or GraphQL node ID:

```json
{"repository":"LeafAI/apexes","action":"get","label":"area/backend"}
```

Create a new label:

```json
{"repository":"LeafAI/apexes","action":"create","name":"area/backend","color":"0052cc","description":"Backend implementation"}
```

Color is six hexadecimal digits without a leading #. Names must be
nonblank; descriptions are optional, up to 100 bytes. Edit by existing
label name or ID:

```json
{"repository":"LeafAI/apexes","action":"edit","label":"LA_example","name":"area/platform","color":"5319e7"}
```

Omitted properties are preserved. An empty description clears the
description. Delete with:

```json
{"repository":"LeafAI/apexes","action":"delete","label":"LA_example","confirm":true}
```

Deletion may remove the label from every issue/PR in the repository;
it does not close or delete any issues. Runner resolves repository and
label IDs through GraphQL, verifies membership, and uses createLabel,
updateLabel and deleteLabel with variables, not paths constructed
from untrusted label names. Names containing slashes or punctuation
are not interpreted as API endpoints.

## github_milestone_manage

List all milestone definitions, including closed ones:

```json
{"repository":"LeafAI/apexes","action":"list","page":1,"per_page":30}
```

Get by repository milestone number (not a global ID):

```json
{"repository":"LeafAI/apexes","action":"get","number":3}
```

Alternatively use milestone with a unique title or node ID, but not
both references. Create:

```json
{"repository":"LeafAI/apexes","action":"create","title":"Release 2.0","description":"Release acceptance criteria","due_on":"2027-01-15T00:00:00Z"}
```

Milestones are created open. due_on is optional and accepts RFC3339
timestamps normalized to UTC. Edit with action edit and one reference
plus title, description and/or due_on. An omitted property is
preserved. Clearing the due date is not exposed because the published
REST request schema specifies a date-time string, not null.

```json
{"repository":"LeafAI/apexes","action":"edit","number":3,"description":"Updated release scope","due_on":"2027-01-31T00:00:00Z"}
```

Close, reopen, or delete:

```json
{"repository":"LeafAI/apexes","action":"close","number":3}
```

Use action reopen to reverse closure, or delete with confirm=true
and destructive permission. Closing/reopening affects only the
milestone definition, not its issue/PR states. Deleting a milestone
can remove its associations and is destructive. Assignment of an
existing milestone to an issue remains with the GitHub plugin.

## github_issue_type_manage

Read existing definitions with github_issue_types:

```json
{"organization":"LeafAI"}
```

The existing response additionally includes color and updated_at
when returned by GitHub. Create an organization type:

```json
{"organization":"LeafAI","action":"create","name":"Feature","description":"Customer-facing capability","color":"green","is_enabled":true}
```

name and is_enabled are required for creation. Colors are gray,
blue, green, yellow, orange, red, pink or purple; omit for default.
Edit an existing definition using its name or numeric ID as a string:

```json
{"organization":"LeafAI","action":"edit","type":"Feature","name":"Capability","color":"blue"}
```

The documented PUT requires both name and is_enabled. Runner merges
explicit edits with the observed definition and preserves omitted
description, color and enabled state. An empty color clears the
color via documented null. Disable/enable via action disable or
enable; disabling (including edit with is_enabled false) requires
destructive permission and confirmation. Delete requires the same:

```json
{"organization":"LeafAI","action":"disable","type":"Capability","confirm":true}
```

These operations have organization-wide effects. A disabled or deleted
type may affect its availability or associations across repositories.
They never close/delete issues. Assigning a type to an existing issue
uses the already implemented github_issue_set_type.

## Results, pagination and recovery

All three tools return typed resource definitions, confirmed, changed,
and reconciled. A successful update can return changed=false for an
already achieved state. Example:

```json
{
  "confirmed":true,"changed":true,"reconciled":false,
  "resource":{"id":"LA_example","name":"area/backend","color":"0052cc","description":"Backend implementation"}
}
```

The list actions return items (including an empty array), total_count,
and next_page if another page is available. page defaults to 1 and
per_page defaults to 30 (maximum 100). Runner collects a bounded
inventory using native GraphQL cursors (labels: 20 pages of 50)
or REST Link pagination (milestones: 20 pages of 100), then returns
the requested slice. An oversized, duplicate or incomplete inventory
fails closed; no unsafe mutation based on a truncated list. Page
requests are independent snapshots, not a frozen inventory.

Name references are case-insensitive and must resolve uniquely;
stable IDs are preferred for mutation/retry. Duplicate destination
names are rejected, even if GitHub itself would allow them.
Runner rechecks definitions before mutation and reads back actual
state afterward. A successful read-back after a lost mutation response
returns reconciled=true; this confirms desired state, not exclusive
authorship of the change. Independent external writers may still
change state between API requests; no transaction or global CAS is
claimed. An ambiguous deletion must be inspected using list/get
before retrying, especially if a name has been reused.

Creates use the existing private fsynced journal, with keys scoped by
resource kind, repository or organization, and normalized destination
name. Changing color/description does not bypass a pending creation.
If an uncertain create can be reconciled to a unique matching
definition, the resource is returned; otherwise the journal remains
pending and replay is blocked. Confirmed duplicates are rejected.
To recreate a deliberately deleted/renamed definition with the same
name, an administrator may need to reconcile the exact journal record
after verifying actual GitHub state. See [project administration
recovery](github-project-admin.md). No distributed idempotency across
unrelated Runner homes is guaranteed.

Errors use the existing structured error_details envelope, including
permission_denied, invalid_argument, conflict, rate_limited and
uncertain_mutation. GitHub tokens are excluded from tool arguments and
output previews. The shared client redacts credentials from responses,
uses fixed API origins, and does not blindly retry writes. API
permission, availability and validation errors are surfaced directly.

All automated tests use mock HTTP servers. No production project,
repository definitions or organizational issue types are changed.

## Documented API support

- [GraphQL Issues reference (label mutations)](https://docs.github.com/en/graphql/reference/issues)
- [REST milestone endpoints](https://docs.github.com/en/rest/issues/milestones)
- [REST organization issue types](https://docs.github.com/en/rest/orgs/issue-types)
- [Published REST OpenAPI schema](https://github.com/github/rest-api-description)
- [Published GraphQL schema](https://docs.github.com/public/fpt/schema.docs.graphql)

Unsupported operations are omitted; older GitHub Enterprise Server
versions may not provide all current GitHub.com features. No arbitrary
API requests, CLI commands or undocumented endpoints are exposed.
