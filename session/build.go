package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contexts"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/route"
)

// BuildKind identifies the leaves whose Checkpoint changes require verification.
func BuildKind(kind contract.Kind) bool {
	return kind == contract.KindBuild || kind == contract.KindCritique
}

// IntegrateVerifiedBuild publishes only the committed tree attested by the
// current Build session. The Git operation and the event remain workspace-scoped.
func IntegrateVerifiedBuild(b bd.Bead, wt, head string) error {
	return integrateVerified(b, wt, head, "")
}

// IntegrateVerifiedNoChange accepts a verified slice whose tree already equals the
// Checkpoint tip, publishing no synthetic commit. Git re-proves the equality.
func IntegrateVerifiedNoChange(b bd.Bead, wt, head, proofTip string) error {
	if proofTip == "" {
		return errors.New("no-change acceptance requires the proven Checkpoint tip")
	}
	return integrateVerified(b, wt, head, proofTip)
}

func integrateVerified(b bd.Bead, wt, head, noChangeTip string) error {
	if !BuildKind(b.Kind) {
		return fmt.Errorf("expected a Build or Critique, got %s", b.Kind)
	}
	repo, child, err := buildRepo(b, wt)
	if err != nil {
		return err
	}
	if dirty, err := git.Dirty(wt); err != nil {
		return err
	} else if dirty || git.Repo(wt).RebaseInProgress() {
		return errors.New("verification requires a clean committed Workspace tree")
	}
	d, err := route.Route(b)
	if err != nil {
		return err
	}
	var pin, base string
	if d.Mode == route.Replace {
		pin = d.Tip
		base, _ = git.ParseBase(b.Description)
		if name, err := git.LandStrategyName(); err != nil {
			return err
		} else if name == git.LandStrategyGitlab {
			if _, err := fetchMainline(repo); err != nil {
				return fmt.Errorf("integrate: fetching Forge main failed: %w", err)
			}
		}
	}
	if bd.CombinedOwner(b) {
		if pin != "" {
			return errors.New("combined verification cannot replace a pinned tip")
		}
		return repo.VerifyCheckpointSuite(d.Container, b.ID, head)
	}
	subject := git.IntegrateSubject(string(b.Kind), b.ID, b.Title, subjectContext(b))
	sha, retries, err := repo.IntegrateVerifiedBuild(d.Container, b.ID, subject, git.TrailerFor(string(b.Kind), b.ID), head, pin, base, noChangeTip)
	attrs := child.attrs()
	if noChangeTip != "" {
		attrs = append(attrs, "no_change", true)
	}
	eventlog.RecordIntegrate(b, d.Container, sha, retries, eventlog.ByBackstop, err, attrs...)
	return err
}

// ResumeBuildTree adopts only a registered effort retained on quota hold or
// by a completed job from before the direct-test cutover.
func ResumeBuildTree(b bd.Bead) (string, func(), error) {
	var cp bd.Bead
	if len(declaredRepos(".")) > 0 {
		var err error
		if cp, err = bd.Show(b.Parent); err != nil {
			return "", nil, err
		}
	}
	repo, childDir := contexts.RepoDirOf(cp)
	branch := git.EffortBranch(b.ID)
	holder, exists, err := repo.WorktreeOn(branch)
	if err == nil && !exists {
		holder, exists, err = repo.RebasingOn(branch)
	}
	if err != nil || !exists || holder.Prunable {
		return "", nil, err
	}
	wt := holder.Path
	if childDir != "" {
		for range strings.Split(filepath.Clean(childDir), string(filepath.Separator)) {
			wt = filepath.Dir(wt)
		}
	}
	if !git.IsTempWorktree(wt) || filepath.Join(wt, childDir) != holder.Path {
		return "", nil, nil
	}
	owner, err := git.CommonDirOf(".")
	if err != nil {
		return "", nil, err
	}
	common, err := git.CommonDirOf(wt)
	if err != nil || common != owner {
		return "", nil, err
	}
	// The old worker could yield a test after resuming a quota hold.
	legacy, err := legacyCheckout(common, b.ID, wt)
	if err != nil || (!legacy && !hasLimitMarker(b, wt)) {
		return "", nil, err
	}
	return wt, func() {
		if childDir != "" {
			_ = repo.RemoveWorktree(holder.Path)
		}
		if git.RemoveWorktree(wt) == nil {
			_ = os.Remove(limitMarkerPath(wt))
			_ = os.Remove(filepath.Dir(wt))
		}
	}, nil
}

// Read old queue data only for a retained worktree, never on a loop tick.
func legacyCheckout(common, owner, root string) (bool, error) {
	dir := filepath.Join(common, "mugicrew", "test-queue")
	data, err := os.ReadFile(filepath.Join(dir, "queue.json"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var history []struct{ ID, Owner, Root string }
	if err := json.Unmarshal(data, &history); err != nil {
		return false, err
	}
	for _, e := range slices.Backward(history) {
		if e.Owner != owner {
			continue
		}
		if e.Root != root || len(e.ID) != 64 || filepath.Base(e.ID) != e.ID {
			return false, nil
		}
		_, err := os.Stat(filepath.Join(dir, e.ID, "result.json"))
		if err != nil {
			return false, fmt.Errorf("retained test %s for %s has no completion record, drain it with the previous release: %w", e.ID, owner, err)
		}
		return true, nil
	}
	return false, nil
}

func limitMarkerPath(wt string) string {
	return filepath.Join(filepath.Dir(wt), ".mugicrew-limited-build")
}

func limitMarker(b bd.Bead) string { return b.ID + "\n" + b.Parent + "\n" }

func hasLimitMarker(b bd.Bead, wt string) bool {
	fi, err := os.Lstat(limitMarkerPath(wt))
	if err != nil || !fi.Mode().IsRegular() || fi.Size() != int64(len(limitMarker(b))) {
		return false
	}
	data, err := os.ReadFile(limitMarkerPath(wt))
	return err == nil && string(data) == limitMarker(b)
}

func writeLimitMarker(b bd.Bead, wt string) error {
	if hasLimitMarker(b, wt) {
		return nil
	}
	f, err := os.OpenFile(limitMarkerPath(wt), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(limitMarker(b))
	return errors.Join(err, f.Close())
}

// BuildRepo locates the repository that holds the integrated effort tree.
func BuildRepo(b bd.Bead, wt string) (git.Repo, error) {
	r, _, err := buildRepo(b, wt)
	return r, err
}

func buildRepo(b bd.Bead, wt string) (git.Repo, Child, error) {
	if kids := ProbeChildren(wt); len(kids) != 0 {
		if len(kids) != 1 || kids[0].Effort != b.ID {
			return "", Child{}, fmt.Errorf("expected one nested checkout for effort/%s", b.ID)
		}
		return kids[0].Repo, kids[0], nil
	}
	return git.Repo(wt), Child{}, nil
}

// HoldBuildBehindMainline checks the reported dependency on local mainline and
// reuses an existing Checkpoint rewrite when one can release the Build.
func HoldBuildBehindMainline(b bd.Bead, detail string) error {
	wt, err := os.Getwd()
	if err != nil {
		return err
	}
	repo, _, err := buildRepo(b, wt)
	if err != nil {
		return err
	}
	tip, err := containerTip(repo, git.BranchName("checkpoint", b.Parent))
	var in bool
	if err == nil {
		in, err = checkpointContainsMainline(repo, tip)
	}
	if err != nil || in {
		return errors.Join(HoldBuild(b, "behind-unverifiable", "behind-mainline", "could not verify that the Checkpoint is behind mainline: "+detail), err)
	}
	if err := bd.AddComment(b.ID, "Behind mainline: "+detail); err != nil {
		return err
	}
	if rewrite, ok := standingRewrite(b.Parent); ok {
		if err := bd.Blocks(b.ID, rewrite); err == nil {
			liftStaleNotBuilt(b)
			return fmt.Errorf("waiting for Checkpoint rewrite %s", rewrite)
		}
	}
	if err := bd.Pause(b.ID, bd.PausedBehindMainline); err != nil {
		return err
	}
	liftStaleNotBuilt(b)
	return errors.New("Checkpoint needs a mainline rebase")
}

// OffPinBuild shares the single re-pin with the legacy backstop, but never
// deletes a retained effort or assumes the new tip delivered its scope.
func OffPinBuild(b bd.Bead, repo git.Repo) error {
	cur, err := bd.Show(b.ID)
	if err != nil {
		return err
	}
	if !cur.Unclosed() || cur.Draft() || bd.Paused(cur) || cur.Parent != b.Parent || cur.Description != b.Description || cur.Kind != b.Kind {
		return errors.New("rewrite owner changed")
	}
	tip, err := containerTip(repo, git.BranchName("checkpoint", cur.Parent))
	if err != nil {
		return err
	}
	old, ok := git.ParseTip(cur.Description)
	if ok && tip != old && repo.IsAncestor(old, tip) {
		if body, once := repin(cur.Description, tip); once {
			if _, err := repo.VerifyEffortHead(cur.ID, old); err == nil {
				if err := bd.SetDescription(cur.ID, body, bd.UnderClaim(cur.ID)); err != nil {
					return err
				}
				return fmt.Errorf("re-pinned clean Critique to %s before verification", tip)
			}
		}
	}
	return HoldBuild(cur, "retry-base", "off-pin", fmt.Sprintf("Checkpoint tip %s differs from pin %s. Preserve effort/%s. Compare its changes with the new tip and verify the original failure there. Retrying the unchanged pin cannot publish this rewrite.", tip, old, cur.ID))
}

// FinishBuildTree keeps unpublished commits on the effort branch and leaves a
// dirty or interrupted checkout intact. A retained checkout needs attention
// before the same effort branch can be checked out again.
func FinishBuildTree(b bd.Bead, wt string, teardown func(), s bd.Serializer, limited bool) (held bool, err error) {
	cur, err := bd.Show(b.ID)
	if err != nil {
		return false, fmt.Errorf("retained checkout %s: %w", wt, err)
	}
	var invalidClose error
	if cur.Status == "closed" && !validUnverifiedClose(cur, wt) {
		// Native verified completions are published by the parent after this step.
		// The worker cannot complete its own Build or changed Critique.
		invalidClose = HoldBuild(cur, "worker-closed", "worker-closed-own-bead", fmt.Sprintf("worker closed %s before verification was published", cur.ID))
		if err := bd.ReopenUnder(cur.ID, s); err != nil {
			return true, errors.Join(invalidClose, fmt.Errorf("retained checkout %s: %w", wt, err))
		}
		cur.Status = "open"
	} else if cur.Status == "closed" && cur.HasLabel(bd.VerificationIncompleteLabel) {
		// A valid close (a verdict, a sweep, a withdrawal) ends the verification record.
		if err := bd.RemoveLabel(cur.ID, bd.VerificationIncompleteLabel); err != nil {
			slog.Warn("effort.label_clear_failed", append(eventlog.BeadAttrs(cur), "label", bd.VerificationIncompleteLabel, "error", err.Error())...)
		}
	}

	paths := []string{wt}
	for _, dir := range declaredRepos(".") {
		if path := filepath.Join(wt, dir); git.IsRepoRoot(path) {
			paths = append(paths, path)
		}
	}
	if len(paths) > 2 {
		return true, errors.Join(invalidClose, retainBuildTree(cur, wt, wt, false), errors.New("multiple child checkouts remain in the Build workspace"))
	}
	worker := git.Repo(paths[len(paths)-1])
	workerID, workerErr := worker.CurrentEffort()
	if workerErr != nil || workerID != b.ID {
		head, headErr := worker.Head("HEAD")
		saved, savedErr := worker.Head(git.EffortBranch(b.ID))
		if headErr != nil || savedErr != nil || head != saved {
			return true, errors.Join(invalidClose, retainBuildTree(cur, wt, string(worker), false), headErr, savedErr)
		}
	}
	resumable := limited && workerErr == nil && workerID == b.ID && git.IsTempWorktree(wt)
	for _, path := range paths {
		dirty, readErr := git.Dirty(path)
		if readErr == nil && !dirty && !git.Repo(path).RebaseInProgress() {
			continue
		}
		return true, errors.Join(invalidClose, retainBuildTree(cur, wt, path, resumable), readErr)
	}
	// A verification child can still be using a clean checkout at the plan limit.
	if resumable && cur.Unclosed() {
		return true, errors.Join(invalidClose, retainBuildTree(cur, wt, string(worker), true))
	}
	teardown()
	held = slices.ContainsFunc(bd.PausedCauses(cur), func(cause string) bool {
		return cause == bd.PausedManual || cause == bd.PausedAbandoned || !bd.PausedBy(b, cause)
	})
	return held || invalidClose != nil, invalidClose
}

func retainBuildTree(b bd.Bead, wt, path string, limited bool) error {
	if limited {
		if err := writeLimitMarker(b, wt); err == nil {
			slog.Info("effort.retained", append(eventlog.BeadAttrs(b), "cause", "plan-limit", "tree", wt)...)
			if b.Unclosed() {
				handoff := buildRecoveryHandoff(b.ID, path, "Resume the retained checkout after the provider limit resets.")
				if err := bd.RecordHandoff(b.ID, handoff); err != nil {
					slog.Warn("handoff.write_failed", "bead", b.ID)
				}
			}
			return nil
		}
	}
	detail := fmt.Sprintf("retained checkout %s; save or reconcile its work before resuming", path)
	slog.Warn("effort.retained", append(eventlog.BeadAttrs(b), "note", detail, "tree", wt)...)
	if !b.Unclosed() {
		return nil
	}
	var err error
	if !bd.Paused(b) {
		err = bd.Pause(b.ID, bd.PausedNotBuilt)
	}
	held := errors.New(detail)
	if err == nil { // the bead is paused now or already was: a held effort (ADR 0473 §3)
		held = &contract.HeldError{Err: held}
	}
	handoff := buildRecoveryHandoff(b.ID, path, "Run git status in the retained checkout and save or reconcile its work before resuming.")
	return errors.Join(held, err, bd.AddComment(b.ID, "Retained Build work: "+detail+"\n"+bd.HandoffLine(handoff)))
}

func buildRecoveryHandoff(id, path, next string) bd.Handoff {
	head, _ := git.Repo(path).Head("HEAD") // Leave the revision empty if Git cannot read it.
	return bd.Handoff{
		Checkout: path,
		Head:     head,
		Owner:    id,
		Next:     next,
	}
}

func validUnverifiedClose(b bd.Bead, wt string) bool {
	if b.CloseReason == bd.WithdrawnReason || strings.HasPrefix(b.CloseReason, "withdrawn:") || strings.HasPrefix(b.CloseReason, "cancelled:") || Swept(b.ID) {
		return true
	}
	if b.Kind != contract.KindCritique || claimsFix(b, b.CloseReason) {
		return false
	}
	verdict, detail, _ := strings.Cut(b.CloseReason, ":")
	detail = strings.TrimSpace(detail)
	if !slices.Contains([]string{"accepted", "rejected", "answered", "deferred", "duplicate"}, verdict) || detail == "" {
		return false
	}
	// Someone can close a running Critique as a duplicate. Reopening it would put a
	// settled ask back in front of the Checkpoint's Approval. The original must carry
	// the ask itself, so two duplicates cannot name each other.
	if verdict == "duplicate" {
		original, err := bd.Show(detail)
		if err != nil || original.ID == b.ID || original.Parent != b.Parent ||
			!bd.IsMember(original.Kind) || strings.HasPrefix(original.CloseReason, bd.DuplicateReason) {
			return false
		}
	}
	repo, _, err := buildRepo(b, wt)
	if err != nil {
		return false
	}
	dirty, err := git.Dirty(string(repo))
	if dirty || err != nil || repo.RebaseInProgress() {
		return false
	}
	n, known, err := repo.CommitsSinceCut(b.ID, git.EffortBranch(b.ID), git.BranchName("checkpoint", b.Parent))
	return known && err == nil && n == 0
}

// VerifyConflictResolution binds a Conflict's verified result to the revision it
// covers. The resolver publishes its rewrite with mugicrew integrate, so the
// attested HEAD must be the clean effort HEAD and must already be on the
// Checkpoint, never an unpublished or different tree, and the pinned Base must
// be on the Checkpoint too.
func VerifyConflictResolution(b bd.Bead, wt, head string) error {
	if b.Kind != contract.KindConflict {
		return fmt.Errorf("expected a Conflict, got %s", b.Kind)
	}
	repo, _, err := buildRepo(b, wt)
	if err != nil {
		return err
	}
	if _, err := repo.VerifyEffortHead(b.ID, head); err != nil {
		return err
	}
	if repo.RebaseInProgress() {
		return errors.New("verification requires no rebase in progress")
	}
	tip, err := containerTip(repo, git.BranchName("checkpoint", b.Parent))
	if err != nil {
		return err
	}
	in, err := containsCommit(repo, tip, head)
	if err != nil {
		return err
	}
	if !in {
		return fmt.Errorf("verified HEAD %s is not on checkpoint/%s: verify the HEAD that mugicrew integrate published", head, b.Parent)
	}
	// A rebase, number-clash or requested Conflict exists to put the Checkpoint on its
	// pinned Base. A resolver that left that Base out has not resolved it.
	if base, ok := git.ParseBase(b.Description); ok {
		if in, err := containsCommit(repo, tip, base); err != nil {
			return err
		} else if !in {
			return fmt.Errorf("pinned Base %s is not on checkpoint/%s: the rewrite did not rebase onto it", base, b.Parent)
		}
	}
	return nil
}

// holdRecords name, per hold reason, what was attempted, the exact remaining
// blocker and the next trigger: the three facts a hold's own detail does not carry.
var holdRecords = map[string][3]string{
	"retry-exhausted":      {"one automatic native retry on the retained effort", "the same required verification still did not pass after the retry", "an operator or a changed input: fix the cause, then run-now or lift paused:not-built"},
	"retry-unrecorded":     {"none: the retry budget could not be recorded", "Beads refused the retry marker write", "an operator: repair Beads, then run-now or lift paused:not-built"},
	"needs-human":          {"none: the worker reported a boundary only a person can cross", "the human decision or access named in the first line", "that decision or access, then run-now or lift paused:not-built"},
	"technical-repair":     {"the worker reported a separate verification prerequisite", "the technical prerequisite named in the first line", "confirm the repair receipt and resolve the dependency named in the first line, then resume the held verification"},
	"checkpoint-landed":    {"stopped verification after the merge", "this effort cannot integrate into the landed Checkpoint", "check the Signal or Remnant for remaining work and reuse applicable evidence"},
	"retry-base":           {"alignment before verification", "the retained effort or checkpoint changed", "preserve local edits and resolve the checkout before retrying"},
	"integration":          {"publication of the attested tree to the Checkpoint", "the Checkpoint state named in the first line", "an operator: resolve that state, then run-now or lift paused:not-built"},
	"worker-closed":        {"reopened the bead and kept the retained work", "the worker closed its own bead before Franky published a verified tree", "run-now once the work is verified, or lift paused:not-built"},
	"conflict-unpublished": {"the integrate backstop's turn after the first deferral", "the resolver again returned with its rewrite off the Checkpoint", "an operator: find why mugicrew integrate does not publish this rewrite, then run-now or lift paused:not-built"},
	"behind-unverifiable":  {"none: mainline's position against the Checkpoint could not be read", "whether the Checkpoint is behind mainline is unknown", "an operator: check the Checkpoint branch, then run-now or lift paused:not-built"},
}

// MarkVerificationIncomplete labels b as having required verification that has not
// passed on a published revision. A close clears it.
func MarkVerificationIncomplete(b bd.Bead) {
	if b.HasLabel(bd.VerificationIncompleteLabel) {
		return
	}
	if err := bd.AddLabel(b.ID, bd.VerificationIncompleteLabel); err != nil {
		slog.Warn("effort.label_failed", append(eventlog.BeadAttrs(b), "label", bd.VerificationIncompleteLabel, "error", err.Error())...)
	}
}

// BuildHold is the typed portion of the existing verification report. A
// consumer can only resume against its own recorded prerequisite.
type BuildHold struct{ Reason, Repair string }

const HoldKey = "mugicrew_build_hold"

func HoldOf(b bd.Bead) BuildHold {
	var h BuildHold
	if json.Unmarshal(b.Metadata[HoldKey], &h) != nil {
		return BuildHold{}
	}
	return h
}

// HoldBuild pauses b not-built and leaves one actionable record: its first line is
// "Not built: <detail>" (the form the Not built readers match), followed by
// cause, evidence, attempted action, outcome, the exact remaining blocker and the
// next trigger, and logs one effort.paused event. The pause stops re-dispatch,
// so neither repeats per tick. The saved effort branch and checkout are untouched.
func HoldBuild(b bd.Bead, reason, cause, detail string) error {
	MarkVerificationIncomplete(b)
	rec, ok := holdRecords[reason]
	if !ok { // an unmapped reason still leaves an actionable record, never an empty one
		rec = [3]string{"none recorded for this reason", "the cause named above", "an operator: resolve the cause, then run-now or lift paused:not-built"}
	}
	pauseErr := bd.Pause(b.ID, bd.PausedNotBuilt)
	outcome := "held as paused:not-built; not completed, not integrated"
	if pauseErr != nil {
		outcome = "not completed, not integrated; the paused:not-built write FAILED (" + pauseErr.Error() + "), so the bead is not held and may be dispatched again"
	}
	// The bead retains the full report. Events and errors carry a short first line.
	summary, _, _ := strings.Cut(strings.TrimSpace(detail), "\n")
	if short := fmt.Sprintf("%.240s", summary); short != summary {
		summary = short + "…"
	}
	record := fmt.Sprintf("Not built: %s\nVerification incomplete.\nCause: %s (%s)\nEvidence: the worker's report and the retained commits on effort/%s\nAttempted: %s\nOutcome: %s\nBlocker: %s\nNext trigger: %s",
		summary, cause, reason, b.ID, rec[0], outcome, rec[1], rec[2])
	if summary != detail {
		record += "\nWorker report: " + detail
	}
	commentErr := bd.AddComment(b.ID, record)
	if pauseErr == nil {
		slog.Warn("effort.paused", append(eventlog.BeadAttrs(b), "cause", bd.PausedNotBuilt, "reason", reason, "verification", "incomplete",
			"note", summary, "attempted", rec[0], "blocker", rec[1], "next_trigger", rec[2])...)
	}
	held := errors.New(summary)
	if pauseErr == nil { // only a written hold is a hold: a failed pause write leaves the bead dispatchable
		held = &contract.HeldError{Err: held}
	}
	return errors.Join(held, pauseErr, commentErr)
}

// ErrNoChangeEvidence is a no_change claim whose evidence names nothing the
// Checkpoint proves. It is retryable under its own cause, not as a moved tip.
var ErrNoChangeEvidence = errors.New("no_change evidence names no delivering commit or sibling on the Checkpoint")

// VerifyNoChangeEvidence returns the proven tip only when the evidence, read
// whole, names a closed member of the same Checkpoint that delivered work and whose
// own trailer is on the Checkpoint, or a commit in mainline..checkpoint that carries
// such a member's trailer (a member's delivery, never plain history or a hand
// commit). It reads the Checkpoint's members and the trailers ahead of mainline once
// and matches the evidence's words in memory, so the number of words costs nothing.
// A refusal is retryable: the worker can name the delivering commit or bead, or drop
// the claim and verify its own change.
func VerifyNoChangeEvidence(b bd.Bead, wt, evidence string) (string, error) {
	repo, _, err := buildRepo(b, wt)
	if err != nil {
		return "", err
	}
	tip, err := containerTip(repo, git.BranchName("checkpoint", b.Parent))
	if err != nil {
		return "", err
	}
	kids, err := bd.ListChildren(b.Parent)
	if err != nil {
		return "", err
	}
	members := map[string]bd.Bead{} // closed members of this Checkpoint that delivered work
	for _, k := range kids {
		if k.ID != b.ID && k.Parent == b.Parent && bd.IsMember(k.Kind) && k.Status == "closed" && deliveredClose(k.CloseReason) {
			members[k.ID] = k
		}
	}
	ahead, err := repo.TrailersAhead(repo.Mainline(), tip)
	if err != nil {
		return "", err
	}
	onCheckpoint := map[string]bool{} // trailer lines of the commits mainline lacks
	for _, c := range ahead {
		for _, line := range c.Trailers {
			onCheckpoint[line] = true
		}
	}
	for _, tok := range strings.FieldsFunc(evidence, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '.' && r != '_'
	}) {
		tok = strings.Trim(tok, ".-_")
		if m, ok := members[tok]; ok && onCheckpoint[git.TrailerFor(string(m.Kind), m.ID)] {
			return tip, nil
		}
		if len(tok) < 7 || !hexOnly(strings.ToLower(tok)) {
			continue
		}
		for _, c := range ahead {
			if strings.HasPrefix(c.SHA, strings.ToLower(tok)) && carriesMemberTrailer(c, members) {
				return tip, nil
			}
		}
	}
	return "", ErrNoChangeEvidence
}

// EvidenceOnlyTip is the Checkpoint tip an evidence-only slice may complete on: nothing is
// ahead of mainline and no sibling claims code (ADR 0475). "" means the Checkpoint carries
// work, so the slice needs the sibling evidence VerifyNoChangeEvidence reads.
func EvidenceOnlyTip(b bd.Bead, wt string) (string, error) {
	repo, _, err := buildRepo(b, wt)
	if err != nil {
		return "", err
	}
	tip, err := containerTip(repo, git.BranchName("checkpoint", b.Parent))
	if err != nil {
		return "", err
	}
	kids, err := bd.ListChildren(b.Parent)
	if err != nil {
		return "", err
	}
	if _, delivered := bd.EvidenceOnlyMembers(kids, b.ID); delivered {
		return "", nil
	}
	if on, err := contexts.OnMainline(repo, tip); err != nil || !on {
		return "", err
	}
	return tip, nil
}

// carriesMemberTrailer reports whether commit c has the trailer of one of members.
func carriesMemberTrailer(c git.CommitTrailers, members map[string]bd.Bead) bool {
	for _, line := range c.Trailers {
		if _, id, ok := strings.Cut(line, ": "); ok {
			if m, ok := members[id]; ok && line == git.TrailerFor(string(m.Kind), m.ID) {
				return true
			}
		}
	}
	return false
}

// ConflictRewriteUnpublished reports whether a Conflict's effort HEAD is off its
// Checkpoint: the resolver's integrate stopped at a refusal, or never ran.
func ConflictRewriteUnpublished(b bd.Bead, wt string) (bool, error) {
	repo, _, err := buildRepo(b, wt)
	if err != nil {
		return false, err
	}
	head, err := repo.Head("HEAD")
	if err != nil {
		return false, err
	}
	tip, err := containerTip(repo, git.BranchName("checkpoint", b.Parent))
	if err != nil {
		return false, err
	}
	in, err := containsCommit(repo, tip, head)
	return !in, err
}

func hexOnly(s string) bool {
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}

func deliveredClose(reason string) bool {
	return reason == bd.BuiltReason || reason == bd.ResolvedReason || reason == bd.CompletedReason || strings.HasPrefix(reason, "accepted:")
}

// When local mainline still looks integrated, check the tracked upstream
// before downgrading a structured behind-mainline report to a generic hold.
// Never treat a diverged tracking ref as a usable base.
func checkpointContainsMainline(repo git.Repo, tip string) (bool, error) {
	main := repo.Mainline()
	in, err := containsCommit(repo, tip, main)
	if err != nil || !in {
		return in, err
	}
	strategy, err := git.LandStrategyName()
	if err != nil || strategy == git.LandStrategyLocal {
		return in, err
	}
	upstream, err := repo.Head("refs/remotes/" + repo.ForgeRemote() + "/" + main)
	if err != nil {
		return in, err
	}
	if ff, err := containsCommit(repo, upstream, main); err != nil || !ff {
		return in, err
	}
	return containsCommit(repo, tip, upstream)
}
