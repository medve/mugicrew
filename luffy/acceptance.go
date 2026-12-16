package luffy

import (
	"fmt"
	"strings"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contexts"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
)

// Review owns the receipt. The Approval writer owns the packet around it.
// Carry the validated line forward only when the writer omitted it on the same pin.
func retainProof(before, after bd.Bead) (string, error) {
	receipt := func(body string) (string, error) {
		var found string
		for line := range strings.SplitSeq(body, "\n") {
			if strings.HasPrefix(line, bd.ReceiptPrefix) {
				if found != "" {
					return "", fmt.Errorf("duplicate acceptance proof")
				}
				found = line
			}
		}
		return found, nil
	}
	original, err := receipt(before.Description)
	if err != nil {
		return "", err
	}
	written, err := receipt(after.Description)
	if err != nil {
		return "", err
	}
	if original == written {
		return after.Description, nil
	}
	pin, ok := git.ParseCommit(before.Description)
	header, tail, split := strings.Cut(after.Description, "\n")
	if written != "" || !ok || !split || header != git.CommitPin(pin) || before.ID != after.ID || before.Parent != after.Parent || before.Assignee != after.Assignee || before.Status != after.Status {
		return "", fmt.Errorf("approval changed the reviewed proof, pin or claim")
	}
	return header + "\n" + original + "\n" + tail, nil
}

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
