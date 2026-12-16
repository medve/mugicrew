<!-- hand-kept · summarises ADR 0035 (a fast-laned Spec takes the standard template), ADR 0088 (one Spec template), ADR 0113 (a Spec's Errands section) -->

# The Spec template

A Spec is a decision record naming WHAT to build and what's in and out. Its
body carries these seven sections, in exactly this order, so it slices into
Builds like any other Spec, then an optional Errands section last:

## Problem Statement

The problem being solved, from the perspective of whoever the Spec is for.

## Solution

The solution to that problem, at low resolution: what gets built, in and out.

## Functional Requirements

A LONG, exhaustive, numbered list of functional requirements in user-story form:

1. As an <actor>, I want <feature>, so that <benefit>

Actors are drawn from the *target Spec's own domain*: an actor may be an end
user, an external system, a developer consuming a library, a CLI caller, or a
crewmate. Cover every aspect of the feature; this section preserves the *why*
behind each unit a later slicing turns into a Build.

## Build-sliceable Implementation Decisions

The decisions that were settled, framed so they slice cleanly into independent
Builds. This can include:

- The modules built/modified and the interfaces of those modules
- Architectural decisions and technical clarifications
- Schema changes, API contracts, specific interactions

Do NOT include specific file paths: they go stale fast. Exception: where a
prototype produced a snippet that encodes a decision more precisely than prose
can (state machine, reducer, schema, type shape), inline it within the relevant
decision and note briefly that it came from a prototype. Trim to the
decision-rich parts, not a working demo: just the important bits.

## Testing Decisions

The testing decisions that were settled. Include:

- What makes a good test (test external behavior, not implementation details)
- Which modules will be tested
- Prior art for the tests (similar types of tests already in the codebase)

Declare the in-scope criterion IDs on a plain line such as `Acceptance IDs: AC1 AC2`.
Cover every ID with a verification method and observable outcome. Group IDs before the first pipe when they share a check. Add a separate row for each additional method. For example,
`Verify AC1 | project-files | the checked files satisfy the repository rules`.
Choose one method per row and describe the expected outcome in prose.

- Project uses `project-files` for affected inputs, `project-regression` for changed tests that must fail on the base and `project-full` for required non-SQL module suites.
- Name any required final stack directly with `project-paired` for PACER paired HTTP, `project-upgrade` for its in-place upgrade or `project-browse` for the forwarding probe.
- Use `project-worker-integration` only for Billing delivery worker's `test-integration` target. Keep Go unit, race and lint evidence separate.
- Corpus uses `corpus-connect`, `corpus-db` (required for SQL changes), `corpus-api`, `corpus-check` for the repository check, and service methods `pacerprep`, `pacerexec`, `historylock`, `reviewcopy`, `prodshape`.
- Manage uses `manage-web` for affected web spec files and `manage-validate` for required final repository validation. Name Manage's CI gates using `ci`, and name the authorized disposable database runner and scope for any required local database evidence.
- Infrastructure uses `infra-check` for the offline validation suite.
- Use `manual`, `ci` or `deployed` for manual, CI or deployed evidence.

Distinguish focused slice checks from required final coverage. Name the final slice responsible for any broad run and explain why it is necessary. Keep shell commands out of Verify lines. Record the owner of
each criterion in the slice decisions and keep manual, CI-only, and deployed
checks pending until observed.

## Out of Scope

The things ruled beyond this Spec, each with the gist plus why it is out.

## Further Notes

Any further notes about the feature.

## Errands (optional)

Omit it when the Spec needs no step in the external world (anything outside the
bead graph and the code). Otherwise list each Errand the slicing files beside the
Builds:

### <Errand title>

after: land

<its ## Steps body, in crew doc errand-body.md's format>

Each entry carries one or more ordering lines: `after: land` (the Errand waits
for this Spec's Checkpoint to land), `before: land` (the land waits for the
Errand) or `after: <Errand title>` (another Errand in this section). The ordering
lines become blocks edges; the Errand's own body never carries them.

An entry may instead adopt an existing open Errand by id, so a corrected Spec holds
an Errand rather than filing a duplicate:

### <Errand title>

errand: <id>
before: land

An adopted entry has an `errand: <id>` line, its ordering lines and no Steps body.
Slicing files nothing for it and only adds its missing ordering edges; the Errand
keeps its own body and origin.
