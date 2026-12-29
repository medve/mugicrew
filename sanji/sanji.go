// Package sanji holds Sanji, the prototyping crewmate. He owns the one kind
// `prototype`, a defog bead resolved by a throwaway that answers a question
// during charting (ADR 0017). Prototype is HITL: Launch composes the session
// opened by a human or the workspace's progression policy, and Run rejects AFK
// dispatch. The throwaway lands on a local side ref that never merges (ADR 0009).
package sanji

import (
	_ "embed"
	"fmt"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contexts"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
)

// Sanji is the concrete prototyping crewmate. It carries no state; the harness
// arrives on the ctx (spec §4), mirroring Nami and Zoro.
type Sanji struct{}

// Sanji satisfies the crewmate contract.
var _ contract.Crewmate = Sanji{}

// Run is the AFK path the loop would dispatch — but prototype is HITL, so this
// must never be reached. It errors loudly rather than doing loop work, mirroring
// Zoro's loud Launch default: a prototype bead is opened via Launch, never Run
// (ADR 0017 §1).
func (Sanji) Run(_ contract.Ctx, bead contract.Bead) error {
	return fmt.Errorf("sanji.Run: kind %q is HITL (prototype), not a loop kind — open it via Launch", bead.Kind)
}

// Launch composes one HITL command for a prototype bead (ADR 0017 §1).
func (Sanji) Launch(ctx contract.Ctx, bead contract.Bead) (contract.LaunchCommand, error) {
	if bead.Kind != contract.KindPrototype {
		return nil, fmt.Errorf("sanji.Launch: kind %q is not a launchable HITL kind", bead.Kind)
	}
	b, err := bd.ReadLaunchBead(bead)
	if err != nil {
		return nil, err
	}
	prompt := contract.WithDecisionSources(prototypePrompt(bead.ID, git.TempWorktreePath(bead.ID)), b.DecisionSourceIDs()...)
	inv, err := contract.NewInvocation(bead.ID, contexts.FocusByID(prompt, b.Parent, bd.Show))
	if err != nil {
		return nil, err
	}
	return ctx.Harness().LaunchCommand(inv)
}

//go:embed prompts/prototype.md
var prototypeTmpl string

// prototypePrompt is the throwaway-prototype workflow the launched session runs
// (ADR 0017 §2): the distilled prototype Crew doc, whose every capture step
// lands on the side ref (ADR 0009), run on the defog-session skeleton shared
// with Nami's grilling (ADR 0087, ADR 0088). Rationale the prompt no longer
// cites (ADR 0088 §6): the session works on effort/<id>, integrated onto
// chart/<chart-id> (ADR 0102); separable work is an offshoot Signal (ADR 0006). scratch
// is the temp-shaped path the detached throwaway tree is cut at
// (git.TempWorktreePath, keyed on the bead), so a lingering one reads as
// mugicrew's and blocks nothing (ADR 0071). Pure — asserted through the Launch seam test, mirroring
// Nami's grillingPrompt.
func prototypePrompt(prototypeID, scratch string) string {
	return fmt.Sprintf(prototypeTmpl, prototypeID, git.PrototypeRef(prototypeID), scratch, contract.DraftInstruction(prototypeID), contract.IntegrateExits(), bd.ObsoleteReason, bd.SupersededReason, git.PrototypeRef("<chart-id>"))
}
