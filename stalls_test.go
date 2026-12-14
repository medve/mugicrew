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
	if err := os.WriteFile(filepath.Join(dir, "request.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "started"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	e := eventlog.Event{Bead: "x-1", Time: time.Now(), Msg: "test_queue.completed", Raw: map[string]any{"request": id, "wall_ms": json.Number("1200"), "exit": json.Number("0")}}
	r, _ := stallEvent(e)
	run := completedRun(root, e, r)
	if run.Category != "scripts/validate.sh" || run.Source != "test" || strings.Contains(run.Detail, "private") || !strings.Contains(run.Detail, "1200") || !strings.Contains(run.Detail, "wait_ms") {
		t.Fatal(run)
	}
	if strings.Contains(run.Detail, "classification_reason") || strings.Contains(run.Detail, "command_signature") {
		t.Fatal("inferred a historical decision")
	}
	req.ClassificationReason = "default"
	req.ClassifierVersion = 2
	e.Raw["process_started"] = false
	e.Raw["fixture"] = "shared"
	req.CommandSignature = "scripts/validate.sh"
	data, _ = json.Marshal(req)
	if err := os.WriteFile(filepath.Join(dir, "request.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(completedRun(root, e, r).Detail), &fields); err != nil || fields["classification_reason"] != "default" || fields["command_signature"] != "scripts/validate.sh" || fields["class"] != "heavy" || fields["classifier_version"] != float64(2) || fields["started_at"] == nil || fields["process_started"] != false || fields["fixture"] != "shared" {
		t.Fatal(fields, err)
	}
}

func TestAgentStallExplanation(t *testing.T) {
	e := eventlog.Event{Time: time.Unix(123, 0), Bead: "x-1", Msg: "agent.stall", Raw: map[string]any{"status": "retry", "cause": "local-check", "stall_note": "Check failed. Retry after repair.", "detail": "private", "result": "private"}}
	r, ok := stallEvent(e)
	if !ok || r.Source != "agent" || !strings.Contains(r.Detail, "bd comments x-1") || strings.Contains(r.Detail, "Check failed") {
		t.Fatal(r)
	}
	e.Raw["stall_note"] = "invalid\nprivate"
	r, ok = stallEvent(e)
	if !ok || strings.Contains(r.Detail, "private") || !strings.Contains(r.Detail, "local-check") {
		t.Fatal(r)
	}
	e.Raw["status"] = "verified"
	if _, ok := stallEvent(e); ok {
		t.Fatal("routine outcome captured")
	}
}

func TestRetention(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	p, err := readRetention(path)
	now := time.Now().UTC()
	if err != nil || p.MB != 100 || p.cutoff(now) != now.Add(-90*24*time.Hour) {
		t.Fatal(p, err)
	}
	for _, tc := range []struct {
		cfg  string
		want retention
		bad  bool
	}{
		{"max_mb = 4", retention{90, 4}, false},
		{"retention_days=25", retention{25, 100}, false},
		{"max_mb=0", retention{}, true},
		{"max_mb=-2", retention{}, true},
		{"max_mbb=1", retention{}, true},
		{"retention_days=111111111", retention{}, true},
		{"retention_days='oops'", retention{}, true},
	} {
		if err := os.WriteFile(path, []byte("[stalls]\n"+tc.cfg+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := readRetention(path); (err != nil) != tc.bad || got != tc.want {
			t.Fatal(tc.cfg, got, err)
		}
	}
}
func TestRetentionCut(t *testing.T) {
	for _, size := range []string{"999999", "1000000", "1000001"} {
		calls := 0
		query := func(sql string) ([][]string, error) {
			calls++
			if calls == 1 {
				return [][]string{{size}}, nil
			}
			if !strings.Contains(sql, "stamp DESC,id DESC") || !strings.Contains(sql, "used_bytes > 1000000") {
				t.Fatal(sql)
			}
			return [][]string{{"2026-01-01", "id1"}}, nil
		}
		exec := func(sql string) (string, error) {
			calls++
			if !strings.Contains(sql, "stamp < "+stallHex("2026-01-01")) || !strings.Contains(sql, "id <= "+stallHex("id1")) {
				t.Fatal(sql)
			}
			return "", nil
		}
		if err := trimHistory(retention{90, 1}, query, exec); err != nil {
			t.Fatal(err)
		}
		if (size == "1000001" && calls != 3) || (size != "1000001" && calls != 1) {
			t.Fatal(size, calls)
		}
	}
}

func TestOversizeImportRefused(t *testing.T) {
	if checkImportSize([]stallRow{{Detail: "append"}}, retention{90, 1}, 999999) == nil {
		t.Fatal("append evicted existing rows")
	}
	rows, err := legacyRows(strings.Repeat(strings.Repeat("x", 39999)+"\n", 25))
	if err != nil || checkImportSize(rows, retention{90, 1}, 0) == nil || checkImportSize(rows, retention{90, 2}, 0) != nil {
		t.Fatal(err)
	}
}
