package main

import (
	"encoding/json"
	"io"
	"strings"
	"time"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/loop"
	"jayulabs.org/mugicrew/stats"
)

type sprintMetric struct {
	stats.Row
	stats.EffortFailures
	ReportedChecks, Grilling, NeedsDecision, ResumeAttempts, ResumedClosed, QAReturns, TestingEntries int
	StopsMS                                                                                           map[string]int64
	FirstStageToTestingMS                                                                             []int64
}

func sprintMetrics(w io.Writer, events []eventlog.Event, since time.Time, skipped int) error {
	bs, err := bd.ListAll()
	if err != nil {
		return err
	}
	byID := map[string]bd.Bead{}
	for _, b := range bs {
		byID[b.ID] = b
	}
	group := map[string][]eventlog.Event{}
	for _, e := range events {
		if e.Time.Before(since) || strings.HasPrefix(e.Msg, "test_queue.") {
			continue
		}
		ticket := loop.TicketOf(byID[e.Bead], byID)
		if e.Msg == "sprint.qa_return" || e.Msg == "sprint.testing" {
			ticket = e.Bead
		}
		if ticket != "" {
			group[ticket] = append(group[ticket], e)
		}
	}
	rows := map[string]*sprintMetric{}
	for key, evs := range group {
		m := &sprintMetric{StopsMS: map[string]int64{}}
		m.Row, _ = stats.Sum(evs, stats.Filter{})
		m.EffortFailures = stats.FailedEffortStats(evs)
		m.Key = key
		for _, e := range evs {
			cause, _ := e.Raw["cause"].(string)
			switch e.Msg {
			case "sprint.testing":
				m.TestingEntries++
				if n, ok := e.Raw["dur_ms"].(json.Number); ok {
					v, _ := n.Int64()
					m.FirstStageToTestingMS = append(m.FirstStageToTestingMS, v)
				}
			case "sprint.wait_ended":
				if n, ok := e.Raw["dur_ms"].(json.Number); ok {
					v, _ := n.Int64()
					m.StopsMS[cause] += v
				}
			case "sprint.qa_return":
				m.QAReturns++
			case "sprint.stage":
				if e.Raw["status"] == string(loop.StatusAwaitingHumanDecision) && !strings.HasPrefix(cause, "blocked-by-") {
					m.NeedsDecision++
					if e.Raw["kind"] == "grilling" {
						m.Grilling++
					}
				}
			case "sprint.assessed":
				if cause == "decision-record-open" {
					m.Grilling++
					if e.Raw["status"] == "decision-needed" {
						m.NeedsDecision++
					}
				}
			case "effort.resumed":
				m.ResumeAttempts++
				if b := byID[e.Bead]; b.Status == "closed" && b.Closed.After(e.Time) {
					m.ResumedClosed++
				}
			case "verification.completed":
				m.ReportedChecks += reportedChecks(e)
			}
		}
		rows[key] = m
	}
	return json.NewEncoder(w).Encode(map[string]any{"rows": rows, "skipped_lines": skipped, "since": since})
}
