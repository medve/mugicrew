package git

import "fmt"

// AlignRetry advances a retained effort only when its checkpoint has already
// picked up a newer mainline base. Compute a clean merge first so a conflict
// cannot leave a partially merged checkout. The submission checks still apply.
func (r Repo) AlignRetry(id, checkpoint string) error {
	head, err := r.Head("HEAD")
	if err != nil {
		return err
	}
	tip, err := r.Head("refs/heads/" + checkpoint)
	if err != nil {
		return err
	}
	if head == tip {
		return nil
	}
	old, err := r.MergeBase(r.Mainline(), head)
	if err != nil {
		return err
	}
	next, err := r.MergeBase(r.Mainline(), tip)
	if err != nil || old == next {
		return err
	}
	if r.IsAncestor(next, old) {
		return nil
	}
	if !r.IsAncestor(old, next) {
		return fmt.Errorf("checkpoint base is not a descendant of the retained base")
	}
	if _, err = r.VerifyEffortHead(id, head); err != nil {
		return err
	}
	target := tip
	if !r.IsAncestor(head, tip) {
		tree, err := r.run("merge-tree", "--write-tree", head, tip)
		if err != nil {
			return fmt.Errorf("cannot align retained effort with checkpoint %s: %w", tip, err)
		}
		target, err = r.run("commit-tree", tree, "-p", head, "-p", tip, "-m", "Merge current checkpoint before verification")
		if err != nil {
			return err
		}
	}
	if now, err := r.Head("refs/heads/" + checkpoint); err != nil || now != tip {
		return ErrVerificationStale
	}
	if _, err = r.VerifyEffortHead(id, head); err != nil {
		return err
	}
	if _, err = r.run("merge", "--ff-only", target); err != nil {
		return err
	}
	_, err = r.VerifyEffortHead(id, target)
	return err
}

// PublishedRewrite identifies a previous successful CAS whose close was interrupted.
func (r Repo) PublishedRewrite(id, tip string) bool {
	proof, err := r.Head(verifiedReplacePrefix + id)
	return err == nil && proof == tip
}
