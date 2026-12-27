package strand

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
)

func orphanGraph(t *testing.T) (*bdtest.Fake, bd.Bead) {
	t.Helper()
	cp := bd.Bead{ID: "cp", Kind: contract.KindCheckpoint, Status: "closed", CloseReason: "landed: abc123", Parent: "init", Container: true}
	f := bdtest.New(t, cp,
		bd.Bead{ID: "init", Kind: contract.KindInitiative, Status: "open", Container: true},
		bd.Bead{ID: "b1", Kind: contract.KindBuild, Status: "open", Parent: "cp", Title: "Slice one", Description: "What to build: one",
			Labels: []string{"paused:not-built"}},
		bd.Bead{ID: "c1", Kind: contract.KindCritique, Status: "open", Parent: "cp", Title: "Fix two", Description: "defect two"},
		bd.Bead{ID: "r1", Kind: contract.KindBuild, Status: "in_progress", Parent: "cp", Title: "Running"})
	return f, cp
}

func head(ref string) (string, error) { return "deadbeef:" + ref, nil }

// An open Build or Critique under a landed Checkpoint becomes one open offshoot Signal in
// the Initiative that names its branch and head, and the member closes superseded.
func TestCarryOrphansFilesOneSignalPerMemberAndClosesIt(t *testing.T) {
	f, cp := orphanGraph(t)
	members := []bd.Bead{f.Bead("b1"), f.Bead("c1"), f.Bead("r1")}
	carried, err := CarryOrphans(cp, members, head)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(carried, []string{"b1", "c1"}) {
		t.Fatalf("carried = %v, want b1,c1 (a claimed member is left to its own integrate)", carried)
	}
	b := f.Bead("b1")
	if b.Status != "closed" || !strings.HasPrefix(b.CloseReason, bd.CarriedByReason("")) {
		t.Fatalf("b1 = %s %q", b.Status, b.CloseReason)
	}
	sig := strings.TrimPrefix(b.CloseReason, bd.CarriedByReason(""))
	s := f.Bead(sig)
	if s.Status != "open" || s.Parent != "init" || !s.HasLabel("kind:signal") {
		t.Errorf("signal = %+v, want open kind:signal under init", s)
	}
	if !strings.HasPrefix(s.Title, "Slice one") || !strings.Contains(s.Description, "What to build: one") ||
		!strings.Contains(s.Description, "Branch: effort/b1") || !strings.Contains(s.Description, "Head: deadbeef:refs/heads/effort/b1") {
		t.Errorf("signal title/body = %q / %q", s.Title, s.Description)
	}
	if got := f.Bead("r1"); got.Status != "in_progress" {
		t.Errorf("running member = %s, want untouched", got.Status)
	}
	c := f.Bead(strings.TrimPrefix(f.Bead("c1").CloseReason, bd.CarriedByReason("")))
	if !strings.Contains(c.Description, "bd comments c1") || !strings.Contains(c.Description, "only missing work") {
		t.Fatalf("carried Critique lost its original evidence: %s", c.Description)
	}
}

// A second pass files nothing: closed members are not carried again, and a Signal made
// before a crash (member still open) is reused, not duplicated.
func TestCarryOrphansIsIdempotent(t *testing.T) {
	f, cp := orphanGraph(t)
	if _, err := CarryOrphans(cp, []bd.Bead{f.Bead("b1")}, head); err != nil {
		t.Fatal(err)
	}
	made := len(f.CreatedByRun())
	if carried, err := CarryOrphans(cp, []bd.Bead{f.Bead("b1")}, head); err != nil || len(carried) != 0 {
		t.Fatalf("second pass carried %v, %v", carried, err)
	}
	// crash between the Signal and the close: reopen the member and run again
	f.Mutate("b1", func(b *bd.Bead) { b.Status, b.CloseReason = "open", "" })
	if carried, err := CarryOrphans(cp, []bd.Bead{f.Bead("b1")}, head); err != nil || !slices.Equal(carried, []string{"b1"}) {
		t.Fatalf("recovery pass carried %v, %v", carried, err)
	}
	if got := len(f.CreatedByRun()); got != made {
		t.Errorf("created %d beads after recovery, want the %d from the first pass (Signal reused)", got, made)
	}
}

// A failed head read stops the carry and leaves the member open for the next tick.
func TestCarryOrphansFailedHeadLeavesMemberOpen(t *testing.T) {
	f, cp := orphanGraph(t)
	boom := errors.New("git broke")
	if _, err := CarryOrphans(cp, []bd.Bead{f.Bead("b1")}, func(string) (string, error) { return "", boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the head failure", err)
	}
	if got := f.Bead("b1"); got.Status != "open" {
		t.Errorf("a failed read must leave the member open, got %s", got.Status)
	}
}

// The member is claimed before anything is filed and held through the carry, so a run-now
// cannot take it in a window; the claim is released when the carry skips or fails it.
func TestCarryOrphansHoldsTheClaimThroughTheCarryAndReleasesOnFailure(t *testing.T) {
	f, cp := orphanGraph(t)
	var during bd.Bead
	if _, err := CarryOrphans(cp, []bd.Bead{f.Bead("b1")}, func(string) (string, error) {
		during = f.Bead("b1")
		return "", errors.New("git broke")
	}); err == nil {
		t.Fatal("want the head failure")
	}
	if during.Status != "in_progress" || during.Assignee != bdtest.Actor {
		t.Errorf("during the carry b1 = %s %q, want claimed by the carry", during.Status, during.Assignee)
	}
	if got := f.Bead("b1"); got.Status != "open" || got.Assignee != "" {
		t.Errorf("after a failed carry b1 = %s %q, want the claim released", got.Status, got.Assignee)
	}
	if n := len(f.CreatedByRun()); n != 0 {
		t.Errorf("%d Signals filed before the failure", n)
	}
}

// A member already claimed in bd when the carry starts, though the caller listed it open, is skipped.
func TestCarryOrphansSkipsAMemberClaimedBeforeTheCarry(t *testing.T) {
	f, cp := orphanGraph(t)
	listed := f.Bead("b1")
	f.Mutate("b1", func(b *bd.Bead) { b.Status, b.Assignee = "in_progress", "x" })
	if carried, err := CarryOrphans(cp, []bd.Bead{listed}, head); err != nil || len(carried) != 0 {
		t.Fatalf("carried %v, %v", carried, err)
	}
	if n := len(f.CreatedByRun()); n != 0 {
		t.Errorf("%d Signals filed for a claimed member", n)
	}
}

// A deferred Draft member is never carried.
func TestCarryOrphansSkipsDeferredDrafts(t *testing.T) {
	f, cp := orphanGraph(t)
	f.Seed(bd.Bead{ID: "d1", Kind: contract.KindBuild, Status: "deferred", Parent: "cp", Title: "draft"})
	if carried, err := CarryOrphans(cp, []bd.Bead{f.Bead("d1")}, head); err != nil || len(carried) != 0 {
		t.Fatalf("carried %v, %v", carried, err)
	}
	if got := f.Bead("d1"); got.Status != "deferred" {
		t.Errorf("draft = %s, want deferred", got.Status)
	}
}

// A member an open Remnant of the Checkpoint is blocked on is the Remnant's: the loop leaves it.
func TestCarryOrphansLeavesMembersTheRemnantHolds(t *testing.T) {
	cp := bd.Bead{ID: "cp", Kind: contract.KindCheckpoint, Status: "closed", CloseReason: "landed: abc123", Parent: "init", Container: true}
	m := bd.Bead{ID: "b1", Kind: contract.KindBuild, Status: "open", Parent: "cp", Labels: []string{"paused:not-built"}}
	m.Metadata = bd.Meta{"mugicrew_build_hold": []byte(`{"Reason":"checkpoint-landed"}`)}
	rem := bd.Bead{ID: "rem", Kind: contract.KindRemnant, Status: "open", Title: "Remnant of cp", Related: []string{"cp"},
		BlockedBy: []string{"b1"}, Description: "Remnant of cp\nLanded: abc123\n"}
	f := bdtest.New(t, cp, rem, m, bd.Bead{ID: "init", Kind: contract.KindInitiative, Status: "open", Container: true},
		bd.Bead{ID: "c1", Kind: contract.KindCritique, Status: "open", Parent: "cp", Title: "free"})
	carried, err := CarryOrphans(cp, []bd.Bead{f.Bead("b1"), f.Bead("c1")}, head)
	if err != nil || !slices.Equal(carried, []string{"c1"}) {
		t.Fatalf("carried %v, %v; want only the member the Remnant does not hold", carried, err)
	}
	if got := f.Bead("b1"); got.Status != "open" {
		t.Errorf("held member = %s, want open for the Remnant", got.Status)
	}
	if blockers, _ := bd.OpenBlockers("rem"); len(blockers) != 1 {
		t.Errorf("Remnant blockers = %v, want b1 still blocking", bd.IDs(blockers))
	}
}

// A closed same-titled Signal is not "the" carry Signal: the member gets an open one.
func TestCarryOrphansDoesNotPointAtAClosedSignal(t *testing.T) {
	f, cp := orphanGraph(t)
	f.Seed(bd.Bead{ID: "old", Kind: contract.KindSignal, Status: "closed", CloseReason: "rejected: not wanted",
		Title: "Slice one: carried after cp landed", DiscoveredFrom: []string{"b1"}})
	if carried, err := CarryOrphans(cp, []bd.Bead{f.Bead("b1")}, head); err != nil || len(carried) != 1 {
		t.Fatalf("carried %v, %v", carried, err)
	}
	reason := f.Bead("b1").CloseReason
	if strings.HasSuffix(reason, "carried to old") {
		t.Fatalf("member closed pointing at a closed Signal: %q", reason)
	}
	sig := f.Bead(strings.TrimPrefix(reason, bd.CarriedByReason("")))
	if !sig.Open() {
		t.Errorf("carry Signal = %s, want open", sig.Status)
	}
}

// A very long member title still fits bd's limit.
func TestCarryOrphansLongTitleFits(t *testing.T) {
	f, cp := orphanGraph(t)
	f.Mutate("b1", func(b *bd.Bead) { b.Title = strings.Repeat("x", 490) })
	if _, err := CarryOrphans(cp, []bd.Bead{f.Bead("b1")}, head); err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(f.CreatedByRun()[0].Title)); n > 500 {
		t.Errorf("Signal title is %d runes, over bd's 500", n)
	}
}

// A paused member's Signal says a retained checkout may remain, naming where to look.
func TestCarryOrphansMentionsTheRetainedCheckoutOfAPausedMember(t *testing.T) {
	f, cp := orphanGraph(t) // b1 is paused:not-built, c1 is not
	if _, err := CarryOrphans(cp, []bd.Bead{f.Bead("b1"), f.Bead("c1")}, head); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"b1": true, "c1": false} {
		sig := f.Bead(strings.TrimPrefix(f.Bead(id).CloseReason, bd.CarriedByReason("")))
		if got := strings.Contains(sig.Description, "retained checkout") && strings.Contains(sig.Description, "bd comments "+id); got != want {
			t.Errorf("%s Signal mentions the retained checkout = %v, want %v:\n%s", id, got, want, sig.Description)
		}
	}
}
