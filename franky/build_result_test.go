package franky

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
)

const verifiedHead = "0123456789abcdef0123456789abcdef01234567"

func verifiedLine(extra string) string {
	return `{"build_result":"verified","head":"` + verifiedHead + `","checks":[{"name":"c","status":"passed","evidence":"ok"}],"build_check":{"status":"passed","evidence":"ok"},"full_suite":{"status":"passed","evidence":"ok"},` + extra + `"self_review":{"status":"passed","evidence":"ok"}}`
}

func TestOptionalRepairPreservesHold(t *testing.T) {
	for raw, want := range map[string]string{`"fix-1"`: "fix-1", `"fix-1 "`: "", `{}`: "", `"-q"`: ""} {
		got, err := parseBuildResult(`{"build_result":"hold","cause":"technical-repair","detail":"hold for fix","repair":` + raw + `}`)
		if err != nil || got.Status != "hold" || got.Repair != want {
			t.Fatal(raw, got, err)
		}
	}
}

func TestBuildHandoffRequiresAcceptedVerificationAndPublication(t *testing.T) {
	withHandoff := verifiedLine(`"handoff":{"head":"invented revision","verification":"invented checks","next":"Review the query plan","owner":"ws-review"},`)
	for _, tc := range []struct {
		name         string
		line         string
		critique     bool
		stale        bool
		publishFails bool
		commentFails bool
		wantHandoff  bool
		wantNext     bool
	}{
		{name: "accepted Build", line: withHandoff, wantHandoff: true, wantNext: true},
		{name: "accepted Critique", line: withHandoff, critique: true, wantHandoff: true, wantNext: true},
		{name: "legacy result", line: verifiedLine(""), wantHandoff: true},
		{name: "malformed optional handoff", line: verifiedLine(`"handoff":{"next":["bad type"]},`), wantHandoff: true},
		{name: "stale verification", line: withHandoff, stale: true},
		{name: "failed close", line: withHandoff, publishFails: true},
		{name: "comment write fails without blocking close", line: withHandoff, commentFails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := openBuild()
			if tc.critique {
				b.Kind = contract.KindCritique
			}
			f := cpGraph(t, false, b)
			if tc.publishFails {
				f.FailOn("Batch", b.ID, errors.New("publication unavailable"))
			}
			if tc.commentFails {
				f.FailOn("AddComment", b.ID, errors.New("comment unavailable"))
			}
			prev := integrateVerifiedBuild
			t.Cleanup(func() { integrateVerifiedBuild = prev })
			integrateVerifiedBuild = func(_ bd.Bead, _ string, head string) error {
				if head != verifiedHead {
					t.Fatalf("integration head = %q, want %q", head, verifiedHead)
				}
				if tc.stale {
					return git.ErrVerificationStale
				}
				return nil
			}
			wantOpen := tc.stale || tc.publishFails
			err := (buildAttempt{started: b}).completeBuild(nil, b, tc.line)
			if gotOpen := f.Bead(b.ID).Open(); gotOpen != wantOpen || (err != nil) != wantOpen {
				t.Fatalf("completeBuild = %v, open = %v, want open = %v", err, gotOpen, wantOpen)
			}
			comments, err := f.Comments(b.ID)
			if err != nil {
				t.Fatal(err)
			}
			var receipts []bd.Handoff
			for _, comment := range comments {
				if raw, ok := strings.CutPrefix(comment.Text, bd.HandoffPrefix); ok {
					var h bd.Handoff
					if err := json.Unmarshal([]byte(raw), &h); err != nil {
						t.Fatal(err)
					}
					receipts = append(receipts, h)
				}
			}
			if !tc.wantHandoff {
				if len(receipts) != 0 {
					t.Fatalf("unexpected handoff: %+v", receipts)
				}
				return
			}
			if len(receipts) != 1 {
				t.Fatalf("got %d handoffs, want one", len(receipts))
			}
			h := receipts[0]
			if h.Head != verifiedHead || !strings.Contains(h.Verification, "Local coverage passed") || !strings.Contains(h.Verification, "ok") {
				t.Fatalf("receipt lacks accepted verification: %+v", h)
			}
			if tc.wantNext && (h.Next != "Review the query plan" || h.Owner != "ws-review") {
				t.Fatalf("receipt lost the follow-up: %+v", h)
			}
		})
	}
}

// A Conflict keeps its attested checks for the next owner and Review, without
// granting the Checkpoint combined proof. A refused HEAD or failed write clears nothing.
func TestConflictSavesVerificationReceipt(t *testing.T) {
	refused, down := errors.New("HEAD is not on the Checkpoint"), errors.New("metadata unavailable")
	for _, tc := range []struct {
		name                string
		verifyErr, writeErr error
	}{
		{name: "verified"},
		{name: "rejected HEAD", verifyErr: refused},
		{name: "failed write", writeErr: down},
	} {
		t.Run(tc.name, func(t *testing.T) {
			held := []string{"paused:" + bd.PausedNotBuilt, bd.ConflictUnpublishedLabel, bd.ConflictDeferredLabel, bd.VerificationIncompleteLabel}
			b := openBuild()
			b.ID, b.Kind, b.Labels = "ws-conf", contract.KindConflict, slices.Clone(held)
			f := cpGraph(t, false, b)
			f.Mutate("ws-cp", func(cp *bd.Bead) { cp.Labels = []string{bd.DeferredSuite, bd.DeferredCorpus} })
			if tc.writeErr != nil {
				f.FailOn("SetField", b.ID, tc.writeErr)
			}
			prevVerify, prevUnpublished := verifyConflictResolution, conflictUnpublished
			t.Cleanup(func() { verifyConflictResolution, conflictUnpublished = prevVerify, prevUnpublished })
			conflictUnpublished = func(bd.Bead, string) (bool, error) { return false, nil }
			verifyConflictResolution = func(_ bd.Bead, _ string, head string) error {
				if head != verifiedHead {
					t.Errorf("verified head = %q, want %q", head, verifiedHead)
				}
				return tc.verifyErr
			}

			line := strings.Replace(verifiedLine(""), `"name":"c"`, `"name":"make test-db"`, 1)
			err := (buildAttempt{started: b}).completeBuild(nil, f.Bead(b.ID), line)
			got := f.Bead(b.ID)
			want := cmp.Or(tc.verifyErr, tc.writeErr)
			if !errors.Is(err, want) {
				t.Fatalf("completeBuild = %v, want %v", err, want)
			}
			if want != nil {
				if !got.Open() || got.Metadata["verification_checks"] != nil || !slices.Equal(got.Labels, held) {
					t.Fatalf("a refused receipt must change nothing: %+v", got)
				}
				return
			}
			if got.Open() {
				t.Fatal("a verified Conflict must close")
			}
			var receipt struct {
				Head                  string
				Checks                []buildCheck
				BuildCheck, FullSuite *buildCheck
			}
			if err := json.Unmarshal(got.Metadata["verification_checks"], &receipt); err != nil {
				t.Fatal(err)
			}
			if receipt.Head != verifiedHead || len(receipt.Checks) != 1 || receipt.Checks[0].Name != "make test-db" ||
				receipt.BuildCheck == nil || receipt.FullSuite == nil || receipt.FullSuite.Status != "passed" {
				t.Fatalf("receipt = %+v", receipt)
			}
			// No suite-tree label, and the Checkpoint still owes its combined run.
			if len(got.Labels) != 0 || !f.Bead("ws-cp").HasLabel(bd.DeferredSuite) || !f.Bead("ws-cp").HasLabel(bd.DeferredCorpus) {
				t.Fatalf("a Conflict granted combined proof: %v", got.Labels)
			}
		})
	}
}

func TestVerificationReuseGuidance(t *testing.T) {
	flat := func(p string) string { return strings.Join(strings.Fields(p), " ") }
	build := flat(implementPrompt(promptArgs{BeadID: "mc-x", Checkpoint: "ws-cp"}))
	combined := flat(implementPrompt(promptArgs{BeadID: "mc-x", Checkpoint: "ws-cp", Base: "b4se", Combined: true, VerificationRepo: "caselaw-corpus"}))
	critique := flat(implementPrompt(promptArgs{BeadID: "mc-x", Checkpoint: "ws-cp", Base: "b4se", Replace: true}))
	conflict := flat(conflictPrompt(promptArgs{BeadID: "mc-c", Base: "b4se"}))
	for name, tc := range map[string]struct {
		prompt string
		pinned bool
	}{
		"build": {build, false}, "combined": {combined, false}, "pinned critique": {critique, true}, "conflict": {conflict, true},
	} {
		for _, want := range []string{
			"relevant siblings, including closed Conflicts", "git log -5 --all -- <record-path>", "Match the inputs and environment",
			"cheap checks already required", "actual effect", "never substitute a stale base",
			"check-repeatable-not-deleted", "Group compatible files", "required fresh gates still apply",
		} {
			if !strings.Contains(tc.prompt, want) {
				t.Errorf("%s prompt lacks %q", name, want)
			}
		}
		// A pinned rewrite keeps its Base. Only unpinned work may ask for a Checkpoint rebase.
		if strings.Contains(tc.prompt, "Keep the pinned Base") != tc.pinned || strings.Contains(tc.prompt, "behind-mainline") == tc.pinned {
			t.Errorf("%s prompt has the wrong missing-upstream-fix advice, pinned = %v", name, tc.pinned)
		}
	}
	for _, prompt := range []string{build, critique} {
		if !strings.Contains(prompt, "commit self-review fixes before starting checks reserved for the final tree, even in the background") {
			t.Error("final checks may start before self-review is complete")
		}
	}
	if !strings.Contains(conflict, "`verification_checks` for the next owner and Review") {
		t.Error("the Conflict prompt must explain its receipt")
	}
	if !strings.Contains(combined, "not combined proof") {
		t.Error("the combined owner must not treat a Conflict receipt as proof")
	}
	if manage := implementPrompt(promptArgs{VerificationRepo: "caselaw-manage"}); strings.Contains(manage, "check-repeatable-not-deleted") {
		t.Error("the Corpus check leaked into Manage")
	}
}

func TestParseBuildResultNoChange(t *testing.T) {
	for name, tc := range map[string]struct {
		line string
		ok   bool
	}{
		"verified with evidence":     {verifiedLine(`"no_change":{"evidence":"commit abc1234"},`), true},
		"verified without a claim":   {verifiedLine(""), true},
		"blank evidence":             {verifiedLine(`"no_change":{"evidence":" "},`), false},
		"missing evidence":           {verifiedLine(`"no_change":{},`), false},
		"unknown field in the claim": {verifiedLine(`"no_change":{"evidence":"x","why":"y"},`), false},
		"on a retry":                 {`{"build_result":"retry","cause":"local-check","detail":"d","no_change":{"evidence":"x"}}`, false},
		"on a hold":                  {`{"build_result":"hold","detail":"d","no_change":{"evidence":"x"}}`, false},
		"on behind-mainline":         {`{"build_result":"behind-mainline","detail":"d","no_change":{"evidence":"x"}}`, false},
		"overlong evidence":          {verifiedLine(`"no_change":{"evidence":"` + strings.Repeat("x", 1025) + `"},`), false},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseBuildResult(tc.line); (err == nil) != tc.ok {
				t.Fatalf("parseBuildResult err = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

func TestCombinedVerificationOnly(t *testing.T) {
	p := implementPrompt(promptArgs{BeadID: "mc-x", Checkpoint: "ws-cp", Combined: true})
	for _, instruction := range []string{"Implement the slice", "author and commit", "stage your change", "commit scoped work", "no_change", "bd close mc-x"} {
		if strings.Contains(p, instruction) {
			t.Error(instruction)
		}
	}
	for _, required := range []string{"exact current Checkpoint HEAD", "self_review", "full_suite", "Do not commit"} {
		if !strings.Contains(p, required) {
			t.Error(required)
		}
	}
}

func TestNoChangeIsOfferedToBuildsButNotToPinnedCritiqueRewrites(t *testing.T) {
	build := implementPrompt(promptArgs{BeadID: "mc-x", Checkpoint: "ws-cp"})
	verdict, report, foundAction := strings.Cut(build, "## Evidence-only completion\n")
	evidence, _, foundReport := strings.Cut(report, "If the bead remains open, end your final message with one JSON object")
	if !foundAction || strings.Count(build, `"no_change"`) != 1 {
		t.Fatal("the Build prompt must give one no_change example in the evidence-only action")
	}
	if !foundReport {
		t.Fatal("the JSON report must apply only when the bead remains open")
	}
	flatReport := strings.Join(strings.Fields(report), " ")
	for _, instruction := range []string{
		"Franky reads only the last answer",
		"end every reply with the complete current result even if unchanged",
		"An invalid result may consume the one automatic verification retry",
	} {
		if !strings.Contains(flatReport, instruction) {
			t.Errorf("result instructions missing %q", instruction)
		}
	}
	if !strings.Contains(verdict, "Keep a Critique for missing verification open and follow Evidence-only completion below") {
		t.Fatal("the verdict guidance must direct missing verification to the evidence-only action")
	}
	for _, want := range []string{
		`"no_change":{"evidence":"ws-build delivered this scope (Build: ws-build at <commit> on the Checkpoint)"}`,
		"Checkpoint tip's exact tree",
		"named sibling is closed", "<mainline>..checkpoint/ws-cp", "Preserve active holds", "`No change:`",
	} {
		if !strings.Contains(evidence, want) {
			t.Errorf("evidence-only action missing %q", want)
		}
	}
	pinned := implementPrompt(promptArgs{BeadID: "mc-x", Checkpoint: "ws-cp", Base: "b4se", Replace: true})
	if strings.Contains(pinned, "no_change") {
		t.Error("a pinned Critique rewrite must not be offered no_change")
	}
	conflict := conflictPrompt(promptArgs{BeadID: "mc-y", Base: "b4se"})
	if !strings.Contains(conflict, `"build_result":"hold"`) || !strings.Contains(conflict, "never carries `no_change`") {
		t.Error("the Conflict prompt must point to the hold report and refuse no_change")
	}
}

func TestDetailedTechnicalHold(t *testing.T) {
	detail := strings.Repeat("evidence ", 175) + "repair ws-signal"
	got, err := parseBuildResult(`{"build_result":"hold","cause":"technical-repair","detail":"` + detail + `"}`)
	if err != nil || got.Detail != detail || got.Cause != "technical-repair" {
		t.Fatal(err)
	}
	for _, line := range []string{`{"build_result":"hold","detail":"  "}`, `{"build_result":"retry","cause":"local-check","detail":"` + detail + `"}`} {
		if _, err := parseBuildResult(line); err == nil {
			t.Fatal("accepted invalid result")
		}
	}
}

func TestVerificationRepairHandoffRendersForTheOwningStage(t *testing.T) {
	for _, tc := range []struct {
		id     string
		prompt func(promptArgs) string
	}{
		{"repair-build", implementPrompt},
		{"repair-conflict", conflictPrompt},
	} {
		t.Run(tc.id, func(t *testing.T) {
			brief := tc.prompt(promptArgs{BeadID: tc.id, Checkpoint: "repair-checkpoint"})
			for _, want := range []string{
				"Franky records it on " + tc.id,
				"retained effort commit, the failed or missing check",
				"Retry cleanup discards every Draft",
				"Reuse a matching published repair",
				"mugicrew signal offshoot --from " + tc.id + " --drafted-by " + tc.id,
				"A verified hold publishes Signal Drafts only",
				`"build_result":"hold","cause":"technical-repair"`,
				"pending publication",
				"`bd show <repair-id>` after cleanup",
				"bd dep list <consumer-id> --direction=down -t blocks --json",
				"a leaf-only blocker, file with `--order none`",
				"Preserve any manual hold",
			} {
				if !strings.Contains(brief, want) {
					t.Errorf("rendered brief lacks %q", want)
				}
			}
		})
	}
}

// The result is the last JSON object of the final message: plain, fenced, after prose,
// or spread over lines. A message whose end is anything else keeps its last line.
func TestBuildResultLineFindsTheLastObjectOfTheFinalMessage(t *testing.T) {
	plain := verifiedLine("")
	pretty := strings.NewReplacer(`,"`, ",\n  \"", `{"build_result"`, "{\n  \"build_result\"").Replace(plain)
	for name, tc := range map[string]struct {
		output string
		want   string // "" = the fallback last line
	}{
		"valid plain line, unchanged":    {"checks ran\n" + plain, plain},
		"plain line only":                {plain, plain},
		"trailing newline":               {plain + "\n\n", plain},
		"fenced json":                    {"```json\n" + plain + "\n```", plain},
		"fence without a language":       {"```\n" + plain + "\n```\n", plain},
		"prose then a fenced result":     {"All checks passed on the head.\n\n```json\n" + plain + "\n```", plain},
		"pretty-printed in a fence":      {"Done.\n```json\n" + pretty + "\n```", plain},
		"pretty-printed, no fence":       {"Done.\n" + pretty, plain},
		"the last of two objects":        {`{"build_result":"hold","detail":"first"}` + "\nthen\n" + plain, plain},
		"build_result not the first key": {`{"head":"` + verifiedHead + `","build_result":"hold","detail":"d"}`, `{"head":"` + verifiedHead + `","build_result":"hold","detail":"d"}`},
		"prose after the object":         {plain + "\nDone!", ""},
		"an object with no result":       {"see " + `{"a":1}`, ""},
		"no object at all":               {"rejected", ""},
	} {
		t.Run(name, func(t *testing.T) {
			last := lastLine(tc.output)
			want := tc.want
			if want == "" {
				want = last
			}
			if got := buildResultLine(tc.output, last); got != want {
				t.Fatalf("buildResultLine = %q, want %q", got, want)
			}
			if tc.want != "" && !strings.Contains(name, "build_result not") {
				if _, err := parseBuildResult(buildResultLine(tc.output, last)); err != nil {
					t.Fatalf("the extracted result does not parse: %v", err)
				}
			}
		})
	}
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// A schema mistake is reported by field, with the fields that are allowed, so the
// native retry can fix exactly that field.
func TestParseBuildResultNamesTheBadField(t *testing.T) {
	head := `"build_result":"verified","head":"` + verifiedHead + `","checks":[{"name":"c","status":"passed","evidence":"ok"}]`
	for name, tc := range map[string]struct {
		line string
		want string
	}{
		"reason instead of evidence":    {`{` + head + `,"build_check":{"status":"passed","reason":"tsc clean"},"full_suite":{"status":"passed","evidence":"ok"},"self_review":{"status":"passed","evidence":"ok"}}`, `build_check has unknown field "reason"; its fields are status, evidence`},
		"unknown top-level field":       {strings.Replace(verifiedLine(""), `"self_review"`, `"notes":"x","self_review"`, 1), `the Build result has unknown field "notes"`},
		"unknown field in a check":      {strings.Replace(verifiedLine(""), `"name":"c"`, `"name":"c","reason":"r"`, 1), `checks[0] has unknown field "reason"`},
		"missing evidence":              {strings.Replace(verifiedLine(""), `"full_suite":{"status":"passed","evidence":"ok"}`, `"full_suite":{"status":"passed"}`, 1), `"full_suite" needs "evidence"`},
		"missing self_review":           {`{` + head + `,"build_check":{"status":"passed","evidence":"ok"},"full_suite":{"status":"passed","evidence":"ok"}}`, `"self_review" is missing`},
		"self_review not-applicable":    {strings.Replace(verifiedLine(""), `"self_review":{"status":"passed"`, `"self_review":{"status":"not-applicable"`, 1), `"self_review" status is "not-applicable"; it must be "passed"`},
		"short head":                    {strings.Replace(verifiedLine(""), verifiedHead, "abc1234", 1), `"head" must be the full 40- or 64-character`},
		"no checks":                     {strings.Replace(verifiedLine(""), `"checks":[{"name":"c","status":"passed","evidence":"ok"}],`, "", 1), `"checks" must list at least one`},
		"retry with an unknown cause":   {`{"build_result":"retry","cause":"flaky","detail":"d"}`, `"cause" must be test-environment`},
		"hold without detail":           {`{"build_result":"hold"}`, `a hold result needs "detail"`},
		"hold with retry cause":         {`{"build_result":"hold","cause":"local-check","detail":"d"}`, `a hold result's optional "cause" must be technical-repair`},
		"retry with hold cause":         {`{"build_result":"retry","cause":"technical-repair","detail":"d"}`, `"cause" must be test-environment`},
		"unknown status":                {`{"build_result":"done"}`, `"build_result" must be verified, retry, hold or behind-mainline (got "done")`},
		"nested build_check not object": {strings.Replace(verifiedLine(""), `"build_check":{"status":"passed","evidence":"ok"}`, `"build_check":"passed"`, 1), `"build_check" must be an object`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseBuildResult(tc.line)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("parseBuildResult err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
	if _, err := parseBuildResult("rejected"); err == nil || !strings.Contains(err.Error(), "no structured Build result") {
		t.Fatalf("prose = %v, want the no-result message", err)
	}
	if _, err := parseBuildResult(verifiedLine("")); err != nil {
		t.Fatalf("a valid plain line must stay valid: %v", err)
	}
}

// The retry text states the problem, then the advice as its own sentence.
func TestWithAdviceJoinsAsASeparateSentence(t *testing.T) {
	for name, tc := range map[string]struct{ detail, advice, want string }{
		"no trailing punctuation": {"no_change evidence names nothing", " Name a sibling.", "no_change evidence names nothing. Name a sibling."},
		"trailing period":         {"the head is stale.", " Re-sync.", "the head is stale. Re-sync."},
		"trailing spaces":         {"the head is stale. ", "Re-sync.", "the head is stale. Re-sync."},
		"no advice":               {"detail", "  ", "detail"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := withAdvice(tc.detail, tc.advice); got != tc.want {
				t.Fatalf("withAdvice = %q, want %q", got, tc.want)
			}
		})
	}
}

// "Fix exactly the field named above" is only said when the error names a field.
func TestRetryAdviceForAnInvalidResultNamesAFieldOnlyWhenOneIsNamed(t *testing.T) {
	_, fieldErr := parseBuildResult(`{"build_result":"hold"}`)
	_, noResultErr := parseBuildResult("rejected")
	if got := retryAdviceFor("invalid-verification-result", fieldErr.Error()); !strings.Contains(got, "field named above") {
		t.Errorf("field error advice = %q", got)
	}
	if got := retryAdviceFor("invalid-verification-result", noResultErr.Error()); strings.Contains(got, "field named") || got == "" {
		t.Errorf("no-result advice = %q, want advice that names no field", got)
	}
}

// The backwards scan is bounded: a message ending in many unrelated objects costs a
// bounded number of decodes and keeps its last line, while a normal result still reads.
func TestBuildResultLineScanIsBounded(t *testing.T) {
	junk := strings.Repeat(`{"a":1} {`, 200)
	if got := buildResultLine(verifiedLine("")+"\n"+junk, "last line"); got != "last line" {
		t.Fatalf("junk after the result = %q, want the fallback", got)
	}
	checks := strings.Repeat(`{"name":"c","status":"passed","evidence":"ok"},`, 20)
	many := strings.Replace(verifiedLine(""), `"checks":[`, `"checks":[`+checks, 1)
	if got := buildResultLine("done\n"+many, "x"); got != many {
		t.Fatalf("a result with 21 checks was not read")
	}
}

func TestHoldKeepsLongReproductionWithoutRetry(t *testing.T) {
	for _, n := range []int{1069, 1526, 4096, 16384} {
		detail := strings.Repeat("x", n-8) + " fix now"
		r, err := parseBuildResult(`{"build_result":"hold","cause":"technical-repair","detail":"` + detail + `"}`)
		if n < 16384 && (err != nil || r.Detail != detail || r.Status != "hold" || r.Cause != "technical-repair") {
			t.Fatalf("%d: %v", n, err)
		}
		if n >= 16384 && err == nil {
			t.Fatal("unbounded hold")
		}
		if _, err := parseBuildResult(`{"build_result":"retry","cause":"local-check","detail":"` + detail + `"}`); err == nil {
			t.Fatal("retry limit changed")
		}
	}
}

// A sibling landing mid-run makes the engine reject the result, so an ordinary
// slice checks the tip itself. A pinned rewrite and a combined run must not merge.
func TestBuildPromptChecksForMovedCheckpoint(t *testing.T) {
	const check = "git merge-base --is-ancestor checkpoint/ws-cp HEAD"
	inv, err := contract.NewInvocation("mc-x", implementPrompt(promptArgs{BeadID: "mc-x", Checkpoint: "ws-cp"}))
	if err != nil {
		t.Fatal(err)
	}
	plain := strings.Join(strings.Fields(inv.Prompt), " ")
	for _, want := range []string{check, "before each heavy final check and again right before your result",
		"A hold accepts only `technical-repair` or `checkpoint-landed` there; omit `cause` from any other hold",
		" HEAD` with `git merge-base ", "then merge the tip into your effort branch in this session", "rerun the checks whose inputs changed, under the reuse rules above, and report the new HEAD",
		"start no heavy check and return `retry` with cause `local-check`"} {
		if !strings.Contains(plain, want) {
			t.Errorf("build prompt lacks %q", want)
		}
	}
	if strings.Contains(plain, "MAINLINE") {
		t.Error("build prompt keeps an unfilled mainline token")
	}
	for _, a := range []promptArgs{{BeadID: "mc-x", Checkpoint: "ws-cp", Base: "b4se", Replace: true}, {BeadID: "mc-x", Checkpoint: "ws-cp", Combined: true}} {
		if strings.Contains(implementPrompt(a), check) {
			t.Errorf("prompt for %+v must not tell the worker to merge the tip", a)
		}
	}
}

// validate-mr's static policies failed MRs that had passed Build and Review.
func TestBuildPromptRunsStaticPolicies(t *testing.T) {
	const cmd = "bash scripts/ci/consumer-checks.sh"
	if p := implementPrompt(promptArgs{BeadID: "mc-x", Checkpoint: "ws-cp", VerificationRepo: "caselaw-project"}); strings.Count(p, cmd) != 1 {
		t.Error("the caselaw-project prompt must name the static policies once")
	}
	for _, combined := range []bool{false, true} {
		p := implementPrompt(promptArgs{BeadID: "mc-x", Checkpoint: "ws-cp", VerificationRepo: "caselaw-project", Combined: combined})
		for _, want := range []string{"CASELAW_CI_ROOT=", `CI_MERGE_REQUEST_DIFF_BASE_SHA="$(git merge-base origin/master HEAD)"`, `CI_MERGE_REQUEST_DIFF_HEAD_SHA="$(git rev-parse HEAD)"`} {
			if !strings.Contains(p, want) {
				t.Errorf("combined=%v: the static policies lack %q", combined, want)
			}
		}
		if strings.Contains(p, "Fix a failure your branch causes") == combined {
			t.Errorf("combined=%v: only an editing effort fixes a failure", combined)
		}
	}
	for _, repo := range []string{"", "caselaw-manage", "caselaw-corpus", "caselaw-libs-angular"} {
		if strings.Contains(implementPrompt(promptArgs{BeadID: "mc-x", Checkpoint: "ws-cp", VerificationRepo: repo}), cmd) {
			t.Errorf("%q has no such script", repo)
		}
	}
}

// A focused pgTAP run has its own Postgres and uses about one core, so only
// caselaw-project's test-run.sh form is exempt from the heavy lock.
func TestFocusedPgtapNeedsNoHeavyLockOnlyInProject(t *testing.T) {
	const line = "lists only a few named pgTAP files needs\nno lock"
	for _, repo := range []string{"caselaw-project", "caselaw-corpus", "caselaw-manage", ""} {
		p := implementPrompt(promptArgs{BeadID: "mc-x", Checkpoint: "ws-cp", VerificationRepo: repo})
		if got := strings.Contains(p, line); got != (repo == "caselaw-project") {
			t.Errorf("%q: exemption present = %v", repo, got)
		}
	}
}
