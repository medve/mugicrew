package franky

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"strings"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/git"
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
	Detail     string         `json:"detail,omitempty"`
	Check      string         `json:"check,omitempty"`
	Command    []string       `json:"command,omitempty"`
	Attempt    int            `json:"attempt,omitempty"`
}

var verifiedCommit = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

func shortEvidence(s string) bool { return strings.TrimSpace(s) != "" && len(s) <= 1024 }

func validBuildCheck(check *buildCheck) bool {
	return check != nil && (check.Status == "passed" || check.Status == "not-applicable") && shortEvidence(check.Evidence)
}

var errWorkerNeeded = errors.New("saved evidence no longer covers this effort")

// completeBuild leaves holds with the original effort and hands off a successful
// close only after publishing the verified Git tree. Run-now can repair existing
// retryable pauses, but a pause added while the worker ran always takes priority.
func (a buildAttempt) completeBuild(ctx contract.Ctx, fresh bd.Bead, line string) error {
	started, saved := a.started, a.saved
	// Never spend the repair allowance on a replay of the same handoff.
	retry := func(cause, detail string) error {
		if saved != nil {
			return fmt.Errorf("%w: %s", errWorkerNeeded, withAdvice(detail, retryAdviceFor(cause, detail)))
		}
		return retryBuild(fresh, cause, detail)
	}
	for _, cause := range bd.PausedCauses(fresh) {
		if cause == bd.PausedManual || cause == bd.PausedAbandoned || !bd.PausedBy(started, cause) {
			return fmt.Errorf("Build is held by paused:%s", cause)
		}
	}
	if cause, err := bd.PausedAncestor(fresh, bd.Show); err != nil || cause != "" {
		return errors.Join(err, fmt.Errorf("Build has an inherited hold %q", cause))
	}
	report, err := parseBuildResult(line)
	if saved != nil && (err != nil || report.Status != "ready" || report.Head != saved.Head) {
		return errWorkerNeeded
	}
	cause := "verification-gap"
	if err != nil {
		cause = "invalid-verification-result"
	}
	var managed *verification
	if err == nil {
		managed, err = a.verifyReport(ctx, fresh, line, &report)
		var yield *contract.LocalTestYield
		if errors.As(err, &yield) || errors.Is(err, errWorkerNeeded) {
			return err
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
		return retry(cause, err.Error())
	}
	if report.Status == "hold" || report.Status == "retry" || report.Status == "behind-mainline" {
		slog.Info("agent.stall", append(eventlog.BeadAttrs(fresh), "status", report.Status, "cause", report.Cause)...)
	}
	switch report.Status {
	case "retry":
		if bd.Paused(fresh) {
			return fmt.Errorf("local verification still pending: %s", report.Detail)
		}
		return retry(report.Cause, report.Detail)
	case "hold":
		if report.Cause == "technical-repair" {
			return holdBuild(fresh, "technical-repair", report.Cause, report.Detail)
		}
		return holdBuild(fresh, "needs-human", "hold", report.Detail)
	case "behind-mainline":
		if started.Kind == contract.KindConflict {
			return holdBuild(fresh, "needs-human", "behind-mainline", report.Detail)
		}
		return session.HoldBuildBehindMainline(fresh, report.Detail)
	}
	if started.Kind == contract.KindConflict {
		if report.FullSuite.Status == "deferred" {
			return retry("verification-gap", "a conflict cannot defer coverage")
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
	if report.NoChange != nil {
		integrate = integrateVerifiedNoChange
		// A pinned Critique rewrite is the work itself, like a Conflict's: the same
		// invalid-result retry, never a hold.
		_, hasBase := git.ParseBase(fresh.Description)
		_, hasTip := git.ParseTip(fresh.Description)
		if fresh.Kind == contract.KindCritique && hasBase && hasTip {
			return retry("verification-gap", "a pinned Critique rewrite cannot report no_change: the rewrite is the work")
		}
		// The claim must name where the scope lives, and that place must exist on the
		// Checkpoint, before the tree comparison in Git is allowed to publish nothing.
		if err := verifyNoChangeEvidence(fresh, wt, report.NoChange.Evidence); err != nil {
			if !bd.Paused(fresh) {
				return retry("invalid-no-change-evidence", err.Error())
			}
			return holdBuild(fresh, "integration", "invalid-no-change-evidence", err.Error())
		}
	}
	_, receipt := localVerification(ctx)
	dbPassed := receipt != nil && receipt.Head == report.Head && receipt.CorpusDB && receipt.Exit == 0 && receipt.Error == ""
	if bd.CombinedOwner(fresh) && (report.FullSuite.Status != "passed" || (parent.HasLabel(bd.DeferredCorpus) && !dbPassed)) {
		return retry("verification-gap", "combined verification requires a passing full suite and any outstanding native database gate")
	}
	if managed != nil && !managed.manual {
		if managed.combined {
			if report.FullSuite.Status != "passed" || (managed.database && !dbPassed) {
				return retry("verification-gap", "combined verification must pass")
			}
		} else {
			report.FullSuite.Status = "deferred"
		}
		if err := bd.MarkDeferred(parent.ID, managed.database); err != nil {
			return err
		}
	} else if report.FullSuite.Status == "deferred" {
		return retry("verification-gap", "deferred checks require a reviewed plan")
	}
	if managed != nil && len(report.Checks) > 0 {
		if err := bd.SetMetadataUnder(fresh.ID, "verification_checks", struct {
			Head   string
			Checks []buildCheck
		}{report.Head, report.Checks}, bd.UnderClaim(fresh.ID)); err != nil {
			return err
		}
	}
	if err := integrate(fresh, wt, report.Head); err != nil {
		if (errors.Is(err, git.ErrVerificationStale) || errors.Is(err, git.ErrContended)) && !bd.Paused(fresh) {
			return retry("checkpoint-moved", err.Error())
		}
		return holdBuild(fresh, "integration", "verified-integration", fmt.Sprintf("verified integration failed: %v", err))
	}
	if (managed != nil || parent.HasLabel(bd.DeferredSuite) || dbPassed) && report.FullSuite.Status == "passed" {
		if err := recordSuite(fresh, parent, wt, report.Head, dbPassed, managed); err != nil {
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
	if report.NoChange != nil {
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
	return bd.CloseWithHandoffOnPublish(ctx, fresh.ID, finishReason(fresh), verifiedBuildHandoff(report))
}

// verifyReport owns the boundary between worker evidence and controller receipts.
func (a buildAttempt) verifyReport(ctx contract.Ctx, fresh bd.Bead, line string, report *buildResult) (*verification, error) {
	saved := a.saved
	var managed *verification
	var err error
	if report.Status == "ready" || report.Status == "verified" || report.Status == "queue-test" {
		managed, err = a.enforcePlan(ctx, fresh, *report)
		var yield *contract.LocalTestYield
		if saved != nil {
			proof := saved.Results[contract.CommandKey(saved.Argv)]
			if managed == nil || managed.continuation == "" || saved.Continuation != managed.binding(line) ||
				proof.ID != saved.ID || !proof.Passed || len(proof.Remaining) != 0 ||
				(err != nil && (!errors.As(err, &yield) || yield.Attempt != 1)) {
				return nil, errWorkerNeeded
			}
		}
		if errors.As(err, &yield) {
			if report.Status == "ready" && managed != nil && managed.continuation != "" {
				yield.Report = line
				yield.Continuation = managed.binding(line)
			}
			return nil, yield
		}
		if err == nil && report.Status == "ready" {
			switch {
			case managed == nil:
				err = invalidResult("ready requires a reviewed plan")
			case managed.combined && len(managed.commands) == 0:
				err = invalidResult("combined verification requires a nonempty suite")
			case managed.combined:
				report.FullSuite = &buildCheck{Status: "passed", Evidence: fmt.Sprintf("%d reviewed commands covered on %s", len(managed.commands), report.Head)}
			case managed.manual:
				report.FullSuite = &buildCheck{Status: "not-applicable", Evidence: "No automatic suite for this scope"}
			default:
				report.FullSuite.Evidence = "Combined verification belongs to the Checkpoint"
			}
		}
	}
	if err == nil && report.Status == "queue-test" {
		enabled, receipt := localVerification(ctx)
		if enabled && report.Check == "@failed" {
			if receipt == nil || len(receipt.FailedCommand) == 0 {
				err = invalidResult("no focused retry available for this receipt")
			} else {
				report.Command, err = focusedRetry(fresh.ID, report.Head, receipt)
			}
		} else if enabled && report.Check != "" {
			err = invalidResult("no pending planned check for this request")
		}
		switch {
		case err != nil: // A missing plan never widens to an unfiltered suite.
		case !enabled:
			err = invalidResult("this dispatch has no local test queue")
		default:
			err = requestCheck(*report, report.Command, resultFor(receipt, report.Head, report.Command))
		}
	}

	return managed, err
}

func verifiedBuildHandoff(report buildResult) bd.Handoff {
	var handoff bd.Handoff
	if report.Handoff != nil {
		handoff = *report.Handoff
	}
	// Tie the receipt to the attestation the integration gate accepted.
	handoff.Head = report.Head
	handoff.Verification = fmt.Sprintf("Full suite %s, build check %s, self-review %s. Suite evidence: %s",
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
	"invalid-no-change-evidence": " Name in the no_change evidence a closed sibling Build that delivered the scope and whose trailer is on the Checkpoint, or a commit that is on the Checkpoint but not on mainline and carries that sibling's trailer; or drop the claim and verify your own change.",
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
	detail = withAdvice(detail, retryAdviceFor(cause, detail))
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

func recordSuite(b, cp bd.Bead, wt, head string, dbPassed bool, managed *verification) error {
	repo, err := session.BuildRepo(b, wt)
	if err != nil {
		return err
	}
	tree, err := repo.Head(head + "^{tree}")
	if err != nil {
		return err
	}
	if managed != nil && managed.review != "" {
		return bd.RecordSuite(b.ID, tree, dbPassed, bd.ReviewedTree(tree, managed.review))
	}
	return bd.RecordSuite(b.ID, bd.SuiteKey(cp, tree), dbPassed)
}
