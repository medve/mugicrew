package luffy

import (
	"errors"
	"fmt"
	"strings"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contexts"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/registry"
)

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
	if !ok || err != nil || head != pin {
		return fmt.Errorf("acceptance evidence stale for %s", cp.ID)
	}
	if err := bd.CheckCombinedTree(cp, contexts.RepoOf(cp), pin); err != nil {
		return err
	}
	return scope.Check(a, pin, cp.HasLabel(bd.DeferredSuite))
}

// Only a claimed, unattended Approval can retire its own stale packet.
// Keep human decisions and existing holds with their owners.
func staleApproval(ctx contract.Ctx, cp, approval bd.Bead, err error) error {
	if !errors.Is(err, bd.ErrStaleProof) && !errors.Is(err, bd.ErrMissingSuite) && !errors.Is(err, bd.ErrAcceptanceGap) {
		return err
	}
	if bd.Paused(cp) || bd.Paused(approval) || decisionPending(approval) || bd.AwaitingUndraft(approval) || approval.HasLabel(registry.AutoApproveFailedLabel) {
		return err
	}
	return bd.CloseOnPublish(ctx, approval.ID, "obsolete: fresh acceptance proof required", nil)
}
