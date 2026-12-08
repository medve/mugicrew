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

const (
	verificationRetryUsed = "build:verification-retry-used"
	// verificationIncomplete marks a Build or Critique whose required verification
	// has not passed on a published revision. It is set on every unverified outcome
	// and cleared only by a verified integration, so the state never reads as an
	// ordinary wait.
	verificationIncomplete = "build:verification-incomplete"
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
	if fresh.HasLabel(verificationIncomplete) {
		if err := bd.RemoveLabel(fresh.ID, verificationIncomplete); err != nil {
			return err
		}
	}
	return bd.CloseOnPublish(ctx, fresh.ID, finishReason(fresh), nil)
}

// completeConflict closes a Conflict resolved only on the same verified result a
// Build gives. A Conflict rewrites the Checkpoint and publishes through its own
// mugicrew integrate (a replace-CAS the backstop still settles), so Franky
// binds the report to that published revision instead of publishing a second
// time. An unbound, stale or unpublished HEAD takes the Build's one-retry
// budget, then the same single hold record.
func completeConflict(fresh bd.Bead, report buildResult) error {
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
	if fresh.HasLabel(verificationIncomplete) {
		if err := bd.RemoveLabel(fresh.ID, verificationIncomplete); err != nil {
			return err
		}
	}
	return finish(fresh)
}

// The marker lives with the bead so a loop restart cannot grant another
// automatic continuation. Explicit operator retries remain available.
func retryBuild(b bd.Bead, cause, detail string) error {
	markIncomplete(b)
	if b.HasLabel(verificationRetryUsed) {
		return holdBuild(b, "retry-exhausted", cause, "automatic verification retry exhausted: "+detail)
	}
	if err := bd.AddLabel(b.ID, verificationRetryUsed); err != nil {
		return holdBuild(b, "retry-unrecorded", cause, fmt.Sprintf("could not record a bounded verification retry: %v", err))
	}
	slog.Info("effort.retry_scheduled", append(eventlog.BeadAttrs(b), "cause", cause)...)
	return errors.Join(fmt.Errorf("verification needs a native retry: %s", detail),
		bd.AddComment(b.ID, "Verification retry: "+detail))
}

func markIncomplete(b bd.Bead) {
	if b.HasLabel(verificationIncomplete) {
		return
	}
	if err := bd.AddLabel(b.ID, verificationIncomplete); err != nil {
		slog.Warn("effort.label_failed", append(eventlog.BeadAttrs(b), "label", verificationIncomplete, "error", err.Error())...)
	}
}

// holdRecords name, per hold reason, what was attempted and what unblocks it.
// Every hold writes one comment and one effort.paused event, and the pause keeps
// the loop from re-dispatching, so neither repeats per tick.
var holdRecords = map[string][2]string{
	"retry-exhausted":  {"one automatic native retry on the retained effort", "an operator or a changed input: fix the cause, then run-now or lift paused:not-built"},
	"retry-unrecorded": {"none: the retry budget could not be recorded", "an operator: repair Beads, then run-now or lift paused:not-built"},
	"needs-human":      {"none: the worker reported a boundary only a person can cross", "the named human decision or access, then run-now or lift paused:not-built"},
	"integration":      {"verified publication of the attested tree", "an operator: resolve the Checkpoint state named above, then run-now or lift paused:not-built"},
}

// holdBuild pauses the Build and leaves one actionable record: cause, evidence,
// attempted action, outcome, the exact remaining blocker and the next trigger.
// The saved effort branch and checkout are untouched, so no work is lost.
func holdBuild(b bd.Bead, reason, cause, detail string) error {
	markIncomplete(b)
	rec := holdRecords[reason]
	pauseErr := bd.Pause(b.ID, bd.PausedNotBuilt)
	record := fmt.Sprintf("Not built: %s\nVerification incomplete; retained work is preserved on effort/%s.\nCause: %s (%s)\nEvidence: %s\nAttempted: %s\nOutcome: held as paused:not-built; not completed, not integrated\nBlocker: %s\nNext trigger: %s",
		detail, b.ID, cause, reason, detail, rec[0], detail, rec[1])
	commentErr := bd.AddComment(b.ID, record)
	if pauseErr == nil {
		slog.Warn("effort.paused", append(eventlog.BeadAttrs(b), "cause", bd.PausedNotBuilt, "reason", reason, "verification", "incomplete",
			"note", detail, "attempted", rec[0], "next_trigger", rec[1])...)
	}
	return errors.Join(errors.New(detail), pauseErr, commentErr)
}

var integrateVerifiedBuild = session.IntegrateVerifiedBuild
var integrateVerifiedNoChange = session.IntegrateVerifiedNoChange
var verifyConflictResolution = session.VerifyConflictResolution
