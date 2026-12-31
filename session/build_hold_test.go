package session

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog/eventlogtest"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/internal/projecttest"
)

// The behind-mainline arm that cannot read the Checkpoint is a hold like any other
// Franky writes: the label, one Not built record and one event.
func TestHoldBuildBehindMainlineUnreadableIsOneRecordedHold(t *testing.T) {
	evs := eventlogtest.Capture(t)
	g := bdtest.New(t,
		bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open", Container: true},
		bd.Bead{ID: "ws-b", Kind: contract.KindBuild, Parent: "ws-cp", Status: "open"})
	repo := t.TempDir()
	projecttest.Git(t, repo, "init", "-b", "main", "--template=")
	t.Chdir(repo)
	prev := containerTip
	t.Cleanup(func() { containerTip = prev })
	containerTip = func(git.Repo, string) (string, error) { return "", errors.New("ref unreadable") }

	err := HoldBuildBehindMainline(g.Bead("ws-b"), "code from mainline is missing")
	if err == nil || !strings.Contains(err.Error(), "could not verify") {
		t.Fatalf("err = %v", err)
	}
	b := g.Bead("ws-b")
	if !bd.PausedBy(b, bd.PausedNotBuilt) || !b.HasLabel(bd.VerificationIncompleteLabel) {
		t.Fatalf("hold = %+v", b.Labels)
	}
	cs, _ := bd.Comments("ws-b")
	records := 0
	for _, c := range cs {
		if strings.HasPrefix(c.Text, "Not built:") {
			records++
			for _, want := range []string{"Cause:", "Evidence:", "Attempted:", "Outcome:", "Blocker:", "Next trigger:"} {
				if !strings.Contains(c.Text, want) {
					t.Errorf("record lacks %q: %s", want, c.Text)
				}
			}
		}
	}
	paused := 0
	for _, e := range *evs {
		if e.Name == "effort.paused" {
			paused++
		}
	}
	if records != 1 || paused != 1 {
		t.Fatalf("records = %d, events = %d, want 1 and 1", records, paused)
	}
}

// A hold whose pause write failed says so: the record must not claim a held bead that
// is not held, and no attention event is logged for a pause that never happened.
func TestHoldBuildRecordsAFailedPauseWrite(t *testing.T) {
	evs := eventlogtest.Capture(t)
	g := bdtest.New(t, bd.Bead{ID: "ws-b", Kind: contract.KindBuild, Status: "open"})
	g.FailOn("AddLabels", "ws-b", errors.New("bd down"))
	err := HoldBuild(g.Bead("ws-b"), "retry-exhausted", "local-check", "suite still failing")
	if err == nil || !strings.Contains(err.Error(), "bd down") {
		t.Fatalf("err = %v, want the pause failure joined", err)
	}
	cs, _ := bd.Comments("ws-b")
	if len(cs) != 1 {
		t.Fatalf("records = %d, want 1", len(cs))
	}
	if strings.Contains(cs[0].Text, "Outcome: held as paused:not-built") || !strings.Contains(cs[0].Text, "FAILED") {
		t.Fatalf("record claims a hold that was not written: %s", cs[0].Text)
	}
	for _, e := range *evs {
		if e.Name == "effort.paused" {
			t.Fatal("effort.paused logged for a pause that failed")
		}
	}
}

// An unmapped reason still leaves a complete record, never blank Attempted, Blocker and
// Next trigger lines.
func TestHoldBuildUnmappedReasonStillLeavesAnActionableRecord(t *testing.T) {
	eventlogtest.Capture(t)
	g := bdtest.New(t, bd.Bead{ID: "ws-b", Kind: contract.KindBuild, Status: "open"})
	_ = HoldBuild(g.Bead("ws-b"), "brand-new-reason", "some-cause", "something stopped")
	cs, _ := bd.Comments("ws-b")
	if len(cs) != 1 {
		t.Fatalf("records = %d, want 1", len(cs))
	}
	for _, field := range []string{"Attempted:", "Blocker:", "Next trigger:"} {
		line := ""
		for _, l := range strings.Split(cs[0].Text, "\n") {
			if strings.HasPrefix(l, field) {
				line = strings.TrimSpace(strings.TrimPrefix(l, field))
			}
		}
		if line == "" {
			t.Errorf("%s is blank in: %s", field, cs[0].Text)
		}
	}
}

func TestHoldPreservesEvidenceOffTheSummary(t *testing.T) {
	eventlogtest.Capture(t)
	g := bdtest.New(t, bd.Bead{ID: "ws-b", Kind: contract.KindBuild, Status: "open"})
	report := "Repair ws-signal\n" + strings.Repeat("evidence ", 175) + "rerun probe"
	err := HoldBuild(g.Bead("ws-b"), "technical-repair", "technical-repair", report)
	cs, _ := bd.Comments("ws-b")
	if !errors.Is(err, contract.ErrHeld) || err.Error() != "Repair ws-signal" || len(cs) != 1 || !strings.Contains(cs[0].Text, report) {
		t.Fatal(err, cs)
	}
}

// A written hold is a typed hold error (contract.ErrHeld) with its message unchanged; a hold
// whose pause write failed is not one, so dispatch never publishes for a bead that is not held.
func TestHoldBuildReturnsATypedHoldOnlyWhenWritten(t *testing.T) {
	eventlogtest.Capture(t)
	g := bdtest.New(t, bd.Bead{ID: "ws-b", Kind: contract.KindBuild, Status: "open"})
	err := HoldBuild(g.Bead("ws-b"), "retry-exhausted", "local-check", "suite still failing")
	if !errors.Is(err, contract.ErrHeld) || err.Error() != "suite still failing" {
		t.Fatalf("err = %v (held=%v), want the typed hold with its message", err, errors.Is(err, contract.ErrHeld))
	}
	g2 := bdtest.New(t, bd.Bead{ID: "ws-c", Kind: contract.KindBuild, Status: "open"})
	g2.FailOn("AddLabels", "ws-c", errors.New("bd down"))
	if err := HoldBuild(g2.Bead("ws-c"), "retry-exhausted", "x", "y"); errors.Is(err, contract.ErrHeld) {
		t.Errorf("a failed pause write returned a hold: %v", err)
	}
}

// A retained checkout of an unclosed Build is a hold (the bead is paused not-built), so its
// effort's Signal Drafts publish; a closed bead is not held, and a failed pause is not a hold.
func TestRetainBuildTreeReturnsATypedHoldOnlyForAnUnclosedPausedBead(t *testing.T) {
	eventlogtest.Capture(t)
	g := bdtest.New(t, bd.Bead{ID: "ws-b", Kind: contract.KindBuild, Status: "open"},
		bd.Bead{ID: "ws-c", Kind: contract.KindBuild, Status: "closed"},
		bd.Bead{ID: "ws-d", Kind: contract.KindBuild, Status: "open"})
	if err := retainBuildTree(g.Bead("ws-b"), "/wt", "/wt", false); !errors.Is(err, contract.ErrHeld) {
		t.Errorf("unclosed Build: err = %v, want a typed hold", err)
	}
	if err := retainBuildTree(g.Bead("ws-c"), "/wt", "/wt", false); err != nil {
		t.Errorf("closed Build: err = %v, want none", err)
	}
	g.FailOn("AddLabels", "ws-d", errors.New("bd down"))
	if err := retainBuildTree(g.Bead("ws-d"), "/wt", "/wt", false); err == nil || errors.Is(err, contract.ErrHeld) {
		t.Errorf("failed pause write: err = %v, want an untyped error", err)
	}
}

func TestFinishBuildTreeRecordsRecoveryOnlyWhenRetained(t *testing.T) {
	for _, tc := range []struct {
		name        string
		dirty       bool
		limited     bool
		failComment bool
		next        string
	}{
		{name: "interrupted with local edits", dirty: true, next: "git status"},
		{name: "provider-limited with local edits", dirty: true, limited: true, next: "after the provider limit resets"},
		{name: "provider-limited with unavailable comments", dirty: true, limited: true, failComment: true},
		{name: "clean checkout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eventlogtest.Capture(t)
			b := bd.Bead{ID: "ws-b", Kind: contract.KindBuild, Status: "open"}
			g := bdtest.New(t, b)
			if tc.failComment {
				g.FailOn("AddComment", b.ID, errors.New("comments unavailable"))
			}
			repo := t.TempDir()
			projecttest.Git(t, repo, "init", "-b", "main", "--template=")
			projecttest.WriteFile(t, filepath.Join(repo, "work.txt"), "initial fixture")
			projecttest.Commit(t, repo)
			t.Chdir(repo)
			wt, teardown, err := git.NewEffortWorktree(b.ID, "main", "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(teardown)
			head, err := git.Repo(wt).Head("HEAD")
			if err != nil {
				t.Fatal(err)
			}
			work := filepath.Join(wt, "work.txt")
			const edit = "uncommitted fixture contents"
			if tc.dirty {
				projecttest.WriteFile(t, work, edit)
			}
			var tornDown bool
			held, err := FinishBuildTree(b, wt, func() { tornDown = true }, nil, tc.limited)
			cs, commentsErr := bd.Comments(b.ID)
			if commentsErr != nil {
				t.Fatal(commentsErr)
			}
			if !tc.dirty {
				if err != nil || held || !tornDown || len(cs) != 0 || bd.Paused(g.Bead(b.ID)) {
					t.Fatalf("clean checkout: held=%v err=%v teardown=%v comments=%+v labels=%v", held, err, tornDown, cs, g.Bead(b.ID).Labels)
				}
				return
			}
			if tc.limited {
				if !held || err != nil || tornDown || bd.Paused(g.Bead(b.ID)) || !hasLimitMarker(b, wt) {
					t.Fatalf("provider limit: held=%v err=%v teardown=%v labels=%v marker=%v", held, err, tornDown, g.Bead(b.ID).Labels, hasLimitMarker(b, wt))
				}
				if got, _, err := ResumeBuildTree(b); err != nil || got != wt {
					t.Fatalf("quota resume %q: %v", got, err)
				}
				old := filepath.Join(repo, ".git", "mugicrew", "test-queue")
				if err := os.MkdirAll(old, 0700); err != nil {
					t.Fatal(err)
				}
				job, _ := json.Marshal([]map[string]string{{"owner": b.ID, "root": wt, "id": strings.Repeat("b", 64)}})
				projecttest.WriteFile(t, filepath.Join(old, "queue.json"), string(job))
				if got, _, err := ResumeBuildTree(b); err == nil || got != "" {
					t.Fatal("quota marker overrode pending test")
				}
			} else if !held || !errors.Is(err, contract.ErrHeld) || tornDown || !bd.PausedBy(g.Bead(b.ID), bd.PausedNotBuilt) {
				t.Fatalf("dirty checkout: held=%v err=%v teardown=%v labels=%v", held, err, tornDown, g.Bead(b.ID).Labels)
			}
			if data, err := os.ReadFile(work); err != nil || string(data) != edit {
				t.Fatalf("retained edit changed: %q, %v", data, err)
			}
			if tc.failComment {
				if len(cs) != 0 {
					t.Fatalf("expected no comment after write failure, got %+v", cs)
				}
				return
			}
			if len(cs) != 1 || strings.Contains(cs[0].Text, edit) {
				t.Fatalf("expected one retained comment without edit contents, got %+v", cs)
			}
			payload, ok := strings.CutPrefix(cs[0].Text, bd.HandoffPrefix)
			if !tc.limited {
				prefix, line, found := strings.Cut(cs[0].Text, "\n")
				payload, ok = strings.CutPrefix(line, bd.HandoffPrefix)
				ok = ok && found && strings.HasPrefix(prefix, "Retained Build work:")
			}
			if !ok {
				t.Fatalf("missing recovery handoff in %q", cs[0].Text)
			}
			var h bd.Handoff
			if err := json.Unmarshal([]byte(payload), &h); err != nil {
				t.Fatal(err)
			}
			if h.Checkout != wt || h.Head != head || h.Owner != b.ID || !strings.Contains(h.Next, tc.next) {
				t.Fatalf("handoff = %+v, want checkout %s, HEAD %s, owner %s, and recovery action %q", h, wt, head, b.ID, tc.next)
			}
		})
	}
}

func TestLegacyCheckoutRequiresMatchingCompletedJob(t *testing.T) {
	common := t.TempDir()
	id := strings.Repeat("a", 64)
	dir := filepath.Join(common, "mugicrew", "test-queue")
	if err := os.MkdirAll(filepath.Join(dir, id), 0700); err != nil {
		t.Fatal(err)
	}
	projecttest.WriteFile(t, filepath.Join(dir, "queue.json"), `[{"id":"`+id+`","owner":"b","root":"/retained"}]`)
	if ok, err := legacyCheckout(common, "b", "/retained"); ok || err == nil {
		t.Fatal("adopted active checkout")
	}
	projecttest.WriteFile(t, filepath.Join(dir, id, "result.json"), `{"exit":1}`)
	for _, tc := range []struct {
		owner, root string
		want        bool
	}{{"b", "/retained", true}, {"other", "/retained", false}, {"b", "/other", false}} {
		if ok, err := legacyCheckout(common, tc.owner, tc.root); err != nil || ok != tc.want {
			t.Fatal(tc, ok, err)
		}
	}
}

func TestCleanLimitedBuildKeepsChildWorkingDirectory(t *testing.T) {
	b := bd.Bead{ID: "ws-b", Kind: contract.KindBuild, Status: "open"}
	bdtest.New(t, b)
	repo := t.TempDir()
	projecttest.Git(t, repo, "init", "-b", "main", "--template=")
	projecttest.WriteFile(t, filepath.Join(repo, "work.txt"), "fixture")
	projecttest.Commit(t, repo)
	t.Chdir(repo)
	wt, teardown, err := git.NewEffortWorktree(b.ID, "main", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(teardown)
	if got, _, err := ResumeBuildTree(b); err != nil || got != "" {
		t.Fatalf("resumed without a limit marker: %q, %v", got, err)
	}
	child := exec.Command("sh", "-c", "read line && test -f work.txt && pwd -P")
	child.Dir = wt
	in, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	held, finishErr := FinishBuildTree(b, wt, teardown, nil, true)
	got, cleanup, resumeErr := ResumeBuildTree(b)
	_, _ = in.Write([]byte("check\n"))
	in.Close()
	if err := child.Wait(); err != nil {
		t.Errorf("lost child cwd: %v", err)
	}
	if !held || finishErr != nil || got != wt || resumeErr != nil {
		t.Fatalf("held=%v finish=%v resume=%q err=%v", held, finishErr, got, resumeErr)
	}
	other := b
	other.Parent = "another-checkpoint"
	if path, _, err := ResumeBuildTree(other); err != nil || path != "" {
		t.Fatalf("resumed another checkpoint: %q, %v", path, err)
	}
	if held, err := FinishBuildTree(b, got, cleanup, nil, false); held || err != nil {
		t.Fatalf("completion held=%v err=%v", held, err)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatalf("cleanup: %v", err)
	}
}

func TestBehindReportWithStaleLocalMain(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) { t.Helper(); projecttest.Git(t, dir, args...) }
	run("init", "-b", "main", "--template=")
	run("config", "user.email", "local@example.test")
	run("config", "user.name", "local")
	run("commit", "--allow-empty", "-m", "base")
	run("checkout", "-b", "work")
	run("commit", "--allow-empty", "-m", "landed change")
	run("update-ref", "refs/remotes/origin/main", "HEAD")
	prev := git.LandStrategyName
	t.Cleanup(func() { git.LandStrategyName = prev })
	git.LandStrategyName = func() (string, error) { return git.LandStrategyGitlab, nil }
	for tip, want := range map[string]bool{"main": false, "work": true} {
		if got, err := checkpointContainsMainline(git.Repo(dir), tip); err != nil || got != want {
			t.Fatalf("%s: %v %v", tip, got, err)
		}
	}
}

// A Critique can be closed with a verdict and no change: the worker answers it, or a person
// marks it a duplicate. An answer needs a text, and a duplicate must name
// another member of the Checkpoint. Neither stands when the effort holds work of its own.
func TestFinishBuildTreeKeepsAVerdictClose(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		kind         contract.Kind
		commit       bool
		dirty        bool
		stands       bool
	}{
		{name: "duplicate of a sibling", reason: "duplicate: ws-o", kind: contract.KindCritique, stands: true},
		{name: "effort has a commit", reason: "duplicate: ws-o", kind: contract.KindCritique, commit: true},
		{name: "effort has local edits", reason: "duplicate: ws-o", kind: contract.KindCritique, dirty: true},
		{name: "duplicate of itself", reason: "duplicate: ws-b", kind: contract.KindCritique},
		{name: "original on another Checkpoint", reason: "duplicate: ws-x", kind: contract.KindCritique},
		{name: "original is itself a duplicate", reason: "duplicate: ws-d", kind: contract.KindCritique},
		{name: "original is not a member", reason: "duplicate: ws-a", kind: contract.KindCritique},
		{name: "unknown original", reason: "duplicate: ws-none", kind: contract.KindCritique},
		{name: "no original", reason: "duplicate:", kind: contract.KindCritique},
		{name: "a Build", reason: "duplicate: ws-o", kind: contract.KindBuild},
		{name: "answered", reason: "answered: production is not on per_page", kind: contract.KindCritique, stands: true},
		{name: "answered without a text", reason: "answered:", kind: contract.KindCritique},
		{name: "answered after a commit", reason: "answered: done", kind: contract.KindCritique, commit: true},
		{name: "answered with local edits", reason: "answered: done", kind: contract.KindCritique, dirty: true},
		{name: "an answered Build", reason: "answered: done", kind: contract.KindBuild},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eventlogtest.Capture(t)
			b := bdtest.Claimed(bd.Bead{ID: "ws-b", Kind: tc.kind, Parent: "ws-cp"})
			b.Status, b.CloseReason = "closed", tc.reason
			g := bdtest.New(t, b,
				bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "open"},
				bd.Bead{ID: "ws-o", Kind: contract.KindCritique, Parent: "ws-cp", Status: "open"},
				bd.Bead{ID: "ws-d", Kind: contract.KindCritique, Parent: "ws-cp", Status: "closed", CloseReason: "duplicate: ws-b"},
				bd.Bead{ID: "ws-a", Kind: contract.KindApproval, Parent: "ws-cp", Status: "open"},
				bd.Bead{ID: "ws-x", Kind: contract.KindCritique, Parent: "ws-cp2", Status: "open"})
			repo := t.TempDir()
			projecttest.Git(t, repo, "init", "-b", "main", "--template=")
			projecttest.WriteFile(t, filepath.Join(repo, "work.txt"), "initial")
			projecttest.Commit(t, repo)
			projecttest.Git(t, repo, "branch", "checkpoint/ws-cp")
			t.Chdir(repo)
			wt, teardown, err := git.NewEffortWorktree(b.ID, "checkpoint/ws-cp", "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(teardown)
			if tc.commit || tc.dirty {
				projecttest.WriteFile(t, filepath.Join(wt, "work.txt"), "changed")
			}
			if tc.commit {
				projecttest.Commit(t, wt)
			}
			held, err := FinishBuildTree(b, wt, func() {}, bd.UnderHold(b.ID, func() bool { return true }), false)
			got := g.Bead(b.ID)
			if tc.stands {
				if held || err != nil || got.Status != "closed" || bd.Paused(got) {
					t.Fatalf("held=%v err=%v status=%s labels=%v, want the close to stand", held, err, got.Status, got.Labels)
				}
				return
			}
			if got.Status != "open" || !bd.PausedBy(got, bd.PausedNotBuilt) {
				t.Fatalf("status=%s labels=%v, want reopened and paused", got.Status, got.Labels)
			}
		})
	}
}
