package loop

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/liveness"
)

// Errand bodies in the shapes the real graph holds (read from the live workspace,
// 2026-12-08, copied and shortened here; the live graph is never touched). A doc-fix
// Errand is free text with a quoted review note and no steps; the gated ones carry the
// ## Steps format of crew doc errand-body.md with an [irreversible] marker or an Ask:.
const (
	// amw-f7b.5.11, .12, .13 and amw-yiw.15.17, .18, .19 are this shape.
	errandDocFix = "In docs/research/gateway-candidates.md lines 79 and 84, the library is cited as libs/go/x/identity.go. " +
		"Other docs cite apps/gate/vendor/x/identity.go. Verify the real path and correct the citations.\n\n" +
		"Source: !5385 214fad37 4420029825\n> reviewer-bot: Cross-document path inconsistency. Ask: which path is right?\n" +
		"> Ask: is the library extracted?\nhttps://gitlab.example/-/merge_requests/5385#note_1\n"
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

func errandBead(id, desc string, prio int, extra ...func(*bd.Bead)) bd.Bead {
	b := bd.Bead{ID: id, Kind: contract.KindErrand, Status: "open", Priority: prio, Created: t0, Parent: "ini", Description: desc, Labels: []string{"kind:errand"}}
	for _, f := range extra {
		f(&b)
	}
	return b
}

// The gate reads the body: any [irreversible], [elevated] or [secret] step, or an Ask:
// line, needs a human; a free-text doc fix, a quoted review note (even one that says
// "Ask:") and a body with only Do/Check steps do not.
func TestHumanGateRealErrandShapes(t *testing.T) {
	for _, c := range []struct{ name, body, want string }{
		{"doc fix (f7b.5.11 shape)", errandDocFix, ""},
		{"irreversible step (ov7.7 shape)", errandIrreversible, "irreversible-step"},
		{"irreversible step with an Ask (dcy.6 shape)", errandIrreversibleAsk, "irreversible-step"},
		{"Ask steps only (vqd shape)", errandAskOnly, "ask-step"},
		{"elevated step", "## Steps\n\n1. Install it.   [elevated]\nDo: sudo make install\nCheck: which x\n", "elevated-step"},
		{"secret step", "## Steps\n\n1. Store the token.   [secret]\nDo: read it hidden\nCheck: file mode\n", "secret-step"},
		{"marker in any case", "1. Drop it.   [IRREVERSIBLE]\n", "irreversible-step"},
		{"Do and Check steps only", "## Steps\n\n1. Edit the doc.\nDo: fix line 4\nCheck: grep line 4\n", ""},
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
	// An unknown kind is still unusable, an Errand is not.
	p := ProgressionSetting(".")
	if !p.Enabled || slices.Contains(p.Kinds, contract.KindErrand) {
		t.Errorf("default policy %+v", p)
	}
}

const errandOn = "concurrency = 3\n[progression]\nenabled = true\nkinds = [\"signal\", \"survey\", \"errand\"]\nmax_priority = 2\n"

// With errand covered, a doc-fix Errand at P0-P2 is launched under the same holds,
// order and brief as the other kinds; a gated Errand never is, whatever its priority,
// and is classified awaiting-human-decision in ps --stages.
func TestProgressionLaunchesDocFixErrandsAndNeverGatedOnes(t *testing.T) {
	h := newProg(t, errandOn, with(progBase,
		errandBead("doc-p2", errandDocFix, 2),
		errandBead("doc-p0", errandDocFix, 0, func(b *bd.Bead) { b.Created = t0.Add(1) }),
		errandBead("doc-p3", errandDocFix, 3, func(b *bd.Bead) { b.Parent = "" }), // outside any Initiative: its own P3 counts
		errandBead("irrev", errandIrreversible, 0),
		errandBead("irrev-ask", errandIrreversibleAsk, 1),
		errandBead("ask", errandAskOnly, 1),
	)...)
	h.progress()
	if got := h.startedIDs(); !slices.Equal(got, []string{"doc-p0", "doc-p2"}) {
		t.Fatalf("started %v, want the P0 then the P2 doc fix, and no gated or P3 Errand", got)
	}
	p := h.prompts["doc-p0"]
	stage, brief, closing := strings.Index(p, "STAGE PROMPT"), strings.Index(p, "Policy-launched session"), strings.Index(p, contract.ClosingPhrase)
	if stage < 0 || brief < stage || closing < brief || !strings.Contains(p, "Errand without a human") {
		t.Errorf("an Errand prompt is the stage prompt, the shared brief with the Errand section, then the closing line last (stage %d brief %d closing %d)", stage, brief, closing)
	}
	for _, id := range []string{"doc-p0", "doc-p2"} {
		if b := h.g.Bead(id); b.Status != "in_progress" || !b.HasLabel(ProgressionLaunchedLabel) {
			t.Errorf("%s = %s %v, want claimed and labelled", id, b.Status, b.Labels)
		}
	}
	env := h.env()
	for id, cause := range map[string]string{"irrev": "human-gate:irreversible-step", "irrev-ask": "human-gate:irreversible-step", "ask": "human-gate:ask-step"} {
		st, ok := env.HITLStage(h.g.Bead(id))
		if ok || st.Status != StatusAwaitingHumanDecision || st.Cause != cause {
			t.Errorf("%s = %+v eligible=%v, want awaiting-human-decision %s", id, st, ok, cause)
		}
	}
	if st, ok := env.HITLStage(h.g.Bead("doc-p3")); ok || st.Cause != "human-launch-only:priority-P3-over-P2" {
		t.Errorf("a P3 Errand = %+v eligible=%v", st, ok)
	}
}

// A gated Errand is awaiting-human-decision in ps --stages even with the policy off or
// the kind not covered: the gate is a fact about the body.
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
			t.Errorf("config %q: a doc-fix Errand is no human decision: %+v", config, r.Stage)
		}
	}
}

// A step added to the body after the tick read it (an Ask: or a marker) rolls the claim
// back: the session never starts, and the bead is released and unlabelled.
func TestProgressionErrandGainingAGateAfterTheClaimRollsBack(t *testing.T) {
	h := newProg(t, errandOn, with(progBase, errandBead("doc", errandDocFix, 1))...)
	claimBead = func(b bd.Bead) (*liveness.Hold, error) {
		if err := bd.Claim(b.ID); err != nil {
			return nil, err
		}
		h.g.Mutate("doc", func(x *bd.Bead) { x.Description += "\n3. Approve the change.   [irreversible]\n   Ask: yes?\n" })
		return nil, nil
	}
	h.progress()
	if got := h.startedIDs(); len(got) != 0 {
		t.Fatalf("started %v after the body gained a gated step", got)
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
	if reason != "human-gate:irreversible-step" {
		t.Errorf("rolled_back reason = %q", reason)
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
