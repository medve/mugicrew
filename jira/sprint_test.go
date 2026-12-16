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
 *"workitem view"*) echo '{"key":"EX-1","fields":{"status":{"name":"In Progress"},"statuscategorychangedate":"2026-12-01","issuelinks":[{"type":{"name":"Blocks"},"inwardIssue":{"key":"EX-2","fields":{"status":{"statusCategory":{"key":"new"}}}}}],"comment":{"total":1,"comments":[{"id":"42","updated":"2026-12-01","author":{"accountId":"u"}}]}}}';;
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
	if os.Getenv("MUGI_SPRINT_SMOKE") == "" {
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

func TestReachablePeersOnly(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
case "$*" in
  *comment*|*"workitem view EX-4 "*|*"assignee = currentUser()"*) exit 11;;
  *"workitem search"*"assignee IS EMPTY"*"issueLinkType"*"--paginate"*)
    echo '[{"key":"EX-2","fields":{"status":{"name":"In Progress"},"priority":{"name":"Medium"},"issuetype":{"name":"Story"}}},{"key":"EX-3","fields":{"status":{"name":"To Do"},"priority":{"name":"Critical"},"issuetype":{"name":"Story"}}},{"key":"EX-4","fields":{"status":{"name":"To Do"},"priority":{"name":"High"},"issuetype":{"name":"Story"}}}]';;
  *"workitem search"*"updated >="*) echo '[]';;
  *"workitem view EX-2 "*)
    [ -z "$CACHED" ] || exit 12
    echo '{"key":"EX-2","fields":{"status":{"name":"In Progress"},"issuelinks":[{"type":{"name":"Blocks"},"inwardIssue":{"key":"EX-1","fields":{"status":{"statusCategory":{"key":"new"}}}}},{"type":{"name":"Blocks"},"inwardIssue":{"key":"EX-3","fields":{"status":{"statusCategory":{"key":"new"}}}}},{"type":{"name":"Blocks"},"outwardIssue":{"key":"EX-3"}}]}}';;
  *"workitem view EX-3 "*)
    [ -z "$CACHED$BROKEN" ] || exit 13
    echo '{"key":"EX-3","fields":{"status":{"name":"To Do"},"issuelinks":[{"type":{"name":"Blocks"},"inwardIssue":{"key":"EX-2","fields":{"status":{"statusCategory":{"key":"new"}}}}},{"type":{"name":"Blocks"},"outwardIssue":{"key":"EX-2"}}]}}';;
  *) exit 14;;
esac`
	if err := os.WriteFile(filepath.Join(dir, "acli"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	owned := []SprintTicket{{Key: "EX-1", Blocks: []string{"EX-2", "EX-8"}}}
	now := time.Now()
	rows, err := ReadPeers(context.Background(), "EX", nil, time.Time{}, owned)
	if err != nil || len(rows) != 2 || rows[1].Key != "EX-3" || rows[1].BlocksOn[0] != "EX-2" {
		t.Fatal(rows, err)
	}
	t.Setenv("CACHED", "1")
	if cached, err := ReadPeers(context.Background(), "EX", rows, now, owned); err != nil || len(cached) != 2 {
		t.Fatal(cached, err)
	}
	t.Setenv("CACHED", "")
	t.Setenv("BROKEN", "1")
	if partial, err := ReadPeers(context.Background(), "EX", nil, time.Time{}, owned); err == nil || len(partial) != 0 {
		t.Fatal("partial graph admitted", partial)
	}
}

func TestBlockerStatusInvalidatesDependent(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
case "$*" in
  *"status CHANGED"*) echo '[]';;
  *"updated >="*) echo '[{"key":"EX-2"}]';;
  *"workitem search"*) echo '[{"key":"EX-1","fields":{"priority":{"name":"High"},"status":{"name":"In Progress"},"issuetype":{"name":"Bug"}}}]';;
  *"workitem view EX-1"*) echo '{"key":"EX-1","fields":{"status":{"name":"In Progress"},"issuelinks":[{"type":{"name":"Blocks"},"inwardIssue":{"key":"EX-2","fields":{"status":{"statusCategory":{"key":"'"$CATEGORY"'"}}}}}]}}';;
  *) exit 1;;
esac`
	if err := os.WriteFile(filepath.Join(dir, "acli"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	var prior []SprintTicket
	for _, status := range []string{"new", "done", "indeterminate"} {
		t.Setenv("CATEGORY", status)
		ts, err := ReadSprint(context.Background(), "EX", prior, time.Now())
		if err != nil || len(ts) != 1 || (len(ts[0].BlocksOn) == 0) != (status == "done") {
			t.Fatal(status, ts, err)
		}
		prior = ts
	}
}

func TestMRWaitRequiresClearOwner(t *testing.T) {
	for _, c := range [][3]string{{"feat/EX-1", "EX-1 follows EX-2", "EX-1"}, {"topic", "EX-1 and EX-2", ""}, {"topic", "EX-2 alone", "EX-2"}, {"EX-1/EX-2", "EX-1", ""}} {
		if got := mrOwner(c[0], c[1]); got != c[2] {
			t.Fatal(c, got)
		}
	}
}

func TestReciprocalSprintLinks(t *testing.T) {
	a := SprintTicket{Key: "EX-1", Blocks: []string{"EX-2"}}
	b := SprintTicket{Key: "EX-2", BlocksOn: []string{"EX-1", "EX-99"}}
	if err := checkLinks([]SprintTicket{a, b}); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][]SprintTicket{{a, {Key: b.Key}}, {{Key: a.Key}, b}} {
		if checkLinks(pair) == nil {
			t.Fatal("accepted a one-sided link", pair)
		}
	}
}

func TestOnlyCompleteBaselinesSurviveRestart(t *testing.T) {
	var ticket SprintTicket
	if err := json.Unmarshal([]byte(`{"Baseline":["old"]}`), &ticket); err != nil || ticket.Baseline != nil {
		t.Fatal(err, ticket)
	}
	data, err := json.Marshal(SprintTicket{Baseline: []string{}})
	if err != nil || json.Unmarshal(data, &ticket) != nil || ticket.Baseline == nil {
		t.Fatal("lost known empty baseline", err)
	}
}

func TestIncompleteFeedbackIsUnknown(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	const record = `{"id":"42","updated":"stamp","author":{"accountId":"u"}}`
	for _, page := range []string{
		`{"comments":[]}`,
		`{"total":2,"comments":[` + record + `]}`,
		`{"total":2,"comments":[` + record + `,` + record + `]}`,
		`{"total":1,"comments":[{"id":"42"}]}`,
		`{"total":0,"comments":[]}`,
	} {
		script := "#!/bin/sh\necho '" + `{"key":"EX-1","fields":{"status":{"name":"In Testing"},"issuelinks":[],"comment":` + page + "}}'"
		if err := os.WriteFile(filepath.Join(dir, "acli"), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		tk := SprintTicket{Key: "EX-1", Status: "In Testing"}
		if err := tk.detail(context.Background(), false, false, viewer{}); err != nil || (tk.Feedback != nil) != (page == `{"total":0,"comments":[]}`) {
			t.Fatal(page, tk, err)
		}
	}
}
