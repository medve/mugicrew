package session

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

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
	return integrateVerified(b, wt, head, false)
}

// IntegrateVerifiedNoChange accepts a verified slice whose tree already equals the
// Checkpoint tip, publishing no synthetic commit. Git re-proves the equality.
func IntegrateVerifiedNoChange(b bd.Bead, wt, head string) error {
	return integrateVerified(b, wt, head, true)
}

func integrateVerified(b bd.Bead, wt, head string, noChange bool) error {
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
	subject := git.IntegrateSubject(string(b.Kind), b.ID, b.Title, subjectContext(b))
	sha, retries, err := repo.IntegrateVerifiedBuild(d.Container, b.ID, subject, git.TrailerFor(string(b.Kind), b.ID), head, pin, base, noChange)
	eventlog.RecordIntegrate(b, d.Container, sha, retries, eventlog.ByBackstop, err, child.attrs()...)
	return err
}

// ResumeLimitedBuildTree adopts only a registered controller checkout left by a
// plan-limited Build. Dispatch admits it under the same claim and profile gate
// as a fresh cut; the marker cannot make a foreign or manual checkout runnable.
func ResumeLimitedBuildTree(b bd.Bead) (string, func(), error) {
	cp, err := bd.Show(b.Parent)
	if err != nil {
		return "", nil, err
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
	if !git.IsTempWorktree(wt) || filepath.Join(wt, childDir) != holder.Path || !hasLimitMarker(b, wt) {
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
		in, err = containsCommit(repo, tip, repo.Mainline())
	}
	if err != nil || in {
		return errors.Join(errors.New("could not verify that the Checkpoint is behind mainline"), err, bd.Pause(b.ID, bd.PausedNotBuilt),
			bd.AddComment(b.ID, "Not built: "+detail))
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
		err = errors.Join(bd.Pause(cur.ID, bd.PausedNotBuilt), bd.ReopenUnder(cur.ID, s))
		if err != nil {
			return true, fmt.Errorf("retained checkout %s: %w", wt, err)
		}
		invalidClose = fmt.Errorf("worker closed %s before verification was published", cur.ID)
		cur.Status = "open"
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
	for _, path := range paths {
		dirty, readErr := git.Dirty(path)
		if readErr == nil && !dirty && !git.Repo(path).RebaseInProgress() {
			continue
		}
		resumable := limited && workerID == b.ID && git.IsTempWorktree(wt)
		return true, errors.Join(invalidClose, retainBuildTree(cur, wt, path, resumable), readErr)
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
	return errors.Join(errors.New(detail), err, bd.AddComment(b.ID, "Retained Build work: "+detail))
}

func validUnverifiedClose(b bd.Bead, wt string) bool {
	if b.CloseReason == bd.WithdrawnReason || strings.HasPrefix(b.CloseReason, "withdrawn:") || strings.HasPrefix(b.CloseReason, "cancelled:") || Swept(b.ID) {
		return true
	}
	if b.Kind != contract.KindCritique || claimsFix(b, b.CloseReason) {
		return false
	}
	verdict, detail, _ := strings.Cut(b.CloseReason, ":")
	if !slices.Contains([]string{"accepted", "rejected", "deferred"}, verdict) || strings.TrimSpace(detail) == "" {
		return false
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
// Checkpoint, never an unpublished or different tree.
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
	return nil
}
