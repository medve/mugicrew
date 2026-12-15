package main

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contract"
)

func TestSprintStatsFailedEffortCost(t *testing.T) {
	now := time.Now()
	before := now.Add(-48 * time.Hour)
	stubStatsLog(t,
		endEv(before, "effort.started", "build", "initiative", `"effort":"straddles"`),
		endEv(before, "session.started", "build", "initiative", `"effort":"straddles"`),
		endEv(before, "session.ended", "build", "initiative", `"effort":"straddles","cost_usd":2`),
		endEv(now, "effort.failed", "build", "initiative", `"effort":"straddles"`),
		endEv(now, "effort.started", "build", "initiative", `"effort":"run"`),
		endEv(now, "session.started", "build", "initiative", `"effort":"run"`),
		endEv(now, "session.ended", "build", "initiative", `"effort":"run",`+cost1),
		endEv(now, "effort.failed", "build", "initiative", `"effort":"run"`),
	)
	bdtest.New(t,
		bd.Bead{ID: "initiative", Kind: contract.KindInitiative, ExternalRef: "jira-EX-123"},
		statsKid("build", "initiative"),
	)
	var out bytes.Buffer
	if err := runStats([]string{"--sprint", "--json", "--since", "24h"}, &out); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Rows map[string]sprintMetric `json:"rows"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	row := got.Rows["EX-123"]
	if len(got.Rows) != 1 || row.Sessions != 1 || row.Failed != 0 || row.CostUSD != 1.5 ||
		row.FailedEfforts != 2 || row.FailedEffortSessions != 1 || row.FailedEffortCostUSD != 1.5 || row.FailedEffortsIncompleteCost != 1 {
		t.Fatalf("sprint metrics = %s", out.String())
	}
}
