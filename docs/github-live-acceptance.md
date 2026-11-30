# Live GitHub acceptance

The normal Go suite uses mock GitHub APIs, including an end-to-end
lifecycle fixture. It never needs a GitHub token or changes a live
project. The optional TestGitHubLiveAcceptance exercises the same native
Runner handlers against actual GitHub.com resources. It is skipped
unless explicitly enabled. No automatic CI workflow enables it.

## Provision disposable resources

Choose a fresh private organization repository named
machine-acceptance-<unique-suffix>, for example
LeafAI/machine-acceptance-example. Set its description to exactly:

    Disposable machine live acceptance fixture

Enable issues, leave the repository active and empty of issues and
pull requests, and create a separate private, open organization
Projects V2 project titled exactly:

    Machine acceptance: machine-acceptance-example

Use the repository's actual name as the suffix of the project title.
The project must have no items (including archived items) and the
default single-select Status field with Todo, In Progress and Done.
Do not pre-create Acceptance evidence; the test exercises custom field
creation. Disable project auto-add and unrelated external automations
for these fixtures. Do not link or reuse a production repository or
project. The test checks the exact target confirmation, identities,
visibility, dedicated naming, repository description, empty inventories,
and status configuration before the first mutation.

Create a separate least-privilege PAT restricted to the disposable
repository, with repository Issues read/write, Pull requests read,
and organization Projects read/write permissions. Organization approval
and additional permissions may be required by GitHub. Never use a
production token. Supply it via a secure environment/secret mechanism
as MACHINE_ACCEPTANCE_PAT; the test will not fall back to an existing
Runner token or configuration. Do not put the credential into a command
argument, committed file, PR or log.

## Explicitly opt in

From the repository root, after securely exporting MACHINE_ACCEPTANCE_PAT
and replacing the example project number with the real disposable project
number:

```sh
export MACHINE_ACCEPTANCE_TARGET='LeafAI/machine-acceptance-example#123'
export MACHINE_ACCEPTANCE_CONFIRM="$MACHINE_ACCEPTANCE_TARGET"
MACHINE_LIVE_ACCEPTANCE=1 go test -count=1 -timeout=10m -v -run '^TestGitHubLiveAcceptance$' .
```

The test uses only that organization and repository allowlist, with
write permission and no destructive permission. It creates an acceptance
text field, one unmanaged sentinel issue and three synchronized issues
(parent and two children). It previews the sync, checks hierarchy and
dependency persistence, tests repeated synchronization, selects and starts
eligible tasks, rejects a blocked transition, records acceptance evidence,
reconciles completed issues in child-before-parent order, rejects a premature
parent Done transition, checks qualified leaf progress, repeats reconciliation
and sync without duplication, and confirms the unrelated issue is unchanged
and not attached to the project.

The external issue-closure steps in this automated test use test-only
REST fixture calls, not new public issue tools. No PR is created or merged,
and the test deliberately leaves PR checks/review gates disabled. The
normal mocked lifecycle tests cover those gates, including invalid or
missing evidence. The live harness verifies actual Projects, fields,
issue hierarchy, dependency and reconciliation APIs rather than real CI
or review approval semantics.

The test leaves the four issues and project field in place for inspection;
the three managed issues should be closed and Done. There is no automatic
cleanup or deletion. The private synchronization journal remains in the
normal Runner journal directory. If any step fails or has an uncertain
outcome, inspect the resources and journal; never blindly replay a live
mutation. Use a fresh repository/project pair for another full run.
Empty-state preflight is a guard, not a distributed lock against other
clients. Do not let other agents or automations mutate the fixtures
during the run.

## Manual cross-plugin PR/CI acceptance

Use a separate disposable repository/project pair, with an initial
commit and a trivial CI workflow that succeeds. Configure a Runner
workflow with Todo, In Progress, In Review and Done (create the missing
status option and Acceptance evidence field if necessary), and a Done
edge requiring acceptance, merged PR, successful checks and approved
review. Use an independent authorized reviewer; GitHub may not permit
self-approval. Configure a genuine check on the PR head. Follow the
normal GitHub branch protection and review rules.

1. Use Runner project sync to create an implementation issue, a dependent
   issue and their feature parent; inspect the native relationships.
2. Use Runner next_tasks to verify that only the independent task is ready.
   Start it using transition.
3. Use Runner local development tools and GitHub plugin repository/PR tools
   to implement a trivial change and open a PR linked to that issue using
   a closing keyword. Use the GitHub plugin to inspect its checks/reviews.
4. Confirm the open PR does not qualify for Done. After successful CI and
   an independent approval, merge through the GitHub plugin and verify
   the linked issue has closed with completed reason.
5. Record verified acceptance evidence and preview Runner reconciliation.
   Apply only the configured Done edge. Verify the dependent issue is
   now selectable. Repeat reconciliation and ensure no duplicate mutation.
6. Finish the remaining tasks through the same process. Qualify parent
   completion according to the configured policy, and verify the leaf
   denominator and parent rollup with project summary. Never close the
   parent merely because one child PR merged.
7. Record the project/repository identifiers, resulting issue/PR links,
   check results and Runner outputs, without credentials. Keep the
   fixtures for review or dispose of them explicitly through GitHub.

This manual sequence exercises the real cross-plugin PR/CI path which
the optional automated harness intentionally does not simulate by
creating privileged PR approvals or bypassing protections.

## Acceptance status

A successful local Go run without MACHINE_LIVE_ACCEPTANCE only confirms
the mock suite and target-safety guards. It does not certify the live
acceptance path. Mark live acceptance complete only after the explicitly
authorized disposable-target execution succeeds and the manual PR/CI
sequence has been verified. Production projects must not be used.
