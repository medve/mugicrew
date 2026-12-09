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
	if b.Status != "closed" || !strings.HasPrefix(b.CloseReason, "superseded: landed before this member; carried to ") {
		t.Fatalf("b1 = %s %q", b.Status, b.CloseReason)
	}
	sig := strings.TrimPrefix(b.CloseReason, "superseded: landed before this member; carried to ")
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
