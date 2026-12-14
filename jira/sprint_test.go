package jira

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestReadSprintFixture(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
case "$*" in
 *"workitem view"*) echo '{"key":"EX-1","fields":{"status":{"name":"In Progress"},"statuscategorychangedate":"2026-12-01","issuelinks":[{"type":{"name":"Blocks"},"inwardIssue":{"key":"EX-2","fields":{"status":{"statusCategory":{"key":"new"}}}}}],"comment":{"comments":[{"id":"42","updated":"2026-12-01","author":{"accountId":"u"}},{"id":"44"}]}}}';;
 *) echo '[{"key":"EX-1","fields":{"priority":{"name":"High"},"status":{"name":"In Progress"},"issuetype":{"name":"Bug"}}}]';;
esac`
	if err := os.WriteFile(filepath.Join(dir, "acli"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	ts, err := ReadSprint(context.Background(), "EX", nil, time.Time{})
	if err != nil || len(ts) != 1 || !ts[0].Bug || len(ts[0].Feedback) != 1 || ts[0].BlocksOn[0] != "EX-2" {
		t.Fatal(ts, err)
	}
	if _, err := ReadSprint(context.Background(), "EX OR x", nil, time.Time{}); err == nil {
		t.Fatal("bad project accepted")
	}
}
func TestSprintReadOnlySmoke(t *testing.T) {
	if os.Getenv("MUGI_SPRINT_SMOKE")=="" {
		t.Skip("opt-in read-only source probe")
	}
	if _, err := exec.LookPath("acli"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	now := time.Now()
	ts, err := ReadSprint(ctx, os.Getenv("MUGI_SPRINT_SMOKE"), nil, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if err = ReadMRs(ctx, ts); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(ts)
	if err = os.WriteFile(filepath.Join(t.TempDir(), "snapshot.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	n, qa, m := 0, 0, 0
	for _, x := range ts {
		n += len(x.BlocksOn)
		if x.Return != "" {
			qa++
		}
		m += len(x.MRs)
	}
	t.Log(len(ts), n, qa, m)
	if _, err = ReadSprint(ctx, os.Getenv("MUGI_SPRINT_SMOKE"), ts, now); err != nil {
		t.Fatal(err)
	}
}
