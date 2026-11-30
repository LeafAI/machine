# Complementary GitHub project management roadmap

## Phase 0: capability audit and ownership

This specification supersedes the earlier proposal to duplicate issue, PR and CI tools. Runner is a project-management and local engineering companion to the GitHub plugin, not a replacement connector.

Audit performed 2026-11-30 against the actual connected GitHub plugin inventory (89 functions), its fetch contract, and read-only endpoint probes using LeafAI/machine. No production mutations were made. The GitHub plugin and Runner are independent credential boundaries: a calling agent chooses the intended service, and a denied plugin request must not be silently retried with Runner's PAT.

| Capability | Owner | Audit / rationale |
|---|---|---|
| Repository discovery, files, Git objects, refs | GitHub plugin; local Runner tools for local execution | list_repositories, get_repo, fetch_file, create_file, update_file, create_commit, update_ref etc. |
| Standard issue CRUD, search, comments, labels and assignees | GitHub plugin | create_issue, update_issue, fetch_issue, search_issues, list_recent_issues, fetch_issue_comments, add_comment_to_issue, add_issue_assignees, add_issue_labels etc. |
| PR lifecycle, approvals, review threads | GitHub plugin | create_pull_request, update_pull_request, fetch_pr, get_pr_info, merge_pull_request, enable_auto_merge, list_pull_request_reviews, add_review_to_pr, resolve_review_thread etc. |
| CI status, jobs, logs, artifacts, retry | GitHub plugin | get_commit_combined_status, fetch_commit_workflow_runs, fetch_workflow_run_jobs, fetch_workflow_job_logs, rerun_failed_workflow_run_jobs, rerun_workflow_job etc. |
| Raw parent, sub-issue and dependency reads | GitHub plugin fetch | GET /repos/{owner}/{repo}/issues/{number}/parent, /sub_issues, /dependencies/blocked_by and /dependencies/blocking were accepted by fetch; parent returned GitHub's expected no-parent 404. |
| Recursive WBS, parent context and leaf progress | Runner | Structured aggregate spanning multiple relationship reads; not a renamed flat issue endpoint. |
| Combined dependency state with pagination and blocker qualification | Runner | Aggregates both directions; incomplete page cannot establish dependency clearance. |
| Native relationship mutation and cycle validation | Runner | No plugin mutation tools for sub-issues or issue dependencies; fetch is GET-only. |
| Organization issue types and issue type assignment | Runner | fetch rejects /orgs/{org}/issue-types; create_issue/update_issue schemas lack type assignment. |
| Existing GitHub Projects v2 tools | Runner | No equivalent plugin project tools. |
| Project sync, task group creation, batch | Runner (Phase 2A) | Compound operations, internal API helpers only; no standalone issue CRUD.
| Project summary, task selection, workflow transitions and reconciliation | Runner (Phases 2B/5) | Dependency/PR evidence, optional check/review gates, scoped status reconciliation and qualified progress. |
| Project configuration | Runner (Phase 3) | Native create/copy, fields, draft conversion, views, reports, repository links and iteration configuration; only documented API inputs. |
| Label definitions and milestones | Runner (Phase 4) | Rechecked plugin inventory and fetch list/detail denials; definition list/get/create/edit/delete and milestone close/reopen. Plugin still owns assignment. |
| Organization issue-type definition management | Runner (Phase 4) | Create/edit/enable/disable/delete via documented REST; existing github_issue_types handles reads. |
| Merge and branch protections | GitHub plugin / GitHub | No Runner merge endpoint; project transitions may inspect PR state internally but must not merge or bypass checks. |

## Existing architecture and gaps

The merged Projects v2 implementation has ten opt-in native tools, a server-side PAT (private YAML or MACHINE_GITHUB_PAT), organization allowlist, optional MCP authentication, per-call config reload, fixed GraphQL endpoint, bounded responses, pagination, and shared MCP concurrency/audit logging. Existing project-only configurations stay valid.

Phase 1 extends the same GitHub client with a bounded REST transport, typed resource identity validation and structured errors; explicit repository allowlist and separate destructive permission apply to the new WBS tools. It reuses native MCP registration and output-log suppression. Phase 2A extends repository-scoped enforcement to linked content when repositories is configured; mixed-scope pages fail closed. Existing project-only configurations without repositories retain their historical organization scope. Do not configure a broad PAT assuming the allowlist is a sandbox for shell or filesystem access.

Shared service design: fixed REST/GraphQL hosts, PAT authentication, per-operation authorization, typed resource identity, bounded pagination/timeouts, read-only retries, sanitized errors, and state reconciliation for mutations. MCP handlers should be thin. No CLI or shell delegation, no direct invocation of other plugins.

## Independently deliverable phases

| Phase | Deliverable | Priority |
|---|---|---|
| 0 | Audit and non-duplication matrix | P0 |
| 1 | WBS, relationship and type tools; shared REST service | P0 |
| 2 | Idempotent project sync, structured task groups, project-specific mutation batch, summary/selection/transition foundations | P0 |
| 3 | Project configuration and supported custom fields/views/iterations | P1 |
| 4 | Missing classification and planning operations | P1 |
| 5 | Configurable workflow, dependency-aware task selection, parent progress and PR evidence | P1 |

Each increment requires focused changes, mock tests, documentation, formatting, vet/test/build and CI before proceeding. Real write integration requires explicit opt-in and a dedicated test repository/project. Production Apexes must not be used for automated mutation tests.

## Tool contract inventory

Phase 1 contracts are documented in [GitHub WBS](github-wbs.md); Phase 2A sync, compound task creation and batch are documented in [project synchronization](github-sync.md). Phase 2B summary, task selection and validated transitions are documented in [project workflow](github-workflow.md). Phase 3 administration is documented in [Projects V2 administration](github-project-admin.md); the existing project tools retain their compatible schemas, with added multi-select field support. Phase 4 definition management is documented in [classification and planning](github-classification.md). Phase 5 adds [stronger evidence and reconciliation](github-workflow.md#phase-5-stronger-evidence-and-reconciliation), with end-to-end mock lifecycle acceptance tests. Live acceptance remains explicit opt-in against dedicated resources.

| Tool | Phase | Contract |
|---|---|---|
| github_project_list | Existing | organization, limit, cursor |
| github_project_get | Existing | organization, project_number |
| github_project_update | Existing | project ref, title, description, readme, closed |
| github_project_fields | Existing | project ref, limit, cursor |
| github_project_items | Existing | project ref, limit, cursor |
| github_project_item_get | Existing | project ref, item_id, limit, cursor |
| github_project_add_item | Existing | project ref, content_id or url |
| github_project_create_draft | Existing | project ref, title, body |
| github_project_manage_item | Existing | project ref, item_id, action, after_id |
| github_project_update_field | Existing | project ref, item_id, field_id, typed value or clear |
| github_issue_subissues | 1 | repository, number, max_depth, max_nodes -> recursive hierarchy, parent, known leaf counts, completeness |
| github_issue_manage_subissue | 1 | repository, number, child ref, action, before or after -> confirmed relation |
| github_issue_dependencies | 1 | repository, number, page, per_page -> both directions, blockers on page, dependency state |
| github_issue_manage_dependency | 1 | repository, number, target ref, direction, action -> confirmed relation |
| github_issue_types | 1 | organization -> types |
| github_issue_set_type | 1 | repository, number, type_name or clear -> confirmed type |
| github_project_sync | 2A implemented | organization/owner, project_number, repository, mode, dry_run, nested items with external_id, fields and dependencies -> per-item results |
| github_project_create_tasks | 2A implemented | structured groups with project, hierarchy, dependencies and fields; share sync engine, not simple CRUD |
| github_project_batch_update | 2A implemented | typed operations with ID, dependencies, dry_run -> per-operation outcomes |
| github_project_summary | 2B | project ref, optional repository, max_items -> qualified leaf progress, blockers, native parent rollups and completeness |
| github_project_next_tasks | 2B | project ref, optional repository/max_items, limit, assignee, iteration, milestone -> eligible tasks and exclusions |
| github_project_transition | 2B | project ref, issue ref, expected_status, target_status, dry_run, optional completion_notes -> confirmed transition or reasons; server-side workflow policy |
| github_project_create | 3 | organization, title -> project |
| github_project_copy | 3 | source project ref, target org, title -> project |
| github_project_create_field | 3 | name, data type, options -> field |
| github_project_edit_field | 3 | supported definition, field ID/name -> field |
| github_project_delete_field | 3 | field ID, destructive permission, confirmation -> deletion result |
| github_project_convert_draft | 3 | project item ID, repository -> issue/item |
| github_project_views | 3 | project ref, limit, cursor -> views |
| github_project_manage_view | 3 implemented | project ref, create/edit/delete, view reference, name/layout/filter/visible fields; destructive confirmation |
| github_project_status_update | 3 | project ref, status, body, dates -> status update |
| github_project_manage_repository | 3 | project ref, repository, action -> link/unlink |
| github_project_manage_iteration | 3 implemented | project ref, iteration field, full configuration with preserved IDs; destructive confirmation |
| github_label_manage | 4 implemented | repository, list/get/create/edit/delete, name or ID, color/description, pagination, destructive confirmation |
| github_milestone_manage | 4 implemented | repository, list/get/create/edit/close/reopen/delete, number or unique title/ID, description/due date; destructive confirmation |
| github_issue_type_manage | 4 implemented | organization, create/edit/enable/disable/delete, type reference, name/color/description/enabled, destructive confirmation |
| github_project_reconcile | 5 implemented | bounded project scope, preview by default, explicit scoped apply, validated Done edges and per-item outcomes |

No standalone github_issue_create, github_issue_update, github_issue_get, github_issue_list/search, PR lifecycle or CI tools. No standalone github_issue_parent: raw read already covered by fetch, and the WBS aggregate includes the parent.

## Phase 2 design constraints

Use stable external IDs stored as reserved Markdown markers, not titles; never overwrite unrelated issue content or remove unmatched items. Scan authoritative repository issue pages (search indexing can lag). Detect duplicate IDs, use dry-run with no side effects, serialize conflicting inventory mutations, persist uncertain creation records and reconcile before retry. Use bounded operation graphs with explicit dependencies, per-operation authorization and result records. Never claim GitHub transactions; incomplete scans or missing authorization must block unsafe mutations.

For task selection, require complete blocker evidence and leaf hierarchy information; distinguish completed children from completed parent features. Transitions must validate expected status and configurable target/evidence, not infer completion from one merged PR. PR merge remains with the GitHub plugin. Existing read-only batch stays read-only.

## Cross-plugin workflow

1. Runner inspects project, WBS and dependencies.
2. Runner synchronizes the inventory (implemented) and selects an eligible task.
3. Runner transitions project status using its configured workflow policy.
4. GitHub plugin fetches issue details; Runner local tools implement.
5. GitHub plugin creates PR, inspects checks/reviews, and merges subject to repository protections.
6. GitHub plugin updates/closes the implementation issue.
7. Runner reconciles project status and parent progress.

A GitHub plugin denial must not cause an automatic switch to the Runner PAT. Each component must be used intentionally under its own permissions.

## Final integration acceptance

The implementation phases are merged. The
[live acceptance procedure](github-live-acceptance.md) documents the
opt-in disposable-target test and manual cross-plugin PR/CI sequence.
Mock integration and normal CI do not imply live acceptance has passed.
