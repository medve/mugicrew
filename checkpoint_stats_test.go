package main

import (
	"encoding/json"
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog"
)

func TestCheckpointStatsWindow(t *testing.T) {
	now := time.Now()
	beads := []bd.Bead{
		{ID: "cp", Kind: contract.KindCheckpoint, Status: "closed"},
		{ID: "r2", Parent: "cp", Kind: contract.KindReview, Created: now, Closed: now, Status: "closed", CloseReason: "clean: approval"},
		{ID: "r1", Parent: "cp", Kind: contract.KindReview, Created: now.Add(-time.Hour), Closed: now.Add(-time.Minute), Status: "closed", CloseReason: "critiqued: a, b"},
		{ID: "a", Parent: "cp", Kind: contract.KindCritique},
		{ID: "ap", Parent: "cp", Kind: contract.KindApproval, Closed: now, Status: "closed", CloseReason: "rework: b"},
	}
	evs := []eventlog.Event{
		{Time: now.Add(-time.Hour), Bead: "r1", Msg: "session.ended"},
		{Time: now, Bead: "a", Msg: "session.ended", Raw: map[string]any{"profile": "senior", "models": map[string]any{"model": map[string]any{"out": json.Number("10")}}}},
		{Time: now, Bead: "r2", Msg: "session.failed", Raw: map[string]any{"cost_usd": json.Number("1.2")}},
		{Time: now, Bead: "a", Msg: "effort.retry_scheduled"},
		{Time: now, Bead: "a", Msg: "effort.failed"},
		{Time: now, Bead: "a", Msg: "verification.completed", Raw: map[string]any{"checks": json.Number("3")}},
		{Time: now, Bead: "a", Msg: "test_queue.completed", Raw: map[string]any{"exit": json.Number("2")}},
		{Time: now, Bead: "unknown", Msg: "session.ended"},
	}
	report := checkpointReport(beads, evs, now, 2)
	if len(report.Rows) != 1 || report.Skipped != 2 {
		t.Fatal(report)
	}
	if all := checkpointReport(beads, nil, time.Time{}, 0); len(all.Rows) != 1 || all.Rows[0].Returns != 1 || all.Rows[0].Reviews != 2 || all.Rows[0].FirstReview != "critiqued" {
		t.Fatal(all)
	}
	r := report.Rows[0]
	if r.Out != 10 || r.CostUSD != 1.2 || r.CostPartial != 1 || r.Sessions != 2 || len(r.Profiles) != 2 || r.FirstReview != "clean" || r.Reviews != 1 || r.Returns != 0 || r.ApprovalRework != 1 || r.Retries != 1 || r.FailedEfforts != 1 || r.FailedTests != 1 || r.ReportedChecks != 3 {
		t.Fatalf("%+v", r)
	}
}

func TestCheckpointCLI(t *testing.T) {
	now := time.Now()
	stubStatsLog(t,
		endEv(now, "effort.started", "cp.a", "cp", `"effort":"run"`),
		endEv(now, "session.started", "cp.a", "cp", `"effort":"run"`),
		endEv(now, "session.ended", "cp.a", "cp", `"effort":"run",`+cost1),
		endEv(now, "effort.failed", "cp.a", "cp", `"effort":"run"`),
	)
	spineBeads(t, statsKid("cp.a", "cp"))
	got := runStatsJSON(t, "--checkpoints")
	if len(got.Rows) != 1 || got.Rows[0]["key"] != "cp" {
		t.Fatal(got)
	}
	row := got.Rows[0]
	if row["failed"] != 0.0 || row["failed_efforts"] != 1.0 || row["failed_effort_sessions"] != 1.0 ||
		row["failed_effort_cost_usd"] != 1.5 || row["failed_efforts_incomplete_cost"] != 0.0 {
		t.Errorf("checkpoint effort metrics = %v", row)
	}
}
