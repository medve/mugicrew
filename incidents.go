package main

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"jayulabs.org/mugicrew/eventlog"
)

// Emit only fixed codes. A generic child exit often has a more informative
// reconcile failure in the same effort.
func failureCause(e eventlog.Event) string {
	errText, _ := e.Raw["err"].(string)
	errText = strings.ToLower(errText)
	switch {
	case e.Msg == "progression.awaiting_decision":
		return "waiting_for_decision"
	case e.Msg == "land.pipeline_failed":
		return "pipeline_failed"
	case e.Msg == "land.foreign_commits":
		return "foreign_commits"
	case strings.Contains(errText, "workspace routing discovery timed out"):
		return "provider_timeout"
	case strings.Contains(errText, "checkpoint needs a mainline rebase"):
		return "stale_base"
	case strings.Contains(errText, "verification needs a native retry"):
		return "verification_retry"
	case strings.Contains(errText, "no module named"), strings.Contains(errText, "executable file not found"):
		return "missing_dependency"
	case strings.Contains(errText, "timed out"), strings.Contains(errText, "deadline exceeded"):
		return "timeout"
	case strings.HasPrefix(errText, "exit status "):
		return "child_exit"
	}
	return ""
}

type incident struct {
	Bead        string   `json:"bead"`
	Effort      string   `json:"effort,omitempty"`
	At          string   `json:"at"`
	Cause       string   `json:"cause,omitempty"`
	Events      []string `json:"events"`
	NextSuccess string   `json:"next_effort_ended_at,omitempty"`
	Delay       int64    `json:"until_next_effort_end_ms,omitempty"`
}

// Rows are newest first. An ordinary effort end proves that the stage ran
// again without a dispatch error. It does not prove QA or ticket completion.
func writeIncidents(w io.Writer, rows [][]string) error {
	ends := map[string]string{}
	groups := map[[2]string]*incident{}
	var ordered []*incident
	for _, r := range rows {
		if len(r) != 5 {
			return errors.New("invalid incident row")
		}
		at, bead := r[0], r[1]
		if r[2] == "outcome" {
			ends[bead] = at
			continue
		}
		var d struct{ Effort, Cause string }
		if err := json.Unmarshal([]byte(r[4]), &d); err != nil {
			return err
		}
		key := [2]string{bead, d.Effort}
		item := groups[key]
		if item == nil || d.Effort == "" {
			item = &incident{Bead: bead, Effort: d.Effort, NextSuccess: ends[bead]}
			ordered = append(ordered, item)
			groups[key] = item
		}
		item.At = at
		item.Events = append(item.Events, r[3])
		if item.Cause == "" || item.Cause == "child_exit" && d.Cause != "" {
			item.Cause = d.Cause
		}
		if item.NextSuccess != "" {
			start, e1 := time.Parse(time.RFC3339Nano, at)
			end, e2 := time.Parse(time.RFC3339Nano, item.NextSuccess)
			if e1 == nil && e2 == nil && end.After(start) {
				item.Delay = end.Sub(start).Milliseconds()
			}
		}
	}
	enc := json.NewEncoder(w)
	for _, item := range ordered {
		if err := enc.Encode(item); err != nil {
			return err
		}
	}
	return nil
}

// Yielding to the queue is not evidence that a failed verification recovered.
func recordsOutcome(e eventlog.Event) bool {
	return e.Msg == "effort.ended" && e.Raw["test_wait"] != true && stallCode.MatchString(e.Bead) && !e.Time.IsZero()
}
