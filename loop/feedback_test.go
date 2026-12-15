package loop

import (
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
	if err := Acknowledge(dir, id, "chat-23"); err != nil {
		t.Fatal(err)
	}
	edited := board("c")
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
func TestFollowUpWithoutAssignmentAndPartialComments(t *testing.T) {
	prev := SprintBoard{Project: "EX", Tickets: []jira.SprintTicket{{Key: "EX-1", Status: "On Hold", Revision: jira.Revision{Assignment: "1", Description: "a", Links: "a", Comments: map[string]jira.CommentRevision{"1": {Updated: "before"}}}}}}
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
	if len(b.Pending) != 3 || len(b.Gaps) != 1 || len(b.Tracked[0].Revision.Comments) != 1 || len(b.Tickets) > 0 {
		t.Fatal(b)
	}
	next := SprintBoard{Tracked: []jira.SprintTicket{{Key: "EX-1", Status: "On Hold", Revision: jira.Revision{Description: "b", Assignment: "2", Links: "b", Comments: map[string]jira.CommentRevision{"1": {Updated: "after"}, "2": {Updated: "now"}}}}}}
	next.changes(b)
	if len(next.Pending) != 5 {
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
