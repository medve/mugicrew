// Package franky holds Franky, the AFK build/critique/conflict workhorse. He owns
// the three Checkpoint leaf kinds — build, critique, conflict — whose work reaches
// the Checkpoint branch. Each handler forks an agent that authors +
// commits its slice in its routed tree, its own effort/<id> (a Build or Critique
// squash-integrates onto checkpoint/<parent-id>; a Conflict replace-CAS publishes
// its rebase of it), then
// Franky drives the graph: one shared close tail (Jinbe spawns the Review).
// All three are AFK; his one HITL kind, the Surgery, is a dictation
// session Launch opens on its own effort/<id> (Spec D4, Spec D1).
package franky

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"text/template"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contexts"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/nami"
	"jayulabs.org/mugicrew/route"
	"jayulabs.org/mugicrew/session"
	"jayulabs.org/mugicrew/zoro"
)

// Franky is the concrete build/critique/conflict crewmate. It carries no state;
// bd access and the harness arrive on the ctx (spec §4), mirroring Nami/Zoro.
type Franky struct{}

// Franky satisfies the crewmate contract.
var _ contract.Crewmate = Franky{}

// Run is the AFK path the loop dispatches. It re-reads the bead's current graph
// neighborhood (the loop hands only ID+Kind) and switches on kind: build and
// critique share the implement job (build.md), conflict re-runs the rebase
// (conflict.md). An unowned kind is a loud error, mirroring Nami.Run.
func (Franky) Run(ctx contract.Ctx, bead contract.Bead) error {
	b, err := bd.Show(bead.ID)
	if err != nil {
		return err
	}
	if b.Kind == contract.KindConflict {
		if err := checkConflictHold(b); err != nil {
			return err
		}
	}
	if b.Metadata[session.HoldKey] != nil {
		if err := bd.ClearMetadataUnder(b.ID, session.HoldKey, bd.UnderClaim(b.ID)); err != nil {
			return err
		}
	}
	switch b.Kind {
	case contract.KindBuild, contract.KindCritique:
		return runImplement(ctx, b)
	case contract.KindConflict:
		return runConflict(ctx, b)
	default:
		return fmt.Errorf("franky.Run: kind %q has no handler", b.Kind)
	}
}

// Launch composes the HITL command a human opens. Franky's one HITL kind is the
// Surgery (Spec D4): enter on its row opens a fresh dictation session over
// surgeryPrompt, routed to effort/<id> (integrating onto checkpoint/<parent>) by
// the route arm. The prompt names the Checkpoint the Surgery joins and its bd
// context, read at launch (surgeryContext). Build, critique
// and conflict are AFK (loop-only), so Launch errors loudly for them rather than
// compose a bad command, mirroring Sanji's Run guard.
func (Franky) Launch(ctx contract.Ctx, bead contract.Bead) (contract.LaunchCommand, error) {
	if bead.Kind != contract.KindSurgery {
		return nil, fmt.Errorf("franky.Launch: kind %q is AFK (build/critique/conflict), not launchable — dispatched via Run", bead.Kind)
	}
	a, err := surgeryContext(bead.ID)
	if err != nil {
		return nil, err
	}
	inv, err := contract.NewInvocation(bead.ID, contexts.FocusUnder(surgeryPrompt(a), bead.ID, bd.Show))
	if err != nil {
		return nil, err
	}
	return ctx.Harness().LaunchCommand(inv)
}

// Seams over the non-bd legs the handlers drive: git, and the surgery
// integrate session. Every bd leg is a bd free function called directly, so the
// tests seed a bdtest graph.
var (
	commitsAhead     = git.Repo.CommitsAhead
	commitsByTrailer = git.Repo.CommitsByTrailer
	integrateSurgery = integrateEffort
)

// integrateEffort is surgery end's first leg (Spec D8, FR 33): mugicrew
// integrate in the Surgery's tree on effort/<id>. Run elsewhere, it refuses while
// effort/<id> exists, since counting then would miss the tree's work; with no
// effort branch there is nothing to integrate.
func integrateEffort(sg bd.Bead, r git.Repo) error {
	var child session.Child
	id, err := git.CurrentEffort()
	if err != nil && r != "" { // a nested Surgery's host is detached: its one child on effort/<id> integrates
		if cwd, werr := os.Getwd(); werr == nil {
			if kids := session.ProbeChildren(cwd); len(kids) == 1 {
				child, id, err = kids[0], kids[0].Effort, nil
			}
		}
	}
	if err != nil || id != sg.ID {
		refs, err := r.EffortRefs()
		if err == nil && refs.Branches[sg.ID] {
			err = fmt.Errorf("surgery end: run it in the Surgery's tree on %s, so its work is integrated first", git.EffortBranch(sg.ID))
		}
		return err
	}
	by := eventlog.ByHuman
	if session.InPane() {
		by = eventlog.ByAgent
	}
	if rc := session.IntegrateIn(child, sg, by, os.Stdout); rc != session.ExitIntegrated {
		return fmt.Errorf("surgery end: mugicrew integrate exited %d; nothing was closed", rc)
	}
	return nil
}

// implementPrompt (build.md) carries implement's four steps inline over one Build
// or Critique: test-first from the tdd Crew doc, check as you go, required local
// coverage on the final HEAD, and a self-pass from the code-review Crew doc.
// conflictPrompt (conflict.md) carries the resolution steps inline over a conflict
// bead, with the base SHA to rebase onto, and a numbered-file clash goes to the
// sequence-renumber Crew doc (ADR 0030). Both read the checkpoint-rules Crew doc for the
// effective Spec, Critiques and pivots (ADR 0005, ADR 0043–0045, ADR 0087,
// ADR 0088), keeping only the commands with their own ids filled in. Both carry the Checkpoint's Spec resolved through bd.SpecOf, so a
// Rollback successor's agent reads the real Spec, not its Rollback (Spec
// Decision 6), mirroring Usopp's reviewPrompt. Its Surgeries ride alongside
// (intent.md); the pivot section keys on the Spec alone (Spec D6). Both replace only the terminal
// graph mutation with Go — the agent authors + commits, Franky closes (FR25). Pure — asserted through the
// render tests, mirroring Zoro's slicingPrompt.
//
//go:embed prompts/build.md
var buildSrc string

//go:embed prompts/conflict.md
var conflictSrc string

//go:embed prompts/intent.md
var intentSrc string

var (
	buildTmpl    = promptTmpl("build", buildSrc)
	conflictTmpl = promptTmpl("conflict", conflictSrc)
)

// promptTmpl parses src with intent.md's shared partials.
func promptTmpl(name, src string) *template.Template {
	return template.Must(template.Must(template.New(name).Parse(src)).Parse(intentSrc))
}

// promptArgs names build.md's and conflict.md's slots; Base is conflict's only,
// Checkpoint build.md's.
// SpecID and Surgeries are independent: either, both or neither.
type promptArgs struct {
	VerificationRepo string
	Combined         bool
	DeferredSuite    bool
	BeadID           string    // the Build, Critique or Conflict
	Checkpoint       string    // a Build's or Critique's Checkpoint, its effort's container
	Base             string    // the SHA a Conflict, or a Base-pinned Critique, rebases onto
	Replace          bool      // this Critique replaces a pinned Checkpoint tip
	SpecID           string    // the Checkpoint's Spec
	Surgeries        []bd.Bead // the Checkpoint's Surgeries, filing order: ID and Title are rendered
}

// Draft is the prompt's shared Draft block.
func (a promptArgs) Draft() string { return contract.DraftInstruction(a.BeadID) }

// Exits is the prompt's shared integrate exit block.
func (promptArgs) Exits() string { return contract.IntegrateExits() }

// surgeryPrompt (surgery.md) is one dictation session over a Surgery: start
// (read the Workspace docs, claim, read the record and git log, rebuild a missing
// record, re-read the Checkpoint's children), dictation, the per-session record,
// stop (the idle line) and end (mugicrew surgery end). It names the Checkpoint
// the Surgery joins and renders each context block only when non-empty (Spec
// D10). No pivot section: a Surgery never raises a pivot, Spec or not.
// The ClosingLine splice is the Launch invoker's, unchanged. Pure.
//
//go:embed prompts/surgery.md
var surgeryTmpl string

// surgeryArgs is surgery.md's data, read from bd at launch. One template serves
// a fresh Checkpoint (only the opener) and a joined one (every block).
type surgeryArgs struct {
	ID              string // the Surgery
	Checkpoint      string // the Checkpoint it joins
	CheckpointTitle string
	SpecID          string // the Checkpoint's Spec, "" if none
	SpecTitle       string
	Earlier         []bd.Bead // closed (abandoned included) sibling Surgeries, filing order
	Builds          []bd.Bead // open Builds on the Checkpoint
	Critiques       []bd.Bead // open Critiques on the Checkpoint
}

func surgeryPrompt(a surgeryArgs) string {
	return fmt.Sprintf(surgeryTmpl, a.ID, contract.DraftInstruction(a.ID), surgeryOpener(a), surgeryBlocks(a), regexp.QuoteMeta(a.ID), strings.ReplaceAll(contract.IntegrateExits(), "\n", "\n   "))
}

func surgeryOpener(a surgeryArgs) string {
	return fmt.Sprintf("for Checkpoint %s — %s", a.Checkpoint, a.CheckpointTitle)
}

// beadList renders "- id: title" lines.
func beadList(bs []bd.Bead) string {
	lines := make([]string, len(bs))
	for i, x := range bs {
		lines[i] = fmt.Sprintf("- %s: %s", x.ID, x.Title)
	}
	return strings.Join(lines, "\n")
}

// surgeryBlocks is the optional context blocks, each present only when non-empty.
func surgeryBlocks(a surgeryArgs) string {
	var blocks []string
	if a.SpecID != "" {
		blocks = append(blocks, fmt.Sprintf(`## The Spec, as background

This Checkpoint implements Spec %[1]s: %[2]s  (read it with: bd show %[1]s)
The human's dictation is the intent; Usopp reviews this Surgery's commits against
the Surgery bead, not the Spec. If a dictated change visibly contradicts the Spec,
say so once, then follow the human: never block on it and never raise a pivot.`, a.SpecID, a.SpecTitle))
	}
	if len(a.Earlier) > 0 {
		blocks = append(blocks, "## Earlier Surgeries on this Checkpoint\n\nClosed, abandoned ones included, in filing order. Their commits are not yours;\nread what each did with bd comments <id>.\n\n"+beadList(a.Earlier))
	}
	if len(a.Builds) > 0 {
		blocks = append(blocks, "## Open Builds on this Checkpoint\n\nThey integrate onto the same branch as you, so your integrate may need a rebase.\n\n"+beadList(a.Builds))
	}
	if len(a.Critiques) > 0 {
		blocks = append(blocks, "## Open Critiques on this Checkpoint\n\nHeld, context only: never claim or close one from this session.\n\n"+beadList(a.Critiques))
	}
	if len(blocks) == 0 {
		return ""
	}
	return strings.Join(blocks, "\n\n") + "\n\n"
}

// surgeryContext reads the Surgery's Checkpoint and what bd knows of it at launch.
func surgeryContext(id string) (surgeryArgs, error) {
	sg, err := bd.Show(id)
	if err != nil {
		return surgeryArgs{}, err
	}
	cp, err := bd.Show(sg.Parent)
	if err != nil {
		return surgeryArgs{}, err
	}
	a := surgeryArgs{ID: id, Checkpoint: cp.ID, CheckpointTitle: cp.Title}
	if a.SpecID, _, err = bd.SpecOf(cp.ID); err != nil {
		return a, err
	}
	if a.SpecID != "" {
		spec, err := bd.Show(a.SpecID)
		if err != nil {
			return a, err
		}
		a.SpecTitle = spec.Title
	}
	all, err := bd.SurgeriesOf(cp.ID)
	if err != nil {
		return a, err
	}
	for _, s := range all {
		if s.ID != id && !s.Open() {
			a.Earlier = append(a.Earlier, s)
		}
	}
	if a.Builds, err = openOfKind(cp.ID, contract.KindBuild); err != nil {
		return a, err
	}
	a.Critiques, err = openOfKind(cp.ID, contract.KindCritique)
	return a, err
}

func openOfKind(cp string, k contract.Kind) ([]bd.Bead, error) {
	kids, err := bd.ChildrenOfKind(cp, k)
	return slices.DeleteFunc(kids, func(b bd.Bead) bool { return !b.Open() }), err
}

func implementPrompt(a promptArgs) string { return contract.Render(buildTmpl, a) }
func conflictPrompt(a promptArgs) string  { return contract.Render(conflictTmpl, a) }

// intentOf is the Checkpoint's intent for a prompt: its Spec and its Surgeries,
// read independently (Spec D1, D6); neither on a headless Checkpoint.
func intentOf(checkpointID string) (specID string, surgeries []bd.Bead, err error) {
	if specID, _, err = bd.SpecOf(checkpointID); err != nil {
		return "", nil, err
	}
	surgeries, err = bd.SurgeriesOf(checkpointID)
	return specID, surgeries, err
}

// buildAttempt keeps the inputs seen by the worker across the verification
// boundary.
type buildAttempt struct {
	started                       bd.Bead
	specID, scope, base, startTip string
	alignment                     *git.AlignmentConflict
}

func verificationScope(b, cp, spec bd.Bead) string {
	return strings.Join([]string{
		b.ID, string(b.Kind), b.Parent, b.Title, b.Description,
		cp.CausedBy, bd.PlanDigest(spec, ""),
		string(cp.Metadata[bd.Adoption]), string(spec.Metadata[bd.ReviewedPlan]),
		string(b.Metadata["combined_verification"]),
	}, "\x00")
}

// runImplement is the build/critique handler: fork the implement agent over the
// bead (it authors + commits its slice to the Checkpoint branch, roll-forward
// commit-only-if-dirty inside the agent), then drive the graph. An errored Run
// leaves the bead open for the next tick, mirroring runResearch.
func runImplement(ctx contract.Ctx, bead bd.Bead) error {
	specID, surgeries, err := intentOf(bead.Parent)
	if err != nil {
		return err
	}
	// A Critique with a Base: pin is the failed-gate-build one (Spec D5): the
	// prompt rebases onto that exact base before the fix. Builds and unpinned
	// Critiques carry no Base.
	var base string
	var replace bool
	if bead.Kind == contract.KindCritique {
		base, _ = git.ParseBase(bead.Description)
		_, replace = git.ParseTip(bead.Description)
	}
	args := promptArgs{Combined: bd.CombinedOwner(bead), BeadID: bead.ID, Checkpoint: bead.Parent, Base: base, Replace: base != "" && replace, SpecID: specID, Surgeries: surgeries}
	var spec bd.Bead
	if specID != "" {
		spec, err = bd.VerificationSpec(specID)
		if err != nil {
			return err
		}
	}
	if bd.NativeContext(spec) {
		args.VerificationRepo = bd.ContextOf(spec)
	} else if bd.PlanRepo(spec) == "caselaw-manage" {
		args.VerificationRepo = "caselaw-manage"
	}
	work := buildAttempt{started: bead, specID: specID}
	if err := prepareBuildBranch(&work); err != nil {
		return err
	}
	var scope strings.Builder
	if c := work.alignment; c != nil {
		fmt.Fprintf(&scope, "\nBefore verification, merge checkpoint %s into this retained effort at %s. Preserve both histories and both sides' work. Resolve only mechanical conflicts. Hold for any new decision or permission.\n", c.Tip, c.Head)
	}
	if specID != "" {
		cp, err := bd.Show(bead.Parent)
		if err != nil {
			return err
		}
		if bd.NativeContext(spec) || cp.HasLabel(bd.DeferredSuite) || strings.Contains(spec.Description, "Acceptance IDs:") || cp.Metadata[bd.Adoption] != nil || spec.Metadata[bd.ReviewedPlan] != nil {
			if bd.ObsoleteSuite(cp, spec, work.base) {
				if err := bd.RemoveLabel(cp.ID, bd.DeferredSuite); err != nil {
					return err
				}
				cp, err = bd.Show(cp.ID)
				if err != nil {
					return err
				}
			}
			_, plan, planErr := bd.CheckpointPlan(cp, spec)
			if planErr != nil {
				fmt.Fprintf(&scope, "\nLegacy check mapping needs review (%v). Read the effective Spec and checkpoint metadata. Preserve all obligations and report any unresolved gap.\n", planErr)
			}
			work.scope = verificationScope(bead, cp, spec)
			scope.WriteString("\nVerification scope from the Spec. Use current project tools and verify legacy suggestions against the actual checkout.\n")
			for _, c := range plan {
				fmt.Fprintf(&scope, "%s %s — %s\n", c.ID, c.Method, c.Evidence)
			}
			args.DeferredSuite = cp.HasLabel(bd.DeferredSuite)
			if cp.HasLabel(bd.DeferredCorpus) {
				scope.WriteString("Only for combined verification, include the required unfiltered Corpus database result as a check named make test-db.\n")
			}
		}
	}
	prompt := implementPrompt(args) + scope.String()
	prompt = contract.WithDecisionSources(prompt, bead.DecisionSourceIDs(specID)...)
	inv, err := contract.NewInvocation(bead.ID, contexts.FocusByID(prompt, bead.Parent, bd.Show))
	if err != nil {
		return err
	}
	return work.runAndFinish(ctx, inv)
}

var prepareBuildBranch = (*buildAttempt).prepareBranch

// The integration route determines the base even when no verification plan exists.
func (a *buildAttempt) prepareBranch() error {
	bead := a.started
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	repo, err := session.BuildRepo(bead, wd)
	if err != nil {
		return err
	}
	d, err := route.Route(bead)
	if err != nil {
		return err
	}
	squash := d.Mode == route.Squash && !bd.CombinedOwner(bead)
	_, pinnedTip := git.ParseTip(bead.Description)
	_, pinnedBase := git.ParseBase(bead.Description)
	// A stopped rebase detaches HEAD at an intermediate commit. Resume the
	// original effort before judging any changes made by the rebase.
	ref := "HEAD"
	if repo.RebaseInProgress() {
		ref = "refs/heads/" + d.Branch
	} else if squash && !pinnedTip && !pinnedBase {
		if effort, e := repo.CurrentEffort(); e == nil && effort == bead.ID {
			e = repo.AlignRetry(bead.ID, d.Container)
			if errors.Is(e, git.ErrVerificationStale) {
				e = repo.AlignRetry(bead.ID, d.Container)
			}
			if e != nil {
				if bead.Kind != contract.KindBuild || bd.DeclaresEvidenceOnly(bead) || !errors.As(e, &a.alignment) {
					return session.HoldBuild(bead, "retry-base", "retry-base", e.Error())
				}
				// Verify against the base of the checkpoint the worker must merge.
				if _, err := repo.VerifyEffortHead(bead.ID, a.alignment.Head); err != nil {
					return err
				}
				ref = a.alignment.Tip
			}
		}
	}
	a.startTip, err = repo.Head("refs/heads/" + d.Container)
	if err != nil {
		return err
	}
	if a.alignment != nil && a.alignment.Tip != a.startTip {
		return git.ErrVerificationStale
	}
	base, err := zoro.VerificationBase(repo, bead, ref)
	if errors.Is(err, git.ErrOffPin) {
		return session.OffPinBuild(bead, repo)
	}
	if err != nil {
		return err
	}
	a.base = base
	if squash {
		return checkSquashBase(bead, repo, a.startTip, ref, base)
	}
	return nil
}

func checkSquashBase(b bd.Bead, repo git.Repo, tip, head, base string) error {
	err := repo.CheckSquashBase(tip, head, base)
	if errors.Is(err, git.ErrCheckpointBehind) {
		return session.HoldBuildBehindMainline(b, err.Error())
	}
	return err
}

// runConflict is the conflict handler: read the "Base: <sha>" pin off the bead body
// (git.ParseBase — the base the tail rebases onto, ADR 0004 §4), fork the resolve
// agent over it, then drive the same graph tail. A conflict bead with no Base: pin
// is malformed — fail loud rather than fork an agent with no base to rebase onto.
func runConflict(ctx contract.Ctx, bead bd.Bead) error {
	base, ok := git.ParseBase(bead.Description)
	if !ok {
		return fmt.Errorf("franky: conflict bead %s carries no Base: pin", bead.ID)
	}
	// A merge can win the race with an already queued rebase.
	if name, err := git.LandStrategyName(); err != nil {
		return err
	} else if name == git.LandStrategyGitlab {
		if landed, err := skipLandedConflict(ctx, bead); err != nil || landed {
			return err
		}
	}
	specID, surgeries, err := intentOf(bead.Parent)
	if err != nil {
		return err
	}
	prompt := conflictPrompt(promptArgs{BeadID: bead.ID, Base: base, SpecID: specID, Surgeries: surgeries})
	prompt = contract.WithDecisionSources(prompt, bead.DecisionSourceIDs(specID)...)
	inv, err := contract.NewInvocation(bead.ID, contexts.FocusByID(prompt, bead.Parent, bd.Show))
	if err != nil {
		return err
	}
	return (buildAttempt{started: bead, specID: specID}).runAndFinish(ctx, inv)
}

func checkConflictHold(b bd.Bead) error {
	if bd.PausedBy(b, bd.PausedManual) || bd.PausedBy(b, bd.PausedAbandoned) || bd.PausedBy(b, bd.PausedContext) {
		return fmt.Errorf("Conflict %s is paused", b.ID)
	}
	if held, err := bd.PausedAncestor(b, bd.Show); err != nil {
		return err
	} else if held != "" {
		return fmt.Errorf("Conflict %s is held by %s", b.ID, held)
	}
	return nil
}

func skipLandedConflict(ctx contract.Ctx, b bd.Bead) (bool, error) {
	cp, err := bd.Show(b.Parent)
	if err != nil {
		return false, err
	}
	repo, err := session.BuildRepo(b, ".")
	if err != nil {
		return false, err
	}
	if repo == "." && contexts.RepoOf(cp) != "" {
		return false, fmt.Errorf("missing nested Conflict checkout for %s", b.ID)
	}
	if err := repo.FetchForAutoRebase(); err != nil {
		return false, err
	}
	_, err = repo.LandedBase(git.TrailerFor(string(contract.KindCheckpoint), b.Parent))
	if errors.Is(err, git.ErrNotLanded) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// A clean effort already on the nested Checkpoint integrates as a no-op
	// before the landed check. Hand its close to dispatch, or it stays ready
	// forever. The backstop still owns unpublished work and Replay pins.
	if _, pinned := git.ParseTip(b.Description); !pinned || repo == "." || nami.BodyVariant(b.Description) == nami.ConflictReplay || repo.RebaseInProgress() {
		return true, nil
	}
	head, err := repo.Head("HEAD")
	if err != nil {
		return true, err
	}
	if onBranch, err := repo.Contains("refs/heads/"+git.BranchName("checkpoint", b.Parent), head); err != nil || !onBranch {
		return true, err
	}
	if _, err := repo.VerifyEffortHead(b.ID, head); err != nil {
		return true, err
	}
	fresh, err := bd.Show(b.ID)
	if err != nil || !fresh.Open() {
		return true, err
	}
	if fresh.Parent != b.Parent || fresh.Kind != b.Kind || fresh.Description != b.Description {
		return true, fmt.Errorf("Conflict %s changed during the landing check", b.ID)
	}
	if err := checkConflictHold(fresh); err != nil {
		return true, err
	}
	return true, bd.CloseOnPublish(ctx, b.ID, bd.ContainerLandedReason, nil)
}

// runAndFinish is the tail both handlers share: run the session (a bead closed
// out from under it is done, FR49), then tie the Critiques it drafted to its bead
// (discovered-from, before anything publishes), then raise a pivot the agent filed —
// else finish.
func (a buildAttempt) runAndFinish(ctx contract.Ctx, inv contract.Invocation) error {
	fresh, line, res, open, err := bd.RunSession(ctx, inv, bd.Show)
	// A retry could otherwise start from a reset branch and forget the retained work.
	var limit *contract.LimitError
	if c := a.alignment; c != nil && open && fresh.ID == a.started.ID && !bd.Paused(fresh) &&
		!errors.Is(err, bd.ErrSuperseded) && !errors.As(err, &limit) {
		if ok, readErr := c.Repo.Contains("refs/heads/"+git.EffortBranch(fresh.ID), c.Head); !ok {
			hold := session.HoldBuild(fresh, "retry-base", "retry-base", c.Error()+". Restore the retained history before retrying.")
			return errors.Join(err, readErr, hold)
		}
	}
	if err != nil {
		return err
	}

	// The tie runs even when the session closed its own bead (open=false):
	// dispatch still publishes that bead's Drafts after a nil return.
	if err := bd.TieDrafts(fresh.ID, contract.KindCritique); err != nil {
		return err
	}
	if !open {
		return nil
	}
	if res.Exit != 0 || res.Signal != "" || res.Summary.IsError {
		return errors.New("Build provider did not finish successfully")
	}
	return a.finishSession(ctx, fresh, buildResultLine(res.Output, line))
}

func (a buildAttempt) finishSession(ctx contract.Ctx, fresh bd.Bead, line string) error {
	started := a.started
	if bd.PausedBy(fresh, bd.PausedManual) || bd.PausedBy(fresh, bd.PausedAbandoned) {
		return fmt.Errorf("effort %s is paused", fresh.ID)
	}
	if raised, err := bd.RaiseIfPivoted(ctx, fresh, a.specID); err != nil || raised {
		return err
	}
	if session.BuildKind(started.Kind) || started.Kind == contract.KindConflict {
		if fresh.Kind != started.Kind || fresh.Parent != started.Parent {
			return fmt.Errorf("Build %s changed kind or Checkpoint while running", fresh.ID)
		}
		return a.completeBuild(ctx, fresh, line)
	}
	return finish(fresh)
}

// finish is the shared tail of all three handlers (Spec D8, FR 32): it
// only closes the bead. Jinbe spawns the Review from drained-Checkpoint state, so
// no member races another over deciding it is last (ADR 0103). The Open() guard
// makes a re-dispatch after a committed-but-not-closed crash converge without a
// double close. A Critique is closed "accepted: <rationale>" when its build
// session left a Rationale: comment (Spec D5, D6), else completed; a Conflict closes
// resolved and a Build built (ADR 0415); everything else closes bare.
func finish(bead bd.Bead) error {
	if !bead.Open() {
		return nil // already closed by a prior dispatch: no double close
	}
	return bd.Close(bead.ID, finishReason(bead))
}

func finishReason(bead bd.Bead) string {
	if bead.Kind == contract.KindCritique {
		if note := bd.RationaleNote(bead.ID); note != "" {
			return "accepted: " + note
		}
		return bd.CompletedReason
	}
	if bead.Kind == contract.KindConflict {
		return bd.ResolvedReason
	}
	if bead.Kind == contract.KindBuild {
		return bd.BuiltReason
	}
	return ""
}

// EndSurgery is surgery end (Spec D5, FR27–30), the Franky-owned transition
// his surgery prompt runs once the human says end (and a human may run by hand).
// It refuses anything but an open kind:surgery under a kind:checkpoint. It first
// integrates the Surgery's effort/<id> (a failure closes nothing), then counts: with
// this Surgery's own "Surgery: <id>" squashes on mainline..checkpoint/<cp>, it only
// closes the Surgery ended: Jinbe spawns the Review once the Checkpoint drains (Spec D8).
// With none, it closes the Surgery abandoned, and the Checkpoint too only when
// nothing at all is ahead of mainline and the Surgery is its only child, so a
// joined Surgery never closes the Checkpoint under its Builds or earlier
// Surgeries. The branch is left. Gates and the tree are the prompt's check, not this verb's.
func EndSurgery(id string) error {
	sg, err := bd.Show(id)
	if err != nil {
		return err
	}
	if sg.Kind != contract.KindSurgery {
		return fmt.Errorf("surgery end: %s is kind:%s, not a Surgery", id, sg.Kind)
	}
	if !sg.Open() {
		return fmt.Errorf("surgery end: Surgery %s is already closed", id)
	}
	if sg.Parent == "" {
		return fmt.Errorf("surgery end: Surgery %s has no Checkpoint parent", id)
	}
	cp, err := bd.Show(sg.Parent)
	if err != nil {
		return err
	}
	if cp.Kind != contract.KindCheckpoint {
		return fmt.Errorf("surgery end: Surgery %s's parent %s is kind:%s, not a Checkpoint", id, cp.ID, cp.Kind)
	}
	r := contexts.RepoOf(cp) // a nested Checkpoint's branch and Surgery commits live in the child
	if err := integrateSurgery(sg, r); err != nil {
		return err
	}
	branch := git.BranchName(string(contract.KindCheckpoint), cp.ID)
	mainline := git.Mainline
	if r != "" {
		mainline = r.Mainline
	}
	n, err := commitsByTrailer(r, mainline(), branch, git.TrailerFor(string(contract.KindSurgery), id))
	if err != nil {
		return err
	}
	if n > 0 {
		return bd.Close(id, "ended")
	}
	const reason = "abandoned: surgery ended with no commits"
	if err := bd.Close(id, reason); err != nil {
		return err
	}
	ahead, err := commitsAhead(r, mainline(), branch)
	if err != nil || ahead > 0 {
		return err
	}
	kids, err := bd.ChildCount(cp.ID)
	if err != nil || kids > 1 {
		return err
	}
	return bd.Close(cp.ID, reason)
}
