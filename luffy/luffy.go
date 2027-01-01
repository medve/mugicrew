// Package luffy holds Luffy, the adjudicator. He owns three HITL kinds; an
// `initiative` launches his cut session (Spec D8). A
// `signal` is intake: Luffy triages it (accept, fast lane, reject, duplicate),
// settling its one Spec's scope and priority, and Reconcile drives the accept and
// fast-lane legs (ADR 0129). An `approval` is the Checkpoint tail leaf a clean
// review hands off: Luffy presents the decision packet so a human makes the one
// deliberate approve call. All are HITL by default: Launch composes the one
// session a human opens. Run routes a Signal to Reconcile and resolves an
// Approval headless (the Workspace auto-approve arm, Usopp's hybrid): an AFK
// session writes the packet, then Go checks it and closes the Approval approved.
// Any other kind errors loudly (mirrors Sanji). Approve is authorize-not-author: approval is pure-prompt —
// the launched agent assembles the packet (diff + clean-review evidence + critique history) and runs the one
// `bd close --reason=approved` on the human's explicit OK, and NEVER touches the
// inherited Commit: pin Jinbe's gate reads (§9, FR32–FR37).
package luffy

import (
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contexts"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/registry"
)

// Luffy is the concrete adjudicator crewmate. It carries no state; the harness
// arrives on the ctx (spec §4), mirroring Sanji.
type Luffy struct {
	// Context is the context: label a reconciled Chart carries ("" none), set by
	// `reconcile --context`.
	Context string
}

// Luffy satisfies the crewmate contract.
var _ contract.Crewmate = Luffy{}

// Run is the reconcile verb's re-entry (dispatch.Reconcile runs crew.Run): a
// Signal is re-read with bd.Show, then reconciled, as Nami.Run did. Approval is
// resolved headless by runApproval; every other kind errors loudly, mirroring
// Sanji.Run (FR33). The receiver's Context carries through to the reconciled Chart.
func (l Luffy) Run(ctx contract.Ctx, bead contract.Bead) error {
	if bead.Kind == contract.KindApproval {
		return runApproval(ctx, bead)
	}
	if bead.Kind != contract.KindSignal {
		return fmt.Errorf("luffy.Run: kind %q is neither a Signal nor an Approval", bead.Kind)
	}
	b, err := bd.Show(bead.ID)
	if err != nil {
		return err
	}
	return l.Reconcile(ctx, b)
}

// Launch composes the one HITL command a human opens for an approval, a Signal or an Initiative.
// The interface is as thin as Sanji's — no decision-packet Go type, no
// consolidation layer, no post-close step (FR33): one AgentCommand wrapping
// approvalPrompt or triagePrompt. The packet is assembled in-session by the
// agent, not in Go. Any other kind is a loud error, mirroring Sanji's Launch
// default. The Go reads are the Checkpoint's Spec and Surgeries, which the packet
// names (Spec D7).
func (Luffy) Launch(ctx contract.Ctx, bead contract.Bead) (contract.LaunchCommand, error) {
	var prompt string
	switch bead.Kind {
	case contract.KindSignal:
		sig, _ := bd.Show(bead.ID)
		sig.ID = bead.ID // Keep the stage's own lookup in the prompt if this read failed.
		var require []string
		set := initiativesSetting()
		offers := adoptionOffers(bead.ID)
		if sig.Parent == "" && set.Required {
			inis, err := openInitiatives()
			if err != nil {
				return nil, fmt.Errorf("luffy.Launch: %w", err)
			}
			require = append(require, requireSection(bead.ID, inis, set.ExternalRef))
		}
		require = append(require, memberSectionFor(sig)) // a parented Signal gets no requireSection
		require = append(require, looseSectionFor(sig, offers, set.Required))
		prompt = triagePrompt(bead.ID, sig.ExternalRef, bd.ContextOf(sig), sig.Description, declaredContexts(), offers, require...)
		prompt = contract.WithDecisionSources(prompt, sig.DecisionSourceIDs()...)
	case contract.KindInitiative:
		ini, err := bd.Show(bead.ID)
		if err != nil {
			return nil, fmt.Errorf("luffy.Launch: %w", err)
		}
		prompt = contract.WithDecisionSources(cutPrompt(bead.ID, !bd.HasDoneWhen(ini.Description)), ini.DecisionSourceIDs()...)
	case contract.KindApproval:
		a, err := bd.Show(bead.ID)
		if err != nil {
			return nil, fmt.Errorf("luffy.Launch: %w", err)
		}
		parent, chart, specID, surgeries, err := intentBehind(a)
		if err != nil {
			return nil, fmt.Errorf("luffy.Launch: %w", err)
		}
		if err := checkAcceptance(parent, a, specID); err != nil {
			return nil, err
		}
		strategy, err := git.LandStrategyName()
		if err != nil {
			slog.Warn("luffy.launch_strategy_read_failed", "bead", bead.ID, "err", err) // reads as local, as StampModeSnapshots does
			strategy = git.LandStrategyLocal
		}
		// push takes the non-gitlab leg: no MR, so the ordinary Approval prompt (ADR 0456 §5)
		decisionPin, err := approvalDecisionPin(a)
		if err != nil {
			return nil, err
		}
		if decisionPin == "" && a.HasLabel(registry.DecisionLabel) {
			// A persistent note failure can exhaust the AFK retries with only the label.
			pin, ok := git.ParseCommit(a.Description)
			if !ok {
				return nil, fmt.Errorf("approval %s carries no Commit: pin", a.ID)
			}
			if err := handOffDecision(a, pin, "The question was not saved. Reconstruct it from the diff and decisions with the human before proceeding."); err != nil {
				return nil, err
			}
			decisionPin = pin
		}
		viaMR := strategy == git.LandStrategyGitlab
		if viaMR {
			evidence, err := evidenceOnly(parent, a)
			if err != nil {
				return nil, fmt.Errorf("luffy.Launch: %w", err)
			}
			viaMR = !evidence // no MR to un-draft: the human's OK closes the Approval
		}
		prompt = approvalPrompt(bead.ID, chart, specID != "", surgeries, a.HasLabel(registry.AutoApproveFailedLabel) && decisionPin == "", viaMR)
		if decisionPin != "" {
			prompt += fmt.Sprintf(decisionHITL, bead.ID, decisionPin, resolvedLine(decisionPin))
		}
		prompt, err = withRespin(withCarried(prompt, carriedLapsFor(a)), parent)
		if err != nil {
			return nil, fmt.Errorf("luffy.Launch: respin packet: %w", err)
		}
		prompt = contract.WithDecisionSources(prompt, a.DecisionSourceIDs(specID)...)
		if strings.Contains(a.Description, bd.ReceiptPrefix) || a.Metadata[bd.ReviewProof] != nil {
			prompt += "\nRead the original Review proof on the Approval (review_proof metadata or Acceptance proof: line). Independently inspect its linked evidence. Preserve the proof unchanged. Keep CI and deployment-only checks pending until separately confirmed."
		}
		prompt = contexts.FocusUnder(prompt, bead.ID, bd.Show)
	default:
		return nil, fmt.Errorf("luffy.Launch: kind %q is not a launchable HITL kind", bead.Kind)
	}
	inv, err := contract.NewInvocation(bead.ID, prompt)
	if err != nil {
		return nil, err
	}
	return ctx.Harness().LaunchCommand(inv)
}

// cutPrompt is an Initiative's cut session (Spec D8, ADR 0132–0134): Luffy reads
// the drained phase(s) against Done when, then either closes the Initiative on
// the human's "done" or files the next phase (a member chain, ADR 0252: one or
// more member Signals) as Draft children drafted-by the Initiative, marking ## Phases and adding ## Notes. It never parents defog
// to the Initiative nor edits a Chart.
//
//go:embed prompts/cut.md
var cutTmpl string

func cutPrompt(initiativeID string, bodyless bool) string {
	slot := ""
	if bodyless {
		slot = fmt.Sprintf(firstBodyTmpl, initiativeID)
	}
	split := ""
	if len(repoContexts()) > 0 {
		split = "\n\n## Cross-repo split\n\nThis Workspace declares repo contexts, so split a later phase the way phase 1 did. " + crossRepoSplit +
			" These blocks edges join members of one phase; the rule \"no edge between Charts\" is unchanged."
	}
	return fmt.Sprintf(cutTmpl, initiativeID, contract.DraftInstruction(initiativeID), slot, split) + placingMembers(initiativeID)
}

// placingMembers is the cut prompt's appended Go section (Spec D7; cut.md stays
// byte-identical): adopted heads go into an under-way phase, and later: lines
// become fresh members. The adopt verb never writes Phases.
func placingMembers(initiativeID string) string {
	return fmt.Sprintf(`

## Placing members

Do both in the same whole-body rewrite of the Initiative the cut already does.

1. Run `+"`bd list --parent %[1]s --all`"+` and list the members ## Phases does not name. Write each adopted unclosed Chart, Spec or Checkpoint head into an under-way phase line, never a later one: it is live work, so it is never parked.
2. Each `+"`later: <title> (from <signal>)`"+` line on the phase being cut becomes a fresh member Signal, filed per the member form above. Its description cites the closed Signal and carries its gist. Then mark the line with the new member's title. Never reopen the closed Signal.
`, initiativeID)
}

// firstBodyTmpl is the block cut.md's third slot takes when the Initiative is
// bodyless: the body is settled and written before any member is filed.
//
//go:embed prompts/firstbody.md
var firstBodyTmpl string

// approvalPrompt is the bespoke approval workflow, in two modes over one shared
// core (Spec D9). The core (Orient, Assemble the Decision Packet, the HEAD-vs-pin
// advisory, write the doc to its body file) is the same text in both; the HITL
// head and tail are the session a human opens (FR32–FR37): it carries its own
// instructions whole — no backing skill, no outside dependency (FR37) — to write the Decision Packet
// (the diff, the clean-review evidence, the critique history), surface a
// HEAD-vs-pin mismatch advisorily, and run the approve-only close on the human's
// explicit OK. The AFK head and tail are Run's headless session. The shared stance
// (refer-by-title, authorization-not-authorship, bd/git policy) is the Crewmate
// preamble's, not repeated here. Pure — asserted through the Launch seam + render
// tests, mirroring Sanji's prototypePrompt.
//
//go:embed prompts/approval_core.md
var approvalCore string

//go:embed prompts/approval_hitl_head.md
var approvalHITLHead string

//go:embed prompts/approval_hitl_tail.md
var approvalHITLTail string

//go:embed prompts/approval_chart_core.md
var approvalChartCore string

// The HITL tail's Rework section, per parent kind: a Checkpoint's findings become rework
// Critiques, a Chart's become new grilling or research defog beads.
//
//go:embed prompts/approval_rework_checkpoint.md
var approvalReworkCheckpoint string

//go:embed prompts/approval_rework_chart.md
var approvalReworkChart string

//go:embed prompts/approve_local.md
var approveLocal string

//go:embed prompts/approve_gitlab.md
var approveGitlab string

//go:embed prompts/approval_afk_head.md
var approvalAFKHead string

//go:embed prompts/approval_scope.md
var approvalScope string

//go:embed prompts/approval_afk_tail.md
var approvalAFKTail string

// approvalAFKWaitHead and approvalAFKWaitTail are the gitlab-without-auto-approve
// variant: the session writes the Packet and no History ending, because the human's
// un-draft of the Draft MR, not the session, approves.
//
//go:embed prompts/approval_afk_wait_head.md
var approvalAFKWaitHead string

//go:embed prompts/approval_afk_wait_tail.md
var approvalAFKWaitTail string

// paneProcedure is the shared sibling-doc-pane wording (Spec mc-dbxb); the
// triage prompt renders the same text. It is inserted as an argument, so its
// percent signs are not Sprintf-escaped.
//
//go:embed prompts/pane.md
var paneProcedure string

// intentBehind is whether the Approval's parent is a Chart (which picks the prompt and
// skips the Checkpoint-only intent read), and otherwise which Spec it serves and
// its Surgeries in filing order (none when the Approval has no parent).
func intentBehind(approval bd.Bead) (parent bd.Bead, chart bool, specID string, surgeries []bd.Bead, err error) {
	if approval.Parent == "" {
		return bd.Bead{}, false, "", nil, nil
	}
	parent, err = bd.Show(approval.Parent)
	if err != nil {
		return bd.Bead{}, false, "", nil, err
	}
	if parent.Kind == contract.KindChart {
		return parent, true, "", nil, nil
	}
	if specID, _, err = bd.SpecOf(approval.Parent); err != nil {
		return bd.Bead{}, false, "", nil, err
	}
	surgeries, err = bd.SurgeriesOf(approval.Parent)
	return parent, false, specID, surgeries, err
}

// coreFor is the shared prompt core for the Approval's parent kind.
func coreFor(chart bool) string {
	if chart {
		return approvalChartCore
	}
	return approvalCore
}

// The core's diff-handling clause: a HITL session answers the human from the
// diff, an unattended one only reads it for the packet.
const (
	diffOnHand    = "keep the full diff on hand and answer from it when\n  the human asks about a file or change"
	diffForPacket = "read the full diff for any file or change the\n  packet must name"
)

// The last line the AFK session writes into Approval History, the only mark an
// auto-approval leaves; which one names the layer that switched auto-approve on.
const (
	workspaceHistoryLine = "auto-approved (AFK, Workspace auto-approve on)"
	localHistoryLine     = "auto-approved (AFK, machine-local auto-approve on)"
	offHistoryLine       = "auto-approved (AFK, auto-approve off at run start)"
)

// AutoApprove is the layered [approvals] auto_approve read the AFK arm needs: whether
// it is on and the layer in force ("local" | "config.toml" | "default").
type AutoApprove struct {
	On     bool
	Source string
}

// ReadAutoApprove is the layered auto-approve read (ADR 0353), wired by main to
// loop.ReadAutoApprove (luffy cannot import loop) and faked by tests. Unwired it
// reads off.
var ReadAutoApprove = func() AutoApprove { return AutoApprove{Source: "default"} }

// MRPort is the seam to the container's Merge Request: Open opens it for an Approval (ADR 0185),
// Draft reads it for the re-approval rule (Spec FR 19–24).
type MRPort struct {
	Open  func(container, approval bd.Bead, draft bool) error
	Draft func(container bd.Bead) (open, draft bool, err error)
	// Head is the container branch's head, "" when it cannot be read (nothing is then retired).
	Head func(container bd.Bead) (string, error)
}

// ApprovalMR is wired by main to jinbe's (luffy and jinbe do not import each other) and faked
// by tests. Unwired, Open errors and Draft reports no open MR.
var ApprovalMR = MRPort{
	Open: func(container, approval bd.Bead, draft bool) error {
		return fmt.Errorf("luffy: ApprovalMR.Open is not wired")
	},
	Draft: func(container bd.Bead) (open, draft bool, err error) { return false, false, nil },
	Head:  func(bd.Bead) (string, error) { return "", nil },
}

// afkHistoryLine picks the closing History line from one read: on from the machine-
// local layer names it; on from any other layer is the Workspace line; off (flipped
// after dispatch, ADR 0346 §4) is the off-at-run-start line.
func afkHistoryLine(a AutoApprove) string {
	switch {
	case !a.On:
		return offHistoryLine
	case a.Source == "local":
		return localHistoryLine
	}
	return workspaceHistoryLine
}

// approvedOutcome starts the AFK session's last line.
const approvedOutcome = "Approved:"

const decisionOutcome = "Decision required:"

func approvalDecisionPin(a bd.Bead) (string, error) {
	original, recorded := git.ParseLine(a.Notes, bd.ApprovalDecisionKey)
	if !recorded {
		return "", nil
	}
	if pin, ok := git.ParseCommit(a.Description); !ok || original == "" || original != pin {
		return "", fmt.Errorf("approval %s: decision for %s does not cover %s", a.ID, original, pin)
	}
	return original, nil
}

// Either write lets a retry finish the handoff without another model verdict.
func handOffDecision(a bd.Bead, pin, reason string) error {
	var err error
	if _, recorded := git.ParseLine(a.Notes, bd.ApprovalDecisionKey); !recorded {
		if reason == "" {
			reason = "Resolve the existing decision on this Approval before publication."
		}
		err = bd.AppendNotes(a.ID, bd.ApprovalDecisionKey+" "+pin+"\n"+decisionOutcome+" "+reason)
	}
	if !a.HasLabel(registry.DecisionLabel) {
		err = errors.Join(err, bd.AddLabel(a.ID, registry.DecisionLabel))
	}
	if err != nil {
		return err
	}
	if a.HasLabel(registry.AutoApproveFailedLabel) {
		return nil
	}
	return bd.AddLabel(a.ID, registry.AutoApproveFailedLabel)
}

// evidenceOnlyDecision is the question an evidence-only Checkpoint leaves a human when
// auto-approve is off: with no MR there is no un-draft to approve it by (ADR 0475).
const evidenceOnlyDecision = "This Checkpoint delivers evidence only, so there is no Merge Request to un-draft. Does the recorded evidence satisfy the acceptance criteria?"

// evidenceOnly is contexts.EvidenceOnly at Approval a's pin.
func evidenceOnly(container, a bd.Bead) (bool, error) {
	pin, _ := git.ParseCommit(a.Description)
	return contexts.EvidenceOnly(container, pin)
}

func decisionPending(a bd.Bead) bool {
	_, recorded := git.ParseLine(a.Notes, bd.ApprovalDecisionKey)
	return recorded || a.HasLabel(registry.DecisionLabel)
}

func resolvedLine(pin string) string { return "Decision confirmed for " + pin }

//go:embed prompts/approval_decision_hitl.md
var decisionHITL string

// surgerySlot is the core's Surgery line (Spec D7): on a surgery Checkpoint the
// Surgeries open the packet, on a Spec'd one they follow the Spec under a
// heading. No Surgeries leaves the packet unchanged.
func surgerySlot(hasSpec bool, surgeries []bd.Bead) string {
	if len(surgeries) == 0 {
		return ""
	}
	var lines strings.Builder
	for _, s := range surgeries {
		fmt.Fprintf(&lines, "\n    Surgery: %s — %s", s.ID, s.Title)
	}
	if hasSpec {
		return " After the Spec, list the Surgeries on this Checkpoint under the heading \"Surgeries on this Checkpoint:\", one line each:\n" + lines.String() + "\n\nRead each listed Surgery with `bd show <id>` and `bd comments <id> --json` to check its full intent."
	}
	return " On this surgery Checkpoint, open the packet with these lines, one per Surgery:\n" + lines.String() + "\n\nRead each listed Surgery with `bd show <id>` and `bd comments <id> --json` to check its full intent."
}

// fellBackLine is the history line a HITL session adds when the Approval fell
// back from AFK (Spec D9, ADR 0341 §3).
const fellBackLine = "auto-approve failed (AFK, 3 attempts); resolved HITL"

// approvalPrompt renders the HITL packet session; fellBack (the Approval carries
// auto-approve:failed) fills the conditional Approval History slot.
func approvalPrompt(approvalID string, chart, hasSpec bool, surgeries []bd.Bead, fellBack, gitlab bool) string {
	history := ""
	if fellBack {
		history = "\n\nThis Approval fell back from AFK auto-approve. Before the approved ending, add the line \"" + fellBackLine + "\" to the packet's Approval History."
		if gitlab {
			history += " Only after the human confirms the scope and packet, write it with that line last in Approval History. GitLab supplies the approved ending later."
		}
	}
	rework := approvalReworkCheckpoint
	if chart {
		rework = approvalReworkChart
	}
	return fmt.Sprintf(approvalHITLHead+coreFor(chart)+approvalHITLTail, approvalID, surgerySlot(hasSpec, surgeries), "\n\n"+paneProcedure, history, diffOnHand, approveBullet(approvalID, gitlab), fmt.Sprintf(rework, approvalID))
}

// approveBullet is the prompt's approve step: local closes the Approval on the human's OK;
// under gitlab the OK only confirms the written Packet, because the session's clean exit
// opens the Draft MR and the human's un-draft there approves.
func approveBullet(approvalID string, gitlab bool) string {
	if gitlab {
		return approveGitlab
	}
	return fmt.Sprintf(approveLocal, approvalID)
}

// OpenFallbackMR is the clean-exit step of a gitlab auto-approve:failed Approval's HITL
// session (Spec FR 27): once the Packet is written it opens or reuses the container's MR
// as a GitLab Draft, records MR:/MR link:, and leaves the Approval open for the MR Watch.
// Anything else (another strategy or kind, an Approval without the fallback marker, one
// already closed, or a body with no Packet beyond the pin) does nothing.
func OpenFallbackMR(approvalID string) error {
	a, err := bd.Show(approvalID)
	if err != nil || a.Kind != contract.KindApproval || !a.Open() || !a.HasLabel(registry.AutoApproveFailedLabel) || a.HasLabel(registry.DecisionLabel) {
		return err
	}
	strategy, err := git.LandStrategyName()
	if err != nil || strategy != git.LandStrategyGitlab {
		return err
	}
	pin, ok := git.ParseCommit(a.Description)
	if !ok {
		return nil
	}
	// A clean exit alone cannot vouch for a packet left by an AFK attempt.
	// The technical fallback already requires its own history line (ADR 0341).
	line := fellBackLine
	if original, err := approvalDecisionPin(a); err != nil {
		return err
	} else if original != "" {
		line = resolvedLine(pin)
	}
	if err := checkPacket(bd.RemoveBodyLine(a.Description, bd.ReceiptPrefix), pin, "", line); err != nil {
		slog.Warn("luffy.fallback_mr_no_packet", "bead", approvalID, "err", err)
		return nil // the Packet was never written: nothing to open an MR with
	}
	container, err := bd.Show(a.Parent)
	if err != nil {
		return err
	}
	if container.Kind == contract.KindCheckpoint {
		spec, _, err := bd.SpecOf(container.ID)
		if err != nil {
			return err
		}
		if err := checkAcceptance(container, a, spec); err != nil {
			return err
		}
	}
	if evidence, err := evidenceOnly(container, a); err != nil || evidence {
		return err // nothing to publish: the human's OK in the session closes the Approval
	}
	if err := ApprovalMR.Open(container, a, true); err != nil {
		return fmt.Errorf("luffy.OpenFallbackMR: approval %s: open MR: %w", approvalID, err)
	}
	return nil
}

// approvalPromptAFK renders the headless session Run drives: the shared core
// between the AFK head and tail, the tail carrying the Draft block.
func approvalPromptAFK(approvalID string, chart, hasSpec bool, surgeries []bd.Bead, historyLine string) string {
	return fmt.Sprintf(approvalAFKHead+approvalScope+coreFor(chart)+approvalAFKTail, approvalID, surgerySlot(hasSpec, surgeries), "", contract.DraftInstruction(approvalID), diffForPacket, historyLine)
}

// approvalPromptAFKWait renders the gitlab-without-auto-approve variant: the same core,
// a tail with no History ending line.
func approvalPromptAFKWait(approvalID string, chart, hasSpec bool, surgeries []bd.Bead) string {
	return fmt.Sprintf(approvalAFKWaitHead+approvalScope+coreFor(chart)+approvalAFKWaitTail, approvalID, surgerySlot(hasSpec, surgeries), "", contract.DraftInstruction(approvalID), diffForPacket)
}

// runApproval is the AFK Approval arm (Spec D8, the Usopp hybrid): run the
// headless session that writes the Decision Packet, check its outcome line and the
// written packet, then hand the approved close to the publish with the session's
// Drafts. Any miss is an error and closes nothing.
//
// The dispatched Approval is claimed by the dispatching actor, and the re-approval
// History write (appendHistory) runs under bd.UnderClaim of that Approval. A hand-run
// `mugicrew reconcile` takes the same claim first (ADR 0470, which amends ADR 0423 §1).
func runApproval(ctx contract.Ctx, bead contract.Bead) error {
	a, err := bd.Show(bead.ID)
	if err != nil || !a.Open() {
		return err // already closed by a prior dispatch: no double close
	}
	pin, ok := git.ParseCommit(a.Description)
	if !ok {
		return fmt.Errorf("luffy.Run: approval %s carries no Commit: pin", bead.ID)
	}
	if a.HasLabel(registry.AutoApproveFailedLabel) {
		return nil // a stale dispatch cannot resume an Approval already handed to HITL
	}
	if decisionPending(a) {
		return handOffDecision(a, pin, "")
	}
	patchID, _ := git.ParsePatchID(a.Description) // a Chart's Approval carries one beside the pin; the session must keep it
	parent, chart, specID, surgeries, err := intentBehind(a)
	if err != nil {
		return fmt.Errorf("luffy.Run: %w", err)
	}
	// A tip that moved (a hold's fix, a Critique's) strands this Approval: retire it before a session
	// burns on it. Paused, awaiting-undraft and unreadable heads stay as they are; OpenApprovalMR
	// refuses the same pin as a backstop. Review (Checkpoint) or gateChart (Chart) files what follows.
	if !bd.Paused(parent) && !bd.Paused(a) && !bd.AwaitingUndraft(a) {
		if head, err := approvalHead(parent); err == nil && head != "" && head != pin {
			return bd.CloseOnPublish(ctx, a.ID, bd.ApprovalObsoletedReason, nil)
		}
	}
	if err := checkAcceptance(parent, a, specID); err != nil {
		return staleApproval(ctx, parent, a, err)
	}
	strategy, err := git.LandStrategyName()
	if err != nil {
		return fmt.Errorf("luffy.Run: approval %s: %w", bead.ID, err)
	}
	auto := ReadAutoApprove()
	line := afkHistoryLine(auto)                            // read once: the prompt and the check share it
	waits := strategy == git.LandStrategyGitlab && !auto.On // push takes the non-gitlab leg; the human's un-draft approves: no History ending
	prompt := approvalPromptAFK(bead.ID, chart, specID != "", surgeries, line)
	if waits {
		line, prompt = "", approvalPromptAFKWait(bead.ID, chart, specID != "", surgeries)
	}
	prompt, err = withRespin(withCarried(prompt, carriedLapsFor(a)), parent)
	if err != nil {
		return fmt.Errorf("luffy: respin packet: %w", err)
	}
	prompt = contract.WithDecisionSources(prompt, a.DecisionSourceIDs(specID)...)
	if strings.Contains(a.Description, bd.ReceiptPrefix) || a.Metadata[bd.ReviewProof] != nil {
		prompt += "\nRead the original Review proof on the Approval (review_proof metadata or Acceptance proof: line). Independently inspect its linked evidence. Preserve the proof unchanged. Keep CI and deployment-only checks pending until separately confirmed."
	}
	inv, err := contract.NewInvocation(bead.ID, contexts.Focus(prompt, parent))
	if err != nil {
		return err
	}
	before := a
	var proof string
	if parent.Kind == contract.KindCheckpoint {
		proof, err = bd.PacketProof(a)
		if err != nil {
			return err
		}
		if proof != "" && a.Metadata[bd.ReviewProof] == nil {
			if err := bd.SetMetadataUnder(a.ID, bd.ReviewProof, proof, bd.UnderClaim(a.ID)); err != nil {
				return err
			}
		}
	}
	a, outcome, _, open, err := bd.RunSession(ctx, inv, bd.Show)
	if err != nil || !open {
		return err // swept or closed during the run: done, no further writes
	}
	if a.Parent != before.Parent || a.ID != before.ID || a.Status != before.Status || a.Assignee != before.Assignee || bd.ClaimTokenOf(a) != bd.ClaimTokenOf(before) {
		return fmt.Errorf("approval changed the reviewed claim")
	}
	if proof != "" {
		got, err := bd.PacketProof(a)
		if err != nil || got != proof || a.Metadata[bd.ReviewProof] == nil {
			return fmt.Errorf("approval changed the reviewed proof or claim")
		}
	}
	if reason, held := strings.CutPrefix(outcome, decisionOutcome); held {
		if strings.TrimSpace(reason) == "" {
			return fmt.Errorf("approval %s: missing decision reason", a.ID)
		}
		return handOffDecision(a, pin, strings.TrimSpace(reason))
	}
	if a.HasLabel(registry.AutoApproveFailedLabel) {
		return nil
	}
	if decisionPending(a) {
		return handOffDecision(a, pin, "")
	}
	if !strings.HasPrefix(outcome, approvedOutcome) {
		return fmt.Errorf("luffy.Run: approval %s: final line %q is not an %s outcome", bead.ID, outcome, approvedOutcome)
	}
	if err := checkAcceptance(parent, a, specID); err != nil {
		return staleApproval(ctx, parent, a, err)
	}
	if err := checkPacket(bd.RemoveBodyLine(a.Description, bd.ReceiptPrefix), pin, patchID, line); err != nil {
		return fmt.Errorf("luffy.Run: approval %s: %w", bead.ID, err)
	}
	if strategy == git.LandStrategyGitlab {
		container, err := bd.Show(a.Parent)
		if err != nil {
			return fmt.Errorf("luffy.Run: approval %s: %w", bead.ID, err)
		}
		if evidence, err := evidenceOnly(container, a); err != nil {
			return fmt.Errorf("luffy.Run: approval %s: %w", bead.ID, err)
		} else if evidence { // no diff, so no MR: auto-approve closes it, else a human does
			if !waits {
				return bd.CloseOnPublish(ctx, bead.ID, bd.ApprovedReason, nil)
			}
			if err := handOffDecision(a, pin, evidenceOnlyDecision); err != nil {
				return err
			}
			return bd.EdgesOnPublish(ctx, bead.ID, nil)
		}
		if waits {
			if open, draft, err := ApprovalMR.Draft(container); err != nil {
				return fmt.Errorf("luffy.Run: approval %s: read MR: %w", bead.ID, err)
			} else if open && !draft { // a re-approval: the un-draft may already vouch (ADR 0382 §5)
				if err := reapprove(ctx, container, a); err != nil {
					return fmt.Errorf("luffy.Run: approval %s: %w", bead.ID, err)
				}
				return nil
			}
		}
		// auto-approve on: the MR opens ready (a reused Draft MR is un-drafted), then the Approval
		// closes approved; off: it opens as a GitLab Draft and the Approval stays open, waiting
		if err := ApprovalMR.Open(container, a, waits); err != nil {
			return fmt.Errorf("luffy.Run: approval %s: open MR: %w", bead.ID, err)
		}
		if waits {
			return bd.EdgesOnPublish(ctx, bead.ID, nil) // no-close publish (ADR 0079 §5): offshoot Drafts publish, the Approval stays open
		}
	}
	return bd.CloseOnPublish(ctx, bead.ID, bd.ApprovedReason, nil)
}

// checkPacket requires the written Approval body to keep the claimed pin verbatim
// and first, the Patch-id: line the Approval carried (patchID, if any) verbatim directly
// after it, to hold a packet beyond them, and to end Approval History with the run's
// expected line.
func checkPacket(body, pin, patchID, line string) error {
	pinLine := git.CommitPin(pin)
	lines := strings.SplitN(strings.TrimSpace(body), "\n", 3)
	if strings.TrimSpace(lines[0]) != pinLine {
		return fmt.Errorf("the body does not start with %q", pinLine)
	}
	head := pinLine
	if patchID != "" {
		patchLine := git.PatchIDPin(patchID)
		if len(lines) < 2 || strings.TrimSpace(lines[1]) != patchLine {
			return fmt.Errorf("the body does not keep %q directly after the pin", patchLine)
		}
		head += "\n" + patchLine
	}
	if len(strings.TrimSpace(body)) <= len(head) {
		return fmt.Errorf("the Decision Packet was not written")
	}
	if line == "" { // gitlab without auto-approve: Go writes the ending, so the session writes none
		if historyEndsAny(body) {
			return fmt.Errorf("Approval History ends with an auto-approved line, but auto-approve is off")
		}
		return nil
	}
	if last, in := bd.ApprovalHistoryLast(body); !in || last != line {
		return fmt.Errorf("Approval History does not end with %q", line)
	}
	return nil
}

// historyEndsAny is whether the body's Approval History ends with any auto-approved line.
func historyEndsAny(body string) bool {
	last, _ := bd.ApprovalHistoryLast(body)
	return strings.HasPrefix(last, bd.AutoApprovedPrefix)
}

// approvalHead is ApprovalMR.Head, "" for a port without one.
func approvalHead(container bd.Bead) (string, error) {
	if ApprovalMR.Head == nil {
		return "", nil
	}
	return ApprovalMR.Head(container)
}
