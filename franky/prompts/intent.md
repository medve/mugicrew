{{define "intent" -}}
{{if .SpecID -}}
For Jira change notices on the Checkpoint or Initiative, check the source and current decisions.
If confirmed scope is missing, have the owner map it with mugicrew record-impact CHANGE OWNER CP:AC[,AC]...
Never infer a human decision or expand scope.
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

The repository's runner and CI rules take precedence over assigned commands.
Use focused checks and preserve the required scope on this revision, including
new tests. For a repair, reproduce the failing check first, fix it here
and rerun only failed, missing or invalidated checks. Never count a passing substep as a pass
for a failed command. Unexpected failures, skipped or empty runs leave
required checks pending. Leave CI-only checks pending.

When inputs are ready, run the cheap checks already required for the changed
code, tests and base before related heavy work.
For a known required upstream fix, check its actual effect, not its
commit ID. Use the base each check requires, keep any pinned Base or Tip and never
substitute a stale base to hide a failure. Lag alone justifies no extra rebase.
Report a missing fix under "Hand off failed verification" below.

{{if .Combined -}}
`full_suite` describes combined coverage on this Checkpoint's final tree.
{{else if .DeferredSuite -}}
For this legacy Checkpoint, `full_suite` covers the combined tree. If combined
checks remain on this intermediate slice, report `full_suite.status` as
`deferred` and name the outstanding checks in `evidence`.
{{else -}}
`full_suite` describes the required local scope for this slice. Report
`passed` when that scope passes, even if a later slice owns a final check.
{{end -}}
Read the repository and effective Spec for assigned checks and expected outcomes.
Run required combined coverage once on the final tree when this effort owns it.
Name any outstanding combined check in the handoff.
Before a required full run, record in the check evidence which workflow rule or
acceptance criterion requires it and why focused checks and retained evidence
fall short.

A tool that ships only in the CI image is no reason for `retry` or `hold`. Confirm that
a named job of the Merge Request pipeline runs the same check and blocks the merge. Run
every other step of that script here, and the check itself if there is another way to
run it. Write `left to CI: <job>, <check>` in `full_suite.evidence`, with no entry in
`checks`, and say there if your diff changes files that the check covers. This does not
apply to a check that the Spec or bead requires you to run, to evidence-only work, or to
a missing install, image, server or access: for those follow the rules on failed
verification.

Run ordinary checks directly by default, including Corpus `make check-repository`,
Python unit tests, focused specs, lightweight Bats, lint and typechecks.
Run worktree setup such as `pnpm install --frozen-lockfile` without `flock`. Run Nx
`ci-tags` directly with its `bddgen` dependency when it only lists tests via
Playwright `--list` without starting a browser or server. Inspect the target
or dry run for actual work. On Linux use the shared lock for cold builds,
migrations, broad suites such as Corpus `make check` and `make -j check`, and
heavy integration or browser stacks. Keep inseparable heavy setup, run and
cleanup under the lock. Finish separable heavy setup and release its lock
before running focused checks.
{{if eq .VerificationRepo "caselaw-project"}}A `test-run.sh --files` run whose dry run lists only a few named pgTAP files needs
no lock: its throwaway Postgres uses about one core, while a slow file would hold the
lock for many minutes. A run that also builds an app or lists every file needs it.
{{end}}Check existing runner evidence first. Group compatible HTTP and browser scenarios
on the same HEAD in one focused run when the runner supports it. Preserve phase
order and cleanup. Keep incompatible fixtures in separate stacks. Never share a
mutable stack across worktrees.

Run lightweight serving and compatible focused browser checks directly. Use a
verified bundle from your worktree if available and its build inputs match,
including configuration and local edits. Reuse it across test-only changes.
Confirm any needed locked build passed before serving. Storybook builds are
heavy too.
For browser checks, hold the heavy lock only to compile, not to serve the bundle or
run filters: other workers wait. Build once under the lock, let the job exit, then
serve the finished bundle and run every filter without the lock. Broad suites and
inseparable stacks stay under the lock.
Use a compiling dev server (Angular `nx serve`, Storybook dev) only when the check
needs the dev server itself or you are making several app edits in a row. Run it
under the lock as `timeout --foreground -k 30s 10m pnpm exec <command>`, and stop it
before you analyze results or wait. The limit includes its typecheck and first
compile. Exit 124, or 137 after about 10 minutes, means the limit stopped the server:
rerun any check it interrupted. An earlier 137 may be an out-of-memory kill. Run focused filters against its URL without reacquiring the lock.
After changing app build inputs, confirm a successful rebuild and verify the
changed behavior. Use fresh browser state and assertions per run.
Use a dedicated free loopback port and verify the listener serves your worktree
and tests use its URL. Confirm exclusive ownership for fixed ports. Bound
readiness and rebuild waits, and end them at once when the server process has exited.
Stop only your server and confirm its listener is
gone when the cycle ends, before another heavy job, unrelated work or idle waits.
Run required typechecks on final inputs after any watch has stopped.

Capture each check's output and exit status on the first run, before cleanup or
log display. Never pipe a check into `tail`, `head` or `grep`: the pipe returns
their status, so a failed check looks passed. Use
`log=$(mktemp); <check> > "$log" 2>&1; rc=$?; tail -n 20 "$log"; echo "exit=$rc log=$log"; (exit "$rc")`.
If the tail does not show the error, search that log instead of rerunning the check.
Report a check as passed only after you have seen its own zero exit status.
Record expected control failures and propagate unexpected failures through the
wrapper's exit status. Keep failure details before a shared runner
log is overwritten. Use a separate log for each direct Nx comparison.
Prefer foreground runs for unlocked checks. Every Claude Bash call that takes the
heavy lock needs `run_in_background=true` and `timeout=7200000` (ms): the limit
also counts the queue, and the default stops a job that has not started. Elsewhere
request background execution and the same timeout where supported. Keep the
command or wrapper in the tool job's foreground without a trailing `&`.
Use this Bash wrapper only for heavy work. Pass a safe command or target label
with scope, then the command and arguments. Keep credentials and sensitive
arguments out of the label.

    (( $# >= 2 )) && [[ $1 =~ [[:alnum:]] ]] || { printf 'Pass a safe check label and the command.\n' >&2; exit 2; }
    target=$1
    shift
    dir=$(git rev-parse --absolute-git-dir) || exit 1
    log=$(mktemp "$dir/test-db.XXXXXXXX" || mktemp "/tmp/mugicrew-test-db.{{.BeadID}}.XXXXXXXX") || exit 1
    printf 'log=%s\n' "$log"
    {
        printf 'head=%s target=%s PGTAP_FILES=%s PGTAP_SHARDS=%s\n' "$(git rev-parse HEAD)" "$target" "${PGTAP_FILES:-ALL}" "${PGTAP_SHARDS:-1}"
        rc=0
        time flock --verbose /tmp/mugicrew-heavy.lock "$@" || rc=$?
        printf 'done: exit=%s\n' "$rc"
    } >"$log" 2>&1
    tail -n 20 "$log"
    exit "$rc"

Keep the lock through heavy completion. Follow the same tool job by ID to its
completion notification and final status. Never poll for its wrapper marker in
a second shell. In Claude, never wait on your own background task with a shell loop:
end your turn while a tracked tool task is pending, and its completion notification
resumes you. A leftover loop keeps your finished session open. When every required
check has finished, stop your remaining background tasks by ID, cancel a pending
ScheduleWakeup, then report.

Project `--background` and `--full` detach and send no notification. Keep your turn
open with repeated foreground calls, each with `timeout=600000` (ms) in Claude, until
the native job log has `done: exit=N`:
`tools/dev-helpers/wait-for.sh --grep 'done: exit=' <log> --timeout 540`.

Record observed lock wait and total elapsed time in the existing evidence. Never
rerun just to collect timing.
On resume, check the job ID first. Rejoin a running check. Then check `test-db.*`
logs in this checkout's Git directory or `/tmp/mugicrew-test-db.{{.BeadID}}.*` if
it is read-only. When status is unclear, a writer on the exact log
(`lsof -nP -- "$log"` if available) shows activity. Silence or no visible writer
does not prove exit. Confirm the prior attempt stopped before repeating.
Cancel only your own job by ID. Never poll by process name or kill by command pattern.
For long commands with nested waits, give the outer `exec` more time than
the inner `write_stdin` (e.g. 60 s outside, 55 s inside). If the outer call
yields, use `wait` on the same cell with a long interval.
When planning checks, read `verification_checks` (`bd show <id> --json`) on this
bead and its relevant siblings, including closed Conflicts. If a cited report lacks a
result, check its owner and look for updates in its repository before a
costly rerun (`git log -5 --all -- <record-path>`). Verify the original result.
Require the tested HEAD, command, scope and successful final exit. Match the inputs and
environment, plus the tree and base for a combined run. If HEAD moved,
compare the diff and the target's inputs, including dependencies, fixtures,
runner and environment. Reuse only proven unchanged checks. Cite the original
receipt, tested revision and why it still applies to the current HEAD.
Rerun if uncertain or if fresh execution on this revision is required.
{{if or .Combined .DeferredSuite -}}
Reuse a combined suite only on the identical Git tree with matching scope
and base. A different tree requires a fresh combined run by its owner.
A Conflict receipt is evidence for that owner to check, not combined proof.
{{end -}}
An interrupted log leaves verification pending.

{{if eq .VerificationRepo "caselaw-libs-angular" -}}
- CaseLaw Angular libraries: follow `libs/storybook-host/README.md`. For a
  focused run from the repository root, leave `CI` unset. Set `storybook_url`
  to your worktree's verified loopback URL and `story_file_pattern` to the
  repo-relative path of the affected `.stories.ts` file.
  Build Storybook with the heavy wrapper and `pnpm nx run storybook-host:build-storybook`,
  then serve it without the lock on a free port:
  `node node_modules/http-server/bin/http-server dist/storybook-host -a 127.0.0.1 -p <port>`.
  The Nx `test-storybook` target may compile and uses fixed port 6007. Leave it to CI,
  or run it with the heavy wrapper if a local full run is required.

      TARGET_URL="${storybook_url:?set the verified local Storybook URL}" pnpm exec test-storybook \
        --config-dir libs/storybook-host/.storybook --maxWorkers 1 "${story_file_pattern:?set the story file path}"

  Pass the file path positionally. Avoid empty tag filters and `-t`. Use
  `--listTests` for discovery if needed. Confirm the actual run executed the
  intended, nonempty selection. A new local snapshot compares nothing. Run
  final `pnpm typecheck` and keep the full Storybook CI job.
{{else -}}
{{if and (ne .VerificationRepo "caselaw-corpus") (ne .VerificationRepo "caselaw-manage") -}}
- CaseLaw Project: follow `docs/agents/where-to-look.md` and its `test-run.sh`
  guidance. Use `--files` for focused specs and pgTAP (including migration
  guards), `--base <ref>` for regression proof and `--full` separately for
  affected modules that require it. Leave the full pgTAP suite to CI. On CLW
  and effort branches, never invoke Nx `test` or `test-current-schema`
  directly or pass `--skip-nx-cache`. Check the targets in `--dry-run` exist.
  Local web Playwright specs use the separate `caselaw-web-app-e2e:e2e`
  target per `docs/development/ci-conventions.md`.
{{- if eq .VerificationRepo "caselaw-project"}}
  On the final committed tree, run the static policies of the `validate-mr` job once.
  They take about 40 seconds, need no lock and stop at the first failure:

      CASELAW_CI_ROOT="$(git rev-parse --path-format=absolute --git-common-dir)/../../caselaw-ci" \
        CI_MERGE_REQUEST_DIFF_BASE_SHA="$(git merge-base origin/master HEAD)" \
        CI_MERGE_REQUEST_DIFF_HEAD_SHA="$(git rev-parse HEAD)" bash scripts/ci/consumer-checks.sh

  Keep both SHAs: without them the policies misread a merge commit.
  The same job also runs Nx targets which that script leaves out. Run them once on the
  final committed tree, for the projects you changed in any language, specs included.
  They usually take one to two minutes and need no lock:

      CI_MERGE_REQUEST_DIFF_BASE_SHA="$(git merge-base origin/master HEAD)" \
        pnpm nx run-many -t stylelint,lint,typecheck --projects=<changed projects>
      CI_MERGE_REQUEST_DIFF_BASE_SHA="$(git merge-base origin/master HEAD)" \
        pnpm nx run-many -t typescript-standards,moved-trees,responsive-css --projects=caselaw

  If no project changed, skip the first command: an empty `--projects` selects all of them.
  Without the base SHA `moved-trees` reports files that master deleted. Unit specs and a
  development build do not report type errors in specs. Leave dependent projects to CI.
  {{if .Combined}}Report a failure without editing files.{{else}}Fix a failure your branch causes and rerun. Record any other failure in the
  check evidence and continue.{{end}}
  If any check needs the install (Nx, tsc, prettier) and it is missing or stale, run
  `scripts/worktree-refresh.sh` without `flock` on the clean linked worktree before
  tracked edits. With edits already made, commit them first: the script refuses a
  dirty tree. Return `retry` for a missing install only when that
  script fails, and quote its error. Reuse valid installs
  and preserve existing edits.
  For mocked cases with relative navigation, first verify your worktree's server
  is ready. Then prefix only the focused Nx command with `E2E_TARGET=local` and
  `BASE_URL` set to its verified loopback origin. Pass a narrow filter in `--args`,
  including `--project=local` for `caselaw-web-app-e2e:e2e`.
  Use `caselaw-web-app-e2e:e2e-bdd` for BDD. For optional local controls intended
  to fail, include `--retries=0` in `--args` unless retries or retry traces are
  required. Confirm the expected assertion failed. Check for absolute URLs, inspect Nx
  dependencies and confirm selection with Playwright `--list`. This drops `serve`
  and its typecheck dependency and disables retry traces and blob reports by
  default. Preserve required typechecks, traces and reports.
  To serve a matching bundle for those mocked checks, import `reqHandler` from
  the worktree's `dist/apps/caselaw-web-app/server/server.mjs` into a temporary
  `node:http` listener bound to `127.0.0.1` on a free port. Open it as
  `http://localhost:<port>`: the app answers 400 to a `127.0.0.1` host. If the
  bundle is missing or stale, build it with the heavy wrapper and the cacheable CI
  command `pnpm nx run caselaw-web-app:build-ng:development --source-map=false`.
  For an allowed Angular watch with ephemeral-port support, use the existing heavy wrapper with
  `timeout --foreground -k 30s 10m env PORT=0 pnpm exec nx run caselaw-web-app:serve --host=127.0.0.1 --output-style=stream`.
  Confirm HTTP readiness at the listener owned by your worktree's serve process,
  even if the log is quiet or colored.
  Use the designated runner and inputs for live, fixed-endpoint, incompatible
  fixture, full and pinned checks.
{{- end}}
  For explicit exclusions in a shared spec, filter those exact cases and verify
  the selection with `--list`. A tag or previous failure alone never authorizes
  an exclusion.
  If the helper cannot run a required check, use another documented runner only
  when authorized for this worktree under the existing guard rules. Otherwise
  record the verification gap. Lint only changed projects and follow repository
  policy for CI build checks. Skip empty selections,
  identify any missing coverage and run only the relevant mapped checks.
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
  A CI unit mapping alone does not require every local suite. For Corpus PACER
  Go changes use `bash scripts/test-corpus-go.sh connect` and the affected
  integration service. The module script already runs vet, tests and build.
  Where it applies, run Corpus `make check-repeatable-not-deleted` before SQL runs.
  For Corpus SQL feedback (including Critique fixes and rebases), export
  `PGTAP_FILES` with the affected filenames before calling the wrapper.
  Group compatible files for one revision in one run. Keep the red run, but skip
  a separate green run when this effort's required final run covers those files
  on identical inputs. Self-review and required fresh gates still apply.
  Run the focused Compose runner with
  `--up api-db --run pgtap` under the same heavy lock. Omitting the list
  runs all files. `make test-db` still starts six services with a short list.
  Only the owner of required final SQL integration should
  `export PGTAP_FILES=ALL PGTAP_SHARDS=3` in a subshell before invoking
  the wrapper with label `corpus-full-sql` and command `make test-db`. Record it as
  `make test-db` with shard count, scope and final exit. Preserve any parallel
  failure. Use a serial control only to investigate a specific failure.
  Only exit 75 with "timed out waiting for the local Corpus test slot"
  identifies the runner's slot timeout. Diagnose other exits from the log.
{{end -}}
{{if eq .VerificationRepo "caselaw-manage" -}}
- Manage: follow CLAUDE.md for affected web specs, required final validation
  and disposable database checks. If a required result is missing, report
  that specific verification gap. Keep test-pg, review-app Hurl and types/upgrade,
  node-validate, flux-bundle-validate and browser-e2e checks pending until the
  relevant Manage CI job has run on the required revision.
{{else if not .VerificationRepo -}}
- Manage: use affected Nx targets with the repository cache for local work.
  Check both consumers and changed libraries. Keep the mandated CI flags in CI.
{{end}}{{end}}

Under local resource pressure, opt into `TEST_RUN_BASE_SERIAL=1` for paired
`test-run.sh --base` runs. For supported Nx commands, `--parallel=1` limits Nx
tasks only. Use Node's `--test-concurrency` only with a repository-approved direct
`node --test` command.
{{- end}}

{{define "verification-repair" -}}
## Hand off failed verification

Put the evidence in your result's `detail`. Franky records it on {{.BeadID}}.
Name the retained effort commit, the failed or missing check, the command and
observed result or log, and the next action and its owner. Read the existing
verification comments and retained work before repeating a check or filing work.

- Before a broad baseline rerun or a new repair Signal, compare the failing
  assertion and its history with mainline. {{if and .Base (not .Combined)}}Keep the pinned Base. If
  it lacks a required upstream fix, cite the commit and evidence and follow the
  separate technical repair instructions below.{{else}}If the Checkpoint lacks a required
  upstream fix, report `behind-mainline` with the commit and evidence.{{end}} A pass
  on a different assertion cannot replace the required final branch check.
- Repair local failures here first. Use native `retry` only if resuming later is necessary.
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
  `{"build_result":"hold","cause":"technical-repair","repair":"<signal-or-checkpoint-id>","detail":"<blocker, repair ID, blocked consumer and next action on the first line, then evidence>"}`.
  For a repair delivered through a specific Signal or Checkpoint, include
  `"repair":"<its id>"` in the same JSON. Only name the prerequisite that
  actually fixes this consumer. A closed Signal alone proves no delivery.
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
