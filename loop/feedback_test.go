package loop

import (
	"fmt"
	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/jira"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHeldCommentEditSurvivesRestartAndPriorAck(t *testing.T) {
	now := time.Now().UTC()
	board := func(stamp string) SprintBoard {
		return SprintBoard{Project: "EX", At: now, Tickets: []jira.SprintTicket{{Key: "EX-1", Status: "On Hold", Revision: jira.Revision{Description: "d", Comments: map[string]jira.CommentRevision{"12": {Updated: stamp, Mention: true}}}}}}
	}
	before := board("a")
	changed := board("b")
	changed.changes(before)
	if len(changed.Pending) != 1 || !changed.Pending[0].Mention || changed.Pending[0].Kind != "comment-edited" {
		t.Fatal(changed)
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "mugicrew"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := changed.save(dir); err != nil {
		t.Fatal(err)
	}
	prev, err := ReadBoard(dir)
	if err != nil {
		t.Fatal(err)
	}
	id := prev.Pending[0].ID
	if Acknowledge(dir, id, "") == nil || Acknowledge(dir, "../../bad", "msg-23") == nil {
		t.Fatal("invalid ack")
	}
	if err := Acknowledge(dir, id, "chat:confirmed:23"); err != nil {
		t.Fatal(err)
	}
	if Acknowledge(dir, id, "chat:confirmed:other") == nil {
		t.Fatal("receipt overwritten")
	}
	blocked := prev
	blocked.Gaps = []string{"EX-1 comments"}
	blocked.route(dir, nil)
	if len(blocked.Pending) != 1 {
		t.Fatal("ack consumed during gap")
	}
	edited := board("c")
	edited.Gaps = []string{"EX-2 comments", "MR watch events"}
	edited.changes(prev)
	edited.route(dir, nil)
	if len(edited.Pending) != 1 || edited.Pending[0].ID == id {
		t.Fatal(edited.Pending)
	}
	stable := board("c")
	stable.changes(edited)
	if len(stable.Pending) != 1 {
		t.Fatal(stable.Pending)
	}
}
func TestCommentNeedsUserConfirmationEvenAfterOwnerDelivery(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "mugicrew"), 0700); err != nil {
		t.Fatal(err)
	}
	c := Change{ID: "111111111111111111111111", Ticket: "EX-1", Kind: "comment", Comment: "123", Delivered: true}
	s := Change{ID: "222222222222222222222222", Ticket: "EX-1", Kind: "status"}
	b := SprintBoard{At: time.Now(), Pending: []Change{c, s}}
	if err := b.save(dir); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"bead:ex-1", "jira:123", "chat:reported", "chat:confirmed:"} {
		if Acknowledge(dir, c.ID, ref) == nil {
			t.Fatalf("accepted %q without user confirmation", ref)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "mugicrew", "handled-"+c.ID), []byte("bead:ex-1"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Acknowledge(dir, s.ID, "bead:ex-1"); err != nil {
		t.Fatal(err)
	}
	b.route(dir, nil)
	if len(b.Pending) != 1 || b.Pending[0].ID != c.ID {
		t.Fatal(b.Pending)
	}
	if err := Acknowledge(dir, c.ID, "chat:confirmed:reply-1"); err != nil {
		t.Fatal(err)
	}
	b.route(dir, nil)
	if len(b.Pending) != 0 {
		t.Fatal(b.Pending)
	}
}

func TestFollowUpWithoutAssignmentAndPartialComments(t *testing.T) {
	prev := SprintBoard{Project: "EX", At: time.Now(), Tickets: []jira.SprintTicket{{Key: "EX-1", Status: "On Hold", Revision: jira.Revision{Assignment: "1", Description: "a", Links: "a", Comments: map[string]jira.CommentRevision{"1": {Updated: "before"}}}}}}
	path := filepath.Join(t.TempDir(), "followups")
	if err := os.WriteFile(path, []byte("- [ ] EX-2 | check EX-3\n- [x] EX-4\n"), 0600); err != nil {
		t.Fatal(err)
	}
	keys, gap := trackedKeys(prev, nil, path)
	if gap || len(keys) != 3 {
		t.Fatal(keys)
	}
	b := SprintBoard{Tracked: []jira.SprintTicket{{Key: "EX-1", Status: "On Hold", Revision: jira.Revision{Description: "b", Assignment: "2", Links: "b", Gap: true}}}}
	b.changes(prev)
	if len(b.Pending) != 4 || len(b.Gaps) != 1 || len(b.Tracked[0].Revision.Comments) != 1 || len(b.Tickets) > 0 {
		t.Fatal(b)
	}
	next := SprintBoard{Tracked: []jira.SprintTicket{{Key: "EX-1", Status: "On Hold", Revision: jira.Revision{Description: "b", Assignment: "2", Links: "b", Comments: map[string]jira.CommentRevision{"1": {Updated: "after"}, "2": {Updated: "now"}}}}}}
	next.changes(b)
	if len(next.Pending) != 6 {
		t.Fatal(next.Pending)
	}
}
func TestWatchOnlyActualReadsAdvance(t *testing.T) {
	now := time.Now()
	then := now.Add(-20 * time.Minute)
	beads := map[string]bd.Bead{"w": {Kind: contract.KindMRWatch, Status: "open"}, "z": {Kind: contract.KindMRWatch, Status: "closed"}}
	prior := map[string]time.Time{"w": then}
	if v := watchTimes(now, beads, prior, []eventlog.Event{{Time: now, Bead: "w", Msg: "effort.ended"}}); len(v) != 1 || v["w"] != then {
		t.Fatal(v)
	}
	if v := watchTimes(now, beads, prior, []eventlog.Event{{Time: now, Bead: "w", Msg: "mrwatch.observed"}}); v["w"] != now {
		t.Fatal(v)
	}
}

func TestOwnerDeliverySurvivesUnavailableOwner(t *testing.T) {
	dir := t.TempDir()
	b := SprintBoard{Tickets: []jira.SprintTicket{{Key: "EX-2", Parent: "EX-1"}}}
	for i := range 5 {
		b.Pending = append(b.Pending, Change{Ticket: "EX-2", ID: fmt.Sprint(i)})
	}
	owner := []bd.Bead{{ID: "root", ExternalRef: "jira-EX-1", Kind: contract.KindInitiative}}
	read := func(string) ([]bd.Comment, error) { return nil, nil }
	writes := 0
	write := func(id, note string) error {
		writes++
		if id != "root" {
			t.Fatal(id)
		}
		if writes <= 4 {
			return os.ErrPermission
		}
		return nil
	}
	b.routeWith(dir, owner, read, write)
	if writes != 4 || len(b.Gaps) != 4 || b.Pending[0].ID != "4" {
		t.Fatal(b)
	}
	b.Gaps = nil
	b.routeWith(dir, owner, read, write)
	b.routeWith(dir, owner, read, write)
	if !b.Pending[0].Delivered || len(b.Pending) != 5 || writes != 9 {
		t.Fatal(b, writes)
	}
	b.routeWith(dir, owner, read, write)
	if writes != 9 {
		t.Fatal("duplicate delivery")
	}
}

func TestTrackedOnlyNeverWrites(t *testing.T) {
	b := SprintBoard{Tracked: []jira.SprintTicket{{Key: "EX-1"}}, Pending: []Change{{Ticket: "EX-1", Kind: "comment"}}}
	b.routeWith(t.TempDir(), []bd.Bead{{ID: "x", ExternalRef: "jira-EX-1", Kind: contract.KindInitiative}}, nil, nil)
	if len(b.Pending) != 1 || b.Pending[0].Owner != "x" || b.Pending[0].Delivered {
		t.Fatal(b.Pending)
	}
}

func TestInboxIsNotificationOnly(t *testing.T) {
	now := time.Now().UTC()
	makeBoard := func(v string) SprintBoard {
		return SprintBoard{At: now, Tracked: []jira.SprintTicket{{Key: "EX-2", MentionOnly: true, Revision: jira.Revision{Description: v, Comments: map[string]jira.CommentRevision{"1": {Mention: true, Updated: v}, "2": {Updated: v}}}}}}
	}
	a := makeBoard("a")
	a.changes(SprintBoard{})
	b := makeBoard("a")
	b.changes(a)
	c := makeBoard("b")
	c.changes(b)
	if len(a.Pending) != 1 || len(b.Pending) != 1 || len(c.Pending) != 2 || c.Pending[1].Kind != "comment-edited" || c.Pending[1].Comment != "1" || len(c.Tickets) != 0 {
		t.Fatal(a.Pending, b.Pending, c.Pending)
	}
}

func TestInboxDoesNotBecomeFollowup(t *testing.T) {
	prev := SprintBoard{Project: "EX", Tracked: []jira.SprintTicket{{Key: "EX-1", MentionOnly: true}, {Key: "EX-2"}}}
	path := filepath.Join(t.TempDir(), "actions")
	keys, gap := trackedKeys(prev, nil, path)
	if !gap || len(keys) != 1 || keys[0] != "EX-2" {
		t.Fatal(keys, gap)
	}
	if err := os.WriteFile(path, []byte("- [ ] EX-1 | jira-comment | J1\n- [ ] EX-2 | check MR\n"), 0600); err != nil {
		t.Fatal(err)
	}
	keys, gap = trackedKeys(prev, nil, path)
	if gap || len(keys) != 1 || keys[0] != "EX-2" {
		t.Fatal(keys, gap)
	}
}
