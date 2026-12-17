package zoro

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contexts"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/route"
)

const proposalKey = "verification_proposal_v1"

var ErrCorrection = errors.New("verification plan correction required")

// An operator proposal is only input to review. It never authorizes a Build.
type proposal struct {
	Input, Base, Rows, Digest string
	FreshBudget               bool
}

func canonical(plan []bd.PlannedCheck) string {
	var keys []string
	for _, c := range plan {
		keys = append(keys, c.ID+"\x00"+c.Method+"\x00"+strings.Join(strings.Fields(c.Evidence), " "))
	}
	slices.Sort(keys)
	return strings.Join(slices.Compact(keys), "\n")
}

func correction(s bd.Bead, base, input, rows string, ids []string, prior []bd.PlannedCheck) (proposal, error) {
	plan, err := bd.AdoptionRows(s, rows)
	if err != nil {
		return proposal{}, err
	}
	names, err := bd.AcceptanceIDs(rows)
	if err != nil || len(ids) == 0 || !slices.Equal(ids, names) {
		return proposal{}, errors.New("correction needs the original manifest")
	}
	if err := bd.ValidatePlanMethods(bd.PlanRepo(s), plan); err != nil {
		return proposal{}, err
	}
	remaining := slices.Clone(plan)
	for _, c := range prior {
		unsupported := bd.ValidatePlanMethods(bd.PlanRepo(s), []bd.PlannedCheck{c}) != nil
		i := slices.IndexFunc(remaining, func(n bd.PlannedCheck) bool {
			return n.ID == c.ID && n.Evidence == c.Evidence && (n.Method == c.Method || unsupported)
		})
		if i < 0 {
			return proposal{}, fmt.Errorf("missing retained obligation %s/%s", c.ID, c.Method)
		}
		remaining = slices.Delete(remaining, i, i+1)
	}
	if canonical(plan) == canonical(prior) {
		return proposal{}, errors.New("unchanged verification proposal")
	}
	key := bd.PlanDigest(s, input)
	return proposal{key, base, retainedRows(ids, plan), bd.PlanDigest(s, key+"\x00"+canonical(plan)), false}, nil
}

// SubmitVerification reads complete Verify rows. Recompute the input from the
// live checkpoint, never from the caller's unrelated working directory HEAD.
func SubmitVerification(args []string, r io.Reader) error {
	if len(args) != 2 {
		return errors.New("usage: mugicrew plan-supplement CHECKPOINT-OR-PINNED-CRITIQUE INPUT-DIGEST < complete-plan.txt")
	}
	raw, err := io.ReadAll(io.LimitReader(r, 65537))
	if err != nil {
		return err
	}
	if len(raw) > 65536 {
		return errors.New("verification proposal too large")
	}
	target, err := bd.Show(args[0])
	if err != nil {
		return err
	}
	id := target.ID
	if target.Kind == contract.KindCritique {
		if d, e := route.Route(target); e != nil || d.Mode != route.Replace {
			return errors.New("expected pinned Critique")
		}
		id = target.Parent
	}
	return git.WithPlanLock(id, func() error {
		return bd.WithLandLock(func(lock bd.Serializer) error {
			cp, err := bd.Show(id)
			if err != nil {
				return err
			}
			if cp.Kind != contract.KindCheckpoint || !cp.Open() || bd.Paused(cp) {
				return errors.New("expected an active Checkpoint")
			}
			children, err := bd.ListChildren(id)
			if err != nil {
				return err
			}
			if !slices.ContainsFunc(children, func(b bd.Bead) bool {
				return b.Parent == id && b.Unclosed() && !b.Draft() && (b.Kind == contract.KindBuild || b.Kind == contract.KindCritique)
			}) {
				return errors.New("no existing Build or Critique owner")
			}
			sid, found, err := bd.SpecOf(id)
			if err != nil || !found {
				return fmt.Errorf("cannot resolve Spec for %s", id)
			}
			spec, err := bd.VerificationSpec(sid)
			if err != nil {
				return err
			}
			if spec.Open() {
				return errors.New("Spec is still open")
			}
			repo := contexts.RepoOf(cp)
			base, err := VerificationBase(repo, target, git.BranchName(string(cp.Kind), id))
			if err != nil {
				return err
			}

			ids, prior, err := bd.CheckpointPlan(cp, spec)
			if err != nil {
				return err
			}
			input, _, _, _, _, err := proposalInput(cp, spec, base, ids, prior)
			if err != nil {
				return err
			}
			if args[1] != bd.PlanDigest(spec, input) {
				if target.Kind == contract.KindCritique {
					return errors.New("verification input changed")
				}
				// Only non-replacement efforts can supply an alternate base by branch.
				matched := false
				for _, b := range children {
					if b.Parent != id || !b.Unclosed() || b.Draft() || (b.Kind != contract.KindBuild && b.Kind != contract.KindCritique) {
						continue
					}
					_, pb := git.ParseBase(b.Description)
					_, pt := git.ParseTip(b.Description)
					if pb && pt && b.Kind == contract.KindCritique {
						continue
					}
					alt, e := repo.MergeBase(repo.Mainline(), git.EffortBranch(b.ID))
					if e != nil {
						continue
					}
					if !pb && !pt && !bd.CombinedOwner(b) && !repo.IsAncestor(base, alt) {
						continue
					}
					other, _, _, _, _, e := proposalInput(cp, spec, alt, ids, prior)
					if e == nil && bd.PlanDigest(spec, other) == args[1] {
						matched = true
						base = alt
						input = other
						break
					}
				}
				if !matched {
					return errors.New("verification input changed")
				}
			}
			if bd.Adopted(cp, spec, base) {
				return errors.New("plan already approved")
			}
			history, _, err := feedbackHistory(id, spec, input)
			if err != nil {
				return err
			}
			if len(history) == 0 {
				return errors.New("no rejected verification plan")
			}
			p, err := correction(spec, base, input, string(raw), ids, prior)
			if err != nil {
				return err
			}
			var old proposal
			if json.Unmarshal(cp.Metadata[proposalKey], &old) == nil && old.Digest == p.Digest {
				return errors.New("duplicate proposal")
			}
			if err = checkRejected(id, spec, input, p); err != nil {
				return err
			}
			p.FreshBudget = len(history) >= 2
			return bd.SetMetadataUnder(id, proposalKey, p, lock)
		})
	})
}

func checkRejected(id string, s bd.Bead, input string, p proposal) error {
	notes, err := bd.Comments(id)
	if err != nil {
		return err
	}
	for _, n := range notes {
		if strings.HasPrefix(n.Text, feedbackPrefix(s, input)) && strings.Contains(n.Text, "candidate="+p.Digest) ||
			strings.HasPrefix(n.Text, feedbackPrefix(s, input+"\x00proposal:"+p.Digest)) {
			return fmt.Errorf("%w: previously rejected rows", ErrCorrection)
		}
	}
	return nil
}
