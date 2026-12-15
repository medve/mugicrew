package stats

import (
	"testing"
	"time"

	"jayulabs.org/mugicrew/eventlog"
)

func TestFailedEffortStats(t *testing.T) {
	at := time.Now()
	events := []eventlog.Event{
		endEv(at, "effort.started", "build", "", `"effort":"a"`),
		endEv(at, "session.started", "build", "", `"effort":"a"`),
		endEv(at, "session.ended", "build", "", `"effort":"a","cost_usd":1.5`),
		endEv(at, "session.started", "build", "", `"effort":"a"`),
		endEv(at, "session.failed", "build", "", `"effort":"a","cost_usd":0.25`),
		endEv(at, "effort.failed", "build", "", `"effort":"a"`),
		endEv(at, "session.ended", "build", "", `"effort":"a","cost_usd":4`),  // after the failure
		endEv(at, "session.ended", "review", "", `"effort":"a","cost_usd":8`), // same ID on another bead
		endEv(at, "session.failed", "build", "", `"effort":"b","cost_usd":2`), // no retained effort failure
		endEv(at, "effort.limited", "build", "", `"effort":"b"`),
		endEv(at, "effort.started", "build", "", `"effort":"c"`),
		endEv(at, "effort.failed", "build", "", `"effort":"c"`), // failed before launching a session
	}
	want := EffortFailures{FailedEfforts: 2, FailedEffortSessions: 2, FailedEffortCostUSD: 1.75}
	if got := FailedEffortStats(events); got != want {
		t.Errorf("FailedEffortStats = %+v, want %+v", got, want)
	}
	if total, _ := Sum(events, Filter{}); total.Failed != 2 || total.CostUSD != 15.75 {
		t.Errorf("session totals = %+v, want two CLI failures and $15.75", total)
	}
}

func TestFailedEffortStatsIncompleteHistory(t *testing.T) {
	at := time.Now()
	events := []eventlog.Event{
		endEv(at, "session.ended", "build", "", `"effort":"a","cost_usd":1`), // rotated start
		endEv(at, "effort.failed", "build", "", `"effort":"a"`),
		endEv(at, "effort.started", "build", "", `"effort":"b"`),
		endEv(at, "session.started", "build", "", `"effort":"b"`), // no terminal session event
		endEv(at, "effort.failed", "build", "", `"effort":"b"`),
		endEv(at, "effort.started", "build", "", `"effort":"c"`),
		endEv(at, "session.started", "build", "", `"effort":"c"`),
		endEv(at, "session.failed", "build", "", `"effort":"c"`), // no price
		endEv(at, "effort.failed", "build", "", `"effort":"c"`),
		endEv(at, "effort.started", "build", "", `"effort":"d"`),
		endEv(at, "session.started", "build", "", `"effort":"d"`),
		endEv(at, "session.ended", "build", "", `"effort":"d","cost_usd":0.25,"cost_unpriced":true`),
		endEv(at, "effort.failed", "build", "", `"effort":"d"`),
		endEv(at, "effort.failed", "build", "", ""), // effort identity unavailable
	}
	want := EffortFailures{FailedEfforts: 5, FailedEffortSessions: 3, FailedEffortCostUSD: 1.25, FailedEffortsIncompleteCost: 5}
	if got := FailedEffortStats(events); got != want {
		t.Errorf("FailedEffortStats = %+v, want %+v", got, want)
	}
}
