package loop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/internal/projecttest"
	"jayulabs.org/mugicrew/testqueue"
)

func TestTestQueueReadsIndependentLimitsOnEachPoll(t *testing.T) {
	root := t.TempDir()
	projecttest.Git(t, root, "init", "-b", "main", "--template=")
	if limits := testLimits(root); limits != (testqueue.Limits{Heavy: 1, Light: 2}) {
		t.Fatalf("default limits = %+v", limits)
	}
	projecttest.WriteFile(t, filepath.Join(root, ".mugicrew", "config.toml"), "[test_queue]\nlight=3\n")
	local := filepath.Join(root, ".git", "mugicrew", "config.toml")
	projecttest.WriteFile(t, local, "[test_queue]\nheavy=0\n")
	if limits := testLimits(root); limits != (testqueue.Limits{Heavy: 0, Light: 3}) {
		t.Fatalf("layered limits = %+v", limits)
	}
	if err := os.WriteFile(local, []byte("[test_queue]\nheavy=2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if limits := testLimits(root); limits != (testqueue.Limits{Heavy: 2, Light: 3}) {
		t.Fatalf("edited limits = %+v", limits)
	}
}

func TestTestQueueDefersManualHoldAndShowsStages(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	common := filepath.Join(root, "common")
	q := testqueue.AtCommon(common)
	bead := bd.Bead{ID: "ws-held", Status: "open", Labels: []string{"paused:manual"}}
	_, err := q.Submit(testqueue.Request{Owner: bead.ID, Head: strings.Repeat("0", 40), Root: root, Dir: root, Argv: []string{"make", "test-api"}, Attempt: 1, Runtime: "fixture-runtime"})
	if err != nil {
		t.Fatal(err)
	}
	l := Loop{CommonDir: common}
	pending, err := l.pollTests([]bd.Bead{bead})
	if err != nil || pending[bead.ID] != testqueue.Queued {
		t.Fatalf("manual hold admitted test: %v, %v", pending, err)
	}
	pending["ws-queued"], pending["ws-running"] = testqueue.Queued, testqueue.Running
	rows := withTestStages([]StageRow{
		{ID: bead.ID, Stage: Stage{Status: StatusManualHold}},
		{ID: "ws-queued"},
		{ID: "ws-running"},
	}, pending)
	if rows[0].Status != StatusManualHold || rows[1].Cause != "local-test-queued" || rows[2].Cause != "local-test-running" {
		t.Fatalf("status rows = %+v", rows)
	}
}
