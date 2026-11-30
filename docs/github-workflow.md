# Configurable project workflow and task selection

Runner complements the GitHub plugin: standard issue CRUD, PR lifecycle,
reviews and CI remain with the plugin. These three tools inspect native
project and issue relationships, select eligible work, and validate a project
status transition. They never merge a PR or close an issue.

## Configuration

Add the desired tools to the existing enabled list in private machine.yaml,
and configure one policy per project. Existing configurations without
workflows continue working for the other project/WBS/sync tools. New tools
require an exact repository allowlist and a matching workflow policy.

```yaml
tools:
  enabled:
    - github_project_summary
    - github_project_next_tasks
    - github_project_transition
github_projects:
  pat: "github_pat_REPLACE_WITH_REAL_TOKEN"
  organizations: [LeafAI]
  repositories: [LeafAI/apexes]
  allow_write: true
  allow_destructive: false
  workflows:
    - organization: LeafAI
      project_number: 1
      status_field: Status
      statuses:
        - {option: Backlog, category: backlog}
        - {option: Ready, category: ready}
        - {option: In progress, category: in_progress}
        - {option: Blocked, category: blocked}
        - {option: In review, category: in_review}
        - {option: Done, category: done}
      priority_field: Priority
      priority_order: [P0, P1, P2, P3]
      iteration_field: Sprint
      external_blocker_field: External blocker
      acceptance_field: Acceptance evidence
      notes_field: Completion notes
      transitions:
        - {from: Backlog, to: Ready}
        - {from: Ready, to: In progress}
        - {from: In progress, to: Blocked}
        - {from: Blocked, to: Ready}
        - {from: In progress, to: In review}
        - from: In review
          to: Done
          require_acceptance: true
          require_merged_pr: true
```

This is illustrative: use the project's real field and option names or
IDs. Status and priority are single-select fields; iteration is an
iteration field; blocker, acceptance, and notes fields are distinct
text fields. Priority, iteration, blocker, acceptance and notes are
optional. If priority_order is omitted, all priorities sort equally.
Status categories define semantics; actual status option labels and
permitted directed edges are configurable. Multiple options may map
to one category. Unmapped statuses are inconsistent and never ready.
Each field/option must resolve uniquely against the actual project.
Duplicate or invalid policies are rejected. Edges refer to the
configured status option names/IDs. Policies and authorization reload
from the server configuration per invocation; callers cannot weaken
them in request arguments.

The PAT must have repository Issues read and Pull requests read permissions
as well as organization Projects read; Projects write is required for
status/notes mutation. MCP authentication is independent and optional.
Use a least-privilege PAT and the usual explicit organization/repository
allowlists. A dry run needs only read access. No credential fallback to
the other plugin is performed.

## github_project_summary

```json
{"organization":"LeafAI","project_number":1,"repository":"LeafAI/apexes","max_items":100}
```

The repository filter is optional and defaults to all allowed repositories
belonging to the selected organization. Only active repository-backed
issues contribute to task counts; drafts, PR items and archived items
are excluded. A mixed unauthorized or inaccessible scope is incomplete;
no foreign identity is returned. An explicit repository filter can
exclude known other repositories. Project item count describes the
original GitHub connection, not the filtered issue count.

Summary returns structured project_item_count, inspected_items,
excluded_items, unverified_items, total_tasks, completed_tasks,
remaining_tasks, ready_tasks, in_progress_tasks, blocked_tasks,
pull_requests_awaiting_verification, inconsistent_items, tasks,
by_milestone, by_iteration and by_parent. Complete is required before
using completion_percent (otherwise omitted); a partial scan exposes
known counts and scan_error, never a fabricated full-project percentage.

Only leaf issues count in the overall task denominator and milestone/
iteration groups, avoiding double-counting epics and features. A leaf
is completed only with a mapped Done status, native closed/completed
reason, no unresolved transitive prerequisites, no explicit external
blocker or open linked PR, and the configured Done evidence. Closed
not_planned/duplicate issues are not completed. Done without evidence
and completed issue without Done are inconsistent. Status buckets may
overlap (e.g. an In progress task can have a blocker). Ready counts
include assigned eligible tasks; the next-task tool has an assignment
filter.

Each project parent/feature gets native_descendant_progress based on
all accessible descendant leaf issues (including children not in the
project), and outstanding_descendants. The native count is deliberately
separate from qualified project completion. A Done parent is additionally
checked for every descendant's actual project status, completion,
blockers and required evidence; missing/incomplete evidence is surfaced.
Parent rollups can overlap across nested epics and features; do not sum
them as the overall denominator.

## github_project_next_tasks

```json
{
  "organization":"LeafAI",
  "project_number":1,
  "repository":"LeafAI/apexes",
  "limit":10,
  "assignee":"none",
  "milestone":"Release 1",
  "iteration":"Sprint 4"
}
```

The tool selects open leaf issues in a configured ready category after
verifying the complete native blocking graph, parent ancestry and linked
PR evidence. A blocker must have native closed/completed reason, and
its transitive prerequisites must also be complete. Closed parents,
blocked/done/unmapped/archived project ancestors or ancestor dependencies
prevent selection. A nonempty configured external blocker text field
prevents selection. An open linked pull request is evidence of work
already underway and excludes that issue. Parent containers are excluded.

Default assignee filter is none (unassigned); use a login to select
work assigned to that login, or "*" to include all assignments.
Milestone filters match the title case-insensitively; iteration filters
resolve the configured field's name or ID. Sort order is configured
priority first, then repository and issue number. Unknown priority sorts
last. Omitted milestone/iteration filters are unrestricted. Eligible_count
is before the result limit (1–50, default 10). Excluded entries include
machine-readable reasons. If the project/relationship scan is incomplete,
no tasks are returned as eligible, even if individual candidates look ready.

## github_project_transition

```json
{
  "organization":"LeafAI",
  "project_number":1,
  "issue":{"repository":"LeafAI/apexes","number":256},
  "expected_status":"Ready",
  "target_status":"In progress",
  "dry_run":true
}
```

The current option must match expected_status; a stale expected status
fails before mutation. Only configured edges are allowed (an already
matching expected/target can be verified as a no-op). An authorized
active issue membership is required. Transitions into ready, in_progress,
in_review and done require complete dependency evidence and no unresolved
blockers. Active categories require open issues, and ready additionally
requires no open linked PR. A blocked ancestor prevents active transitions.

A Done transition requires the issue to be closed with completed reason
and no open linked PR, all descendants to be similarly completed and
in a Done category with their project evidence verified, and any required
acceptance or merged PR evidence. If a Done edge requires acceptance/PR,
that requirement applies conservatively to all Done edges and no-op
verification. An absent, archived or inaccessible descendant membership
fails closed. A single merged PR never automatically completes a feature.
If the policy requires a merged PR, every Done issue (including a parent)
must have one; configure the rule appropriately for project conventions.
Acceptance evidence means the configured text field is nonblank; it does
not prove the truth or quality of the evidence, which must be established
by the agent through the issue and GitHub plugin review/CI workflow.

Example successful result (abbreviated):

```json
{
  "previous_status":"Ready",
  "target_status":"In progress",
  "project_item_id":"PVTI_example",
  "allowed":true,
  "confirmed":true,
  "changed":true,
  "dry_run":false,
  "reasons":[]
}
```

Set dry_run false to apply. The status value is re-read and compared to
the observed value before mutation; the new value is read back before
confirming success. For completion notes, optionally send
completion_notes when transitioning to Done with a configured notes_field.
Notes are applied after the status, independently read back. A notes
failure after status confirmation returns partial_success, with
confirmed=true and notes_confirmed=false; inspect and retry with the
actual current status. Refused transitions return reasons with codes
such as stale_status, dependency_blocked, children_incomplete,
acceptance_missing, or pr_not_merged; blocking issue references are
included where known.

These tools validate their own calls, not an organization-wide workflow
enforcement system. The lower-level project field tool, sync/batch
field mutations, GitHub UI and other API clients can still set status
directly. Restrict those tools and credentials operationally if stronger
enforcement is required. There is no cross-resource GitHub transaction;
the project and relationships can change between inspection and mutation.
Runner serializes its own WBS relationship mutations during transitions
and uses optimistic field checking, not a distributed compare-and-swap.

## Cross-plugin lifecycle

Use Runner sync/create_tasks to build the roadmap, next_tasks to select
a ready issue, and transition to start it. Use GitHub plugin fetch_issue
and Runner local development tools for implementation; the GitHub plugin
creates PRs, inspects reviews/checks and performs eligible merges. Close
the implementation issue through the GitHub plugin only when appropriate.
Record verified acceptance evidence, then use Runner transition to
reconcile project status. Runner summary calculates project and parent
progress. Runner never performs merge, branch-protection override, CI
rerun or issue closure on behalf of these workflow tools.

## Limits and evidence scope

Project scans inspect up to 500 items (default 100) and at most ten
cursor pages. The total count and cursors are checked for consistency.
Each dependency/child collection is bounded by the existing WBS limit;
transitive/descendant inspections are bounded at 500 nodes and hierarchy
depth eight. Field and membership scans reuse the existing bounded
helpers. Linked PR reads use GitHub's documented
closedByPullRequestsReferences(includeClosedPrs:true) connection,
including manually linked and closed PRs where GitHub returns them;
they are not an exhaustive search of all PR mentions. Read results show
PR state and review decision, not overall CI/merge eligibility. Incomplete
or unauthorized linked-PR evidence fails closed. If no external blocker
field is configured, only native blockers and ancestor evidence are checked;
the tool cannot discover off-GitHub prerequisites. Use a configured blocker
field when tracking external dependencies. Timeouts/cancellation and API
rate limits remain bounded by shared Runner limits. No automatic tests
mutate real projects; live write verification requires explicit opt-in
and a dedicated repository/project.
