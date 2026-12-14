package main

import (
	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/cfglayer"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"slices"
	"strings"
)

// Only the independent reviewer judges semantic equivalence. Verify the
// provenance of both findings before borrowing the Review profile.
func (c appCtx) ForCritique(b bd.Bead) (contract.Ctx, string, error) {
	prior := ""
	for _, label := range b.Labels {
		if id, ok := strings.CutPrefix(label, "repeat-of:"); ok {
			if prior != "" {
				return c.ForKind(b.Kind)
			}
			prior = id
		}
	}
	if prior == "" || b.Parent == "" || prior == b.ID {
		return c.ForKind(b.Kind)
	}
	root, err := git.RepoRoot()
	if err != nil {
		return nil, "", err
	}
	var cfg struct {
		Escalation struct {
			Repeat bool `toml:"repeat_blocking"`
		} `toml:"escalation"`
	}
	if cfglayer.Decode(cfglayer.LocalPath(root), &cfg) != cfglayer.Set || !cfg.Escalation.Repeat {
		return c.ForKind(b.Kind)
	}
	siblings, err := bd.ListChildren(b.Parent)
	if err != nil {
		return nil, "", err
	}
	if repeatedFinding(b, prior, siblings) {
		return c.ForKind(contract.KindReview)
	}
	return c.ForKind(b.Kind)
}

func repeatedFinding(b bd.Bead, prior string, siblings []bd.Bead) bool {
	var prev, now, then bd.Bead
	for _, child := range siblings {
		if child.Parent != b.Parent || child.Status != "closed" {
			continue
		}
		if child.ID == prior && child.Kind == contract.KindCritique && child.HasLabel("finding:blocking") && (strings.HasPrefix(child.CloseReason, "accepted:") || strings.HasPrefix(child.CloseReason, "fixed:")) {
			prev = child
		}
		if child.Kind != contract.KindReview {
			continue
		}
		ids, ok := strings.CutPrefix(child.CloseReason, bd.CritiquedReason+" ")
		if !ok {
			continue
		}
		members := strings.Split(ids, ", ")
		if slices.Contains(members, b.ID) {
			now = child
		}
		if slices.Contains(members, prior) {
			then = child
		}
	}
	return b.Kind == contract.KindCritique && b.HasLabel("finding:blocking") && prev.ID != "" && now.ID != "" && then.ID != "" && now.ID != then.ID && !prev.Closed.IsZero() && !prev.Closed.After(now.Created)
}
