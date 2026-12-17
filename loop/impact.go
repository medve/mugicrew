package loop

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contexts"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
)

// The unread inbox and application of an acknowledged decision have separate
// lifetimes. Only references and status cross the board boundary.
type Impact struct {
	Change
	Since time.Time
	State string
}
type impactScope struct {
	Decision string
	Targets  map[string][]string
	External []string
}

func (b *SprintBoard) rememberImpact(c Change) {
	if c.Comment == "" && c.Kind != "description" {
		return
	}
	if !slices.ContainsFunc(b.Impacts, func(i Impact) bool { return i.ID == c.ID }) {
		if c.Observed.IsZero() {
			c.Observed = b.At
		}
		b.Impacts = append(b.Impacts, Impact{Change: c, Since: c.Observed, State: "verify-scope"})
	}
}

func impactKey(id string) string { return "jira_impact_" + id }

var refID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,126}$`)

// RecordImpact records the disposition made during the normal owner review.
// It cannot acknowledge a comment, write to Jira, start work or release a hold.
func RecordImpact(common string, args []string) error {
	if len(args) < 3 {
		return errors.New("usage: mugicrew record-impact CHANGE OWNER CHECKPOINT:AC[,AC]... | no-code:DECISION")
	}
	board, err := ReadBoard(common)
	if err != nil || !board.healthy() {
		return errors.New("a fresh sprint board is required")
	}
	var c Change
	for _, v := range board.Impacts {
		if v.ID == args[0] {
			c = v.Change
		}
	}
	for _, v := range board.Pending {
		if v.ID == args[0] {
			c = v
		}
	}
	if c.ID == "" || c.Owner == "" || c.Owner != args[1] || !c.Delivered || (c.Comment == "" && c.Kind != "description") {
		return errors.New("expected a delivered revision and its current owner")
	}
	scope := impactScope{Targets: map[string][]string{}}
	for _, arg := range args[2:] {
		id, refs, ok := strings.Cut(arg, ":")
		if !ok || !refID.MatchString(id) {
			return errors.New("invalid impact target")
		}
		if id == "no-code" {
			if len(args) != 3 || !refID.MatchString(refs) {
				return errors.New("expected a single decision reference")
			}
			scope.Decision = refs
			continue
		}
		if id == "ci" || id == "deployed" {
			if !refID.MatchString(refs) {
				return errors.New("invalid external evidence reference")
			}
			scope.External = append(scope.External, arg)
			continue
		}
		if _, dup := scope.Targets[id]; dup {
			return errors.New("duplicate checkpoint")
		}
		ids := strings.Split(refs, ",")
		for _, ac := range ids {
			if !refID.MatchString(ac) {
				return errors.New("invalid acceptance ID")
			}
		}
		scope.Targets[id] = ids
	}
	if len(scope.Targets) == 0 && scope.Decision == "" {
		return errors.New("missing affected checkpoints")
	}
	return bd.WithLandLock(func(lock bd.Serializer) error {
		owner, err := bd.Show(c.Owner)
		if err != nil {
			return err
		}
		o, known := board.WorkOwners[c.Ticket]
		if !known || o.Unresolved {
			return errors.New("owner unknown")
		}
		if !retainedImpact(c, o) && (!owner.Open() || owner.Draft() || bd.Paused(owner) || board.WorkOwners[c.Ticket].destination() != owner.ID || board.WorkOwners[c.Ticket].Held) {
			return errors.New("owner unavailable")
		}
		if scope.Decision != "" {
			if !decisionVerified(c, scope.Decision) {
				return errors.New("expected a closed decision referencing this change")
			}
		}
		for id, ids := range scope.Targets {
			cp, err := bd.Show(id)
			if err != nil || cp.Kind != contract.KindCheckpoint || cp.Draft() {
				return fmt.Errorf("unknown checkpoint %s", id)
			}
			if cp.ID != owner.ID && cp.Parent != owner.ID && !slices.Contains(strings.Fields(cp.Description), c.ID) {
				return fmt.Errorf("no change reference on %s", id)
			}
			spec, ok, err := bd.SpecOf(id)
			if err != nil || !ok {
				return fmt.Errorf("no Spec for %s", id)
			}
			manifest, _, err := bd.AcceptanceFor(cp, spec)
			for _, ac := range ids {
				if err != nil || !slices.Contains(manifest, ac) {
					return fmt.Errorf("unknown criterion %s on %s", ac, id)
				}
			}
		}
		if raw := owner.Metadata[impactKey(c.ID)]; raw != nil {
			var prev impactScope
			if json.Unmarshal(raw, &prev) != nil {
				return errors.New("invalid prior scope")
			}
			if slices.ContainsFunc(prev.External, func(ref string) bool { return !slices.Contains(scope.External, ref) }) {
				return errors.New("cannot replace required external evidence")
			}
			if prev.Decision != scope.Decision {
				return errors.New("cannot replace an existing disposition")
			}
			for id, acs := range prev.Targets {
				for _, ac := range acs {
					if !slices.Contains(scope.Targets[id], ac) {
						return errors.New("cannot remove an existing criterion")
					}
				}
			}
		}
		return bd.SetMetadataUnder(owner.ID, impactKey(c.ID), scope, lock)
	})
}

func decisionVerified(c Change, id string) bool {
	d, err := bd.Show(id)
	if err != nil || d.Status != "closed" || d.Kind != contract.KindPivot || d.Closed.Before(c.Observed) {
		return false
	}
	marker := "No code required " + c.ID + " " + c.Owner
	if d.CloseReason == bd.ApprovedReason { // legacy receipt
		return slices.Contains(strings.Split(d.Description, "\n"), marker)
	}
	source, ok := strings.CutPrefix(d.CloseReason, bd.DismissedCloseReason(marker+" — "))
	if !ok || strings.TrimSpace(source) == "" {
		return false
	}
	cp, found, err := bd.PivotCheckpoint(id)
	if err != nil || !found {
		return false
	}
	if cp == c.Owner {
		return true
	}
	target, err := bd.Show(cp)
	return err == nil && target.Parent == c.Owner
}

// Match the approved tree even when landing squashes the original commits.
func verifiedImpact(cp bd.Bead, ids []string, since time.Time, change string) bool {
	if cp.Kind != contract.KindCheckpoint || cp.Status != "closed" || len(ids) == 0 {
		return false
	}
	repo := contexts.RepoOf(cp)
	landed, ok, err := contexts.Landed(cp, git.TrailerFor(string(cp.Kind), cp.ID), git.LandedBase)
	if err != nil || !ok || landed == "" || cp.CloseReason != bd.LandedReason+" "+landed {
		return false
	}
	tree, err := repo.Head(landed + "^{tree}")
	if err != nil || !repo.IsAncestor(landed, repo.Mainline()) {
		return false
	}
	spec, found, err := bd.SpecOf(cp.ID)
	if err != nil || !found {
		return false
	}
	manifest, checks, err := bd.AcceptanceFor(cp, spec)
	if err != nil {
		return false
	}
	for _, id := range ids {
		if !slices.Contains(manifest, id) {
			return false
		}
	}
	approvals, err := bd.ChildrenOfKind(cp.ID, contract.KindApproval)
	if err != nil {
		return false
	}
	if change == "" {
		for _, check := range checks {
			if !slices.Contains(ids, check.ID) || (check.Method != "ci" && check.Method != "deployed") {
				continue
			}
			if !slices.ContainsFunc(approvals, func(a bd.Bead) bool {
				return a.ApprovedClosed() && slices.Contains(strings.Split(a.Description, "\n"), "Verified "+check.Method+" "+cp.ID+" "+landed)
			}) {
				return false
			}
		}
	}
	for _, a := range approvals {
		if !a.ApprovedClosed() || a.Closed.Before(since) {
			continue
		}
		pin, ok := git.ParseCommit(a.Description)
		if !ok || bd.CheckPacketProof(a, pin, manifest, cp.HasLabel(bd.DeferredSuite)) != nil {
			continue
		}
		if change != "" {
			raw, e := bd.PacketProof(a)
			var receipt bd.AcceptanceProof
			if e != nil || json.Unmarshal([]byte(raw), &receipt) != nil || slices.ContainsFunc(ids, func(id string) bool {
				return !slices.Contains(strings.Fields(receipt.Evidence[id]), "change:"+change)
			}) {
				continue
			}
		}
		reviewed, err := repo.Head(pin + "^{tree}")
		if err == nil && tree == reviewed && bd.CheckCombinedTree(cp, repo, pin) == nil {
			return true
		}
	}
	return false
}

func impactState(i Impact, scope impactScope, verify func(string, []string) bool) string {
	if scope.Decision != "" && decisionVerified(i.Change, scope.Decision) {
		return "no-code"
	}
	if len(scope.Targets) == 0 {
		return "verify-scope"
	}
	for id, ids := range scope.Targets {
		if !verify(id, ids) {
			return "awaiting-evidence"
		}
	}
	if i.ID != "" {
		for id, ids := range scope.Targets {
			cp, err := bd.Show(id)
			if err != nil {
				return "awaiting-evidence"
			}
			spec, ok, err := bd.SpecOf(id)
			if err != nil || !ok {
				return "awaiting-evidence"
			}
			_, checks, err := bd.AcceptanceFor(cp, spec)
			if err != nil {
				return "awaiting-evidence"
			}
			for _, check := range checks {
				if slices.Contains(ids, check.ID) && (check.Method == "ci" || check.Method == "deployed") && !slices.ContainsFunc(scope.External, func(ref string) bool { return strings.HasPrefix(ref, check.Method+":") }) {
					return "awaiting-" + check.Method
				}
			}
		}
	}
	for _, ref := range scope.External {
		kind, id, _ := strings.Cut(ref, ":")
		d, err := bd.Show(id)
		if err != nil || !d.ApprovedClosed() || d.Kind != contract.KindApproval || d.Closed.Before(i.Since) {
			return "awaiting-" + kind
		}
		for cp := range scope.Targets {
			target, err := bd.Show(cp)
			sha, ok := strings.CutPrefix(target.CloseReason, bd.LandedReason+" ")
			if err != nil || !ok || !slices.Contains(strings.Split(d.Description, "\n"), "Verified "+kind+" "+i.ID+" "+cp+" "+sha) {
				return "awaiting-" + kind
			}
		}
	}
	return "verified"
}

func (b *SprintBoard) checkImpacts() {
	if b.GraphError || b.MRError || b.Error != "" {
		return
	}
	// Rotate pending work. Bound evidence lookups independently of inbox size.
	count := min(len(b.Impacts), 4)
	pending := slices.Clone(b.Impacts[count:])
	for _, i := range b.Impacts[:count] {
		i.State = "verify-owner"
		o, ok := b.WorkOwners[i.Ticket]
		retained := ok && retainedImpact(i.Change, o)
		if !retained && (!ok || o.destination() == "" || o.Held) {
			pending = append(pending, i)
			continue
		}
		if !retained && o.destination() != i.Owner {
			i.Owner = o.destination()
			i.Delivered = false
		}
		if i.Owner != "" && i.Delivered {
			if owner, err := bd.Show(i.Owner); err == nil {
				var scope impactScope
				i.State = "verify-scope"
				if json.Unmarshal(owner.Metadata[impactKey(i.ID)], &scope) == nil {
					i.State = impactState(i, scope, func(id string, ids []string) bool {
						cp, err := bd.Show(id)
						return err == nil && verifiedImpact(cp, ids, i.Since, i.ID)
					})
				}
			}
		}
		if i.State == "verified" || i.State == "no-code" {
			slog.Info("sprint.applied", "change", i.ID, "owner", i.Owner, "state", i.State)
			continue
		}
		pending = append(pending, i)
	}
	b.Impacts = pending
}

// A landed owner leaves the open graph before deployment evidence arrives.
// Only an existing scoped receipt and an unambiguous historical binding can
// retain it. A replacement or a competing destination invalidates the link.
func retainedImpact(c Change, o WorkOwner) bool {
	if o.Unresolved || !c.Delivered || c.Owner == "" || o.Held || o.Checkpoint != "" {
		return false
	}
	cp, err := bd.Show(c.Owner)
	if err != nil || cp.Kind != contract.KindCheckpoint || cp.Status != "closed" || bd.Paused(cp) || !strings.HasPrefix(cp.CloseReason, bd.LandedReason+" ") || o.Initiative != "" && o.Initiative != cp.Parent {
		return false
	}
	var scope impactScope
	if json.Unmarshal(cp.Metadata[impactKey(c.ID)], &scope) != nil || len(scope.Targets[cp.ID]) == 0 {
		return false
	}
	if heads, err := bd.FeedbackHeads(cp); err != nil || len(heads) > 0 {
		return false
	}
	if next, err := bd.SupersededBy(cp.ID); err != nil || next != "" {
		return false
	}
	if cp.Parent != "" {
		parent, err := bd.Show(cp.Parent)
		if err != nil || bd.Paused(parent) {
			return false
		}
	}
	history, err := bd.HistoryByRef("jira-" + c.Ticket)
	if err != nil {
		return false
	}
	bound := false
	for _, x := range history {
		if x.ID == cp.ID {
			bound = true
			continue
		}
		if x.Unclosed() && x.ID != cp.Parent {
			return false
		}
		if target, ok := strings.CutPrefix(x.CloseReason, bd.DuplicateReason+" "); ok {
			fields := strings.Fields(target)
			if len(fields) == 0 || fields[0] != cp.ID {
				return false
			}
			bound = true
		}
	}
	return bound
}
