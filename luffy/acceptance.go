package luffy

import (
	"fmt"
	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contexts"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"strings"
)

func checkAcceptance(cp, a bd.Bead, spec string) error {
	if cp.Kind != contract.KindCheckpoint {
		return nil
	}
	ids, _, err := bd.AcceptanceFor(cp, spec)
	if err != nil {
		return err
	}
	if len(ids) == 0 && !bd.Protected(cp) && !strings.Contains(a.Description, bd.ReceiptPrefix) {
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
	return bd.CheckPacketProof(a.Description, pin, ids, cp.HasLabel(bd.DeferredSuite))
}
