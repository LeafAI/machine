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

## Phase 5: stronger evidence and reconciliation

The existing workflow tools now support two optional server-side gates
on a transition, in addition to require_acceptance and require_merged_pr:

```yaml
github_projects:
  workflows:
    - organization: LeafAI
      project_number: 1
      # Include the normal status mappings, field definitions and edges.
      stale_after_days: 14
      transitions:
        - from: In review
          to: Done
          require_acceptance: true
          require_merged_pr: true
          require_successful_checks: true
          require_approved_review: true
```

This is a fragment of a complete policy. Both new flags default to false,
so existing policies remain compatible. Either flag implies a merged
linked PR requirement. As with the original Done gates, any requirement
on an edge into a Done category applies conservatively to all Done
transitions, descendant completion checks and qualified summary counts.

With require_successful_checks, every merged linked PR must expose a
SUCCESS statusCheckRollup for its actual head commit, not an earlier
commit. Missing/unknown rollup, mismatched head identity, ERROR, FAILURE,
EXPECTED and PENDING do not pass. With require_approved_review, every
merged linked PR must expose reviewDecision APPROVED. A missing review
decision does not pass. Closed unmerged PRs are not completion evidence;
an open linked PR prevents Done. The linked PR result now includes
head_oid and check_state where available. Refusals include
checks_unverified and review_unverified. The existing acceptance field
still requires nonblank evidence; a human or agent must verify the
substance of that evidence using the GitHub plugin's issue/review/CI
tools.

These checks use GitHub's reported current-head aggregate and review
decision, not a replay of branch protection, individual required check
contexts or historical approvals. They do not authorize merge or replace
the GitHub plugin. Native issue closing/manual-link references are not
an exhaustive search of every PR mention. Required evidence that is
absent or inaccessible fails closed. Native dependency qualification
continues to use GitHub completed issue state and transitive prerequisites,
not project field values; completing a parent still requires every
descendant's own project completion evidence.

### Stale and inconsistent items

stale_after_days (0 or omitted disables; 1–3650 enables) flags open
in_progress, in_review and blocked issues whose GitHub issue updated_at
is at least that many 24-hour days old. It is an inactivity signal, not
a deadline, exact status age, or measure of all code activity. Missing
or invalid timestamps under this policy make that task unverified.
Summary returns stale_items, individual stale and issue_updated_at,
and inconsistencies with codes for unmapped status, closed issues with
non-Done project status, Ready with an open linked PR, and incomplete
Done evidence. A parent may have multiple inconsistency reasons but
counts once. No stale item is automatically archived or reopened.

Parent rollups retain native_descendant_progress (native issue closure)
and now add qualified_project_leaf_progress: total native leaf tasks,
verified leaves, completed leaves, unverified leaves, complete and
completion_percent when complete. Only identity-matched leaves from the
inspected project scope with complete evidence qualify. A child absent
from the project, archived, outside the selected scope, or unverified
is not counted as completed; percentage is omitted for incomplete
coverage. The project-wide denominator remains active verified project
leaf issues, not a sum of overlapping parent rollups.

### github_project_reconcile

This opt-in compound tool reconciles already completed repository issues
with their project statuses, after the GitHub plugin's ordinary issue
and PR lifecycle operations. It does not create or close issues, merge
PRs, change classifications, or mutate non-status fields.

```json
{"organization":"LeafAI","project_number":1,"repository":"LeafAI/apexes","max_items":100,"limit":10}
```

Omitting apply (or setting it false) is a read-only preview. The
reconciliation requires a complete project snapshot. It considers only
active issues closed with state reason completed whose status is not
in a Done category. It selects a unique directly permitted Done edge
from the configured policy; missing or ambiguous edges are refused,
not bypassed. Descendants in the snapshot are ordered before parents.
Each candidate is then re-read through the existing transition engine,
including expected current status, membership, blockers, linked PRs,
acceptance and descendants. Preview does not simulate hypothetical
changes: a parent may be refused until its child's actual status is Done.

To apply:

```json
{"organization":"LeafAI","project_number":1,"repository":"LeafAI/apexes","apply":true,"limit":10}
```

Apply requires explicit repository scope, organization/repository
allowlists and allow_write. Limit defaults to 10, range 1–20.
Individual results report issue, previous_status, target_status, status
(would_change, changed, unchanged, refused or failed), reasons and
structured error. Counts include candidates, remaining_candidates,
would_change, changed, unchanged, refused and failed. complete refers
to the initial scan, not whether all candidates transitioned. Independent
candidates can succeed even if others fail; an apply with failures
returns partial_failure. Cancellation stops further work. There is
no multi-resource transaction.

Example preview (abbreviated):

```json
{
  "dry_run":true,"complete":true,"candidates":2,"remaining_candidates":0,
  "would_change":1,"changed":0,"refused":1,
  "items":[
    {"issue":{"number":256},"previous_status":"In review","target_status":"Done","status":"would_change"},
    {"issue":{"number":255},"previous_status":"In review","target_status":"Done","status":"refused","reasons":[{"code":"children_incomplete","message":"descendant issues or their workflow evidence are incomplete"}]}
  ]
}
```

Re-run after correcting refused evidence or state. Already reconciled
issues are no longer candidates, so repeated successful execution is a
no-op. If persistent refusals fill the bounded candidate limit, resolve
them or use github_project_transition for an individual eligible issue.
Do not automatically reopen a Done issue or infer successful acceptance
from one merged PR. Inspect drift via summary and explicitly choose a
permitted transition. When re-running the roadmap sync after development,
omit managed status fields unless intentionally changing those statuses:
sync is an inventory tool and otherwise treats supplied status as desired
state. Lower-level field tools remain available and are not globally
governed by this workflow policy.

### Acceptance testing

The mock lifecycle integration test exercises the actual sync, selection,
transition, reconciliation and summary handlers in sequence, including
native hierarchy/dependency persistence, blocked task exclusion, child
before parent completion, idempotent sync and preservation of unrelated
issues. It simulates the GitHub plugin's external issue/PR mutations in
the fixture, rather than calling the plugin from Runner. This is not a
live GitHub integration test. Production projects are never mutated by
automated tests; dedicated test repository/project and explicit opt-in
are required for live testing.
