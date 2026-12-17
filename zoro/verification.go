package zoro

import (
	"errors"
	"fmt"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/route"
)

// VerificationBase reviews the target of a prescribed rewrite before the
// worker rebases. A Tip alone does not authorize a replacement.
func VerificationBase(repo git.Repo, b bd.Bead, ref string) (string, error) {
	if b.Kind == contract.KindCritique {
		d, err := route.Route(b)
		if err != nil {
			return "", err
		}
		if d.Mode == route.Replace {
			owner, err := bd.Show(b.ID)
			if err != nil {
				return "", err
			}
			if !owner.Unclosed() || owner.Draft() || owner.Kind != b.Kind || owner.Parent != b.Parent || owner.Description != b.Description {
				return "", errors.New("rewrite owner changed")
			}
			tip, err := repo.Head("refs/heads/" + d.Container)
			if err != nil {
				return "", err
			}
			if tip != d.Tip {
				if !repo.PublishedRewrite(b.ID, tip) {
					return "", git.ErrOffPin
				}
				return repo.MergeBase(repo.Mainline(), tip)
			}
			base, _ := git.ParseBase(b.Description)
			target, err := repo.Head(base + "^{commit}")
			if err != nil || target != base {
				return "", fmt.Errorf("invalid rewrite Base %q", base)
			}
			return target, nil
		}
	}
	return repo.MergeBase(repo.Mainline(), ref)
}
