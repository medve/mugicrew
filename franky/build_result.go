package franky

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	Cause      string         `json:"cause,omitempty"`
	Detail     string         `json:"detail,omitempty"`
}

var verifiedCommit = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

func parseBuildResult(line string) (buildResult, error) {
	var report buildResult
	invalid := errors.New("missing or invalid structured Build result")
	if len(line) == 0 || len(line) > 16<<10 {
		return report, invalid
	}
	dec := json.NewDecoder(strings.NewReader(line))
	dec.DisallowUnknownFields()
	if dec.Decode(&report) != nil || dec.Decode(new(any)) != io.EOF {
		return report, invalid
	}
	switch report.Status {
	case "verified":
		if !verifiedCommit.MatchString(report.Head) || len(report.Checks) == 0 || report.SelfReview == nil ||
			report.SelfReview.Status != "passed" || !shortEvidence(report.SelfReview.Evidence) ||
			!validBuildCheck(report.BuildCheck) || !validBuildCheck(report.FullSuite) || report.Cause != "" || report.Detail != "" {
			return report, invalid
		}
		if report.NoChange != nil && !shortEvidence(report.NoChange.Evidence) {
			return report, errors.New("no_change needs evidence naming where the scope already lives")
		}
		seen := make(map[string]bool, len(report.Checks))
		for _, check := range report.Checks {
			name := strings.TrimSpace(check.Name)
			if !validBuildCheck(&check) || !shortEvidence(name) || seen[name] {
				return report, errors.New("Build result must contain unique, passing required checks with evidence")
			}
			seen[name] = true
		}
	case "retry", "hold", "behind-mainline":
		if !shortEvidence(report.Detail) || report.Head != "" || len(report.Checks) != 0 || report.SelfReview != nil || report.BuildCheck != nil || report.FullSuite != nil || report.NoChange != nil {
			return report, invalid
		}
		switch report.Status {
		case "retry":
			switch report.Cause {
			case "test-environment", "migration-conflict", "local-check":
			default:
				return report, invalid
			}
		default:
			if report.Cause != "" {
				return report, invalid
			}
		}
	default:
		return report, invalid
	}
	return report, nil
}

func shortEvidence(s string) bool { return strings.TrimSpace(s) != "" && len(s) <= 1024 }

func validBuildCheck(check *buildCheck) bool {
	return check != nil && (check.Status == "passed" || check.Status == "not-applicable") && shortEvidence(check.Evidence)
}

// completeBuild leaves holds with the original effort and hands off a successful
// close only after publishing the verified Git tree. Run-now can repair existing
// retryable pauses, but a pause added while the worker ran always takes priority.
func completeBuild(ctx contract.Ctx, started, fresh bd.Bead, line string, res contract.Result) error {
	for _, cause := range bd.PausedCauses(fresh) {
		if cause == bd.PausedManual || cause == bd.PausedAbandoned || !bd.PausedBy(started, cause) {
			return fmt.Errorf("Build is held by paused:%s", cause)
		}
	}
	if cause, err := bd.PausedAncestor(fresh, bd.Show); err != nil || cause != "" {
		return errors.Join(err, fmt.Errorf("Build has an inherited hold %q", cause))
	}
	if res.Exit != 0 || res.Signal != "" || res.Summary.IsError {
		return errors.New("Build provider did not finish successfully")
	}
	if started.Kind == contract.KindConflict {
		if deferred, err := deferUnpublishedConflict(fresh, line); deferred {
			return err
		}
	}
	report, err := parseBuildResult(line)
	if err != nil {
		if bd.Paused(fresh) {
			return err
		}
		return retryBuild(fresh, "invalid-verification-result", err.Error())
	}
	switch report.Status {
	case "retry":
		if bd.Paused(fresh) {
			return fmt.Errorf("local verification still pending: %s", report.Detail)
		}
		return retryBuild(fresh, report.Cause, report.Detail)
	case "hold":
		return holdBuild(fresh, "needs-human", "hold", report.Detail)
	case "behind-mainline":
		if started.Kind == contract.KindConflict {
			return holdBuild(fresh, "needs-human", "behind-mainline", report.Detail)
		}
		return session.HoldBuildBehindMainline(fresh, report.Detail)
	}
	if started.Kind == contract.KindConflict {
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
			return retryBuild(fresh, "invalid-verification-result", "a pinned Critique rewrite cannot report no_change: the rewrite is the work")
		}
		// The claim must name where the scope lives, and that place must exist on the
		// Checkpoint, before the tree comparison in Git is allowed to publish nothing.
		if err := verifyNoChangeEvidence(fresh, wt, report.NoChange.Evidence); err != nil {
			if !bd.Paused(fresh) {
				return retryBuild(fresh, "invalid-no-change-evidence", err.Error())
			}
			return holdBuild(fresh, "integration", "invalid-no-change-evidence", err.Error())
		}
	}
	if err := integrate(fresh, wt, report.Head); err != nil {
		if (errors.Is(err, git.ErrVerificationStale) || errors.Is(err, git.ErrContended)) && !bd.Paused(fresh) {
			return retryBuild(fresh, "checkpoint-moved", err.Error())
		}
		return holdBuild(fresh, "integration", "verified-integration", fmt.Sprintf("verified integration failed: %v", err))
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
	return bd.CloseOnPublish(ctx, fresh.ID, finishReason(fresh), nil)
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
		return retryBuild(fresh, "invalid-verification-result", "a Conflict cannot report no_change: its rewrite is verified on the HEAD it published")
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
	return finish(fresh)
}

// retryAdvice tells the next worker what to do for a retry whose cause the worker
// did not write itself.
var retryAdvice = map[string]string{
	"invalid-no-change-evidence": " Name in the no_change evidence a closed sibling Build that delivered the scope and whose trailer is on the Checkpoint, or a commit that is on the Checkpoint but not on mainline and carries that sibling's trailer; or drop the claim and verify your own change.",
	"checkpoint-moved":           " Re-sync this effort onto the current Checkpoint tip, rerun every required check on the new HEAD and report that HEAD. If the Checkpoint already holds this slice's whole scope, report verified with no_change evidence naming the delivering commit or closed sibling Build.",
	"unbound-verification":       " Report the HEAD that is committed, clean and, for a Conflict, already published by mugicrew integrate.",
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
	if advice, ok := retryAdvice[cause]; ok {
		detail += advice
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
var verifyConflictResolution = session.VerifyConflictResolution

var conflictUnpublished = session.ConflictRewriteUnpublished

// deferUnpublishedConflict leaves a Conflict open, once and without spending its
// retry or holding it (a second deferral is held, so a resolver that never
// integrates is bounded), when its resolver returned with the rewrite not on the Checkpoint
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
	if fresh.HasLabel(bd.ConflictDeferredLabel) {
		// the one deferral is spent: the backstop already had its turn at this Conflict
		return true, holdBuild(fresh, "conflict-unpublished", "conflict-rewrite-unpublished", "the Conflict's rewrite is still not on the Checkpoint after the integrate backstop's turn")
	}
	session.MarkVerificationIncomplete(fresh)
	if err := bd.AddLabel(fresh.ID, bd.ConflictDeferredLabel); err != nil {
		return true, fmt.Errorf("Conflict %s is not published and its deferral could not be recorded: %w", fresh.ID, err)
	}
	if err := bd.AddLabel(fresh.ID, bd.ConflictUnpublishedLabel); err != nil {
		return true, fmt.Errorf("Conflict %s is not published and the marker could not be written: %w", fresh.ID, err)
	}
	return true, fmt.Errorf("Conflict %s: its rewrite is not on the Checkpoint; the integrate backstop settles the refusal or publication, and it closes only on a verified result", fresh.ID)
}
