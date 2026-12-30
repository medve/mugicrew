package luffy

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contexts"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/registry"
)

// errMovedTip is an Approval pinned to a commit its Checkpoint has moved past. Retrying it
// cannot help: only a Review of the new tip can vouch for it.
var errMovedTip = errors.New("the Checkpoint moved past the approved commit")

// reviewedAt is whether the Review proof on a names pin. The session rewrites the packet, so a
// pin it shortened or mistyped must not pass for a Checkpoint that moved.
func reviewedAt(a bd.Bead, pin string) bool {
	line, err := bd.PacketProof(a)
	var p bd.AcceptanceProof
	return err == nil && json.Unmarshal([]byte(line), &p) == nil && p.Head == pin
}

func checkAcceptance(cp, a bd.Bead, spec string) error {
	if cp.Kind != contract.KindCheckpoint {
		return nil
	}
	scope, err := bd.AcceptanceFor(cp, spec)
	if err != nil {
		return err
	}
	if len(scope.IDs) == 0 && !bd.Protected(cp) && !strings.Contains(a.Description, bd.ReceiptPrefix) && a.Metadata[bd.ReviewProof] == nil {
		return nil
	}
	pin, ok := git.ParseCommit(a.Description)
	head, err := contexts.RepoOf(cp).Head(git.BranchName(string(contract.KindCheckpoint), cp.ID))
	switch {
	case err != nil:
		return fmt.Errorf("acceptance evidence for %s: read the Checkpoint tip: %w", cp.ID, err)
	case !ok:
		return fmt.Errorf("acceptance evidence for %s: the Approval has no Commit: pin", cp.ID)
	case head != pin && !reviewedAt(a, pin):
		return fmt.Errorf("acceptance evidence for %s: the Approval's Commit: pin is not the reviewed commit", cp.ID)
	case head != pin:
		return fmt.Errorf("acceptance evidence stale for %s: %w", cp.ID, errMovedTip)
	}
	if err := bd.CheckCombinedTree(cp, contexts.RepoOf(cp), pin); err != nil {
		return err
	}
	return scope.Check(a, pin, cp.HasLabel(bd.DeferredSuite))
}

// Only a claimed, unattended Approval can retire its own stale packet.
// Keep human decisions and existing holds with their owners.
func staleApproval(ctx contract.Ctx, cp, approval bd.Bead, err error) error {
	if !errors.Is(err, errMovedTip) && !errors.Is(err, bd.ErrStaleProof) && !errors.Is(err, bd.ErrMissingSuite) && !errors.Is(err, bd.ErrAcceptanceGap) {
		return err
	}
	if bd.Paused(cp) || bd.Paused(approval) || decisionPending(approval) || bd.AwaitingUndraft(approval) || approval.HasLabel(registry.AutoApproveFailedLabel) {
		return err
	}
	return bd.CloseOnPublish(ctx, approval.ID, "obsolete: fresh acceptance proof required", nil)
}
