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

const verificationRetryUsed = "build:verification-retry-used"

type buildCheck struct {
	Name     string `json:"name,omitempty"`
	Status   string `json:"status"`
	Evidence string `json:"evidence"`
}

// The report is a worker attestation. The controller checks its explicit
// statuses and the Git revision, not the semantics of task-specific tests.
type buildResult struct {
	Status     string       `json:"build_result"`
	Head       string       `json:"head,omitempty"`
	Checks     []buildCheck `json:"checks,omitempty"`
	BuildCheck *buildCheck  `json:"build_check,omitempty"`
	FullSuite  *buildCheck  `json:"full_suite,omitempty"`
	SelfReview *buildCheck  `json:"self_review,omitempty"`
	Cause      string       `json:"cause,omitempty"`
	Detail     string       `json:"detail,omitempty"`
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
		seen := make(map[string]bool, len(report.Checks))
		for _, check := range report.Checks {
			name := strings.TrimSpace(check.Name)
			if !validBuildCheck(&check) || !shortEvidence(name) || seen[name] {
				return report, errors.New("Build result must contain unique, passing required checks with evidence")
			}
			seen[name] = true
		}
	case "retry", "hold", "behind-mainline":
		if !shortEvidence(report.Detail) || report.Head != "" || len(report.Checks) != 0 || report.SelfReview != nil || report.BuildCheck != nil || report.FullSuite != nil {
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
		return holdBuild(fresh, report.Detail)
	case "behind-mainline":
		return session.HoldBuildBehindMainline(fresh, report.Detail)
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
	if err := integrateVerifiedBuild(fresh, wt, report.Head); err != nil {
		if (errors.Is(err, git.ErrVerificationStale) || errors.Is(err, git.ErrContended)) && !bd.Paused(fresh) {
			return retryBuild(fresh, "checkpoint-moved", err.Error())
		}
		return holdBuild(fresh, fmt.Sprintf("verified integration failed: %v", err))
	}
	for _, cause := range []string{bd.PausedNotBuilt, bd.PausedIntegrateConflict} {
		if bd.PausedBy(fresh, cause) {
			if err := bd.Unpause(fresh.ID, cause); err != nil {
				return err
			}
		}
	}
	return bd.CloseOnPublish(ctx, fresh.ID, finishReason(fresh), nil)
}

// The marker lives with the bead so a loop restart cannot grant another
// automatic continuation. Explicit operator retries remain available.
func retryBuild(b bd.Bead, cause, detail string) error {
	if b.HasLabel(verificationRetryUsed) {
		return holdBuild(b, "automatic verification retry exhausted: "+detail)
	}
	if err := bd.AddLabel(b.ID, verificationRetryUsed); err != nil {
		return holdBuild(b, fmt.Sprintf("could not record a bounded verification retry: %v", err))
	}
	slog.Info("effort.retry_scheduled", append(eventlog.BeadAttrs(b), "cause", cause)...)
	return errors.Join(fmt.Errorf("verification needs a native retry: %s", detail),
		bd.AddComment(b.ID, "Verification retry: "+detail))
}

func holdBuild(b bd.Bead, detail string) error {
	return errors.Join(errors.New(detail), bd.Pause(b.ID, bd.PausedNotBuilt), bd.AddComment(b.ID, "Not built: "+detail))
}

var integrateVerifiedBuild = session.IntegrateVerifiedBuild
