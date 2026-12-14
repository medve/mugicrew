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
	ids, err := bd.SpecAcceptance(spec)
	if err != nil {
		return err
	}
	if len(ids) == 0 && !cp.HasLabel(bd.DeferredSuite) && !strings.Contains(a.Description, bd.ReceiptPrefix) {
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
	for _, l := range strings.Split(a.Description, "\n") {
		if raw, ok := strings.CutPrefix(l, bd.ReceiptPrefix); ok {
			return bd.CheckProof(raw, pin, ids, cp.HasLabel(bd.DeferredSuite))
		}
	}
	return fmt.Errorf("missing acceptance proof on %s", a.ID)
}
