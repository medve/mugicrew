package main

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/stats"
)

// Filter graph outcomes by close time and operational counters by event time.
// Status describes the checkpoint now.
type checkpointMetrics struct {
	stats.Row
	stats.EffortFailures
	Status         string      `json:"status"`
	FirstReview    string      `json:"first_review"`
	Reviews        int         `json:"reviews"`
	Returns        int         `json:"review_returns"`
	ApprovalRework int         `json:"approval_rework"`
	Retries        int         `json:"scheduled_retries"`
	ReportedChecks int         `json:"reported_checks"`
	FailedTests    int         `json:"failed_queue_runs"`
	Profiles       []stats.Row `json:"profiles"`
}
type checkpointSummary struct {
	RetainedFrom time.Time           `json:"retained_from"`
	Through      time.Time           `json:"through"`
	Skipped      int                 `json:"skipped_lines"`
	Rows         []checkpointMetrics `json:"rows"`
}

func checkpointReport(beads []bd.Bead, events []eventlog.Event, since time.Time, skipped int) checkpointSummary {
	report := checkpointSummary{Skipped: skipped, Rows: []checkpointMetrics{}}
	cp := map[string]*checkpointMetrics{}
	for _, b := range beads {
		if b.Kind == contract.KindCheckpoint {
			cp[b.ID] = &checkpointMetrics{Status: b.Status, FirstReview: "unknown"}
		}
	}
	owner := map[string]string{}
	for id := range cp {
		owner[id] = id
	}
	// Sort by creation rather than close time. Re-review may finish after a rebase.
	sort.SliceStable(beads, func(i, j int) bool { return beads[i].Created.Before(beads[j].Created) })
	for _, b := range beads {
		row := cp[b.Parent]
		if row == nil {
			continue
		}
		owner[b.ID] = b.Parent
		if b.Status != "closed" || b.Closed.Before(since) {
			continue
		}
		if b.Kind == contract.KindApproval && strings.HasPrefix(b.CloseReason, "rework:") {
			row.ApprovalRework++
		}
		if b.Kind != contract.KindReview {
			continue
		}
		outcome, _, _ := strings.Cut(b.CloseReason, ":")
		switch outcome {
		case "clean":
		case "critiqued", "pivoted", "held":
			row.Returns++
		default:
			continue
		}
		if row.Reviews == 0 {
			row.FirstReview = outcome
		}
		row.Reviews++
	}
	byID := map[string][]eventlog.Event{}
	reportable := map[string]bool{}
	for id, row := range cp {
		if row.Reviews+row.ApprovalRework > 0 {
			reportable[id] = true
		}
	}
	for _, ev := range events {
		if report.RetainedFrom.IsZero() || ev.Time.Before(report.RetainedFrom) {
			report.RetainedFrom = ev.Time
		}
		if ev.Time.After(report.Through) {
			report.Through = ev.Time
		}
		if ev.Time.Before(since) {
			continue
		}
		id := owner[ev.Bead]
		row := cp[id]
		if row == nil {
			continue
		}
		switch ev.Msg {
		case "effort.retry_scheduled":
			row.Retries++
		case "verification.completed":
			row.ReportedChecks += reportedChecks(ev)
		case "test_queue.completed":
			if n, ok := ev.Raw["exit"].(json.Number); ok {
				if code, err := n.Int64(); err == nil && code != 0 {
					row.FailedTests++
				}
			}
		case "effort.failed", "session.ended", "session.failed", "hitl.exited", "hitl.failed", "hitl.continued":
		case "effort.started", "session.started":
			byID[id] = append(byID[id], ev)
			continue
		default:
			continue
		}
		reportable[id] = true
		byID[id] = append(byID[id], ev)
	}
	for id := range reportable {
		row := cp[id]
		evs := byID[id]
		row.Row, row.Profiles = stats.Sum(evs, stats.Filter{By: "profile"})
		row.EffortFailures = stats.FailedEffortStats(evs)
		row.Key = id
		report.Rows = append(report.Rows, *row)
	}
	slices.SortFunc(report.Rows, func(a, b checkpointMetrics) int { return strings.Compare(a.Key, b.Key) })
	return report
}

func reportedChecks(e eventlog.Event) int {
	n, _ := e.Raw["checks"].(json.Number)
	count, _ := n.Int64()
	return int(count)
}
