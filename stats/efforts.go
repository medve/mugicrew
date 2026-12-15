package stats

import (
	"encoding/json"

	"jayulabs.org/mugicrew/eventlog"
)

// EffortFailures reports dispatch failures and the recorded session cost within
// those efforts. A failed effort can include successful harness sessions.
type EffortFailures struct {
	FailedEfforts               int     `json:"failed_efforts"`
	FailedEffortSessions        int     `json:"failed_effort_sessions"`
	FailedEffortCostUSD         float64 `json:"failed_effort_cost_usd"`
	FailedEffortsIncompleteCost int     `json:"failed_efforts_incomplete_cost"`
}

// FailedEffortStats joins retained events by bead and effort ID, in append
// order. Its cost is the known portion of the matched sessions' reported USD.
// Missing effort starts, session ends or prices leave the effort's cost partial.
func FailedEffortStats(events []eventlog.Event) (totals EffortFailures) {
	type trace struct {
		end               int
		started, unpriced bool
		starts, ends      int
	}
	failed := map[[2]string]*trace{}
	keyOf := func(e eventlog.Event) [2]string {
		id, _ := e.Raw["effort"].(string)
		return [2]string{e.Bead, id}
	}
	for i, e := range events {
		if e.Msg != "effort.failed" {
			continue
		}
		totals.FailedEfforts++
		key := keyOf(e)
		if key[0] == "" || key[1] == "" || failed[key] != nil {
			totals.FailedEffortsIncompleteCost++
			continue
		}
		failed[key] = &trace{end: i}
	}
	if len(failed) == 0 {
		return totals
	}
	for i, e := range events {
		attempt := failed[keyOf(e)]
		if attempt == nil || i >= attempt.end {
			continue
		}
		switch e.Msg {
		case "effort.started":
			attempt.started = true
		case "session.started":
			attempt.starts++
		case "session.ended", "session.failed":
			attempt.ends++
			totals.FailedEffortSessions++
			n, _ := e.Raw["cost_usd"].(json.Number)
			usd, err := n.Float64()
			if err == nil {
				totals.FailedEffortCostUSD += usd
			}
			attempt.unpriced = attempt.unpriced || err != nil || e.Raw["cost_unpriced"] == true
		}
	}
	for _, attempt := range failed {
		if !attempt.started || attempt.starts != attempt.ends || attempt.unpriced {
			totals.FailedEffortsIncompleteCost++
		}
	}
	return totals
}
