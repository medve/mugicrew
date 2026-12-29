package loop

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog/eventlogtest"
	"jayulabs.org/mugicrew/liveness"
	"jayulabs.org/mugicrew/session"
)

// Errand bodies in the shapes the real graph holds (read from the live workspace,
// 2026-12-08, copied and shortened here; the live graph is never touched). A doc-fix
// Errand is free text with a quoted review note and no steps and no Check line; the
// gated ones carry the ## Steps format of crew doc errand-body.md with an [irreversible]
// marker or an Ask:.
const (
	// amw-f7b.5.11, .12, .13 and amw-yiw.15.17, .18, .19 are this shape: no Check line.
	errandDocFixFreeText = "In docs/research/gateway-candidates.md lines 79 and 84, the library is cited as libs/go/x/identity.go. " +
		"Other docs cite apps/gate/vendor/x/identity.go. Verify the real path and correct the citations.\n\n" +
		"Source: !5385 214fad37 4420029825\n> reviewer-bot: Cross-document path inconsistency, lines 79 and 84.\n" +
		"https://gitlab.example/-/merge_requests/5385#note_1\n"
	// the same fix once it carries a runnable Check, the shape the policy launches.
	errandDocFix = errandDocFixFreeText + "\n## Steps\n\n1. Correct the citations.\nDo: edit lines 79 and 84.\nCheck: grep -c 'libs/go/x/identity.go' docs/research/gateway-candidates.md prints 0.\n"
	// amw-ov7.7: a step marked [irreversible] (an unedited operator note), no Ask.
	errandIrreversible = "Initiative: CLW-3734: search\n\n## Steps\n\n" +
		"1. Start the manual job on protected master.\nDo: play the job; note the job ID.\nCheck: glab api jobs/<id> shows the name.\n" +
		"2. Post the grant note on the merged MR.   [irreversible]\nDo: post exactly the marker line as one unedited note.\nCheck: exactly one note with that marker.\n" +
		"3. Confirm the outcome without opening data.\nDo: read the job log receipts.\nCheck: six receipts.\n"
	// amw-dcy.6: an [irreversible] step whose own check is an Ask.
	errandIrreversibleAsk = "Run only after the deletion Job MR has merged.\n\n## Steps\n\n" +
		"1. Confirm the Job MR is merged.\nDo: open the MR and read its approvals.\nCheck: glab mr view prints merged.\n" +
		"2. Approve the staging data change.   [irreversible]\nDo: the data owner states explicitly that the delete may run now.\n   Ask: the owner's yes is recorded in the bead.\n"
	// amw-vqd: no marker at all, only Ask: steps (post a drafted Jira comment, wait for a ruling).
	errandAskOnly = "Two product questions unblock that grilling. The comment below is a draft the owner approves before anyone posts it.\n\n## Steps\n\n" +
		"1. Approve and post the question.\n   Do: the owner reviews the draft comment and posts it.\n      Ask: Is the comment posted?\n" +
		"2. Record the answer.\n   Do: wait for the reply.\n   Ask: Has she answered both questions?\n"
)

// errandBead is an Errand carrying the opt-in label, as the policy needs.
func errandBead(id, desc string, prio int, extra ...func(*bd.Bead)) bd.Bead {
	b := bd.Bead{ID: id, Kind: contract.KindErrand, Status: "open", Priority: prio, Created: t0, Parent: "ini", Description: desc, Labels: []string{"kind:errand", ProgressionAutoLabel}}
	for _, f := range extra {
		f(&b)
	}
	return b
}

func unlabelled(b *bd.Bead) { b.Labels = []string{"kind:errand"} }

// The gate reads the body: any [irreversible], [elevated] or [secret] step, or an Ask:
// line, needs a human; a free-text doc fix and a body with only Do/Check steps do not.
func TestHumanGateRealErrandShapes(t *testing.T) {
	for _, c := range []struct{ name, body, want string }{
		{"doc fix (f7b.5.11 shape)", errandDocFixFreeText, ""},
		{"doc fix with a Check", errandDocFix, ""},
		{"irreversible step (ov7.7 shape)", errandIrreversible, "irreversible-step"},
		{"irreversible step with an Ask (dcy.6 shape)", errandIrreversibleAsk, "irreversible-step"},
		{"Ask steps only (vqd shape)", errandAskOnly, "ask-step"},
		{"elevated step", "## Steps\n\n1. Install it.   [elevated]\nDo: sudo make install\nCheck: which x\n", "elevated-step"},
		{"secret step", "## Steps\n\n1. Store the token.   [secret]\nDo: read it hidden\nCheck: file mode\n", "secret-step"},
		{"Do and Check steps only", "## Steps\n\n1. Edit the doc.\nDo: fix line 4\nCheck: grep line 4\n", ""},
		{"prose that merely contains the word", "Do: ask the owner whether the task: rename is done. Check: grep\n", ""},
		{"empty body", "", ""},
	} {
		if got := HumanGate(errandBead("e", c.body, 2)); got != c.want {
			t.Errorf("%s: HumanGate = %q, want %q", c.name, got, c.want)
		}
	}
	if got := HumanGate(bd.Bead{Kind: contract.KindSignal, Description: errandAskOnly}); got != "" {
		t.Errorf("a Signal has no Errand gate, got %q", got)
	}
}

// Each evasion of the documented grammar the independent review found (bullets, numbering,
// emphasis, a quote mark, a space before the colon or inside the brackets, full-width
// characters, escapes, CRLF, a marker in the notes, design or acceptance criteria field)
// still gates the Errand.
func TestHumanGateSurvivesFormatEvasions(t *testing.T) {
	for _, c := range []struct {
		name string
		body string
		edit func(*bd.Bead)
		want string
	}{
		{"canonical marker", "1. Do it.   [irreversible]\nDo: x\nCheck: y\n", nil, "irreversible-step"},
		{"marker with inner space", "1. Do it.   [ irreversible ]\nDo: x\nCheck: y\n", nil, "irreversible-step"},
		{"marker with colon", "1. Do it.   [irreversible:]\nDo: x\nCheck: y\n", nil, "irreversible-step"},
		{"paren marker", "1. Do it.   (irreversible)\nDo: x\nCheck: y\n", nil, "irreversible-step"},
		{"escaped marker", "1. Do it.   \\[irreversible\\]\nDo: x\nCheck: y\n", nil, "irreversible-step"},
		{"fullwidth marker", "1. Do it.   ［irreversible］\nDo: x\nCheck: y\n", nil, "irreversible-step"},
		{"emphasised marker", "1. Do it.   **[irreversible]**\nDo: x\nCheck: y\n", nil, "irreversible-step"},
		{"upper case marker", "1. Do it.   [IRREVERSIBLE]\n", nil, "irreversible-step"},
		{"zero-width char in the marker", "1. Do it.   [irrever​sible]\n", nil, "irreversible-step"},
		{"elevated with inner space", "1. Do it.   [ elevated ]\n", nil, "elevated-step"},
		{"secret in round brackets", "1. Do it.   (secret)\n", nil, "secret-step"},
		{"canonical Ask", "1. Do it.\nDo: x\n   Ask: is it done?\n", nil, "ask-step"},
		{"bulleted Ask", "1. Do it.\nDo: x\n- Ask: is it done?\n", nil, "ask-step"},
		{"starred bullet Ask", "1. Do it.\nDo: x\n* Ask: is it done?\n", nil, "ask-step"},
		{"numbered Ask", "1. Do it.\nDo: x\n2. Ask: is it done?\n", nil, "ask-step"},
		{"numbered with paren Ask", "1. Do it.\nDo: x\n2) Ask: is it done?\n", nil, "ask-step"},
		{"bullet then number Ask", "- 2. Ask: is it done?\n", nil, "ask-step"},
		{"bold Ask", "1. Do it.\nDo: x\n**Ask:** is it done?\n", nil, "ask-step"},
		{"italic Ask", "1. Do it.\nDo: x\n_Ask_: is it done?\n", nil, "ask-step"},
		{"Ask after Do on one line", "1. Do it.\nDo: ping the owner. Ask: is it done?\n", nil, "ask-step"},
		{"quoted Ask", "1. Do it.\n> Ask: is it done?\n", nil, "ask-step"},
		{"space before colon", "1. Do it.\nAsk : is it done?\n", nil, "ask-step"},
		{"fullwidth colon", "1. Do it.\nAsk： is it done?\n", nil, "ask-step"},
		{"fullwidth letters", "1. Do it.\nＡｓｋ: is it done?\n", nil, "ask-step"},
		{"tabs and runs of spaces", "1. Do it.\n\t  Ask \t :   is it done?\n", nil, "ask-step"},
		{"CRLF Ask", "1. Do it.\r\nDo: x\r\nAsk: is it done?\r\n", nil, "ask-step"},
		{"upper case Ask", "1. Do it.\nASK: is it done?\n", nil, "ask-step"},
		{"marker only in notes", "1. Do it.\nDo: x\nCheck: y\n", func(b *bd.Bead) { b.Notes = "step 1 [irreversible]" }, "irreversible-step"},
		{"Ask only in design", "1. Do it.\nDo: x\nCheck: y\n", func(b *bd.Bead) { b.Design = "Ask: confirm with the owner" }, "ask-step"},
		{"marker only in acceptance criteria", "1. Do it.\nDo: x\nCheck: y\n", func(b *bd.Bead) { b.AcceptanceCriteria = "[secret]" }, "secret-step"},
	} {
		b := errandBead("e", c.body, 2)
		if c.edit != nil {
			c.edit(&b)
		}
		if got := HumanGate(b); got != c.want {
			t.Errorf("%s: HumanGate = %q, want %q", c.name, got, c.want)
		}
	}
}

// An Errand with no runnable Check: line has nothing to verify: it is never launched, and
// it reads awaiting a human. Check: lines are read in the same normalized form.
func TestHasCheckLine(t *testing.T) {
	for _, c := range []struct {
		name, body string
		want       bool
	}{
		{"canonical", "1. Edit.\nDo: x\nCheck: grep y\n", true},
		{"indented", "1. Edit.\n   Check: grep y\n", true},
		{"bold and bulleted", "- **Check:** grep y\n", true},
		{"space before colon", "Check : grep y\n", true},
		{"full-width colon", "Check： grep y\n", true},
		{"empty Check", "Check:\n", false},
		{"free-text doc fix (f7b.5.11 shape)", errandDocFixFreeText, false},
		{"only a Do", "1. Edit.\nDo: x\n", false},
		{"Check inside a Do line is not a Check line", "Do: edit it. Check: grep y\n", false},
		{"empty", "", false},
	} {
		if got := HasCheckLine(errandBead("e", c.body, 2)); got != c.want {
			t.Errorf("%s: HasCheckLine = %v, want %v", c.name, got, c.want)
		}
	}
}

// The Errand kind is a further opt-in: the default kinds still cover only Signals and
// Surveys, and "errand" is an allowed value.
func TestProgressionErrandIsOptIn(t *testing.T) {
	if slices.Contains(DefaultProgressionKinds, contract.KindErrand) || !slices.Contains(ProgressionKinds, contract.KindErrand) {
		t.Fatalf("defaults %v, allowed %v", DefaultProgressionKinds, ProgressionKinds)
	}
	h := newProg(t, policyOn, with(progBase, errandBead("doc", errandDocFix, 2))...)
	h.progress()
	if got := h.startedIDs(); len(got) != 0 {
		t.Fatalf("an enabled policy with default kinds started %v, want no Errand", got)
	}
	env := h.env()
	if st, ok := env.HITLStage(h.g.Bead("doc")); ok || st.Cause != "human-launch-only:kind-not-covered" {
		t.Errorf("default kinds: %+v eligible=%v", st, ok)
	}
	if p := ProgressionSetting("."); !p.Enabled || slices.Contains(p.Kinds, contract.KindErrand) {
		t.Errorf("default policy %+v", p)
	}
}

const errandOn = "concurrency = 3\n[progression]\nenabled = true\nkinds = [\"signal\", \"survey\", \"errand\"]\nmax_priority = 2\n"

// With errand covered, a labelled doc-fix Errand with a Check at P0-P2 is launched under
// the same holds, order and brief as the other kinds; one with a human step, no Check or
// no opt-in label never is, whatever its priority.
func TestProgressionLaunchesLabelledErrandsWithAChecksOnly(t *testing.T) {
	h := newProg(t, errandOn, with(progBase,
		errandBead("doc-p0", errandDocFix, 0),
		errandBead("doc-p3", errandDocFix, 3, func(b *bd.Bead) { b.Parent = "" }), // outside any Initiative: its own P3 counts
		errandBead("irrev", errandIrreversible, 0),
		errandBead("irrev-ask", errandIrreversibleAsk, 1),
		errandBead("ask", errandAskOnly, 1),
		errandBead("no-check", errandDocFixFreeText, 0),
		errandBead("no-label", errandDocFix, 0, unlabelled),
	)...)
	h.progress()
	if got := h.startedIDs(); !slices.Equal(got, []string{"doc-p0"}) {
		t.Fatalf("started %v, want the one labelled doc fix with a Check at P0, and no other Errand", got)
	}
	p := h.prompts["doc-p0"]
	stage, brief, closing := strings.Index(p, "STAGE PROMPT"), strings.Index(p, "Policy-launched session"), strings.Index(p, contract.ClosingPhrase)
	if stage < 0 || brief < stage || closing < brief || !strings.Contains(p, "Errand without a human") {
		t.Errorf("an Errand prompt is the stage prompt, the shared brief with the Errand section, then the closing line last (stage %d brief %d closing %d)", stage, brief, closing)
	}
	if b := h.g.Bead("doc-p0"); b.Status != "in_progress" || !b.HasLabel(ProgressionLaunchedLabel) {
		t.Errorf("doc-p0 = %s %v, want claimed and labelled", b.Status, b.Labels)
	}
	env := h.env()
	for id, want := range map[string]Stage{
		"irrev":     {Status: StatusAwaitingHumanDecision, Cause: "human-gate:irreversible-step"},
		"irrev-ask": {Status: StatusAwaitingHumanDecision, Cause: "human-gate:irreversible-step"},
		"ask":       {Status: StatusAwaitingHumanDecision, Cause: "human-gate:ask-step"},
		"no-check":  {Status: StatusAwaitingHumanDecision, Cause: "human-gate:no-check-line"},
		"no-label":  {Status: StatusReadyNotDispatched, Cause: "human-launch-only:no-progression-auto-label"},
		"doc-p3":    {Status: StatusReadyNotDispatched, Cause: "human-launch-only:priority-P3-over-P2"},
	} {
		st, ok := env.HITLStage(h.g.Bead(id))
		if ok || st.Status != want.Status || st.Cause != want.Cause {
			t.Errorf("%s = %+v eligible=%v, want %s %s", id, st, ok, want.Status, want.Cause)
		}
	}
}

// The opt-in label and the marker gate are two separate gates: an Errand with the label
// but a human step stays a human's, and an Errand with no human step but no label too.
func TestProgressionErrandNeedsTheLabelAndTheCleanBody(t *testing.T) {
	h := newProg(t, errandOn, with(progBase,
		errandBead("labelled-gated", errandIrreversible, 0),
		errandBead("unlabelled-clean", errandDocFix, 0, unlabelled),
	)...)
	h.progress()
	if got := h.startedIDs(); len(got) != 0 {
		t.Fatalf("started %v, want neither", got)
	}
	// Adding the label to the clean one makes it launchable, and only that one.
	if err := bd.AddLabel("unlabelled-clean", ProgressionAutoLabel); err != nil {
		t.Fatal(err)
	}
	h.progress()
	if got := h.startedIDs(); !slices.Equal(got, []string{"unlabelled-clean"}) {
		t.Errorf("started %v, want the clean Errand once labelled", got)
	}
}

// A gated Errand is awaiting-human-decision in ps --stages even with the policy off or
// the kind not covered: the marker gate is a fact about the body. An Errand with no Check
// line is a human's too once the kind is covered.
func TestStagesShowGatedErrandsAsHumanDecisions(t *testing.T) {
	for _, config := range []string{"", policyOn, errandOn} {
		h := newProg(t, config, with(progBase, errandBead("irrev", errandIrreversible, 0), errandBead("doc", errandDocFix, 0))...)
		open, _ := bd.OpenList()
		ready, _ := bd.Ready()
		_ = h
		rows := classifyStages(newProgressionEnv(ProgressionSetting("."), open, nil, false, 0), ready, open, nil, 0, nil)
		if r := stageOf(rows, "irrev"); r.Status != StatusAwaitingHumanDecision || r.Cause != "human-gate:irreversible-step" {
			t.Errorf("config %q: gated Errand = %+v", config, r.Stage)
		}
		if r := stageOf(rows, "doc"); r.Status == StatusAwaitingHumanDecision {
			t.Errorf("config %q: a doc-fix Errand with a Check is no human decision: %+v", config, r.Stage)
		}
	}
}

// A change to the Errand after the tick read it (a gated step, its Check removed, its
// opt-in label removed) rolls the claim back: the session never starts, and the bead is
// released and unlabelled.
func TestProgressionErrandChangedAfterTheClaimRollsBack(t *testing.T) {
	for _, c := range []struct {
		name, reason string
		edit         func(*bd.Bead)
	}{
		{"gains a gated step", "human-gate:irreversible-step", func(x *bd.Bead) {
			x.Description += "\n3. Approve the change.   [irreversible]\n   Ask: yes?\n"
		}},
		{"gains an Ask only in the notes", "human-gate:ask-step", func(x *bd.Bead) { x.Notes = "- Ask : is it right?" }},
		{"loses its Check", "human-gate:no-check-line", func(x *bd.Bead) { x.Description = errandDocFixFreeText }},
		{"loses its opt-in label", "human-launch-only:no-progression-auto-label", func(x *bd.Bead) { unlabelled(x) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newProg(t, errandOn, with(progBase, errandBead("doc", errandDocFix, 1))...)
			take := claimPolicyBead
			claimPolicyBead = func(b bd.Bead) (*liveness.Hold, string, error) {
				hold, token, err := take(b)
				if err == nil {
					h.g.Mutate("doc", c.edit)
				}
				return hold, token, err
			}
			h.progress()
			if got := h.startedIDs(); len(got) != 0 {
				t.Fatalf("started %v after the Errand changed under the claim", got)
			}
			if b := h.g.Bead("doc"); b.Status == "in_progress" || b.HasLabel(ProgressionLaunchedLabel) {
				t.Errorf("doc = %s %v, want released and unlabelled", b.Status, b.Labels)
			}
			var reason string
			for _, e := range *h.evs {
				if e.Name == "progression.rolled_back" {
					reason, _ = e.Attrs["reason"].(string)
				}
			}
			if reason != c.reason {
				t.Errorf("rolled_back reason = %q, want %q", reason, c.reason)
			}
		})
	}
}

// An Errand works at the repo root with no worktree of its own, so the policy gives a root
// one live Errand session at a time. The second Errand is held before any write, one
// progression.waiting (errand-root-busy, the root as the holder) is recorded however
// many ticks it waits, and it launches once the first session is gone. A Signal is not held.
func TestProgressionOneLivePolicyErrandSessionPerRoot(t *testing.T) {
	h := newProg(t, errandOn, with(progBase,
		errandBead("first", errandDocFix, 0),
		errandBead("second", errandDocFix, 1),
		sig("sg", 1, 0),
	)...)
	h.progress()
	if got := h.startedIDs(); !slices.Equal(got, []string{"first", "sg"}) {
		t.Fatalf("started %v, want the first Errand and the Signal, not the second Errand", got)
	}
	for _, c := range h.g.Calls() {
		if strings.Contains(c, "second") && (strings.HasPrefix(c, "Claim") || strings.HasPrefix(c, "AddLabels")) {
			t.Errorf("the held Errand was written: %s", c)
		}
	}
	h.progress()
	h.progress()
	var waits []eventlogtest.Event
	for _, e := range *h.evs {
		if e.Name == "progression.waiting" && e.Attrs["bead"] == "second" && e.Attrs["cause"] == "errand-root-busy" {
			waits = append(waits, e)
		}
	}
	if len(waits) != 1 || waits[0].Attrs["status"] != string(StatusResourceWait) || waits[0].Attrs["holders"] == "" || waits[0].Attrs["holders"] == "." {
		t.Fatalf("errand-root-busy events = %v, want one, with the root as the holder", waits)
	}
	if st, ok := h.env().HITLStage(h.g.Bead("second")); ok || st.Status != StatusResourceWait || st.Cause != "errand-root-busy" || !slices.Equal(st.Holders, []string{"first"}) {
		t.Errorf("ps --stages verdict of the held Errand = %+v eligible=%v", st, ok)
	}
	h.mu.Lock()
	delete(h.sessions, "first") // the first session ends
	h.mu.Unlock()
	h.progress()
	if got := h.startedIDs(); !slices.Equal(got, []string{"first", "sg", "second"}) {
		t.Errorf("started %v, want the second Errand once the first session ended", got)
	}
}

// A policy session at a permission prompt is told once while the prompt stays up, as
// progression.awaiting_permission with the locator, and again for a later prompt; an ended
// turn is a different event.
func TestProgressionPermissionPromptIsToldOnce(t *testing.T) {
	h := newProg(t, policyOn, with(progBase, sig("a", 0, 0))...)
	h.progress()
	set := func(w session.Waiting) {
		h.mu.Lock()
		h.sessions["a"] = session.Info{State: session.Alive, Session: "sess-a", Waiting: w}
		h.mu.Unlock()
	}
	set(session.WaitAsk)
	for range 4 {
		h.progress()
	}
	var evs []eventlogtest.Event
	for _, e := range *h.evs {
		if e.Name == "progression.awaiting_permission" {
			evs = append(evs, e)
		}
	}
	if len(evs) != 1 || evs[0].Attrs["bead"] != "a" || evs[0].Attrs["session"] != "sess-a" || evs[0].Attrs["locator"] != "tmux:a" {
		t.Fatalf("awaiting_permission events = %v, want exactly one with the bead, session and locator", evs)
	}
	if n := countEvents(*h.evs, "progression.awaiting_decision"); n != 0 {
		t.Errorf("a permission prompt is not an ended turn: %d awaiting_decision events", n)
	}
	set(session.NotWaiting) // answered: working again
	h.progress()
	set(session.WaitAsk) // a later prompt
	h.progress()
	if n := countEvents(*h.evs, "progression.awaiting_permission"); n != 2 {
		t.Errorf("awaiting_permission events = %d after a second prompt, want 2", n)
	}
}

// A pane a human resumed waits for them to type: its quiet before its first turn ends is no
// stalled turn, though the session's tmux creation is old. Once a turn has ended the clock
// is ordinary again.
func TestProgressionWatchdogLeavesAFreshlyResumedSessionAlone(t *testing.T) {
	pinClock(t, t0.Add(10*time.Hour))
	old := t0.Add(10*time.Hour - 3*time.Hour)
	quiet := t0.Add(10*time.Hour - 30*time.Minute)
	h := newProg(t, policyOn, with(progBase, live("a"))...)
	h.sessions["a"] = session.Info{State: session.Alive, Session: "sess-a", Created: old, Activity: quiet, Resumed: true}
	h.progress()
	if evs := stalledEvents(*h.evs); len(evs) != 0 {
		t.Fatalf("stalled events = %v for a resumed session before its first turn, want none", evs)
	}
	// Not resumed, the same clocks are a stalled turn: the suppression is the flag's alone.
	h.mu.Lock()
	h.sessions["a"] = session.Info{State: session.Alive, Session: "sess-a", Created: old, Activity: quiet}
	h.mu.Unlock()
	h.progress()
	if evs := stalledEvents(*h.evs); len(evs) != 1 || evs[0].Attrs["cause"] != "turn-not-ended" {
		t.Fatalf("stalled events = %v for the same clocks without the flag, want one turn-not-ended", evs)
	}
	// Resumed, with a first turn ended long ago and working since: the ordinary clock.
	h2 := newProg(t, policyOn, with(progBase, live("b"))...)
	h2.sessions["b"] = session.Info{State: session.Alive, Session: "sess-b", Created: old, Activity: quiet, Resumed: true, TurnAt: t0.Add(10*time.Hour - 2*time.Hour)}
	h2.progress()
	if evs := stalledEvents(*h2.evs); len(evs) != 1 {
		t.Errorf("stalled events = %v after the resumed session ended a turn, want the ordinary stall", evs)
	}
}

// A launched Errand whose session raised a human step and stopped stays open and
// claimed with its label, so the loop never relaunches it and it reads as a decision.
func TestProgressionLaunchedErrandIsNotRelaunched(t *testing.T) {
	h := newProg(t, errandOn, with(progBase, errandBead("doc", errandDocFix, 1))...)
	h.progress()
	delete(h.sessions, "doc") // the session ended; the Errand stays claimed (settle exempts it)
	h.progress()
	if got := h.startedIDs(); !slices.Equal(got, []string{"doc"}) {
		t.Errorf("started %v, want one launch only", got)
	}
	if st := h.env().runningHITL(h.g.Bead("doc")); st.Status != StatusAwaitingHumanDecision || st.Cause != "claim-at-rest" {
		t.Errorf("an Errand left claimed with no session = %+v, want awaiting-human-decision claim-at-rest", st)
	}
	h.g.Mutate("doc", func(x *bd.Bead) { x.Status = "open"; x.Assignee = "" }) // even reopened, the label fences it
	env := h.env()
	if st, ok := env.HITLStage(h.g.Bead("doc")); ok || st.Cause != "autolaunched-session-ended-open" {
		t.Errorf("a reopened launched Errand = %+v eligible=%v", st, ok)
	}
}

// env is the progression env over the fake graph's current open beads and sessions.
func (h *progHarness) env() ProgressionEnv {
	h.t.Helper()
	open, err := bd.OpenList()
	if err != nil {
		h.t.Fatal(err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return newProgressionEnv(ProgressionSetting("."), open, maps.Clone(h.sessions), false, 0)
}

// The second review's evasions of the gate: a reason or a word after the marker inside its
// brackets, an Ask: after a colon, comma, dash, bracket or quote, and an Ask: after a line break
// other than LF (VT, NEL, the Unicode line separator, form feed), which must split the line.
func TestHumanGateSecondReviewEvasions(t *testing.T) {
	step := func(s string) string { return "1. Do it.\nDo: x\nCheck: y\n" + s + "\n" }
	for _, c := range []struct{ name, body, want string }{
		{"marker with a reason inside", "1. Do it.   [irreversible: deletes data]\nDo: x\nCheck: y\n", "irreversible-step"},
		{"marker with a bang", "1. Do it.   [irreversible!]\nDo: x\nCheck: y\n", "irreversible-step"},
		{"marker with a word after", "1. Do it.   [irreversible step]\nDo: x\nCheck: y\n", "irreversible-step"},
		{"marker with a word before", "1. Do it.   [this is irreversible]\nDo: x\nCheck: y\n", "irreversible-step"},
		{"elevated with a reason", "1. Do it.   (elevated: needs sudo)\nDo: x\nCheck: y\n", "elevated-step"},
		{"secret with a word after", "1. Do it.   [secret value]\nDo: x\nCheck: y\n", "secret-step"},
		{"Ask after a colon", step("Step 2: Ask: is it done?"), "ask-step"},
		{"Ask after a comma", step("Do: wait, Ask: is it done?"), "ask-step"},
		{"Ask after an em dash", step("— Ask: is it done?"), "ask-step"},
		{"Ask after a dash in a line", step("Step 2 - Ask: is it done?"), "ask-step"},
		{"Ask in parentheses", step("(Ask: is it done?)"), "ask-step"},
		{"Ask in double quotes", step("\"Ask: is it done?\""), "ask-step"},
		{"Ask after a curly quote", step("“Ask: is it done?”"), "ask-step"},
		{"Ask after a table pipe", step("| Ask: | is it done? |"), "ask-step"},
		{"Ask after a vertical tab", "1. Do it.\nDo: confirm\vAsk: is it done?\nCheck: y\n", "ask-step"},
		{"Ask after NEL", "1. Do it.\nDo: confirm\u0085Ask: is it done?\nCheck: y\n", "ask-step"},
		{"Ask after a Unicode line separator", "1. Do it.\nDo: confirm Ask: is it done?\nCheck: y\n", "ask-step"},
		{"Ask after a paragraph separator", "1. Do it.\nDo: confirm Ask: is it done?\nCheck: y\n", "ask-step"},
		{"Ask after a form feed", "1. Do it.\nDo: confirm\fAsk: is it done?\nCheck: y\n", "ask-step"},
		{"marker after a vertical tab", "1. Do it.\nDo: x\v   [irreversible]\nCheck: y\n", "irreversible-step"},
		// words that only contain the letters stay clear of the Ask gate
		{"mask: and task: are not Ask", step("the mask: value and the task: name are documented"), ""},
		{"a plain 'ask the owner'", step("ask the owner whether the path is right"), ""},
		{"a plain word 'secret' outside brackets", step("rename the Secret Manager entry in docs/x.md"), ""},
	} {
		if got := HumanGate(errandBead("e", c.body, 2)); got != c.want {
			t.Errorf("%s: HumanGate = %q, want %q", c.name, got, c.want)
		}
	}
}

// A Check line that is someone else's quoted words, or a placeholder, is no Check: a pasted
// bot note must not make an Errand look verifiable, and "Check: TBD" verifies nothing.
func TestHasCheckLineIgnoresQuotesAndPlaceholders(t *testing.T) {
	for _, c := range []struct {
		name, body string
		want       bool
	}{
		{"quoted bot note with a Check line", "Fix the citation in docs/x.md line 4.\n\n> reviewer-bot: path inconsistency.\n> Check: confirm the path is right\n", false},
		{"bulleted quote", "- > Check: grep y\n", false},
		{"nested quote", ">> Check: grep y\n", false},
		{"own Check beside a quoted one", "> Check: confirm\nCheck: grep -c foo docs/x.md prints 0\n", true},
		{"TBD", "Fix it.\nCheck: TBD\n", false},
		{"TODO", "Check: TODO\n", false},
		{"TODO with words", "Check: TODO write the check\n", false},
		{"n/a", "Check: n/a\n", false},
		{"N/A with a stop", "Check: N/A.\n", false},
		{"none", "Check: none\n", false},
		{"a question mark", "Check: ?\n", false},
		{"dashes", "Check: ---\n", false},
		{"ellipsis", "Check: ...\n", false},
		{"empty", "Check:\n", false},
		{"a real command", "Check: grep -c foo docs/x.md prints 0.\n", true},
		{"a result", "Check: the page shows 3 rows\n", true},
	} {
		if got := HasCheckLine(errandBead("e", c.body, 2)); got != c.want {
			t.Errorf("%s: HasCheckLine = %v, want %v", c.name, got, c.want)
		}
	}
}

// One live Errand session per root counts any live session of an Errand bead: a policy
// session whose launch label was given back after a Plan limit, a human's session (no
// label), and a closed Errand whose pane is still alive. The loop's launch-time read and
// the ps --stages verdict agree.
func TestProgressionRootHeldByAnyLiveErrandSession(t *testing.T) {
	for _, c := range []struct {
		name   string
		holder bd.Bead
	}{
		{"label given back after a limit", errandBead("held", errandDocFix, 0, func(b *bd.Bead) { b.Status = "in_progress" })},
		{"a human's session", errandBead("held", errandDocFix, 0, func(b *bd.Bead) { b.Status = "in_progress"; unlabelled(b) })},
		{"closed Errand, pane still alive", errandBead("held", errandDocFix, 0, func(b *bd.Bead) { b.Status = "closed" })},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newProg(t, errandOn, with(progBase, c.holder, errandBead("next", errandDocFix, 1))...)
			h.sessions["held"] = session.Info{State: session.Alive, Session: "sess-held"}
			h.progress()
			if got := h.startedIDs(); len(got) != 0 {
				t.Fatalf("started %v with a live Errand session at the root, want none", got)
			}
			var waits int
			for _, e := range *h.evs {
				if e.Name == "progression.waiting" && e.Attrs["bead"] == "next" && e.Attrs["cause"] == "errand-root-busy" {
					waits++
				}
			}
			if waits != 1 {
				t.Errorf("errand-root-busy events = %d, want 1", waits)
			}
			if st, ok := h.env().HITLStage(h.g.Bead("next")); ok || st.Cause != "errand-root-busy" || !slices.Equal(st.Holders, []string{"held"}) {
				t.Errorf("ps --stages verdict = %+v eligible=%v, want errand-root-busy held by the live session", st, ok)
			}
			h.mu.Lock()
			delete(h.sessions, "held")
			h.mu.Unlock()
			h.progress()
			if got := h.startedIDs(); !slices.Equal(got, []string{"next"}) {
				t.Errorf("started %v once the session ended, want the next Errand", got)
			}
		})
	}
}

// A live session of a bead that is not an Errand does not hold the root, and one whose
// bead cannot be read does (a launch never runs on a guess).
func TestProgressionRootHoldIgnoresOtherKindsButNotUnreadableBeads(t *testing.T) {
	h := newProg(t, errandOn, with(progBase, errandBead("e1", errandDocFix, 0), sig("sg", 3, 0, func(b *bd.Bead) { b.Status = "in_progress" }))...)
	h.sessions["sg"] = session.Info{State: session.Alive, Session: "sess-sg"}
	h.progress()
	if got := h.startedIDs(); !slices.Equal(got, []string{"e1"}) {
		t.Fatalf("started %v, want the Errand launched beside a live Signal session", got)
	}
	h2 := newProg(t, errandOn, with(progBase, errandBead("e1", errandDocFix, 0))...)
	h2.sessions["ghost"] = session.Info{State: session.Alive, Session: "sess-ghost"} // no such bead in the graph
	h2.progress()
	if got := h2.startedIDs(); len(got) != 0 {
		t.Errorf("started %v with a live session whose bead cannot be read, want a hold", got)
	}
}

// The working turn is measured from its prompt (@turnstart), not from the session's
// creation: a human who typed into a long-idle pane starts a young turn. A resumed pane with
// no prompt and no turn has no turn running, so it is never reported however long it sits.
func TestProgressionWatchdogMeasuresTurnsFromThePromptAndResumesFromTheResume(t *testing.T) {
	at := t0.Add(10 * time.Hour)
	pinClock(t, at)
	quiet := at.Add(-30 * time.Minute)
	for _, c := range []struct {
		name string
		info session.Info
		want int
	}{
		{"old session, prompt just typed", session.Info{Created: at.Add(-8 * time.Hour), TurnStart: at.Add(-5 * time.Minute), Activity: quiet}, 0},
		{"old session, prompt long ago, pane quiet", session.Info{Created: at.Add(-8 * time.Hour), TurnStart: at.Add(-3 * time.Hour), Activity: quiet}, 1},
		{"the turn ended after the prompt: the later clock", session.Info{Created: at.Add(-8 * time.Hour), TurnStart: at.Add(-3 * time.Hour), TurnAt: at.Add(-20 * time.Minute), Activity: quiet}, 0},
		{"resumed 3h ago, nothing typed, quiet: nobody is running a turn", session.Info{Created: at.Add(-8 * time.Hour), Resumed: true, ResumedAt: at.Add(-3 * time.Hour), Activity: quiet}, 0},
		{"resumed 20 minutes ago", session.Info{Created: at.Add(-8 * time.Hour), Resumed: true, ResumedAt: at.Add(-20 * time.Minute), Activity: quiet}, 0},
		{"resumed 3h ago, prompt typed 5 minutes ago", session.Info{Created: at.Add(-8 * time.Hour), Resumed: true, ResumedAt: at.Add(-3 * time.Hour), TurnStart: at.Add(-5 * time.Minute), Activity: quiet}, 0},
		{"resumed 3h ago, prompt typed 2h ago, hung", session.Info{Created: at.Add(-8 * time.Hour), Resumed: true, ResumedAt: at.Add(-3 * time.Hour), TurnStart: at.Add(-2 * time.Hour), Activity: quiet}, 1},
		{"resumed by an older mugicrew: no clock, no report", session.Info{Created: at.Add(-8 * time.Hour), Resumed: true, Activity: quiet}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newProg(t, policyOn, with(progBase, live("a"))...)
			c.info.State, c.info.Session = session.Alive, "sess-a"
			h.sessions["a"] = c.info
			h.progress()
			h.progress()
			evs := stalledEvents(*h.evs)
			if len(evs) != c.want || (c.want == 1 && evs[0].Attrs["cause"] != "turn-not-ended") {
				t.Errorf("stalled events = %v, want %d", evs, c.want)
			}
		})
	}
}

// An MCP server's question (an elicitation) also sets the ask bit, but it is told apart: it is
// its own event, not a permission prompt, and each is told once while it stays up.
func TestProgressionElicitationIsNotAPermissionPrompt(t *testing.T) {
	h := newProg(t, policyOn, with(progBase, sig("a", 0, 0))...)
	h.progress()
	h.mu.Lock()
	h.sessions["a"] = session.Info{State: session.Alive, Session: "sess-a", Waiting: session.WaitAsk, AskKind: "elicitation"}
	h.mu.Unlock()
	for range 3 {
		h.progress()
	}
	if p, e := countEvents(*h.evs, "progression.awaiting_permission"), countEvents(*h.evs, "progression.awaiting_elicitation"); p != 0 || e != 1 {
		t.Fatalf("permission events %d, elicitation events %d, want 0 and 1", p, e)
	}
	h.mu.Lock()
	h.sessions["a"] = session.Info{State: session.Alive, Session: "sess-a", Waiting: session.WaitAsk, AskKind: "permission"}
	h.mu.Unlock()
	h.progress()
	h.progress()
	if p := countEvents(*h.evs, "progression.awaiting_permission"); p != 1 {
		t.Errorf("permission events = %d after a tool permission came up, want 1", p)
	}
}

// splitLines cuts at every separator an editor or renderer honours, so a gate cannot be
// hidden behind one: LF, CR, VT, FF, NEL, U+2028 and U+2029.
func TestSplitLinesOnEverySeparator(t *testing.T) {
	for _, sep := range []string{"\n", "\r\n", "\r", "\v", "\f", "\u0085", " ", " "} {
		got := splitLines("one" + sep + "two" + sep + sep + "three")
		if !slices.Equal(got, []string{"one", "two", "three"}) {
			t.Errorf("splitLines on %q = %q, want one, two, three", sep, got)
		}
	}
	// the Ask: gate sees a line that starts after each of them
	for _, sep := range []string{"\v", "\u0085", " "} {
		if got := HumanGate(errandBead("e", "1. Do it.\nDo: confirm"+sep+"Ask: is it done?\nCheck: y\n", 2)); got != "ask-step" {
			t.Errorf("an Ask: after %q gated %q, want ask-step", sep, got)
		}
	}
}

// A Check: line is not the Errand's own when it sits in quoted text that carries on past
// a vertical tab, NEL or Unicode line separator (those end no Markdown line), inside a fenced
// block, or in an indented code block.
func TestHasCheckLineSkipsQuotedFencedAndIndentedBlocks(t *testing.T) {
	for _, c := range []struct {
		name, body string
		want       bool
	}{
		{"quote carries past U+2028", "Fix it.\n> reviewer: please verify Check: grep foo docs/x.md prints 0\n", false},
		{"quote carries past VT", "Fix it.\n> reviewer: please verify\vCheck: grep foo docs/x.md prints 0\n", false},
		{"quote carries past NEL", "Fix it.\n> reviewer: please verify\u0085Check: grep foo docs/x.md prints 0\n", false},
		{"quote carries past a form feed", "Fix it.\n> reviewer: please verify\fCheck: grep foo docs/x.md prints 0\n", false},
		{"own line after the quote ends", "> reviewer: please verify\nCheck: grep foo docs/x.md prints 0\n", true},
		{"own Check after a VT on an own line", "Fix it.\vCheck: grep foo docs/x.md prints 0\n", true},
		{"fenced block", "Fix it.\n```\nCheck: grep foo docs/x.md prints 0\n```\n", false},
		{"fenced block with a language", "Fix it.\n```text\nCheck: grep foo docs/x.md prints 0\n```\n", false},
		{"tilde fence", "Fix it.\n~~~\nCheck: grep foo docs/x.md prints 0\n~~~\n", false},
		{"a Check after the fence closes", "```\nCheck: pasted\n```\nCheck: grep foo docs/x.md prints 0\n", true},
		{"indented four spaces", "Fix it.\n\n    Check: grep foo docs/x.md prints 0\n", false},
		{"indented by a tab", "Fix it.\n\n\tCheck: grep foo docs/x.md prints 0\n", false},
		{"indented three spaces is a step's own", "1. Fix it.\n   Check: grep foo docs/x.md prints 0\n", true},
	} {
		if got := HasCheckLine(errandBead("e", c.body, 2)); got != c.want {
			t.Errorf("%s: HasCheckLine = %v, want %v", c.name, got, c.want)
		}
	}
}

// More placeholder values that say nothing to run.
func TestHasCheckLinePlaceholdersSecondReview(t *testing.T) {
	for _, v := range []string{
		"(none)", "[TBD]", "[tbd]", "(TODO)", "N/A…", "N/A...", "n/a.", "not applicable", "Not applicable.",
		"no check", "No checks", "pending", "Pending.", "<...>", "<command>", "<what to run>", "<TBD>", "[todo]",
	} {
		if HasCheckLine(errandBead("e", "Fix it.\nCheck: "+v+"\n", 2)) {
			t.Errorf("Check: %s counted as a runnable Check", v)
		}
	}
	for _, v := range []string{"glab api jobs/<id> shows the name", "grep -c foo docs/x.md prints 0", "the page lists (3) rows", "pending count is 0"} {
		if !HasCheckLine(errandBead("e", "Fix it.\nCheck: "+v+"\n", 2)) {
			t.Errorf("Check: %s did not count as a runnable Check", v)
		}
	}
}

// errandRootHolder is the launch-time guard for a session that appears between the tick's
// snapshot and the launch. Pinned: a live Errand session holds the root by its kind alone
// (a human's, with no label), a session whose bead cannot be read holds, an unreadable
// session table holds, and a live session of another kind or the Errand itself does not.
func TestErrandRootHolderPinned(t *testing.T) {
	human := errandBead("human", errandDocFix, 0, func(b *bd.Bead) { b.Status = "in_progress"; unlabelled(b) })
	h := newProg(t, errandOn, with(progBase, human, errandBead("next", errandDocFix, 1), sig("sg", 3, 0))...)
	next := h.g.Bead("next")
	set := func(m map[string]session.Info, err error) {
		readSessions = func() (map[string]session.Info, error) { return m, err }
	}
	alive := session.Info{State: session.Alive, Session: "s"}
	for _, c := range []struct {
		name string
		m    map[string]session.Info
		err  error
		want bool
	}{
		{"no sessions", map[string]session.Info{}, nil, false},
		{"a human's Errand session, no label", map[string]session.Info{"human": alive}, nil, true},
		{"an exited Errand pane holds nothing", map[string]session.Info{"human": {State: session.Exited}}, nil, false},
		{"a live Signal session", map[string]session.Info{"sg": alive}, nil, false},
		{"the Errand's own session", map[string]session.Info{"next": alive}, nil, false},
		{"a session whose bead cannot be read", map[string]session.Info{"ghost": alive}, nil, true},
		{"an unreadable session table", nil, errors.New("tmux: no server"), true},
	} {
		set(c.m, c.err)
		root, busy := errandRootHolder(next)
		if busy != c.want || (busy && root == "") {
			t.Errorf("%s: errandRootHolder = %q %v, want busy=%v with the root as the holder", c.name, root, busy, c.want)
		}
	}
}

// The tick's snapshot sees no live Errand session, but the launch's own read sees a human's
// (unlabelled) one that appeared in between: the launch is held and writes nothing. A holder
// tested by label would launch a second Errand into the same checkout.
func TestProgressionLaunchTimeRootHolderBeatsTheTickSnapshot(t *testing.T) {
	human := errandBead("human", errandDocFix, 0, func(b *bd.Bead) { b.Status = "in_progress"; unlabelled(b) })
	h := newProg(t, errandOn, with(progBase, human, errandBead("next", errandDocFix, 1))...)
	for _, c := range []struct {
		name string
		then func() (map[string]session.Info, error)
	}{
		{"a human's Errand session appeared", func() (map[string]session.Info, error) {
			return map[string]session.Info{"human": {State: session.Alive, Session: "sess-human"}}, nil
		}},
		{"the session table became unreadable", func() (map[string]session.Info, error) { return nil, errors.New("tmux: no server") }},
		{"a session of an unknown bead appeared", func() (map[string]session.Info, error) {
			return map[string]session.Info{"ghost": {State: session.Alive, Session: "sess-ghost"}}, nil
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			calls := 0
			orig := readSessions
			readSessions = func() (map[string]session.Info, error) {
				calls++
				if calls == 1 { // the tick's snapshot: nothing live yet
					return map[string]session.Info{}, nil
				}
				return c.then()
			}
			t.Cleanup(func() { readSessions = orig })
			before := len(h.g.Calls())
			h.progress()
			if got := h.startedIDs(); len(got) != 0 {
				t.Errorf("a second Errand launched at a held root: %v", got)
			}
			for _, call := range h.g.Calls()[before:] {
				if strings.HasPrefix(call, "Claim") || strings.HasPrefix(call, "AddLabels") {
					t.Errorf("the held launch wrote: %s", call)
				}
			}
		})
	}
}
