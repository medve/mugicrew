{{define "intent" -}}
{{if .SpecID -}}
Spec this Checkpoint implements: {{.SpecID}}  (read it with: bd show {{.SpecID}})
{{- end}}
{{- if and .SpecID .Surgeries}}
{{end}}
{{- if .Surgeries -}}
Surgeries on this Checkpoint ({{if .SpecID}}context for work touching their commits{{else}}the human's intent, your context in place of a Spec{{end}}; read each with bd show <id>):
{{- range .Surgeries}}
- {{.ID}}: {{.Title}}
{{- end}}
{{- end}}
{{- if not (or .SpecID .Surgeries) -}}
This Checkpoint is headless: there is no Spec.
{{- end}}
{{- end}}

{{define "no-spec-finding" -}}
With no Spec, nothing here is a Spec flaw: file every finding beyond your slice,
including an intent you think is wrong, as a Critique; the human settles it at
Approval.
{{- end}}

{{define "external-work" -}}
Work in the external world that you find mid-run (outside the bead graph and
the code: a repo to create, a token to mint, a console to click through) is an
offshoot Signal, never an Errand, so intake gates it like any other work. Read crew
doc signal-filing.md and file it in its offshoot form, discovered-from {{.}};
the description holds what is needed and why.
{{- end}}

{{define "verification-scope" -}}
## Verification scope

{{if .Managed -}}
Use the project's focused runner during implementation. For Project use
tools/dev-helpers/test-run.sh with --files and inspect --dry-run for scope.
Use the owning repository's documented targets elsewhere. Reproduce failures,
fix them here and check the affected behavior. Reuse matching evidence.
Leave broad suites, migrations and disposable stacks to the reviewed plan.
Keep CI, manual and deployed evidence distinct. Hold when a required check
outside that plan cannot be performed. Never treat a skip as a pass.
{{else -}}
Use the owning repository's documented runners and the Spec and bead's required
checks. Select tests through the documented repository mapping before expanding
to a full suite. Start with affected cases and reproduce the failing check first during
repair. Verify the fix with that check, then run the required local coverage once
on the final committed HEAD. Reuse evidence only for the same HEAD and equivalent
checks. Record what ran and its outcome. Leave CI-only checks pending and cite
the repository policy in the `full_suite` evidence. Unexpected failures,
skipped or empty runs leave required checks pending.
`full_suite` means the required local scope. Before replaying a broad suite,
identify the gate or uncovered risk in its evidence. An environment failure
needs a setup repair before a retry. Never count a passing substep as a pass
for a failed command.

{{if and (ne .VerificationRepo "caselaw-corpus") (ne .VerificationRepo "caselaw-manage") -}}
- CaseLaw Project: follow `docs/agents/where-to-look.md` and its `test-run.sh`
  guidance. Use `--files` for focused specs and pgTAP (including migration
  guards), `--base <ref>` for regression proof and `--full` separately for
  affected modules that require it. Leave the full pgTAP suite to CI. On CLW
  worktrees, do not run Nx test targets by hand or pass `--skip-nx-cache`.
  If the helper cannot run a required check, use another documented runner only
  when authorized for this worktree under the existing guard rules. Otherwise
  record the verification gap. Lint only changed projects and follow repository
  policy for CI build checks. Use `--dry-run` to inspect uncertain mappings.
  Exit 3 with `base=unproven` needs the base log and a working baseline.
  With `base=green`, check the regression test and reference revision.
{{end -}}
{{if not .VerificationRepo -}}
- CaseLaw Platform: use its documented focused checks and leave fleet
  `scripts/validate.sh` to CI.
{{end -}}
{{if and (ne .VerificationRepo "caselaw-project") (ne .VerificationRepo "caselaw-manage") -}}
- CaseLaw Ingest and Corpus: select checks from `.caselaw/native-service.json`
  and the owning repository's targets.
  Use the repository planner for affected units and reverse dependencies.
  Submit independent Make targets directly. A CI unit mapping alone does not
  require every local suite. For a Corpus PACER Go change, start with
  `bash scripts/test-corpus-go.sh connect` and the affected
  pacerprep or pacerexec integration service. The module script already runs
  vet, tests and build. Reuse these results for the same revision and options.
  For a full Corpus database gate submit ["make","test-db"] directly through
  the queue. Only a successful unfiltered run can cover later repairs.
  Keep focused tests separate from `make test-db`. It runs six services
  even with PGTAP_FILES. For SQL feedback use the repository pgTAP scope
  and the affected service. Preserve the required final SQL integration.
  Check the actual CI executor and local contract before a full
  replay. Name the required gate or remaining uncertainty in the handoff. Run
  mandatory full coverage once on the final revision and reuse valid receipts.
{{end -}}
{{if eq .VerificationRepo "caselaw-manage" -}}
- Manage: use the reviewed plan and the Manage checkout's CLAUDE.md. The queue
  runs changed web specs and existing sibling specs for manage-web, and runs scripts/validate.sh
  for manage-validate at the combined gate. Use scripts/install.sh for Manage
  dependencies inside caselaw-workspace. For required local database evidence,
  look for the exact revision and scope of caselaw-manage-api-db:local-pgtap,
  migrate-check and API type generation against disposable Postgres. If a
  required result is missing and no authorized queued runner covers it, report
  that specific verification gap. Keep test-pg, review-app Hurl and types/upgrade,
  node-validate, flux-bundle-validate and browser-e2e checks pending until the
  relevant Manage CI job has run on the required revision.
{{else if not .VerificationRepo -}}
- Manage: use affected Nx targets with the repository cache for local work.
  Check both consumers and changed libraries. Keep the mandated CI flags in CI.
{{end}}

Under local resource pressure, opt into `TEST_RUN_BASE_SERIAL=1` for paired
`test-run.sh --base` runs. For supported Nx commands, `--parallel=1` limits Nx
tasks only. Use Node's `--test-concurrency` only with a repository-approved direct
`node --test` command.
{{- end}}

{{- end}}

{{define "verification-repair" -}}
## Hand off failed verification

Put the evidence in your result's `detail`. Franky records it on {{.BeadID}}.
Name the retained effort commit, the failed or missing check, the command and
observed result or log, and the next action and its owner. Read the existing
verification comments and retained work before repeating a check or filing work.

- If this effort can fix the problem within its scope, use its native `retry`.
  Retry cleanup discards every Draft. Leave the evidence and the action on this
  bead so the retry can run directly from the retained work.
- If a separate technical repair must happen before this effort can resume,
  check for an owner before filing. Inspect the existing blockers, the Initiative's
  relevant work and `bd dep list {{.BeadID}} --direction=up -t discovered-from --json`.
  Follow successors of earlier Signals to find the live repair owner.
  Reuse a matching published repair and name its current owner in `detail`.
  If a failed publish left your matching Signal Draft deferred, reuse it for
  publication and keep its status pending.
  If there is no owner, read crew doc signal-filing.md and file one Signal Draft
  using `mugicrew signal offshoot --from {{.BeadID}} --drafted-by {{.BeadID}}`.
  Include the same evidence, the affected consumer, and the repair deliverable.
  A verified hold publishes Signal Drafts only. Return
  `{"build_result":"hold","cause":"technical-repair","detail":"<blocker, repair ID, blocked consumer and next action on the first line, then evidence>"}`.
  Mark a newly filed Signal as pending publication. The next owner
  must use `bd show <repair-id>` after cleanup to confirm it was published.
- Check the actual order with `bd dep list <consumer-id> --direction=down -t blocks --json`.
  `--order prerequisite` targets the cause's container. Use it only when that
  is an intended gate. For a leaf-only blocker, file with `--order none` and
  keep the leaf held pending the repair. A container's land gate does not block
  a Build's own verification. If the needed consumer edge is missing, record
  the exact consumer and who must arrange the dependency. Do not claim it is
  wired or add edges outside the filing procedure. State what repair receipt
  must exist before resuming {{.BeadID}} and rerunning its required checks.
- If a person must make a decision or grant access, report that specific hold
  and the allowed next action. Preserve any manual hold.
{{- end}}
