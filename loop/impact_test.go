package loop

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
)

func TestImpactAfterAckRestart(t *testing.T) {
	now := time.Now().UTC()
	c := Change{ID: "111111111111111111111111", Ticket: "EX-1", Kind: "comment", Comment: "123", Delivered: true, Owner: "ws-o", Observed: now.Add(-time.Hour)}
	b := SprintBoard{At: now, Pending: []Change{c}, WorkOwners: map[string]WorkOwner{c.Ticket: {Initiative: c.Owner}}}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "mugicrew"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := b.save(dir); err != nil {
		t.Fatal(err)
	}
	if err := Acknowledge(dir, c.ID, "chat:confirmed:23"); err != nil {
		t.Fatal(err)
	}
	b.route(dir, nil)
	if len(b.Pending) != 0 || len(b.Impacts) != 1 {
		t.Fatal(b)
	}
	if err := b.save(dir); err != nil {
		t.Fatal(err)
	}
	prev, err := ReadBoard(dir)
	if err != nil {
		t.Fatal(err)
	}
	b = SprintBoard{At: time.Now().UTC()}
	b.changes(prev)
	b.WorkOwners = prev.WorkOwners
	f := bdtest.New(t, bd.Bead{ID: c.Owner, Kind: contract.KindInitiative, Status: "open"},
		bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Parent: c.Owner},
		bd.Bead{ID: "ws-p", Kind: contract.KindPivot, Status: "closed", Closed: now, CloseReason: bd.DismissedCloseReason("No code required " + c.ID + " " + c.Owner + " — chat 23, clarification only")})
	if err := f.AddEdge("ws-cp", "ws-p", "blocks"); err != nil {
		t.Fatal(err)
	}
	b.checkImpacts()
	if len(b.Impacts) != 1 || b.Impacts[0].State != "verify-scope" {
		t.Fatal(b)
	}
	if RecordImpact(dir, []string{c.ID, "wrong", "no-code:ws-p"}) == nil {
		t.Fatal("wrong owner")
	}
	if err := RecordImpact(dir, []string{c.ID, c.Owner, "no-code:ws-p"}); err != nil {
		t.Fatal(err)
	}
	b.WorkOwners = nil
	b.checkImpacts()
	if len(b.Impacts) != 1 {
		t.Fatal("lost mapping still verified")
	}
	b.WorkOwners = prev.WorkOwners
	b.checkImpacts()
	if len(b.Impacts) != 0 {
		t.Fatal(b)
	}
	c.ID = "222222222222222222222222"
	b.rememberImpact(c)
	b.checkImpacts()
	if len(b.Impacts) != 1 {
		t.Fatal("old proof covered edit")
	}
}
func TestImpactRequiresEveryDestination(t *testing.T) {
	scope := impactScope{Targets: map[string][]string{"backend": {"A"}, "billing": {"B"}}}
	if impactState(Impact{}, scope, func(id string, _ []string) bool { return id == "backend" }) != "awaiting-evidence" {
		t.Fatal("partial")
	}
	ok := func(string, []string) bool { return true }
	if impactState(Impact{}, scope, ok) != "verified" {
		t.Fatal("complete")
	}
	bdtest.New(t, bd.Bead{ID: "ws-r", Kind: contract.KindResearch, Status: "closed"})
	scope.External = []string{"ci:ws-r"}
	if impactState(Impact{}, scope, ok) != "awaiting-ci" {
		t.Fatal("unrelated research")
	}
}

func TestImpactAtLandedRevision(t *testing.T) {
	t.Chdir(t.TempDir())
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatal(err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-qb", "main")
	run("-c", "user.name=test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-qm", "landing", "-m", "Checkpoint: ws-cp")
	sha := run("rev-parse", "HEAD")
	s := bd.Bead{ID: "ws-spec", Kind: contract.KindSpec, Status: "closed", Description: "Acceptance IDs: A\nVerify A | deployed | billing reflects the change"}
	cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Status: "closed", CausedBy: s.ID, CloseReason: bd.LandedReason + " " + sha}
	now := time.Now()
	a := bd.Bead{ID: "ws-a", Kind: contract.KindApproval, Status: "closed", Parent: cp.ID, Closed: now, CloseReason: bd.ApprovedReason, Description: "Commit: " + sha + "\n" + bd.ReceiptPrefix + fmt.Sprintf(`{"head":"%s","suite":"passed: run-34","evidence":{"A":"billing passed change:revision"}}`, sha)}
	cp.ExternalRef = "jira-EX-1"
	active := cp
	active.Status = "open"
	active.CloseReason = ""
	f := bdtest.New(t, s, active, a)
	c := Change{Ticket: "EX-1", ID: "revision", Owner: cp.ID, Delivered: true, Kind: "description", Observed: now.Add(-time.Minute)}
	board := SprintBoard{At: now, Impacts: []Impact{{Change: c, Since: c.Observed}}, WorkOwners: map[string]WorkOwner{c.Ticket: {Checkpoint: cp.ID}}}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "mugicrew"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := board.save(dir); err != nil {
		t.Fatal(err)
	}
	args := []string{c.ID, cp.ID, cp.ID + ":A"}
	if err := RecordImpact(dir, args); err != nil {
		t.Fatal(err)
	}
	f.Mutate(cp.ID, func(x *bd.Bead) { x.Status = "closed"; x.CloseReason = cp.CloseReason })
	board.resolveOwners(nil, nil, SprintBoard{})
	board.checkImpacts()
	if len(board.Impacts) != 1 || board.Impacts[0].State != "awaiting-deployed" {
		t.Fatal(board.Impacts)
	}
	if retainedImpact(c, WorkOwner{Checkpoint: "different"}) {
		t.Fatal("reassigned")
	}
	if retainedImpact(c, WorkOwner{Unresolved: true}) {
		t.Fatal("resolution failure")
	}
	if err := board.save(dir); err != nil {
		t.Fatal(err)
	}
	if err := RecordImpact(dir, append(args, "deployed:ws-a")); err != nil {
		t.Fatal(err)
	}
	ids := []string{"A"}
	since := now.Add(-time.Minute)
	if !verifiedImpact(cp, ids, since, "revision") || verifiedImpact(cp, ids, since, "edited") || verifiedImpact(cp, ids, now.Add(time.Hour), "revision") {
		t.Fatal("revision binding")
	}
	scope := impactScope{Targets: map[string][]string{cp.ID: ids}}
	i := Impact{Change: Change{ID: "revision"}, Since: since}
	check := func(_ string, ids []string) bool { return verifiedImpact(cp, ids, since, i.ID) }
	if state := impactState(i, scope, check); state != "awaiting-deployed" {
		t.Fatal(state)
	}
	scope.External = []string{"deployed:ws-a"}
	if impactState(i, scope, check) == "verified" {
		t.Fatal("unrelated evidence")
	}
	f.Mutate(a.ID, func(x *bd.Bead) { x.Description += "\nVerified deployed revision ws-cp " + sha })
	board.checkImpacts()
	if len(board.Impacts) != 0 {
		t.Fatal(board.Impacts)
	}
	if state := impactState(i, scope, check); state != "verified" {
		t.Fatal(state)
	}
	f.Seed(bd.Bead{ID: "ws-left", Status: "open", Kind: contract.KindCheckpoint, CausedBy: cp.ID}, bd.Bead{ID: "ws-right", Status: "open", Kind: contract.KindCheckpoint, CausedBy: cp.ID})
	if retainedImpact(c, WorkOwner{}) {
		t.Fatal("competing successors")
	}
}

func TestImpactDismissalNeedsExplicitLinkedDecision(t *testing.T) {
	now := time.Now()
	c := Change{ID: "rev", Owner: "ws-o", Observed: now}
	p := bd.Bead{ID: "ws-p", Kind: contract.KindPivot, Status: "closed", Closed: now}
	cp := bd.Bead{ID: "ws-cp", Kind: contract.KindCheckpoint, Parent: c.Owner}
	f := bdtest.New(t, p, cp)
	if err := f.AddEdge(cp.ID, p.ID, "blocks"); err != nil {
		t.Fatal(err)
	}
	f.Mutate(p.ID, func(b *bd.Bead) {
		b.CloseReason = bd.ApprovedReason
		b.Description = "No code required rev ws-o"
	})
	if decisionVerified(c, p.ID) {
		t.Fatal("description alone cannot establish a human decision")
	}
	for _, gist := range []string{"as specced", "No code required rev ws-o — ", "No code required old ws-o — chat 1", "No code required rev ws-o — chat 1"} {
		f.Mutate(p.ID, func(b *bd.Bead) { b.CloseReason = bd.DismissedCloseReason(gist) })
		if decisionVerified(c, p.ID) != (gist == "No code required rev ws-o — chat 1") {
			t.Fatal(gist)
		}
	}
	f.Mutate(cp.ID, func(b *bd.Bead) { b.Parent = "other" })
	if decisionVerified(c, p.ID) {
		t.Fatal("unrelated pivot")
	}
}

func TestOwnerNoticeShowsScopeCommandOnce(t *testing.T) {
	c := Change{Ticket: "EX-1", ID: "rev", Owner: "ws-o", Kind: "description"}
	var notes []bd.Comment
	read := func(string) ([]bd.Comment, error) { return notes, nil }
	write := func(_, text string) error { notes = append(notes, bd.Comment{Text: text}); return nil }
	if !deliverChange(c, read, write) || !deliverChange(c, read, write) || len(notes) != 1 || !strings.Contains(notes[0].Text, "mugicrew record-impact rev ws-o CP:AC") {
		t.Fatal(notes)
	}
	notes[0].Text, _, _ = strings.Cut(notes[0].Text, " During owner review")
	if !deliverChange(c, read, write) || len(notes) != 1 {
		t.Fatal("replayed old notice")
	}
}

func TestFeedbackLineageBounds(t *testing.T) {
	var chain []bd.Bead
	for n := range 129 {
		b := bd.Bead{ID: fmt.Sprintf("ws-%d", n), Status: "closed", Kind: contract.KindCheckpoint}
		if n > 0 {
			b.CausedBy = chain[n-1].ID
		}
		chain = append(chain, b)
	}
	f := bdtest.New(t, chain...)
	if _, err := bd.FeedbackHeads(chain[0]); err == nil || !strings.Contains(err.Error(), "too deep") {
		t.Fatal(err)
	}
	f.Mutate(chain[0].ID, func(b *bd.Bead) { b.CausedBy = chain[1].ID })
	f.Mutate(chain[2].ID, func(b *bd.Bead) { b.CausedBy = "" })
	if _, err := bd.FeedbackHeads(chain[0]); err == nil || !strings.Contains(err.Error(), "cyclic") {
		t.Fatal(err)
	}
}
