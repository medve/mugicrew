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

Declare the in-scope criterion IDs on one plain line, as shown below.
Use one row per observable outcome. Group IDs only when they share that check.
The same ID and mode may have several rows. Each is required.

```text
Acceptance IDs: AC1
Verify AC1 | local | Account component spec shows the saved rate after reload
Verify AC1 | local | Account component spec shows the default after clearing the rate
Verify AC1 | ci | Required storybook-test MR job passes the account settings interaction suite
```

Use `local` for focused checks and required local and pre-push gates, `manual`
for inspection, `ci` for pipeline jobs and `deployed` for environment checks.
Keep MR, release and deployed evidence separate. Name the test, job or evidence
source, scope and expected result. Keep shell commands out of Verify lines.

Read the repository's test instructions. Preview known paths where supported.
Confirm selected targets exist and plan separate proof for any gaps.
In caselaw-project follow `docs/agents/where-to-look.md`. Preview supported
files with `tools/dev-helpers/test-run.sh <worktree> --files <paths> --dry-run`.
Include required migration guards. Leave the full platform pgTAP suite to CI.

Assign focused checks to the changing slice. Preserve required earlier checks
and proof for each distinct outcome or state. Assign any required combined
local check once to its existing owner and document how to run it.

Use `ci` for broad regression coverage when an existing required MR job's rules
and tests cover the outcome and the delivery owner can verify it before merge.
Omit duplicate local Build steps throughout the Spec, including prose. Keep
uncovered checks with their owners and all checks pending until observed. For
MR regression, the job on the applicable source or merged-result revision must
show that a nonempty set of tests covering the outcome ran and passed.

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
