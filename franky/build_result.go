package franky

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/route"
	"jayulabs.org/mugicrew/session"
)

// noChangeClaim is the worker's statement that the Checkpoint already holds this
// slice's scope (for example a sibling delivered it). The controller accepts it
// only when the verified tree equals the Checkpoint tip's tree.
type noChangeClaim struct {
	Evidence string `json:"evidence"`
}

type buildCheck struct {
	Name     string `json:"name,omitempty"`
	Status   string `json:"status"`
	Evidence string `json:"evidence"`
}

// The report is a worker attestation. The controller checks its explicit
// statuses and the Git revision, not the semantics of task-specific tests.
type buildResult struct {
	Status     string         `json:"build_result"`
	Head       string         `json:"head,omitempty"`
	Checks     []buildCheck   `json:"checks,omitempty"`
	BuildCheck *buildCheck    `json:"build_check,omitempty"`
	FullSuite  *buildCheck    `json:"full_suite,omitempty"`
	SelfReview *buildCheck    `json:"self_review,omitempty"`
	NoChange   *noChangeClaim `json:"no_change,omitempty"`
	Handoff    *bd.Handoff    `json:"handoff,omitempty"`
	Cause      string         `json:"cause,omitempty"`
	Repair     string         `json:"repair,omitempty"`
	Detail     string         `json:"detail,omitempty"`
}

var verifiedCommit = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

func shortEvidence(s string) bool { return strings.TrimSpace(s) != "" && len(s) <= 1024 }

// A retry after a reset would start from the new branch and forget the old work.
func (a buildAttempt) retainedLoss() string {
	if c := a.alignment; c != nil {
		ok, err := c.Repo.Contains("refs/heads/"+git.EffortBranch(a.started.ID), c.Head)
		if err != nil {
			return c.Error() + ". Could not confirm retained history: " + err.Error()
		}
		if !ok {
			return c.Error() + ". Restore the retained history before retrying."
		}
	}
	return ""
}

func recordBuildHold(b bd.Bead, h session.BuildHold, detail string) error {
	metaErr := bd.SetMetadataUnder(b.ID, session.HoldKey, h, bd.UnderClaim(b.ID))
	return errors.Join(holdBuild(b, h.Reason, "hold", detail), metaErr)
}

// completeBuild leaves holds with the original effort and hands off a successful
// close only after publishing the verified Git tree. Run-now can repair existing
// retryable pauses, but a pause added while the worker ran always takes priority.
func (a buildAttempt) completeBuild(ctx contract.Ctx, fresh bd.Bead, line string) error {
	started := a.started
	for _, cause := range bd.PausedCauses(fresh) {
		if cause == bd.PausedManual || cause == bd.PausedAbandoned || !bd.PausedBy(started, cause) {
			return fmt.Errorf("Build is held by paused:%s", cause)
		}
	}
	if cause, err := bd.PausedAncestor(fresh, bd.Show); err != nil || cause != "" {
		return errors.Join(err, fmt.Errorf("Build has an inherited hold %q", cause))
	}
	report, err := parseBuildResult(line)
	if loss := a.retainedLoss(); loss != "" {
		if err == nil && report.Status == "hold" && report.Cause == "" {
			report.Detail += "\n" + loss
		} else {
			// Completing a linked repair cannot restore the original branch.
			if err == nil && report.Status == "hold" {
				loss += fmt.Sprintf("\n%s %s: %s", report.Cause, report.Repair, report.Detail)
			}
			return recordBuildHold(fresh, session.BuildHold{Reason: "retry-base"}, loss)
		}
	}
	if started.Kind == contract.KindConflict {
		if deferred, err := deferUnpublishedConflict(fresh, line); deferred {
			return err
		}
	}
	if err != nil {
		if bd.Paused(fresh) {
			return err
		}
		return retryBuild(fresh, "invalid-verification-result", err.Error())
	}
	if report.Status == "hold" || report.Status == "retry" || report.Status == "behind-mainline" {
		slog.Info("agent.stall", append(eventlog.BeadAttrs(fresh), "status", report.Status, "cause", report.Cause)...)
	}
	switch report.Status {
	case "retry":
		if bd.Paused(fresh) {
			return fmt.Errorf("local verification still pending: %s", report.Detail)
		}
		return retryBuild(fresh, report.Cause, report.Detail)
	case "hold":
		h := session.BuildHold{Reason: "needs-human"}
		if report.Cause != "" {
			h = session.BuildHold{Reason: report.Cause, Repair: report.Repair}
		}
		return recordBuildHold(fresh, h, report.Detail)
	case "behind-mainline":
		if started.Kind == contract.KindConflict {
			return holdBuild(fresh, "needs-human", "behind-mainline", report.Detail)
		}
		return session.HoldBuildBehindMainline(fresh, report.Detail)
	}
	if started.Kind == contract.KindConflict {
		if report.FullSuite.Status == "deferred" {
			return retryBuild(fresh, "verification-gap", "a conflict cannot defer coverage")
		}
		return completeConflict(fresh, report)
	}

	parent, err := bd.Show(fresh.Parent)
	if err != nil {
		return err
	}
	if !parent.Open() || bd.Paused(parent) {
		return errors.New("Build Checkpoint is no longer active")
	}
	for _, id := range []string{fresh.ID, parent.ID} {
		blockers, err := bd.OpenBlockers(id)
		if err != nil {
			return err
		}
		for _, blocker := range blockers {
			if id == fresh.ID || !blocker.Kind.AdmitsLandOnlyHold() {
				return fmt.Errorf("Build remains blocked on %s", blocker.ID)
			}
		}
	}
	wt, err := os.Getwd()
	if err != nil {
		return err
	}
	integrate := integrateVerifiedBuild
	if c := a.alignment; c != nil {
		_, hasTip := git.ParseTip(fresh.Description)
		_, hasBase := git.ParseBase(fresh.Description)
		if bd.DeclaresEvidenceOnly(fresh) || hasTip || hasBase {
			return holdBuild(fresh, "retry-base", "retry-base", c.Error()+". The Build assignment changed.")
		}
	}
	evidenceTip := "" // the unchanged tip an evidence-only slice is accepted on
	if bd.CombinedOwner(fresh) {
		var pin string
		if json.Unmarshal(fresh.Metadata["combined_verification"], &pin) != nil || !verifiedCommit.MatchString(pin) {
			return errors.New("combined verification requires a valid Checkpoint assignment")
		}
	} else if report.NoChange != nil {
		// A pinned Critique rewrite is the work itself, like a Conflict's: the same
		// invalid-result retry, never a hold.
		_, hasBase := git.ParseBase(fresh.Description)
		_, hasTip := git.ParseTip(fresh.Description)
		if fresh.Kind == contract.KindCritique && hasBase && hasTip {
			return retryBuild(fresh, "verification-gap", "a pinned Critique rewrite cannot report no_change: the rewrite is the work")
		}
		// A slice approved as evidence-only has no delivering sibling: its passed checks on
		// a Checkpoint with nothing ahead of mainline are the deliverable (ADR 0475). The
		// line must predate the run, so a worker cannot grant it to itself mid-run.
		if bd.DeclaresEvidenceOnly(started) && bd.DeclaresEvidenceOnly(fresh) {
			if evidenceTip, err = evidenceOnlyTip(fresh, wt); err != nil {
				return err
			}
		}
		// Otherwise the claim must name where the scope lives, and that place must exist on
		// the Checkpoint, before the tree comparison in Git is allowed to publish nothing.
		proofTip := evidenceTip
		if evidenceTip != "" {
			if i := slices.IndexFunc(report.Checks, func(c buildCheck) bool { return c.Status != "passed" }); i >= 0 {
				detail := fmt.Sprintf("an evidence-only slice needs every check observed: %q is %s", report.Checks[i].Name, report.Checks[i].Status)
				if !bd.Paused(fresh) {
					return retryBuild(fresh, "verification-gap", detail)
				}
				return holdBuild(fresh, "integration", "verification-gap", detail)
			}
		} else if proofTip, err = verifyNoChangeEvidence(fresh, wt, report.NoChange.Evidence); err != nil {
			if !bd.Paused(fresh) {
				return retryBuild(fresh, "invalid-no-change-evidence", err.Error())
			}
			return holdBuild(fresh, "integration", "invalid-no-change-evidence", err.Error())
		}
		integrate = func(b bd.Bead, wt, head string) error {
			return integrateVerifiedNoChange(b, wt, head, proofTip)
		}
	}
	if a.base != "" {
		if err := a.checkSubmittedBase(fresh, wt, report.Head); err != nil {
			return err
		}
	}
	var spec bd.Bead
	if a.scope != "" {
		spec, err = bd.VerificationSpec(a.specID)
		if err != nil {
			return err
		}
		if a.scope != verificationScope(fresh, parent, spec) {
			return retryBuild(fresh, "verification-gap", "task or verification scope changed during implementation")
		}
	}
	// Old Checkpoints may still carry a pending combined or database check.
	dbPassed := slices.ContainsFunc(report.Checks, func(c buildCheck) bool { return c.Name == "make test-db" && c.Status == "passed" })
	if bd.CombinedOwner(fresh) && (report.FullSuite.Status != "passed" || (parent.HasLabel(bd.DeferredCorpus) && !dbPassed)) {
		return retryBuild(fresh, "verification-gap", "combined verification requires the outstanding checks on this tree")
	}
	if report.FullSuite.Status == "deferred" && !parent.HasLabel(bd.DeferredSuite) {
		return retryBuild(fresh, "verification-gap", "report the required local coverage of this slice")
	}
	if err := saveVerificationChecks(fresh.ID, report); err != nil {
		return err
	}
	if err := integrate(fresh, wt, report.Head); err != nil {
		if errors.Is(err, git.ErrCheckpointBehind) {
			return session.HoldBuildBehindMainline(fresh, err.Error())
		}
		if errors.Is(err, git.ErrMissingIntegration) && !bd.Paused(fresh) {
			return retryBuild(fresh, "invalid-no-change-evidence", err.Error())
		}
		if (errors.Is(err, git.ErrVerificationStale) || errors.Is(err, git.ErrContended)) && !bd.Paused(fresh) {
			return retryBuild(fresh, "checkpoint-moved", err.Error())
		}
		return holdBuild(fresh, "integration", "verified-integration", fmt.Sprintf("verified integration failed: %v", err))
	}
	if parent.HasLabel(bd.DeferredSuite) && report.FullSuite.Status == "passed" {
		if err := recordSuite(fresh, parent, wt, report.Head, dbPassed, spec); err != nil {
			return err
		}
	}
	for _, cause := range []string{bd.PausedNotBuilt, bd.PausedIntegrateConflict} {
		if bd.PausedBy(fresh, cause) {
			if err := bd.Unpause(fresh.ID, cause); err != nil {
				return err
			}
		}
	}
	if evidenceTip != "" {
		// Luffy and Jinbe read it to finish the approved Checkpoint with nothing to land.
		if err := bd.SetMetadataUnder(fresh.ID, bd.EvidenceOnlyKey, evidenceTip, bd.UnderClaim(fresh.ID)); err != nil {
			return err
		}
	}
	if report.NoChange != nil && !bd.CombinedOwner(fresh) {
		// The acceptance stays visible beside the evidence it rested on.
		if err := bd.AddComment(fresh.ID, "No change: "+strings.TrimSpace(report.NoChange.Evidence)); err != nil {
			return err
		}
	}
	if fresh.HasLabel(bd.VerificationIncompleteLabel) {
		if err := bd.RemoveLabel(fresh.ID, bd.VerificationIncompleteLabel); err != nil {
			return err
		}
	}
	slog.Info("verification.completed", append(eventlog.BeadAttrs(fresh), "head", report.Head, "status", report.FullSuite.Status, "checks", len(report.Checks))...)
	return bd.CloseWithHandoffOnPublish(ctx, fresh.ID, finishReason(fresh), verifiedBuildHandoff(report))
}

// saveVerificationChecks keeps the attested checks on the bead for the next owner
// and Review. It is evidence only: recordSuite alone grants combined proof.
func saveVerificationChecks(id string, report buildResult) error {
	return bd.SetMetadataUnder(id, "verification_checks", struct {
		Head                  string
		Checks                []buildCheck
		BuildCheck, FullSuite *buildCheck
	}{report.Head, report.Checks, report.BuildCheck, report.FullSuite}, bd.UnderClaim(id))
}

func verifiedBuildHandoff(report buildResult) bd.Handoff {
	var handoff bd.Handoff
	if report.Handoff != nil {
		handoff = *report.Handoff
	}
	// Tie the receipt to the attestation the integration gate accepted.
	handoff.Head = report.Head
	handoff.Verification = fmt.Sprintf("Local coverage %s, build check %s, self-review %s. Evidence: %s",
		report.FullSuite.Status, report.BuildCheck.Status, report.SelfReview.Status, report.FullSuite.Evidence)
	return handoff
}

// completeConflict closes a Conflict resolved only on the same verified result a
// Build gives. A Conflict rewrites the Checkpoint and publishes through its own
// mugicrew integrate (a replace-CAS the backstop still settles), so Franky
// binds the report to that published revision instead of publishing a second
// time. A result that is invalid for a Conflict (a no_change claim), or an
// unbound, stale or unpublished HEAD, takes the one native retry every
// verification failure shares (retryBuild); the failure after it is the single
// hold record.
func completeConflict(fresh bd.Bead, report buildResult) error {
	if report.NoChange != nil {
		return retryBuild(fresh, "verification-gap", "a Conflict cannot report no_change: its rewrite is verified on the HEAD it published")
	}
	wt, err := os.Getwd()
	if err != nil {
		return err
	}
	if err := verifyConflictResolution(fresh, wt, report.Head); err != nil {
		if bd.Paused(fresh) {
			return err
		}
		return retryBuild(fresh, "unbound-verification", err.Error())
	}
	// Save before clearing any pause or label, so a failed write leaves them in place.
	if err := saveVerificationChecks(fresh.ID, report); err != nil {
		return err
	}
	if bd.PausedBy(fresh, bd.PausedNotBuilt) {
		if err := bd.Unpause(fresh.ID, bd.PausedNotBuilt); err != nil {
			return err
		}
	}
	for _, label := range []string{bd.ConflictUnpublishedLabel, bd.ConflictDeferredLabel} {
		if fresh.HasLabel(label) {
			if err := bd.RemoveLabel(fresh.ID, label); err != nil {
				return err
			}
		}
	}
	if fresh.HasLabel(bd.VerificationIncompleteLabel) {
		if err := bd.RemoveLabel(fresh.ID, bd.VerificationIncompleteLabel); err != nil {
			return err
		}
	}
	// Rewritten trees need native verification before re-review.
	return finish(fresh)
}

// retryAdvice tells the next worker what to do for a retry whose cause the worker
// did not write itself.
var retryAdvice = map[string]string{
	"invalid-no-change-evidence": " Cite a closed sibling that delivered the scope and has its trailer on the Checkpoint ahead of mainline, or cite that trailered commit. Omit no_change only if this effort delivers changes of its own. If you cannot verify the delivery, report the blocker.",
	"checkpoint-moved":           " Re-sync onto the current Checkpoint tip, report the new HEAD with focused evidence. If the Checkpoint already holds this slice's whole scope, report verified with no_change evidence naming the delivering commit or closed sibling Build.",
	"unbound-verification":       " Report the HEAD that is committed, clean and, for a Conflict, already published by mugicrew integrate.",
}

// retryAdviceFor is the advice for cause. An invalid result gets "fix the field named
// above" only when its message names one.
func retryAdviceFor(cause, detail string) string {
	if cause == "invalid-verification-result" {
		if strings.HasPrefix(detail, "invalid structured Build result: ") {
			return "Fix exactly the field named above and end your final message with the corrected JSON object, with no prose after it."
		}
		return "End your final message with the JSON object, with no prose after it."
	}
	return retryAdvice[cause]
}

// withAdvice appends advice to detail as its own sentence.
func withAdvice(detail, advice string) string {
	if strings.TrimSpace(advice) == "" {
		return detail
	}
	return strings.TrimRight(detail, ". ") + ". " + strings.TrimSpace(advice)
}

// The marker lives with the bead so a loop restart cannot grant another
// automatic continuation. Explicit operator retries remain available.
func retryBuild(b bd.Bead, cause, detail string) error {
	session.MarkVerificationIncomplete(b)
	if b.HasLabel(bd.VerificationRetryUsedLabel) {
		return holdBuild(b, "retry-exhausted", cause, "automatic verification retry exhausted: "+detail)
	}
	if err := bd.AddLabel(b.ID, bd.VerificationRetryUsedLabel); err != nil {
		return holdBuild(b, "retry-unrecorded", cause, fmt.Sprintf("could not record a bounded verification retry: %v", err))
	}
	if cause == "checkpoint-moved" && bd.CombinedOwner(b) {
		detail = withAdvice(detail, "Verify the outstanding suite at the current Checkpoint HEAD. Reuse applicable results.")
	} else {
		detail = withAdvice(detail, retryAdviceFor(cause, detail))
	}
	slog.Info("effort.retry_scheduled", append(eventlog.BeadAttrs(b), "cause", cause)...)
	return errors.Join(fmt.Errorf("verification needs a native retry: %s", detail),
		bd.AddComment(b.ID, "Verification retry: "+detail))
}

func holdBuild(b bd.Bead, reason, cause, detail string) error {
	return session.HoldBuild(b, reason, cause, detail)
}

var integrateVerifiedBuild = session.IntegrateVerifiedBuild
var integrateVerifiedNoChange = session.IntegrateVerifiedNoChange
var verifyNoChangeEvidence = session.VerifyNoChangeEvidence
var evidenceOnlyTip = session.EvidenceOnlyTip
var verifyConflictResolution = session.VerifyConflictResolution

var conflictUnpublished = session.ConflictRewriteUnpublished

// deferUnpublishedConflict leaves a Conflict open, without spending its
// retry or holding it (the backstop holds a later deferral that would loop), when its resolver returned with the rewrite not on the Checkpoint
// and no explicit retry or hold result. The resolver stopped at a refusal of
// mugicrew integrate (a held or landed container, an off-pin tip, no cut point, a
// rebase left in the tree), or never ran it, and the integrate backstop settles
// both exactly as it did before verification: it re-runs the integrate and either
// pauses, re-pins, closes carried or moot, or publishes. The marker label tells
// dispatch to run it. The Conflict still needs a verified result to close.
func deferUnpublishedConflict(fresh bd.Bead, line string) (bool, error) {
	if report, err := parseBuildResult(line); err == nil && report.Status != "verified" {
		return false, nil // an explicit retry or hold is the worker's own verdict
	}
	wt, err := os.Getwd()
	if err != nil {
		return false, nil
	}
	if unpublished, err := conflictUnpublished(fresh, wt); err != nil || !unpublished {
		return false, nil
	}
	session.MarkVerificationIncomplete(fresh)
	if !fresh.HasLabel(bd.ConflictDeferredLabel) { // a later deferral is dispatch's "spent": the backstop holds the arms that would loop
		if err := bd.AddLabel(fresh.ID, bd.ConflictDeferredLabel); err != nil {
			return true, fmt.Errorf("Conflict %s is not published and its deferral could not be recorded: %w", fresh.ID, err)
		}
	}
	if err := bd.AddLabel(fresh.ID, bd.ConflictUnpublishedLabel); err != nil {
		return true, fmt.Errorf("Conflict %s is not published and the marker could not be written: %w", fresh.ID, err)
	}
	return true, fmt.Errorf("Conflict %s: its rewrite is not on the Checkpoint; the integrate backstop settles the refusal or publication, and it closes only on a verified result", fresh.ID)
}

func recordSuite(b, cp bd.Bead, wt, head string, dbPassed bool, spec bd.Bead) error {
	repo, err := session.BuildRepo(b, wt)
	if err != nil {
		return err
	}
	tree, err := repo.Head(head + "^{tree}")
	if err != nil {
		return err
	}
	base, err := repo.MergeBase(repo.Mainline(), head)
	if err != nil {
		return err
	}
	return bd.RecordSuite(b.ID, bd.CombinedKey(cp, spec, base, tree), dbPassed)
}

func (a buildAttempt) checkSubmittedBase(b bd.Bead, wt, head string) error {
	repo, err := session.BuildRepo(b, wt)
	if err != nil {
		return err
	}
	d, err := route.Route(b)
	if err != nil {
		return err
	}
	tip, err := repo.Head("refs/heads/" + d.Container)
	if err != nil {
		return err
	}
	if d.Mode == route.Replace && tip != d.Tip && !repo.PublishedRewrite(b.ID, tip) {
		return session.OffPinBuild(b, repo)
	}
	if c := a.alignment; c != nil {
		if _, e := repo.Head("MERGE_HEAD"); !errors.Is(e, git.ErrMissingRef) || !repo.IsAncestor(c.Head, head) || !repo.IsAncestor(c.Tip, head) {
			return holdBuild(b, "retry-base", "retry-base", c.Error()+". Verify a completed merge with the current checkpoint.")
		}
		if !repo.IsAncestor(tip, head) {
			return retryBuild(b, "checkpoint-moved", "merge the new checkpoint tip before verification")
		}
	}
	base, err := repo.MergeBase(repo.Mainline(), head)
	if err == nil && base == a.base {
		return nil
	}
	if err == nil && a.startTip != "" && tip != a.startTip && repo.IsAncestor(tip, head) {
		return retryBuild(b, "checkpoint-moved", "submitted HEAD includes a new Checkpoint tip with a different review base")
	}
	if err == nil && tip == a.startTip && d.Mode == route.Squash && !bd.CombinedOwner(b) {
		if _, err := repo.VerifyEffortHead(b.ID, head); err == nil {
			if err := checkSquashBase(b, repo, tip, head, base); err != nil {
				return err
			}
		}
	}
	return retryBuild(b, "verification-gap", "submitted HEAD no longer matches the expected base")
}
