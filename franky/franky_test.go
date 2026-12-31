package franky

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contexts"
	"jayulabs.org/mugicrew/contexts/contextstest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/promptguard"
)

// recordingHarness is the fake contract.Harness the handler tests dispatch through:
// it records every AFK invocation and can be made to fail. No live Claude Code.
// Mirrors zoro_test's recordingHarness.
type recordingHarness struct {
	invs []contract.Invocation
	err  error
	text string
}

func (h *recordingHarness) Run(_ contract.Ctx, inv contract.Invocation) (contract.Result, error) {
	h.invs = append(h.invs, inv)
	return contract.Result{Output: h.text}, h.err
}

func verifiedHarness(t *testing.T) *recordingHarness {
	t.Helper()
	head := strings.Repeat("a", 40)
	prev := integrateVerifiedBuild
	t.Cleanup(func() { integrateVerifiedBuild = prev })
	prevConflict := verifyConflictResolution
	t.Cleanup(func() { verifyConflictResolution = prevConflict })
	verifyConflictResolution = func(_ bd.Bead, _ string, got string) error {
		if got != head {
			t.Errorf("verified conflict head = %q, want %q", got, head)
		}
		return nil
	}
	integrateVerifiedBuild = func(_ bd.Bead, _ string, got string) error {
		if got != head {
			t.Errorf("verified head = %q, want %q", got, head)
		}
		return nil
	}
	return &recordingHarness{text: `{"build_result":"verified","head":"` + head + `","checks":[{"name":"acceptance test","status":"passed","evidence":"go test ./..."}],"build_check":{"status":"passed","evidence":"go build ./..."},"full_suite":{"status":"passed","evidence":"go test ./..."},"self_review":{"status":"passed","evidence":"completed"}}`}
}
func (h *recordingHarness) LaunchCommand(contract.Invocation) (contract.LaunchCommand, error) {
	return nil, nil
}

func (h *recordingHarness) ResumeCommand(string, bool) (contract.AgentCommand, error) {
	return contract.AgentCommand{}, nil
}

type stubCtx struct{ h contract.Harness }

func (c stubCtx) Harness() contract.Harness { return c.h }

func stubBuildCheckout(t *testing.T) {
	t.Helper()
	prev := prepareBuildBranch
	t.Cleanup(func() { prepareBuildBranch = prev })
	prepareBuildBranch = func(*buildAttempt) error { return nil }
}

// cpGraph seeds a Checkpoint "ws-cp" caused-by a Spec "ws-spec" (when withSpec) and
// the given beads, and installs it as bd's core.
func cpGraph(t *testing.T, withSpec bool, beads ...bd.Bead) *bdtest.Fake {
	t.Helper()
	stubBuildCheckout(t)
	cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open", Container: true}
	seed := []bd.Bead{cp}
	if withSpec {
		seed[0].CausedBy = "ws-spec"
		seed = append(seed, bd.Bead{ID: "ws-spec", Title: "the spec", Kind: contract.KindSpec, Status: "closed"})
	}
	return bdtest.New(t, append(seed, beads...)...)
}

func openBuild() bd.Bead {
	return bdtest.Claimed(bd.Bead{ID: "ws-build", Kind: contract.KindBuild, Parent: "ws-cp"})
}

func closeReason(f *bdtest.Fake, id string) string {
	b := f.Bead(id)
	if b.Open() {
		return "<open>"
	}
	return b.CloseReason
}

// Launch errors for every kind but surgery — build, critique and conflict are AFK.
func TestLaunchErrorsForEveryKind(t *testing.T) {
	for _, k := range []contract.Kind{contract.KindBuild, contract.KindCritique, contract.KindConflict, contract.KindReview} {
		if _, err := (Franky{}).Launch(stubCtx{&recordingHarness{}}, contract.Bead{ID: "x", Kind: k}); err == nil {
			t.Errorf("Launch of AFK kind %q must error", k)
		}
	}
}

// launchHarness hands back an agent command over the prompt it was given.
type launchHarness struct {
	recordingHarness
	inv contract.Invocation
}

func (h *launchHarness) LaunchCommand(inv contract.Invocation) (contract.LaunchCommand, error) {
	h.inv = inv
	return contract.AgentCommand{Argv: []string{"claude", inv.Prompt}}, nil
}

// Spec D4: l on a Surgery launches a session over the surgery prompt.
func TestLaunchSurgeryComposesSession(t *testing.T) {
	cpGraph(t, true, bd.Bead{ID: "ws-surg", Title: "t-ws-surg", Kind: contract.KindSurgery, Status: "in_progress", Parent: "ws-cp"})
	h := &launchHarness{}
	lc, err := Franky{}.Launch(stubCtx{h}, contract.Bead{ID: "ws-surg", Kind: contract.KindSurgery})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if _, ok := lc.(contract.AgentCommand); !ok {
		t.Fatalf("Launch must return the agent variety, got %T", lc)
	}
	if h.inv.BeadID != "ws-surg" || !strings.Contains(h.inv.Prompt, "mugicrew surgery end ws-surg") {
		t.Errorf("Launch must run the surgery prompt anchored to the Surgery, got %+v", h.inv)
	}
}

// The surgery prompt carries the idle line verbatim, the end verb with the id
// filled in, and no pivot section (Spec D4).
func TestSurgeryPromptRenders(t *testing.T) {
	p := surgeryPrompt(surgeryArgs{ID: "ws-surg", Checkpoint: "ws-cp", CheckpointTitle: "Cp title"})
	for _, want := range []string{
		"⏸ Surgery idle — /exit; enter on its row resumes it.",
		"mugicrew surgery end ws-surg",
		"bd update ws-surg --claim",
		"bd comments add ws-surg",
		"Ending: N commits → review",
		"CONTRIBUTING.md",
		"--grep='^Surgery: ws-surg$'",
		contract.DraftInstruction("ws-surg"),
		"signal-filing.md",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("surgery prompt missing %q", want)
		}
	}
	for _, bad := range []string{"pivot", "Pivot", "paused", "%!"} {
		if strings.Contains(p, bad) {
			t.Errorf("surgery prompt must not carry %q", bad)
		}
	}
	promptguard.Check(t, "surgery", p)
}

// A fresh-Checkpoint Surgery carries the opener and no context block; a joined
// one renders every block; no case has a pivot section.
func TestSurgeryPromptContextBlocks(t *testing.T) {
	fresh := surgeryPrompt(surgeryArgs{ID: "ws-surg", Checkpoint: "ws-cp", CheckpointTitle: "Cp title"})
	if !strings.Contains(fresh, "for Checkpoint ws-cp — Cp title") {
		t.Error("fresh prompt lacks the opener")
	}
	for _, absent := range []string{"as background", "Earlier Surgeries", "Open Builds", "Open Critiques"} {
		if strings.Contains(fresh, absent) {
			t.Errorf("fresh prompt must not render %q", absent)
		}
	}
	if !strings.Contains(fresh, "bd show ws-surg)\n\nA surgery spans") {
		t.Error("an empty context must leave the template's spacing untouched")
	}
	bead := func(id string) bd.Bead { return bd.Bead{ID: id, Title: "title " + id} }
	joined := surgeryPrompt(surgeryArgs{
		ID: "ws-surg", Checkpoint: "ws-cp", CheckpointTitle: "Cp title", SpecID: "ws-spec", SpecTitle: "Spec title",
		Earlier: []bd.Bead{bead("ws-s1"), bead("ws-s2")}, Builds: []bd.Bead{bead("ws-b1")}, Critiques: []bd.Bead{bead("ws-c1")},
	})
	for _, want := range []string{
		"bd show ws-spec", "Spec title", "never raise a pivot",
		"- ws-s1: title ws-s1\n- ws-s2: title ws-s2", "bd comments <id>",
		"- ws-b1: title ws-b1", "may need a rebase",
		"- ws-c1: title ws-c1", "never claim or close",
		"bd children <checkpoint-id>",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("joined prompt missing %q", want)
		}
	}
	for _, p := range []string{fresh, joined} {
		if strings.Contains(strings.ReplaceAll(p, "never raise a pivot", ""), "pivot") {
			t.Error("surgery prompt must carry no pivot section")
		}
	}
}

// surgeryContext reads the Checkpoint, its Spec, closed sibling Surgeries and
// open Builds and Critiques; the Surgery itself and closed Builds are left out.
func TestSurgeryContextFromBd(t *testing.T) {
	cpGraph(t, true,
		bd.Bead{ID: "ws-s0", Kind: contract.KindSurgery, Status: "closed", Parent: "ws-cp"},
		bd.Bead{ID: "ws-surg", Kind: contract.KindSurgery, Status: "in_progress", Parent: "ws-cp"},
		bd.Bead{ID: "ws-s2", Kind: contract.KindSurgery, Status: "in_progress", Parent: "ws-cp"},
		bd.Bead{ID: "open-build", Kind: contract.KindBuild, Status: "open", Parent: "ws-cp"},
		bd.Bead{ID: "done-build", Kind: contract.KindBuild, Status: "closed", Parent: "ws-cp"},
		bd.Bead{ID: "open-critique", Kind: contract.KindCritique, Status: "open", Parent: "ws-cp"},
		bd.Bead{ID: "done-critique", Kind: contract.KindCritique, Status: "closed", Parent: "ws-cp"})
	a, err := surgeryContext("ws-surg")
	if err != nil {
		t.Fatal(err)
	}
	if a.Checkpoint != "ws-cp" || a.SpecID != "ws-spec" || a.SpecTitle != "the spec" {
		t.Errorf("checkpoint/spec = %+v", a)
	}
	if got := bd.IDs(a.Earlier); !slices.Equal(got, []string{"ws-s0"}) {
		t.Errorf("Earlier = %v", got)
	}
	if got := bd.IDs(a.Builds); !slices.Equal(got, []string{"open-build"}) {
		t.Errorf("Builds = %v", got)
	}
	if got := bd.IDs(a.Critiques); !slices.Equal(got, []string{"open-critique"}) {
		t.Errorf("Critiques = %v", got)
	}
}

// Spec D6 over both rendered prompts: no skill call, no ADR citation,
// every crew-doc reference resolves. Build carries implement's four steps inline
// and reads tdd.md and code-review.md; conflict carries the merge-conflict steps
// inline and reads sequence-renumber.md; both read checkpoint-rules.md.
func TestFrankyPromptsSkillFree(t *testing.T) {
	b := implementPrompt(promptArgs{BeadID: "mc-x", SpecID: "ws-spec"})
	c := conflictPrompt(promptArgs{BeadID: "mc-y", Base: "deadbeef", SpecID: "ws-spec"})
	promptguard.Check(t, "build", b)
	promptguard.Check(t, "conflict", c)
	for name, tc := range map[string]struct {
		p    string
		docs []string
	}{
		"build":    {b, []string{"tdd.md", "code-review.md", "checkpoint-rules.md"}},
		"conflict": {c, []string{"sequence-renumber.md", "checkpoint-rules.md"}},
	} {
		refs := promptguard.CrewDocRefs(tc.p)
		for _, d := range tc.docs {
			if !slices.Contains(refs, d) {
				t.Errorf("%s prompt reads no crew doc %s (refs %q)", name, d, refs)
			}
		}
	}
	for _, want := range []string{"git rebase --continue", "never `git rebase --abort`", "intent"} {
		if !strings.Contains(c, want) {
			t.Errorf("conflict prompt lost merge-conflict step %q", want)
		}
	}
	// The AFK seams come from the Spec and the bead, not a user (FR 24).
	if tdd := promptguard.Docs(t)["tdd.md"]; !strings.Contains(tdd, "acceptance criteria") || !strings.Contains(tdd, "build-sliceable") {
		t.Errorf("tdd.md does not source its seams from the Spec and the bead")
	}
}

func TestFrankyPromptsScopeVerification(t *testing.T) {
	for kind, prompt := range map[string]string{
		"build":    implementPrompt(promptArgs{BeadID: "mc-build"}),
		"critique": implementPrompt(promptArgs{BeadID: "mc-critique", Base: "deadbeef"}),
		"conflict": conflictPrompt(promptArgs{BeadID: "mc-conflict", Base: "deadbeef"}),
	} {
		t.Run(kind, func(t *testing.T) {
			if strings.Count(prompt, "## Verification scope") != 1 {
				t.Fatal("prompt must include one verification scope section")
			}
			flat := strings.Join(strings.Fields(prompt), " ")
			if strings.Contains(flat, "`full_suite.status` as `deferred`") {
				t.Fatal("ordinary checks cannot defer local coverage")
			}
			for _, want := range []string{
				"Check existing runner evidence first", "Group compatible HTTP and browser scenarios on the same HEAD",
				"Keep incompatible fixtures in separate stacks", "Never share a mutable stack across worktrees", "outer `exec` more time", "same cell",
				"reproduce the failing check first", "required combined coverage once on the final tree", "only failed, missing or invalidated checks",
				"Run ordinary checks directly by default, including Corpus `make check-repository`",
				"release its lock before running focused checks", "Before a required full run, record in the check evidence", "A tool that ships only in the CI image is no reason for `retry` or `hold`", "a named job of the Merge Request pipeline runs the same check and blocks the merge. Run every other step of that script here, and the check itself if there is another way to run it",
				"`left to CI: <job>, <check>` in `full_suite.evidence`, with no entry in `checks`, and say there if your diff changes files that the check covers",
				"This does not apply to a check that the Spec or bead requires you to run, to evidence-only work, or to a missing install, image, server or access",
				"Run lightweight serving and compatible focused browser checks directly", "across test-only changes",
				"if available and its build inputs match", "hold the heavy lock only to compile, not to serve the bundle or run filters", "Broad suites and inseparable stacks stay under the lock",
				"only when the check needs the dev server itself", "`timeout --foreground -k 30s 10m pnpm exec <command>`", "without reacquiring the lock",
				"After changing app build inputs", "verify the changed behavior", "fresh browser state and assertions",
				"its listener is gone", "at once when the server process has exited", "before another heavy job", "typechecks on final inputs after any watch has stopped",
				"broad suites such as Corpus `make check` and `make -j check`",
				"`pnpm install --frozen-lockfile` without `flock`", "Use this Bash wrapper only for heavy work",
				"Capture each check's output and exit status on the first run", "the pipe returns their status, so a failed check looks passed", "only after you have seen its own zero exit status", "rc=$?; tail -n 20 \"$log\"; echo \"exit=$rc log=$log\"; (exit \"$rc\")", "Use a separate log for each direct Nx comparison",
				"never wait on your own background task with a shell loop: end your turn while a tracked tool task is pending", "stop your remaining background tasks by ID, cancel a pending ScheduleWakeup, then report", "detach and send no notification", "Cancel only your own job by ID", "Never poll by process name or kill by command pattern",
				"Run Nx `ci-tags` directly with its `bddgen` dependency", "Playwright `--list` without starting a browser or server",
				"a safe command or target label with scope", "Keep credentials and sensitive arguments out of the label",
				"(( $# >= 2 ))", "target=$1 shift", "tested HEAD, command, scope and successful final exit",
				"Reuse only proven unchanged checks", "Rerun if uncertain or if fresh execution on this revision is required",
				`time flock --verbose /tmp/mugicrew-heavy.lock "$@"`, "lock wait and total elapsed time",
				`|| rc=$? printf 'done: exit=%s\n' "$rc" } >"$log" 2>&1 tail -n 20 "$log"`, `exit "$rc"`, "done: exit=N",
				"Rejoin a running check", "`run_in_background=true` and `timeout=7200000` (ms): the limit also counts the queue",
				"Follow the same tool job by ID to its completion notification and final status", "locked build passed before serving", "Only exit 75", "under the same heavy lock",
				"test-db.XXXXXXXX", "/tmp/mugicrew-test-db.mc-" + kind + ".*", "Never poll by process name",
				"Leave CI-only checks pending", "skipped or empty runs leave required checks pending",
				"`--files`", "`--base <ref>`", "`--full` separately", "full pgTAP suite to CI",
				"fleet `scripts/validate.sh` to CI", "`.caselaw/native-service.json`",
				"On CLW and effort branches, never invoke Nx `test` or `test-current-schema` directly or pass `--skip-nx-cache`",
				"`caselaw-web-app-e2e:e2e` target per `docs/development/ci-conventions.md`",
				"filter those exact cases and verify the selection with `--list`", "A tag or previous failure alone never authorizes an exclusion",
				"when authorized for this worktree", "Otherwise record the verification gap",
				"`TEST_RUN_BASE_SERIAL=1`", "`--parallel=1` limits Nx tasks", "`--test-concurrency` only",
			} {
				if !strings.Contains(flat, want) {
					t.Errorf("prompt misses verification guidance %q", want)
				}
			}
			for _, legacy := range []string{"queue-test", "controller runs", "Run the typecheck (or build)", "the tests, the full suite", "use its owning Nx target", "/tmp/mugicrew-heavy.lock make test-db", "--output-style=static"} {
				if strings.Contains(flat, legacy) {
					t.Errorf("prompt retains blanket check guidance %q", legacy)
				}
			}
		})
	}
}

func TestFrankyLocalBrowserRecipeScope(t *testing.T) {
	projectGuidance := []string{
		"first verify your worktree's server is ready",
		"pnpm nx run-many -t stylelint,lint,typecheck --projects=<changed projects>",
		"-t typescript-standards,moved-trees,responsive-css --projects=caselaw", "do not report type errors in specs", "for the projects you changed in any language, specs included",
		"If no project changed, skip the first command", "HEAD)\" \\ pnpm nx run-many -t stylelint", "HEAD)\" \\ pnpm nx run-many -t typescript-standards",
		"E2E_TARGET=local",
		"`scripts/worktree-refresh.sh` without `flock` on the clean linked worktree before tracked edits",
		"Return `retry` for a missing install only when that script fails",
		"With edits already made, commit them first",
		"build it with the heavy wrapper and the cacheable CI command `pnpm nx run caselaw-web-app:build-ng:development --source-map=false`",
		"import `reqHandler`",
		"`dist/apps/caselaw-web-app/server/server.mjs`",
		"bound to `127.0.0.1` on a free port",
		"Open it as `http://localhost:<port>`",
		"use the existing heavy wrapper with `timeout --foreground -k 30s 10m env PORT=0 pnpm exec nx run caselaw-web-app:serve --host=127.0.0.1 --output-style=stream`",
		"Confirm HTTP readiness at the listener owned by your worktree's serve process, even if the log is quiet or colored",
		"`--retries=0` in `--args`",
	}
	for _, args := range []promptArgs{
		{VerificationRepo: "caselaw-project"},
		{VerificationRepo: "caselaw-project", Base: "deadbeef"},
		{VerificationRepo: "caselaw-project", Combined: true},
		{VerificationRepo: "caselaw-manage"},
		{VerificationRepo: "caselaw-corpus"},
		{VerificationRepo: "other"},
		{},
	} {
		prompt := strings.Join(strings.Fields(implementPrompt(args)), " ")
		for _, guidance := range projectGuidance {
			if strings.Contains(prompt, guidance) != (args.VerificationRepo == "caselaw-project") {
				t.Errorf("wrong scope for %q in %+v", guidance, args)
			}
		}
		if args.Combined && !strings.Contains(prompt, "Reuse a combined suite only on the identical Git tree") {
			t.Error("combined prompt must require evidence on the final tree")
		}
	}
	conflict := strings.Join(strings.Fields(conflictPrompt(promptArgs{Base: "deadbeef"})), " ")
	for _, guidance := range projectGuidance {
		if strings.Contains(conflict, guidance) {
			t.Errorf("%q leaked into Conflict", guidance)
		}
	}
}

// FR 31: a filed Critique may close as not needed or already fixed, with a full
// close reason.
func TestBuildPromptCritiqueMayCloseNotNeeded(t *testing.T) {
	b := implementPrompt(promptArgs{BeadID: "mc-x", Checkpoint: "ws-cp", SpecID: "ws-spec"})
	for _, want := range []string{
		"not needed or is already fixed",
		`bd close mc-x --reason "rejected: <why`,
		`bd close mc-x --reason "accepted: <what`,
		`bd close mc-x --reason "deferred: <why`,
		"relayed whole",
		`bd comments add mc-x "Rationale: <what changed and why>"`,
	} {
		if !strings.Contains(b, want) {
			t.Errorf("build prompt lacks %q", want)
		}
	}
}

func TestBuildPromptAfterLanding(t *testing.T) {
	for _, args := range []promptArgs{
		{Checkpoint: "ws-cp"}, {Checkpoint: "ws-cp", Base: "abc123", Replace: true}, {Checkpoint: "ws-cp", Combined: true},
	} {
		body := strings.Join(strings.Fields(implementPrompt(args)), " ")
		if !strings.Contains(body, "bd show ws-cp") || !strings.Contains(body, `"cause":"checkpoint-landed"`) {
			t.Error("missing landed Checkpoint handoff")
		}
		if !args.Combined && !strings.Contains(body, "no commits since the effort was cut") {
			t.Error("a committed Critique cannot use an unchanged verdict")
		}
	}
	if strings.Contains(conflictPrompt(promptArgs{}), "checkpoint-landed") {
		t.Error("a Conflict must use the integration backstop")
	}
}

func TestBuildPromptReportsVerifiedEffortBranch(t *testing.T) {
	b := implementPrompt(promptArgs{BeadID: "mc-x", Checkpoint: "ws-cp", SpecID: "ws-spec"})
	for _, want := range []string{"effort/mc-x", "git log --oneline checkpoint/ws-cp..HEAD", "Do not run `mugicrew integrate`", `"build_result":"verified"`, `"build_result":"retry"`, `"build_result":"hold"`, `"build_result":"behind-mainline"`} {
		if !strings.Contains(b, want) {
			t.Errorf("build prompt lacks %q", want)
		}
	}
}

// The prompts render with the id (and the conflict base) and carry no stray % that
// fmt.Sprintf would turn into %!(...) — guards a broken embed or a literal %.
func TestPromptsRender(t *testing.T) {
	b := implementPrompt(promptArgs{BeadID: "mc-x", SpecID: "ws-spec"})
	if !strings.Contains(b, "mc-x") || !strings.Contains(b, "bd show ws-spec") || strings.Contains(b, "%!") {
		t.Fatalf("bad build prompt render: %q", b)
	}
	c := conflictPrompt(promptArgs{BeadID: "mc-y", Base: "deadbeef", SpecID: "ws-spec"})
	if !strings.Contains(c, "mc-y") || !strings.Contains(c, "deadbeef") || !strings.Contains(c, "bd show ws-spec") || strings.Contains(c, "%!") {
		t.Fatalf("bad conflict prompt render: %q", c)
	}
	// The raise the tail keys on is a kind:pivot discovered-from this bead; the
	// retired human-label placeholder must be gone from both prompts (FR50).
	for id, p := range map[string]string{"mc-x": b, "mc-y": c} {
		for _, want := range []string{"kind:pivot", "discovered-from:" + id, "bd dep add"} {
			if !strings.Contains(p, want) {
				t.Errorf("prompt for %s must carry the pivot raise (%q)", id, want)
			}
		}
		const anchor = "bd create --type task --labels kind:critique"
		i := strings.Index(p, anchor)
		if i < 0 {
			if id == "mc-x" { // the Build prompt files Critiques; the conflict prompt does not
				t.Errorf("prompt for %s lacks the Critique create (%q)", id, anchor)
			}
		} else if n := strings.Index(p[i:], "--title"); n < 0 {
			t.Fatalf("prompt for %s: the Critique create has no --title", id)
		} else if create := p[i : i+n]; !strings.Contains(create, "--deps discovered-from:"+id) {
			t.Errorf("prompt for %s: the Critique create must carry --deps discovered-from:%s, got %q", id, id, create)
		}
		if strings.Contains(p, "bd label add") {
			t.Errorf("prompt for %s still carries the human-label placeholder", id)
		}
	}
	// FR 24: both prompts embed the shared Draft block for their own bead, and the
	// pivot creates (and build's critique) are Drafts by it.
	for id, p := range map[string]string{"mc-x": b, "mc-y": c} {
		for _, want := range []string{
			contract.DraftInstruction(id),
			"kind:pivot," + contract.DraftedBy(id) + " -s deferred",
		} {
			if !strings.Contains(p, want) {
				t.Errorf("prompt for %s missing %q", id, want)
			}
		}
	}
	if want := "kind:critique," + contract.DraftedBy("mc-x") + " -s deferred"; !strings.Contains(b, want) {
		t.Errorf("build prompt missing %q", want)
	}
	// Build/Critique/Conflict work to the effective Spec: AMENDMENT comments override
	// (FR38); the rule lives in the checkpoint-rules Crew doc both prompts read.
	for name, p := range map[string]string{"build": b, "conflict": c} {
		if !strings.Contains(p, "effective") || !slices.Contains(promptguard.CrewDocRefs(p), "checkpoint-rules.md") {
			t.Errorf("%s prompt must work to the effective Spec from checkpoint-rules.md", name)
		}
	}
	rules := promptguard.Docs(t)["checkpoint-rules.md"]
	if !strings.Contains(rules, "AMENDMENT (") || !strings.Contains(rules, "latest wins") {
		t.Errorf("checkpoint-rules.md must explain AMENDMENT comments, latest wins")
	}
}

// Spec FR 12: external work found mid-run is an offshoot Signal by this
// bead, never an Errand.
func TestAFKPromptsFileExternalWorkAsSignal(t *testing.T) {
	for id, p := range map[string]string{
		"mc-x": implementPrompt(promptArgs{BeadID: "mc-x", SpecID: "ws-spec"}),
		"mc-y": conflictPrompt(promptArgs{BeadID: "mc-y", Base: "deadbeef"}),
	} {
		for _, want := range []string{"offshoot Signal, never an Errand", "signal-filing.md", "discovered-from " + id} {
			if !strings.Contains(p, want) {
				t.Errorf("prompt for %s missing %q", id, want)
			}
		}
	}
}

// Finishing a Build, Critique or Conflict only closes it (Spec D8, FR 32):
// Franky spawns no Review, even as the last open member — Jinbe spawns it from
// drained-Checkpoint state.
func TestFinishOnlyCloses(t *testing.T) {
	for k, want := range map[contract.Kind]string{
		contract.KindBuild: bd.BuiltReason, contract.KindCritique: bd.CompletedReason, contract.KindConflict: bd.ResolvedReason,
	} {
		b := openBuild()
		b.Kind = k
		f := cpGraph(t, false, b)
		if err := finish(b); err != nil {
			t.Fatalf("%s: finish: %v", k, err)
		}
		if got := closeReason(f, "ws-build"); got != want {
			t.Errorf("%s: closed with %q, want %q", k, got, want)
		}
		if kids, _ := bd.ChildCount("ws-cp"); kids != 1 {
			t.Errorf("%s: finish spawned a member, children = %d", k, kids)
		}
	}
}

// Spec D5, D6: a Critique with a Rationale: comment closes accepted: <it>; one
// with none closes completed; no other kind carries a reason from a comment.
func TestFinishCritiqueAcceptedWithRationale(t *testing.T) {
	b := openBuild()
	b.Kind = contract.KindCritique
	f := cpGraph(t, false, b)
	f.AddComment("ws-build", "Rationale: fixed the nil deref; declined the rename")
	if err := finish(b); err != nil {
		t.Fatal(err)
	}
	if got := closeReason(f, "ws-build"); got != "accepted: fixed the nil deref; declined the rename" {
		t.Errorf("reason = %q", got)
	}

	f2 := cpGraph(t, false, b)
	if err := finish(b); err != nil {
		t.Fatal(err)
	}
	if got := closeReason(f2, "ws-build"); got != bd.CompletedReason {
		t.Errorf("no rationale: reason = %q, want completed", got)
	}
}

func TestFinishNonCritiqueIgnoresRationale(t *testing.T) {
	for _, k := range []contract.Kind{contract.KindBuild, contract.KindConflict} {
		b := openBuild()
		b.Kind = k
		f := cpGraph(t, false, b)
		f.AddComment("ws-build", "Rationale: should be ignored")
		if err := finish(b); err != nil {
			t.Fatal(err)
		}
		want := bd.BuiltReason
		if k == contract.KindConflict {
			want = bd.ResolvedReason
		}
		if got := closeReason(f, "ws-build"); got != want {
			t.Errorf("%s: reason %q, want close %q", k, got, want)
		}
	}
}

// Roll-forward idempotency: a re-dispatch after the close already happened (bead
// re-read as closed) is a no-op — no double close, so a Critique's reason stands.
func TestFinishClosedBeadIsNoOp(t *testing.T) {
	for _, k := range []contract.Kind{contract.KindBuild, contract.KindCritique} {
		b := openBuild()
		b.Kind = k
		f := cpGraph(t, false, b)
		f.AddComment("ws-build", "Rationale: x")
		f.Mutate("ws-build", func(b *bd.Bead) { b.Status, b.CloseReason = "closed", "first close" })
		closed := f.Bead("ws-build")
		if err := finish(closed); err != nil {
			t.Fatalf("%s: finish: %v", k, err)
		}
		if got := closeReason(f, "ws-build"); got != "first close" {
			t.Errorf("%s: a closed bead must be left alone, reason now %q", k, got)
		}
	}
}

// Run(build) forks the implement agent then drives the tail through to the close.
// A Rollback successor's parent is caused-by the Rollback, not a Spec: the prompt
// carries the Spec SpecOf resolves through it (Spec Decision 6).
func TestRunBuildForksThenCloses(t *testing.T) {
	f := cpGraph(t, true, openBuild())
	const grant = "Operator approved the keyed dev readback after current-head CI."
	if err := f.AddComment("ws-spec", grant); err != nil {
		t.Fatal(err)
	}
	h := verifiedHarness(t)

	if err := (Franky{}).Run(stubCtx{h}, contract.Bead{ID: "ws-build", Kind: contract.KindBuild}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(h.invs) != 1 || h.invs[0].BeadID != "ws-build" || !strings.Contains(h.invs[0].Prompt, "ws-build") {
		t.Fatalf("build must fork the implement agent anchored to the bead, got %v", h.invs)
	}
	prompt := h.invs[0].Prompt
	for _, id := range []string{"ws-build", "ws-cp", "ws-spec"} {
		if !strings.Contains(prompt, "`bd show "+id+"` and `bd comments "+id+" --json`") {
			t.Errorf("build prompt must point to the body, Notes and comments of %s", id)
		}
	}
	if strings.Contains(prompt, grant) {
		t.Error("the grant must be read from the graph in session, outside process arguments")
	}
	if got := closeReason(f, "ws-build"); got != bd.BuiltReason {
		t.Errorf("build must close itself built, got %q", got)
	}
}

func TestFrankyVerificationAdviceForSpec(t *testing.T) {
	ctxRepo(t, "")
	const (
		project  = "CaseLaw Project:"
		platform = "CaseLaw Platform:"
		corpus   = "CaseLaw Ingest and Corpus:"
		manage   = "Manage:"
		story    = "CaseLaw Angular libraries:"
	)
	library := []string{"context:caselaw-libs-angular", "repo:caselaw-libs-angular"}
	fallback := []string{project, platform, corpus, manage}
	for _, tc := range []struct {
		name   string
		kind   contract.Kind
		labels []string
		want   []string
	}{
		{"library-build", contract.KindBuild, library, []string{story}},
		{"library-critique", contract.KindCritique, library, []string{story}},
		{"library-stamp", contract.KindBuild, []string{"context:other", "repo:caselaw-libs-angular"}, []string{story}},
		{"native-project", contract.KindBuild, []string{"context:caselaw-project", "repo:caselaw-libs-angular"}, []string{project}},
		{"native-corpus", contract.KindBuild, []string{"context:caselaw-corpus", "repo:caselaw-libs-angular"}, []string{corpus}},
		{"manage", contract.KindBuild, []string{"context:other", "repo:caselaw-manage"}, []string{manage}},
		{"unknown", contract.KindBuild, []string{"context:caselaw-libs-angular", "repo:other"}, fallback},
		{"unlabelled", contract.KindBuild, []string{}, fallback},
		{"no-spec", contract.KindBuild, nil, fallback},
		{"conflict", contract.KindConflict, library, fallback},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := openBuild()
			b.Kind = tc.kind
			if b.Kind == contract.KindConflict {
				b.Description = "Base: cafef00d\n"
			}
			f := cpGraph(t, tc.labels != nil, b)
			if tc.labels != nil {
				f.Mutate("ws-spec", func(s *bd.Bead) { s.Labels = tc.labels })
			}
			h := verifiedHarness(t)
			if err := (Franky{}).Run(stubCtx{h}, contract.Bead{ID: b.ID, Kind: b.Kind}); err != nil {
				t.Fatal(err)
			}
			if len(h.invs) != 1 {
				t.Fatalf("expected one worker prompt, got %d", len(h.invs))
			}
			prompt := h.invs[0].Prompt
			t.Logf("worker prompt: %d bytes", len(prompt))
			for _, section := range []string{project, platform, corpus, manage, story} {
				if strings.Contains(prompt, section) != slices.Contains(tc.want, section) {
					t.Errorf("unexpected presence or absence of %q", section)
				}
			}
			if slices.Contains(tc.want, story) {
				for _, want := range []string{
					`TARGET_URL="${storybook_url:?set the verified local Storybook URL}" pnpm exec test-storybook`,
					`--config-dir libs/storybook-host/.storybook --maxWorkers 1 "${story_file_pattern:?set the story file path}"`,
					"--listTests", "`pnpm nx run storybook-host:build-storybook`", "nonempty selection", "pnpm typecheck", "full Storybook CI job",
				} {
					if !strings.Contains(prompt, want) {
						t.Errorf("library prompt is missing %q", want)
					}
				}
				if strings.Contains(prompt, "--browsers") {
					t.Error("variadic --browsers can consume the positional story filter")
				}
			}
		})
	}
}

// A fork failure propagates so the bead stays open (not closed) — the loop
// re-dispatches next tick.
func TestRunForkFailureLeavesBeadOpen(t *testing.T) {
	f := cpGraph(t, true, openBuild())
	h := &recordingHarness{err: errors.New("build session crashed")}

	if err := (Franky{}).Run(stubCtx{h}, contract.Bead{ID: "ws-build", Kind: contract.KindBuild}); err == nil {
		t.Fatal("a fork failure must propagate")
	}
	if got := f.Bead("ws-build"); !got.Open() {
		t.Errorf("a fork failure must not close the bead, got %q", got.Status)
	}
}

// A raise: the agent created (or merged into) a pivot discovered-from its bead.
// Franky raises it against the Checkpoint's Spec — the gate edges land in the
// graph and the bead closes 'pivoted:' — for the implement and conflict tails alike.
func TestRunPivotRaiseGatesCheckpointAndClosesPivoted(t *testing.T) {
	for name, b := range map[string]bd.Bead{
		"build":    openBuild(),
		"conflict": bdtest.Claimed(bd.Bead{ID: "ws-conf", Kind: contract.KindConflict, Parent: "ws-cp", Description: "Base: cafef00d\n"}),
	} {
		piv := bdtest.Draft(b.ID, bd.Bead{ID: "ws-piv", Kind: contract.KindPivot, DiscoveredFrom: []string{b.ID}})
		f := cpGraph(t, true, b, piv)

		if err := (Franky{}).Run(stubCtx{&recordingHarness{}}, contract.Bead{ID: b.ID, Kind: b.Kind}); err != nil {
			t.Fatalf("%s Run: %v", name, err)
		}
		if got := closeReason(f, b.ID); got != "pivoted: ws-piv" {
			t.Errorf("%s closed with %q, want pivoted: ws-piv", name, got)
		}
		if p := f.Bead("ws-piv"); !slices.Contains(p.Related, "ws-spec") {
			t.Errorf("%s: the pivot must relate to the Spec, got %+v", name, p)
		}
		if cp := f.Bead("ws-cp"); !slices.Contains(cp.BlockedBy, "ws-piv") {
			t.Errorf("%s: the Checkpoint must be gated on the pivot, got %v", name, cp.BlockedBy)
		}
	}
}

// The pivot raise resolves the Spec through bd.SpecOf, so a successor Checkpoint a
// Rollback caused (ADR 0048 §2) still relates its pivot to the original Spec:
// ws-cp →caused-by→ Rollback →related→ old Checkpoint →caused-by→ Spec, which no
// one-hop caused-by read would find.
func TestPivotRaiseResolvesSpecThroughRollback(t *testing.T) {
	stubBuildCheckout(t)
	piv := bdtest.Draft("ws-build", bd.Bead{ID: "ws-piv", Kind: contract.KindPivot, DiscoveredFrom: []string{"ws-build"}})
	f := bdtest.New(t,
		bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open", Container: true, CausedBy: "ws-rb"},
		bd.Bead{ID: "ws-rb", Kind: contract.KindRollback, Status: "closed", Related: []string{"ws-old"}},
		bd.Bead{ID: "ws-old", Kind: contract.KindCheckpoint, Status: "closed", Container: true, CausedBy: "ws-orig-spec"},
		bd.Bead{ID: "ws-orig-spec", Kind: contract.KindSpec, Status: "closed"},
		openBuild(), piv)
	h := &recordingHarness{}

	if err := (Franky{}).Run(stubCtx{h}, contract.Bead{ID: "ws-build", Kind: contract.KindBuild}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(h.invs) != 1 || !strings.Contains(h.invs[0].Prompt, "bd show ws-orig-spec") {
		t.Errorf("the build prompt must name the resolved Spec, got %v", h.invs)
	}
	if p := f.Bead("ws-piv"); !slices.Contains(p.Related, "ws-orig-spec") {
		t.Errorf("the pivot must relate to the resolved Spec, got %+v", p)
	}
}

// A pivot with no Spec to relate to is a loud failure: the bead stays open.
func TestRunPivotRaiseWithoutSpecFails(t *testing.T) {
	piv := bdtest.Draft("ws-build", bd.Bead{ID: "ws-piv", Kind: contract.KindPivot, DiscoveredFrom: []string{"ws-build"}})
	f := cpGraph(t, false, openBuild(), piv)
	if err := (Franky{}).Run(stubCtx{&recordingHarness{}}, contract.Bead{ID: "ws-build", Kind: contract.KindBuild}); err == nil {
		t.Fatal("a raise with no Spec must fail")
	}
	if !f.Bead("ws-build").Open() {
		t.Error("the bead must stay open")
	}
}

type landingPublisher struct {
	stubCtx
	close string
}

func (p *landingPublisher) CloseOnPublish(reason string) { p.close = reason }
func (*landingPublisher) EdgeOnPublish(contract.Edge)    { panic("unexpected conflict edge") }

func TestConflictLandingCheckBeforeModel(t *testing.T) {
	ws, kid := contextstest.Workspace(t)
	remote := t.TempDir()
	contextstest.Git(t, ws, "clone", "-q", kid, remote)
	contextstest.Git(t, kid, "remote", "add", "origin", remote)
	strategy := git.LandStrategyName
	t.Cleanup(func() { git.LandStrategyName = strategy })
	git.LandStrategyName = func() (string, error) { return git.LandStrategyGitlab, nil }
	defer git.SetGraphID("ours")()
	tip := contextstest.Git(t, kid, "rev-parse", "HEAD")
	b := bdtest.Claimed(bd.Bead{ID: "ws-conf", Kind: contract.KindConflict, Parent: "ws-cp", Description: git.BasePin(tip) + "\n" + git.TipPin(tip)})
	cp := bd.Bead{ID: b.Parent, Kind: contract.KindCheckpoint, Status: "open", Labels: []string{contextstest.Label}}
	g := bdtest.New(t, b, cp)
	if _, err := skipLandedConflict(nil, b); err == nil {
		t.Fatal("missing child must not use host")
	}
	contextstest.Git(t, kid, "switch", "-qc", git.EffortBranch(b.ID))
	contextstest.Git(t, kid, "branch", "checkpoint/ws-cp")
	if landed, err := skipLandedConflict(nil, b); err != nil || landed {
		t.Fatalf("before merge: %t %v", landed, err)
	}
	h := verifiedHarness(t)
	run := func() error { return (Franky{}).Run(stubCtx{h}, contract.Bead{ID: b.ID, Kind: b.Kind}) }
	for _, id := range []string{"foreign", "ours"} {
		contextstest.Git(t, remote, "commit", "--allow-empty", "-qm", "merge\n\nCheckpoint: ws-cp\nGraph: "+id)
		p := &landingPublisher{stubCtx: stubCtx{h}}
		err := (Franky{}).Run(p, contract.Bead{ID: b.ID, Kind: b.Kind})
		if (id == "foreign") != (err != nil) || len(h.invs) != 0 {
			t.Fatalf("%s: %v, sessions %d", id, err, len(h.invs))
		}
		if !g.Bead(b.ID).Open() || id == "ours" && p.close != bd.ContainerLandedReason || id == "foreign" && p.close != "" {
			t.Fatalf("%s: expected only our landing to hand dispatch a close, got %q", id, p.close)
		}
	}
	for _, desc := range []string{b.Description + "\nvariant: replay", git.BasePin(tip)} {
		g.Seed(b)
		g.Mutate(b.ID, func(v *bd.Bead) { v.Description = desc })
		if err := run(); err != nil || !g.Bead(b.ID).Open() {
			t.Fatalf("retired a replay or unpinned Conflict: %v", err)
		}
	}
	g.Seed(b)
	contextstest.Git(t, kid, "commit", "--allow-empty", "-qm", "effort-only rewrite")
	if err := run(); err != nil || !g.Bead(b.ID).Open() {
		t.Fatalf("preflight must leave a unique rewrite for the backstop: %v", err)
	}
	contextstest.Git(t, kid, "branch", "-f", "checkpoint/ws-cp", "HEAD")
	contextstest.Git(t, remote, "commit", "--allow-empty", "-qm", "unrelated change")
	if err := run(); err != nil || g.Bead(b.ID).CloseReason != bd.ContainerLandedReason || len(h.invs) != 0 {
		t.Fatalf("already published rewrite must not restart: %v", err)
	}
	g.Seed(b)
	if err := os.WriteFile(kid+"/dirty", []byte("uncommitted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(); err == nil || !g.Bead(b.ID).Open() {
		t.Fatal("dirty effort was retired")
	}
	if err := os.Remove(kid + "/dirty"); err != nil {
		t.Fatal(err)
	}
	g.Mutate(cp.ID, func(v *bd.Bead) { v.Labels = append(v.Labels, "paused:manual") })
	if _, err := skipLandedConflict(nil, b); err == nil || !g.Bead(b.ID).Open() {
		t.Fatal("late inherited hold ignored")
	}
	g.Seed(cp)
	g.Mutate(b.ID, func(v *bd.Bead) { v.Labels = []string{"paused:manual"} })
	if _, err := skipLandedConflict(nil, b); err == nil || !g.Bead(b.ID).Open() {
		t.Fatal("late manual hold ignored")
	}
	b.Labels = []string{"paused:manual"}
	b.Metadata = bd.Meta{"mugicrew_build_hold": []byte("{}")}
	g.Seed(b)
	if err := run(); err == nil || len(h.invs) > 0 || g.Bead(b.ID).Metadata["mugicrew_build_hold"] == nil {
		t.Fatalf("manual pause: %v", err)
	}
}

func TestRunConflictReadsBasePin(t *testing.T) {
	conf := bdtest.Claimed(bd.Bead{ID: "ws-conf", Kind: contract.KindConflict, Parent: "ws-cp", Description: "Base: cafef00d\n"})
	cpGraph(t, true, conf)
	h := verifiedHarness(t)

	if err := (Franky{}).Run(stubCtx{h}, contract.Bead{ID: "ws-conf", Kind: contract.KindConflict}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(h.invs) != 1 || !strings.Contains(h.invs[0].Prompt, "cafef00d") {
		t.Fatalf("conflict prompt must carry the Base: SHA, got %v", h.invs)
	}
	if !strings.Contains(h.invs[0].Prompt, "bd show ws-spec") {
		t.Errorf("conflict prompt must carry the SpecOf-resolved Spec, got %q", h.invs[0].Prompt)
	}
}

// A Critique carrying a Base: pin (the failed-gate-build Critique) rebases onto
// that pinned base before the test-first fix, in the one session.
func TestRunCritiqueBasePinRebasesThenFixes(t *testing.T) {
	cpGraph(t, true, bdtest.Claimed(bd.Bead{ID: "ws-crit", Kind: contract.KindCritique, Parent: "ws-cp", Description: "Base: cafef00d\ngate failed: TestX"}))
	h := verifiedHarness(t)

	if err := (Franky{}).Run(stubCtx{h}, contract.Bead{ID: "ws-crit", Kind: contract.KindCritique}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(h.invs) != 1 {
		t.Fatalf("want one session, got %v", h.invs)
	}
	p := h.invs[0].Prompt
	rebase, fix := strings.Index(p, "git rebase cafef00d"), strings.Index(p, "Test-first")
	if rebase < 0 || fix < 0 || rebase > fix {
		t.Errorf("prompt must rebase onto the pin, then fix test-first; got %q", p)
	}
}

// A Critique with no Base: pin (Usopp's finding) keeps the plain implement leg.
func TestRunCritiqueWithoutBasePinSkipsRebase(t *testing.T) {
	cpGraph(t, true, bdtest.Claimed(bd.Bead{ID: "ws-crit", Kind: contract.KindCritique, Parent: "ws-cp", Description: "a review finding"}))
	h := verifiedHarness(t)

	if err := (Franky{}).Run(stubCtx{h}, contract.Bead{ID: "ws-crit", Kind: contract.KindCritique}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(h.invs) != 1 || strings.Contains(h.invs[0].Prompt, "Rebase first") {
		t.Errorf("an unpinned Critique must not rebase, got %v", h.invs)
	}
}

// A conflict bead with no Base: pin is malformed — fail loud, fork nothing.
func TestRunConflictNoBasePinFailsLoud(t *testing.T) {
	cpGraph(t, true, bdtest.Claimed(bd.Bead{ID: "ws-conf", Kind: contract.KindConflict, Parent: "ws-cp", Description: "no pin here"}))
	h := &recordingHarness{}

	if err := (Franky{}).Run(stubCtx{h}, contract.Bead{ID: "ws-conf", Kind: contract.KindConflict}); err == nil {
		t.Fatal("a conflict bead with no Base: pin must fail loud")
	}
	if len(h.invs) != 0 {
		t.Errorf("no base → no fork, got %v", h.invs)
	}
}

// An unowned kind is a loud error, mirroring Nami.Run.
func TestRunUnknownKindErrors(t *testing.T) {
	bdtest.New(t, bd.Bead{ID: "x", Kind: contract.KindReview, Status: "open"})
	if err := (Franky{}).Run(stubCtx{&recordingHarness{}}, contract.Bead{ID: "x", Kind: contract.KindReview}); err == nil {
		t.Error("a kind Franky doesn't own must error")
	}
}

// FR49: a confirm sweep closes the bead out from under its running effort. Whether
// the fork then returns cleanly or fails, the re-read sees it closed and the tail
// is a no-op — no error, no gate edge, no second close.
func TestRunOverSweepClosedBeadIsNoOp(t *testing.T) {
	piv := bdtest.Draft("ws-build", bd.Bead{ID: "ws-piv", Kind: contract.KindPivot, DiscoveredFrom: []string{"ws-build"}})
	f := cpGraph(t, true, openBuild(), piv)
	h := &sweepHarness{f: f, recordingHarness: recordingHarness{err: errors.New("session killed")}}
	if err := (Franky{}).Run(stubCtx{h}, contract.Bead{ID: "ws-build", Kind: contract.KindBuild}); err != nil {
		t.Errorf("Run = %v, want nil (swept is done)", err)
	}
	if got := closeReason(f, "ws-build"); got != "swept" {
		t.Errorf("swept bead reason = %q, want it left as swept", got)
	}
	if cp := f.Bead("ws-cp"); len(cp.BlockedBy) != 0 {
		t.Errorf("swept bead gated the Checkpoint: %v", cp.BlockedBy)
	}
}

// sweepHarness closes the bead mid-session, as a confirm sweep would.
type sweepHarness struct {
	recordingHarness
	f *bdtest.Fake
}

func (h *sweepHarness) Run(ctx contract.Ctx, inv contract.Invocation) (contract.Result, error) {
	h.f.Mutate(inv.BeadID, func(b *bd.Bead) { b.Status, b.CloseReason = "closed", "swept" })
	return h.recordingHarness.Run(ctx, inv)
}

// surgeryEndRec fakes the git legs EndSurgery drives: the branch's commit count
// and what integrate moves onto it. The beads are a bdtest graph.
type surgeryEndRec struct {
	f                 *bdtest.Fake
	commits           int
	mine              int    // this Surgery's own trailered squashes among commits
	effort            int    // commits on effort/<id> only, that integrate moves onto the branch
	intErr            error  // integrate's failure
	branch            string // the branch counted
	integrated        bool
	sgOpenAtIntegrate bool // the Surgery was still open when integrate ran
}

// stubSurgeryEnd seeds the Surgery under its Checkpoint, plus extra children of the
// Checkpoint (earlier Surgeries, Builds), and stubs the git and integrate seams.
func stubSurgeryEnd(t *testing.T, r *surgeryEndRec, edit func(sg, cp *bd.Bead), siblings ...bd.Bead) {
	t.Helper()
	sg := bd.Bead{ID: "ws-sg", Kind: contract.KindSurgery, Status: "in_progress", Parent: "ws-cp"}
	cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open", Container: true}
	if edit != nil {
		edit(&sg, &cp)
	}
	r.f = bdtest.New(t, append([]bd.Bead{sg, cp}, siblings...)...)
	oAhead, oInt, oMine := commitsAhead, integrateSurgery, commitsByTrailer
	t.Cleanup(func() { commitsAhead, integrateSurgery, commitsByTrailer = oAhead, oInt, oMine })
	commitsByTrailer = func(_ git.Repo, base, branch, trailer string) (int, error) {
		r.branch = branch
		if trailer != "Surgery: ws-sg" {
			t.Errorf("trailer = %q", trailer)
		}
		return r.mine, nil
	}
	integrateSurgery = func(sg bd.Bead, _ git.Repo) error {
		r.integrated = true
		r.sgOpenAtIntegrate = r.f.Bead(sg.ID).Open()
		if r.intErr == nil {
			r.commits, r.mine, r.effort = r.commits+r.effort, r.mine+r.effort, 0
		}
		return r.intErr
	}
	commitsAhead = func(_ git.Repo, base, branch string) (int, error) {
		return r.commits, nil
	}
}

// state is whether Surgery and Checkpoint read open, as "sg=<reason|open> cp=<reason|open>".
func (r *surgeryEndRec) state() string {
	return "sg=" + closeReason(r.f, "ws-sg") + " cp=" + closeReason(r.f, "ws-cp")
}

// N > 0: the Surgery only closes, spawning no Review — Jinbe spawns it once the
// Checkpoint drains (Spec D8) — and the Checkpoint stays open.
func TestEndSurgeryWithCommitsOnlyCloses(t *testing.T) {
	r := &surgeryEndRec{commits: 3, mine: 3}
	stubSurgeryEnd(t, r, nil)

	if err := EndSurgery("ws-sg"); err != nil {
		t.Fatalf("EndSurgery: %v", err)
	}
	if want := "sg=ended cp=<open>"; r.state() != want {
		t.Fatalf("state = %s, want %s", r.state(), want)
	}
	if !r.sgOpenAtIntegrate {
		t.Error("the Surgery must still be open when integrate runs")
	}
	if r.branch != "checkpoint/ws-cp" {
		t.Errorf("counted %q, want checkpoint/ws-cp", r.branch)
	}
}

// N = 0: the Surgery closes abandoned, then its empty Checkpoint.
func TestEndSurgeryWithNoCommitsClosesBoth(t *testing.T) {
	r := &surgeryEndRec{}
	stubSurgeryEnd(t, r, nil)

	if err := EndSurgery("ws-sg"); err != nil {
		t.Fatalf("EndSurgery: %v", err)
	}
	const why = "abandoned: surgery ended with no commits"
	if want := "sg=" + why + " cp=" + why; r.state() != want {
		t.Fatalf("state = %s, want %s", r.state(), want)
	}
}

// A joined zero-commit Surgery closes only itself: Builds' commits ahead, or
// other children (a stacked surgery Checkpoint's earlier Surgery), keep the
// Checkpoint open (Spec D8).
func TestEndSurgeryZeroCommitsKeepsSharedCheckpoint(t *testing.T) {
	const why = "abandoned: surgery ended with no commits"
	earlier := bd.Bead{ID: "ws-sg0", Kind: contract.KindSurgery, Status: "closed", Parent: "ws-cp"}
	for name, r := range map[string]*surgeryEndRec{
		"builds ahead":    {commits: 2},
		"earlier sibling": {},
	} {
		var sibs []bd.Bead
		if name == "earlier sibling" {
			sibs = append(sibs, earlier)
		} else {
			sibs = append(sibs, bd.Bead{ID: "ws-b1", Kind: contract.KindBuild, Status: "closed", Parent: "ws-cp"})
		}
		stubSurgeryEnd(t, r, nil, sibs...)
		if err := EndSurgery("ws-sg"); err != nil {
			t.Fatalf("%s: EndSurgery: %v", name, err)
		}
		if want := "sg=" + why + " cp=<open>"; r.state() != want {
			t.Errorf("%s: state = %s, want %s", name, r.state(), want)
		}
	}
}

// surgery end integrates before it counts (Spec D8, FR 33): commits only on
// effort/<id> reach the Checkpoint and the Surgery reads as done, not empty. A
// failed integrate closes nothing.
func TestEndSurgeryIntegratesBeforeCounting(t *testing.T) {
	r := &surgeryEndRec{effort: 2}
	stubSurgeryEnd(t, r, nil)
	if err := EndSurgery("ws-sg"); err != nil {
		t.Fatalf("EndSurgery: %v", err)
	}
	if want := "sg=ended cp=<open>"; r.state() != want {
		t.Fatalf("state = %s, want %s", r.state(), want)
	}

	r = &surgeryEndRec{effort: 2, intErr: errors.New("integrate: conflict")}
	stubSurgeryEnd(t, r, nil)
	if err := EndSurgery("ws-sg"); err == nil {
		t.Error("EndSurgery = nil after a failed integrate")
	}
	if want := "sg=<open> cp=<open>"; r.state() != want {
		t.Errorf("state = %s, want %s: a failed integrate closes nothing", r.state(), want)
	}
}

// The verb refuses anything but an open Surgery under a Checkpoint, touching nothing.
func TestEndSurgeryRefusesBadBeads(t *testing.T) {
	for name, edit := range map[string]func(sg, cp *bd.Bead){
		"wrong kind":            func(sg, _ *bd.Bead) { sg.Kind = contract.KindBuild },
		"closed":                func(sg, _ *bd.Bead) { sg.Status = "closed" },
		"no parent":             func(sg, _ *bd.Bead) { sg.Parent = "" },
		"non-checkpoint parent": func(_, cp *bd.Bead) { cp.Kind = contract.KindChart },
	} {
		r := &surgeryEndRec{commits: 1, mine: 1}
		stubSurgeryEnd(t, r, edit)
		before := r.state()
		if err := EndSurgery("ws-sg"); err == nil {
			t.Errorf("%s: EndSurgery = nil, want a refusal", name)
		}
		if r.integrated || r.state() != before {
			t.Errorf("%s: a refusal must touch nothing, state %s -> %s, integrated=%v", name, before, r.state(), r.integrated)
		}
	}
}

// A read fault on the Checkpoint surfaces and closes nothing.
func TestEndSurgeryCheckpointReadFaultClosesNothing(t *testing.T) {
	r := &surgeryEndRec{commits: 1, mine: 1}
	stubSurgeryEnd(t, r, nil)
	r.f.FailOn("Show", "ws-cp", errors.New("dolt down"))
	if err := EndSurgery("ws-sg"); err == nil {
		t.Fatal("EndSurgery = nil after a failed Checkpoint read")
	}
	if want := "sg=<open> cp=<open>"; r.state() != want {
		t.Errorf("state = %s, want %s", r.state(), want)
	}
}

// A Conflict resolves on its own effort branch, cut at the Checkpoint's pinned Tip,
// and publishes the rewrite with mugicrew integrate before its bead closes (Spec
// D14, FR 13, 56).
func TestConflictPromptIntegratesEffortBranch(t *testing.T) {
	p := conflictPrompt(promptArgs{BeadID: "mc-x", Base: "b4se", SpecID: "ws-spec"})
	if !promptguard.IntegratesBeforeClose(p) {
		t.Error("conflict prompt must name mugicrew integrate before bd close")
	}
	for _, want := range []string{"effort/mc-x", "git rebase --continue", "git rebase --abort"} {
		if !strings.Contains(p, want) {
			t.Errorf("conflict prompt lacks %q", want)
		}
	}
}

// A Surgery works on its own effort branch and runs mugicrew integrate before
// surgery end; on a conflict it can't resolve it asks the human before aborting
// (Spec D14, FR 12, 56).
func TestSurgeryPromptIntegratesEffortBranch(t *testing.T) {
	p := surgeryPrompt(surgeryArgs{ID: "ws-sg"})
	if !promptguard.IntegratesBeforeClose(p) {
		t.Error("surgery prompt must name mugicrew integrate before bd close")
	}
	if i, e := strings.Index(p, "mugicrew integrate"), strings.Index(p, "mugicrew surgery end"); i < 0 || e < 0 || i > e {
		t.Error("surgery prompt must run mugicrew integrate before mugicrew surgery end")
	}
	for _, want := range []string{"effort/ws-sg", "git rebase --continue", "ask the human", "git rebase --abort"} {
		if !strings.Contains(p, want) {
			t.Errorf("surgery prompt lacks %q", want)
		}
	}
}

// Spec D1/D6 over the build and conflict prompts: the Spec and the Surgeries
// render independently, each only when present; the pivot section keys on the
// Spec alone. No render carries an empty `bd show `.
func TestPromptsIntentSource(t *testing.T) {
	sg := func(id, title string) bd.Bead { return bd.Bead{ID: id, Title: title} }
	one := []bd.Bead{sg("ws-s1", "tweak colour")}
	many := []bd.Bead{sg("ws-s1", "tweak colour"), sg("ws-s2", "abandoned idea"), sg("ws-s3", "fix gap")}
	type tc struct {
		args      promptArgs
		want, bad []string
	}
	base := promptArgs{BeadID: "mc-x", Base: "deadbeef"}
	with := func(spec string, sgs []bd.Bead) promptArgs { a := base; a.SpecID, a.Surgeries = spec, sgs; return a }
	cases := map[string]tc{
		"spec only":      {with("ws-spec", nil), []string{"bd show ws-spec", "kind:pivot,drafted-by:mc-x"}, []string{"Surgeries", "no Spec"}},
		"one surgery":    {with("", one), []string{"Surgeries on this Checkpoint", "- ws-s1: tweak colour", "as a Critique"}, []string{"pivot", "headless", "Spec this"}},
		"spec+surgery":   {with("ws-spec", one), []string{"Spec this Checkpoint implements: ws-spec", "context for work touching their commits", "- ws-s1: tweak colour", "kind:pivot,drafted-by:mc-x"}, []string{"headless"}},
		"many surgeries": {with("", many), []string{"- ws-s1: tweak colour", "- ws-s2: abandoned idea", "- ws-s3: fix gap"}, []string{"pivot", "headless"}},
		"headless":       {with("", nil), []string{"headless: there is no Spec", "as a Critique"}, []string{"pivot", "Surgeries"}},
	}
	for kind, render := range map[string]func(promptArgs) string{"build": implementPrompt, "conflict": conflictPrompt} {
		for name, c := range cases {
			p, name := render(c.args), kind+"/"+name
			for _, w := range c.want {
				if !strings.Contains(p, w) {
					t.Errorf("%s prompt missing %q", name, w)
				}
			}
			for _, bad := range append(c.bad, "%!", "<no value>") {
				if strings.Contains(p, bad) {
					t.Errorf("%s prompt must not carry %q", name, bad)
				}
			}
			if emptyShow.MatchString(p) {
				t.Errorf("%s prompt renders an empty bd show", name)
			}
			promptguard.Check(t, name, p)
		}
	}
}

// The conflict prompt keeps commit messages and their trailers, since review and
// the end rule attribute commits by trailer.
func TestConflictPromptPreservesTrailers(t *testing.T) {
	p := conflictPrompt(promptArgs{BeadID: "mc-x", Base: "deadbeef"})
	for _, w := range []string{"`Surgery: <id>`", "`Build: <id>`", "trailers"} {
		if !strings.Contains(p, w) {
			t.Errorf("conflict prompt missing %q", w)
		}
	}
}

var emptyShow = regexp.MustCompile("bd show [^a-z<]")

// A Build on a Spec-less Checkpoint with a Surgery member gets the Surgery as its
// context (Spec D6), resolved through bd.SurgeriesOf.
func TestRunImplementResolvesSurgeryWhenNoSpec(t *testing.T) {
	cpGraph(t, false, openBuild(), bd.Bead{ID: "ws-surg", Title: "t", Kind: contract.KindSurgery, Status: "closed", Parent: "ws-cp"})
	h := verifiedHarness(t)
	if err := (Franky{}).Run(stubCtx{h}, contract.Bead{ID: "ws-build", Kind: contract.KindBuild}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(h.invs) != 1 || !strings.Contains(h.invs[0].Prompt, "- ws-surg: t") || strings.Contains(h.invs[0].Prompt, "kind:pivot") {
		t.Errorf("the build prompt must carry the Surgery and no pivot, got %v", h.invs)
	}
}

// ctxRepo makes a git repo with the given .mugicrew/config.toml and chdirs into it.
func ctxRepo(t *testing.T, cfg string) {
	t.Helper()
	d := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", d).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	os.MkdirAll(d+"/.mugicrew", 0o755)
	os.WriteFile(d+"/.mugicrew/config.toml", []byte(cfg), 0o644)
	t.Chdir(d)
}

const ctxCfg = "[context.mugicrew]\npath = \"apps/mugicrew\"\n"

var ctxFocus = "\n\n" + contexts.FocusLine(map[string]string{"mugicrew": "apps/mugicrew"}, bd.Bead{Labels: []string{"context:mugicrew"}})

// ADR 0157: build, conflict and surgery prompts are the old render, plus exactly the
// focus line under a labelled container; no table or an unlabelled one changes nothing.
func TestFrankyFocusLine(t *testing.T) {
	stubBuildCheckout(t)
	run := func(label string) []string {
		cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open", Container: true, CausedBy: "ws-spec"}
		if label != "" {
			cp.Labels = []string{label}
		}
		bdtest.New(t, cp, bd.Bead{ID: "ws-spec", Kind: contract.KindSpec, Status: "closed"}, openBuild(),
			bd.Bead{ID: "ws-surg", Kind: contract.KindSurgery, Status: "in_progress", Parent: "ws-cp"})
		h := verifiedHarness(t)
		if err := (Franky{}).Run(stubCtx{h}, contract.Bead{ID: "ws-build", Kind: contract.KindBuild}); err != nil {
			t.Fatal(err)
		}
		lh := &launchHarness{}
		if _, err := (Franky{}).Launch(stubCtx{lh}, contract.Bead{ID: "ws-surg", Kind: contract.KindSurgery}); err != nil {
			t.Fatal(err)
		}
		return []string{h.invs[0].Prompt, lh.inv.Prompt}
	}
	ctxRepo(t, "")
	base := run("")
	ctxRepo(t, ctxCfg)
	if got := run("kind:checkpoint"); !slices.Equal(got, base) {
		t.Error("unlabelled container changed a prompt")
	}
	got := run("context:mugicrew")
	for i := range base {
		if got[i] != base[i]+ctxFocus {
			t.Errorf("prompt %d is not old + focus line", i)
		}
	}
}

// ADR 0157: critique and conflict runs are the old render, plus exactly the focus
// line under a labelled container; no table or an unlabelled one changes nothing.
func TestFrankyFocusLineCritiqueConflict(t *testing.T) {
	stubBuildCheckout(t)
	run := func(label string) []string {
		cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open", Container: true, CausedBy: "ws-spec"}
		if label != "" {
			cp.Labels = []string{label}
		}
		bdtest.New(t, cp, bd.Bead{ID: "ws-spec", Kind: contract.KindSpec, Status: "closed"},
			bdtest.Claimed(bd.Bead{ID: "ws-crit", Kind: contract.KindCritique, Parent: "ws-cp", Description: "a review finding"}),
			bdtest.Claimed(bd.Bead{ID: "ws-conf", Kind: contract.KindConflict, Parent: "ws-cp", Description: "Base: cafef00d\n"}))
		var out []string
		for _, b := range []contract.Bead{{ID: "ws-crit", Kind: contract.KindCritique}, {ID: "ws-conf", Kind: contract.KindConflict}} {
			h := verifiedHarness(t)
			if err := (Franky{}).Run(stubCtx{h}, b); err != nil {
				t.Fatal(err)
			}
			out = append(out, h.invs[0].Prompt)
		}
		return out
	}
	ctxRepo(t, "")
	base := run("")
	ctxRepo(t, ctxCfg)
	if got := run("kind:checkpoint"); !slices.Equal(got, base) {
		t.Error("unlabelled container changed a prompt")
	}
	got := run("context:mugicrew")
	for i := range base {
		if got[i] != base[i]+ctxFocus {
			t.Errorf("prompt %d is not old + focus line", i)
		}
	}
}

// A dotted id's "." is escaped in the start-step grep, so mc-x.1 cannot match mc-xy1.
func TestSurgeryPromptEscapesDottedID(t *testing.T) {
	p := surgeryPrompt(surgeryArgs{ID: "mc-x.1", Checkpoint: "mc-x", CheckpointTitle: "t"})
	if want := `--grep='^Surgery: mc-x\.1$'`; !strings.Contains(p, want) {
		t.Errorf("surgery prompt missing %q", want)
	}
}

// A Surgery joined to a nested Checkpoint is integrated and counted in the child
// (Spec FR 25): the repo and trunk the reads take are the child's.
func TestEndSurgeryReadsAndIntegratesInTheChild(t *testing.T) {
	_, kid := contextstest.Workspace(t)
	r := &surgeryEndRec{commits: 3, mine: 3}
	stubSurgeryEnd(t, r, func(_, cp *bd.Bead) { cp.Labels = []string{contextstest.Label} })
	var got []git.Repo
	oInt, oMine := integrateSurgery, commitsByTrailer
	integrateSurgery = func(sg bd.Bead, repo git.Repo) error { got = append(got, repo); return oInt(sg, repo) }
	commitsByTrailer = func(repo git.Repo, base, branch, trailer string) (int, error) {
		got = append(got, repo)
		if base != "main" {
			t.Errorf("base = %q, want the child's trunk", base)
		}
		return oMine(repo, base, branch, trailer)
	}
	if err := EndSurgery("ws-sg"); err != nil {
		t.Fatal(err)
	}
	if want := []git.Repo{git.Repo(kid), git.Repo(kid)}; !slices.Equal(got, want) {
		t.Errorf("repos = %v, want %v", got, want)
	}
}

// A requested rebase has no failed Landing behind it: the conflict prompt carries
// the requested arm and the shared close path closes it as for any conflict.
func TestRunRequestedConflictClosesWithoutLanding(t *testing.T) {
	f := cpGraph(t, true, bdtest.Claimed(bd.Bead{ID: "ws-conf", Kind: contract.KindConflict, Parent: "ws-cp",
		Description: "requested rebase\nBase: cafef00d\nTip: t1p\nvariant: requested"}))
	h := verifiedHarness(t)
	if err := (Franky{}).Run(stubCtx{h}, contract.Bead{ID: "ws-conf", Kind: contract.KindConflict}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(h.invs) != 1 || !strings.Contains(h.invs[0].Prompt, "variant: requested") {
		t.Fatalf("prompt lacks requested arm: %v", h.invs)
	}
	if got := closeReason(f, "ws-conf"); got != bd.ResolvedReason {
		t.Errorf("want the conflict closed resolved, got %q", got)
	}
}

// A replay Conflict's prompt names the three-way merge-tree and the seed trailers,
// and tells Franky not to rebase onto the base.
func TestConflictPromptReplayArm(t *testing.T) {
	p := conflictPrompt(promptArgs{BeadID: "mc-x", Base: "b4se"})
	for _, want := range []string{"variant: replay", "git merge-tree --write-tree --merge-base=<Replay-from> b4se <Tip>",
		"Seed-trailer:", "Replayed: <Replay-from>..<Tip>", "Remnant: <id>", "ONE seed commit"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
}

// Every Franky prompt that runs mugicrew integrate carries the exit block
// spliced from the session exit constants (ADR 0328).
func TestPromptsCarryIntegrateExits(t *testing.T) {
	for name, got := range map[string]string{
		"conflict": conflictPrompt(promptArgs{BeadID: "mc-x", Base: "b4se"}),
		"surgery":  surgeryPrompt(surgeryArgs{ID: "ws-sg"}),
	} {
		// surgery nests the block under a numbered step, so compare line by line.
		for _, line := range strings.Split(contract.IntegrateExits(), "\n") {
			if !strings.Contains(got, line) {
				t.Errorf("%s prompt lacks the integrate exit line %q", name, line)
			}
		}
	}
}

// Spec FR 7–9: every committing Franky prompt (build, surgery, conflict; with and
// without a Spec or Surgeries) names the <type>(<bead-id>) commit form, and the
// conflict prompt still keeps replayed commits' messages and trailers.
func TestFrankyPromptsConventionalCommit(t *testing.T) {
	surgeries := []bd.Bead{{ID: "ws-s1", Title: "A surgery"}}
	prompts := map[string]string{
		"surgery/spec":    surgeryPrompt(surgeryArgs{ID: "ws-surg", Checkpoint: "ws-cp", SpecID: "ws-spec"}),
		"surgery/nospec":  surgeryPrompt(surgeryArgs{ID: "ws-surg", Checkpoint: "ws-cp"}),
		"build/spec":      implementPrompt(promptArgs{BeadID: "mc-x", Checkpoint: "ws-cp", SpecID: "ws-spec"}),
		"build/surgeries": implementPrompt(promptArgs{BeadID: "mc-x", Checkpoint: "ws-cp", Surgeries: surgeries}),
		"build/bare":      implementPrompt(promptArgs{BeadID: "mc-x", Checkpoint: "ws-cp"}),
		"conflict/spec":   conflictPrompt(promptArgs{BeadID: "mc-y", Base: "deadbeef", SpecID: "ws-spec"}),
		"conflict/surg":   conflictPrompt(promptArgs{BeadID: "mc-y", Base: "deadbeef", Surgeries: surgeries}),
		"conflict/bare":   conflictPrompt(promptArgs{BeadID: "mc-y", Base: "deadbeef"}),
	}
	for name, p := range prompts {
		if v := promptguard.CommitRuleViolations(p); len(v) > 0 {
			t.Errorf("%s prompt breaks the conventional-commit guard: %v", name, v)
		}
		if !strings.Contains(p, "<type>(<bead-id>): <subject>") {
			t.Errorf("%s prompt must spell out <type>(<bead-id>): <subject>", name)
		}
		if strings.HasPrefix(name, "conflict/") && !strings.Contains(p, "Keep every commit message and its trailers") {
			t.Errorf("%s prompt must keep replayed commits' messages and trailers", name)
		}
	}
}

// Spec mc-4cjq1 FR 15: a prompt that may write a numbered file points at
// crew doc sequence-number.md. The map takes every such prompt.
func TestNumberedFileWritersPointAtSequenceNumber(t *testing.T) {
	prompts := map[string]string{
		"franky build": implementPrompt(promptArgs{BeadID: "mc-x", Checkpoint: "ws-cp", SpecID: "ws-spec"}),
	}
	// The other crews' prompts are unexported embeds; read their sources.
	for name, path := range map[string]string{
		"nami charting":        "../nami/prompts/charting.md",
		"nami grilling-source": "../nami/prompts/grilling-source.md",
		"zoro pivot":           "../zoro/prompts/pivot.md",
		"sanji prototype":      "../sanji/prompts/prototype.md",
	} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		prompts[name] = string(b)
	}
	for name, p := range prompts {
		if !strings.Contains(strings.Join(strings.Fields(p), " "), "crew doc sequence-number.md") {
			t.Errorf("%s prompt does not reference crew doc sequence-number.md", name)
		}
	}
}

// A failed caused-by read is an error, not "no Spec": the build forks nothing and
// stays open for the next tick (FR 6).
func TestRunSpecReadFaultForksNothing(t *testing.T) {
	f := cpGraph(t, true, openBuild())
	f.FailOn("Edges", "ws-cp", errors.New("dolt down"))
	h := &recordingHarness{}
	if err := (Franky{}).Run(stubCtx{h}, contract.Bead{ID: "ws-build", Kind: contract.KindBuild}); err == nil {
		t.Fatal("a failed Spec read must fail the run")
	}
	if len(h.invs) != 0 || !f.Bead("ws-build").Open() {
		t.Errorf("forked %d sessions, build open = %v; want none, open", len(h.invs), f.Bead("ws-build").Open())
	}
}

// The Critique backstop runs once, before any raise or close, on the completed
// path and the pivoted path alike: a Critique Draft filed without --deps comes out
// discovered-from the Build, and its edge is written before the bead closes.
func TestTailTiesCritiquesBeforeRaiseOrClose(t *testing.T) {
	for _, pivoted := range []bool{false, true} {
		crit := bdtest.Draft("ws-build", bd.Bead{ID: "ws-crit", Kind: contract.KindCritique})
		beads := []bd.Bead{openBuild(), crit}
		if pivoted {
			beads = append(beads, bdtest.Draft("ws-build", bd.Bead{ID: "ws-piv", Kind: contract.KindPivot, DiscoveredFrom: []string{"ws-build"}}))
		}
		f := cpGraph(t, true, beads...)
		if err := (Franky{}).Run(stubCtx{verifiedHarness(t)}, contract.Bead{ID: "ws-build", Kind: contract.KindBuild}); err != nil {
			t.Fatalf("pivoted=%v Run: %v", pivoted, err)
		}
		if c := f.Bead("ws-crit"); !slices.Contains(c.DiscoveredFrom, "ws-build") {
			t.Errorf("pivoted=%v: the Critique must be discovered-from ws-build, got %+v", pivoted, c)
		}
		if f.Bead("ws-build").Open() {
			t.Errorf("pivoted=%v: the build must close", pivoted)
		}
		if !f.EdgeBeforeClose("ws-crit", "ws-build", "ws-build") {
			t.Errorf("pivoted=%v: the tie must precede the close, calls %v", pivoted, f.Calls())
		}
	}
}

// closingHarness stands in for a Critique session that closes its own bead
// (franky/prompts/build.md: "rejected:", "accepted:", "deferred:").
type closingHarness struct {
	recordingHarness
	close func()
}

func (h *closingHarness) Run(ctx contract.Ctx, inv contract.Invocation) (contract.Result, error) {
	h.close()
	return h.recordingHarness.Run(ctx, inv)
}

// A Critique session that closes its own bead still gets the backstop: dispatch
// publishes that bead's Drafts, so a kind:critique Draft filed without --deps
// must come out discovered-from the Critique.
func TestTailTiesCritiquesWhenSessionClosesItsOwnBead(t *testing.T) {
	crit := bdtest.Claimed(bd.Bead{ID: "ws-self", Kind: contract.KindCritique, Parent: "ws-cp"})
	draft := bdtest.Draft("ws-self", bd.Bead{ID: "ws-new", Kind: contract.KindCritique})
	f := cpGraph(t, true, crit, draft)
	h := &closingHarness{close: func() {
		if err := f.Close([]string{"ws-self"}, "rejected: not needed", false); err != nil {
			t.Fatal(err)
		}
	}}
	if err := (Franky{}).Run(stubCtx{h}, contract.Bead{ID: "ws-self", Kind: contract.KindCritique}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if c := f.Bead("ws-new"); !slices.Contains(c.DiscoveredFrom, "ws-self") {
		t.Errorf("the Draft must be discovered-from ws-self, got %+v", c)
	}
}

func TestCombinedVerificationResumesCorpusChecks(t *testing.T) {
	args := promptArgs{DeferredSuite: true, BeadID: "mc-verify", VerificationRepo: "caselaw-corpus"}
	if !strings.Contains(implementPrompt(args), "`deferred` and name the outstanding checks") {
		t.Fatal("intermediate legacy work must report outstanding combined checks")
	}
	args.Combined = true
	prompt := implementPrompt(args)
	if strings.Contains(prompt, "`deferred` and name the outstanding checks") {
		t.Fatal("combined owner cannot defer its own checks")
	}
	if !strings.Contains(prompt, "Rejoin a running check") || !strings.Contains(prompt, "`full_suite.status` must be `passed`") || strings.Contains(prompt, "no_change") {
		t.Fatal("combined verification must reuse the running check and require a passing suite without a code delivery claim")
	}
}

func TestCorpusParallelScope(t *testing.T) {
	const full = "export PGTAP_FILES=ALL PGTAP_SHARDS=3"
	for _, args := range []promptArgs{
		{VerificationRepo: "caselaw-corpus"},
		{VerificationRepo: "caselaw-corpus", Base: "deadbeef", DeferredSuite: true},
		{VerificationRepo: "caselaw-corpus", Combined: true},
	} {
		p := implementPrompt(args)
		if strings.Contains(p, "Reuse a combined suite only on the identical Git tree") != (args.Combined || args.DeferredSuite) {
			t.Errorf("wrong combined evidence rule for %+v", args)
		}
		if strings.Count(p, full) != 1 || !strings.Contains(p, "Only the owner of required final SQL integration") ||
			!strings.Contains(p, "${PGTAP_SHARDS:-1}") || !strings.Contains(p, "label `corpus-full-sql` and command `make test-db`") ||
			!strings.Contains(p, "--up api-db --run pgtap") || strings.Contains(p, "full pgTAP suite to CI") {
			t.Errorf("missing distinction between focused and final Corpus checks for %+v", args)
		}
	}
	for _, repo := range []string{"caselaw-manage", "caselaw-project"} {
		if strings.Contains(implementPrompt(promptArgs{VerificationRepo: repo}), full) {
			t.Errorf("Corpus sharding leaked into %s", repo)
		}
	}
}

func TestSiblingBuildsReachWorkerWithoutPlanApproval(t *testing.T) {
	ctxRepo(t, "")
	if err := exec.Command("git", "symbolic-ref", "HEAD", "refs/heads/main").Run(); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("git", "-c", "user.name=test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-qm", "base").Run(); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("git", "branch", "checkpoint/ws-cp").Run(); err != nil {
		t.Fatal(err)
	}
	spec := bd.Bead{ID: "ws-spec", Kind: contract.KindSpec, Status: "closed", Labels: []string{"context:caselaw-project"}, Description: `Acceptance IDs: AC8
Verify AC8 | local | pagination browser check passes
Verify AC8 | local | details browser check passes
Verify AC8 | local | all browser checks pass together on the final tree`}
	cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open", CausedBy: spec.ID}
	first := bd.Bead{ID: "ws-build", Kind: contract.KindBuild, Parent: cp.ID, Status: "open", Description: "AC8: pagination browser check passes"}
	sibling := first
	sibling.ID = "ws-sibling"
	sibling.Description = "AC8: details browser check passes. Combined owner after pagination: all browser checks pass together on the final tree."
	critique := bd.Bead{ID: "ws-critique", Kind: contract.KindCritique, Parent: cp.ID, Status: "open", Description: "AC8: reproduce the details browser defect"}
	f := bdtest.New(t, spec, cp, bdtest.Claimed(first), bdtest.Claimed(sibling), bdtest.Claimed(critique))
	stop := errors.New("worker reached")
	h := &recordingHarness{err: stop}
	for i, b := range []bd.Bead{first, sibling, critique} {
		if err := runImplement(stubCtx{h}, f.Bead(b.ID)); !errors.Is(err, stop) || len(h.invs) != i+1 || bd.Paused(f.Bead(b.ID)) {
			t.Fatal("implementation blocked", err)
		}
		inv := h.invs[i]
		if inv.ReadOnly || inv.BeadID != b.ID {
			t.Fatalf("wrong worker invocation for %s", b.ID)
		}
		for _, want := range []string{"bd show " + b.ID, "bd show " + spec.ID, "`test-run.sh`", "keep mandatory per-change checks", "assigned Build or Critique", "Record each assigned outcome"} {
			if !strings.Contains(inv.Prompt, want) {
				t.Errorf("%s prompt misses %q", b.ID, want)
			}
		}
		for _, row := range []string{"pagination browser check passes", "details browser check passes", "all browser checks pass together on the final tree"} {
			if strings.Contains(inv.Prompt, row) {
				t.Errorf("%s received flattened Spec row %q", b.ID, row)
			}
		}
	}
}

func TestLegacyVerificationScopeReachesWorker(t *testing.T) {
	const legacy = "AC1 local — legacy SQL assertion"
	const amended = "AC2 local — amended SQL assertion"
	for _, tc := range []struct {
		name                     string
		amend, invalid, combined bool
		want, absent             []string
	}{
		{name: "intermediate", want: []string{legacy, "`deferred` and name the outstanding checks"}, absent: []string{amended}},
		{name: "amended combined", amend: true, combined: true, want: []string{legacy, amended, "## Combined verification", "unfiltered Corpus database result", "`full_suite.status` must be `passed`"}, absent: []string{"`deferred` and name the outstanding checks"}},
		{name: "invalid mapping", invalid: true, want: []string{"Legacy check mapping needs review", "unreadable legacy checks", "`deferred` and name the outstanding checks"}, absent: []string{legacy, amended}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := openBuild()
			if tc.combined {
				b.Kind = contract.KindCritique
				b.Metadata = bd.Meta{"combined_verification": []byte(`"` + verifiedHead + `"`)}
			}
			f := cpGraph(t, true, b)
			f.Mutate("ws-spec", func(s *bd.Bead) { s.Labels = []string{"context:caselaw-corpus"} })
			a := bd.AdoptedPlan{Base: "old", Rows: "Acceptance IDs: AC1\nVerify AC1 | local | legacy SQL assertion"}
			a.Digest = a.DigestFor("ws-cp", f.Bead("ws-spec"))
			raw, err := json.Marshal(a)
			if err != nil {
				t.Fatal(err)
			}
			if tc.invalid {
				raw = []byte(`{}`)
			}
			f.Mutate("ws-cp", func(cp *bd.Bead) {
				cp.Labels = []string{bd.DeferredSuite, bd.DeferredCorpus}
				cp.Metadata = bd.Meta{bd.Adoption: raw}
			})
			if tc.amend {
				if err := f.AddComment("ws-spec", "AMENDMENT (decision)\nAcceptance IDs: AC2\nVerify AC2 | local | amended SQL assertion"); err != nil {
					t.Fatal(err)
				}
			}
			stop := errors.New("worker reached")
			h := &recordingHarness{err: stop}
			if err := runImplement(stubCtx{h}, f.Bead(b.ID)); !errors.Is(err, stop) || len(h.invs) != 1 {
				t.Fatalf("worker invocation = %d, err = %v", len(h.invs), err)
			}
			for _, want := range tc.want {
				if !strings.Contains(h.invs[0].Prompt, want) {
					t.Errorf("prompt misses %q", want)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(h.invs[0].Prompt, absent) {
					t.Errorf("prompt unexpectedly includes %q", absent)
				}
			}
		})
	}
}

func TestConflictPromptNamesChecksForAnEmptyReplay(t *testing.T) {
	flat := strings.Join(strings.Fields(conflictPrompt(promptArgs{})), " ")
	if !strings.Contains(flat, "`checks` is never empty. When the rebase had nothing to replay, list the Git commands") {
		t.Error("the Conflict prompt must say what to report when nothing was replayed")
	}
}
