package main

import (
	"encoding/json"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/testqueue"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStallIdentityAndPrivacy(t *testing.T) {
	e := eventlog.Event{Time: time.Unix(123, 0), Pid: "1", Bead: "x-1.2", Msg: "progression.stalled", Raw: map[string]any{"session": "session-1", "cause": "turn-not-ended", "since": "2026-01-01T00:00:00Z", "stderr": "private", "result": "private", "note": "private", "prompt": "private"}}
	a, ok := stallEvent(e)
	if !ok || strings.Contains(a.Detail, "private") || !strings.Contains(a.Detail, "turn-not-ended") {
		t.Fatal(a)
	}
	e.Time = e.Time.Add(time.Minute)
	e.Pid = "2"
	b, _ := stallEvent(e)
	if a.ID != b.ID {
		t.Fatal("restart changed id")
	}
	e.Raw["since"] = "2026-01-01T00:01:00Z"
	c, _ := stallEvent(e)
	if c.ID == a.ID {
		t.Fatal("new stall lost")
	}
	e.Msg = "session.ended"
	if _, ok := stallEvent(e); ok {
		t.Fatal("routine event retained")
	}
}

func TestJournalImportPreservesText(t *testing.T) {
	text := "Hello\r\n\n世界\nrepeat\nrepeat\nlast"
	rows, err := legacyRows(text)
	if err != nil || len(rows) != 6 {
		t.Fatal(rows, err)
	}
	var b strings.Builder
	for _, row := range rows {
		b.WriteString(row.Detail)
	}
	if b.String() != text || rows[3].ID == rows[4].ID {
		t.Fatal(rows)
	}
	if _, err := legacyRows("\xff"); err == nil {
		t.Fatal("invalid input accepted")
	}
	if stallHex("'") != "X'27'" {
		t.Fatal("unsafe literal")
	}
}

func TestStallBinding(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "journal")
	if err := os.WriteFile(path, []byte("graph1"), 0600); err != nil {
		t.Fatal(err)
	}
	defer git.SetGraphID("graph2")()
	if _, err := stallGraph(path, true); err == nil {
		t.Fatal("accepted foreign graph")
	}
}

func TestQueueReceipt(t *testing.T) {
	root := t.TempDir()
	id := strings.Repeat("a", 64)
	dir := filepath.Join(root, "test-queue", id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	req := testqueue.Entry{ID: id, Class: testqueue.Heavy, Request: testqueue.Request{Owner: "x-1", Argv: []string{"bash", "scripts/validate.sh", "private"}}}
	data, _ := json.Marshal(req)
	for file, b := range map[string][]byte{"request.json": data, "started": nil} {
		if err := os.WriteFile(filepath.Join(dir, file), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	e := eventlog.Event{Bead: "x-1", Time: time.Now(), Msg: "test_queue.completed", Raw: map[string]any{"request": id, "wall_ms": json.Number("1200"), "exit": json.Number("0")}}
	r, _ := stallEvent(e)
	run := completedRun(root, e, r)
	if run.Category != "scripts/validate.sh" || run.Source != "test" || strings.Contains(run.Detail, "private") || !strings.Contains(run.Detail, "1200") || !strings.Contains(run.Detail, "wait_ms") {
		t.Fatal(run)
	}
}
