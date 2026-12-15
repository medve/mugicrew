package loop

import (
	"fmt"
	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/jira"
	"slices"
	"strings"
	"time"
)

// A status history match alone is a hint. Only a newly observed transition
// with new attributed comment metadata may file a verification Signal.
func qaRoute(t jira.SprintTicket, open []bd.Bead) (string, error) {
	var owner string
	for _, b := range open {
		if b.ExternalRef == "jira-"+t.Key && b.Kind == contract.KindInitiative {
			if owner != "" || bd.Paused(b) || b.Status != "open" {
				return "check-owner", nil
			}
			owner = b.ID
		}
	}
	if owner == "" || len(t.BlocksOn) > 0 {
		return "check-owner", nil
	}
	action := "existing-owner"
	err := bd.WithLandLock(func(land bd.Serializer) error {
		ini, err := bd.Show(owner)
		if err != nil {
			return err
		}
		if ini.Status != "open" || bd.Paused(ini) || ini.ExternalRef != "jira-"+t.Key {
			return nil
		}
		if held, err := bd.PausedAncestor(ini, bd.Show); err != nil || held != "" {
			return err
		}
		title := fmt.Sprintf("%s verify QA return %s", t.Key, t.Return)
		kids, err := bd.ListChildren(owner)
		if err != nil {
			return err
		}
		for _, k := range kids {
			if k.Title == title && k.Kind == contract.KindSignal {
				action = "verification-signal"
				return nil
			}
			if k.Unclosed() && !k.Event {
				if bd.Paused(k) {
					return nil
				}
				comments, err := bd.Comments(owner)
				if err != nil {
					return err
				}
				note := title + ". Verify the latest Jira feedback and deployment before a new QA handoff. Require changed evidence and passing reproduction."
				if !slices.ContainsFunc(comments, func(c bd.Comment) bool { return c.Text == note }) {
					if err := bd.AddComment(owner, note); err != nil {
						return err
					}
				}
				action = "pending"
				return nil
			}
		}
		if blocked, err := bd.OpenBlockers(owner); err != nil || len(blocked) > 0 {
			return err
		}
		body := "Read the Jira status history and attributed comments, including edits. Confirm QA authorship, ownership and the failed AC against deployed versions before proposing repairs. Check for existing work. Do not repeat a handoff without changed fix or test evidence and a fresh reproduction. Preserve manual holds. No Jira comments or external messages. Comment references: " + strings.Join(t.Feedback, ", ")
		_, err = bd.SpawnChild(owner, bd.Successor{Kind: contract.KindSignal, Title: title, Description: body, Serializer: land})
		if err == nil {
			action = "verification-signal"
		}
		return err
	})
	return action, err
}

// Status category timestamps can be identical across two visits. Use the
// observed transition time, persisted until the ticket leaves In Progress.
func pendingQA(t *jira.SprintTicket, old jira.SprintTicket, at time.Time) bool {
	// Retain the last complete baseline for this visit even when a later
	// response is truncated. A partial page is never a feedback change.
	if t.Status == "In Testing" {
		t.Baseline = t.Feedback
		if t.Baseline == nil && old.Key == t.Key && old.Status == t.Status {
			t.Baseline = old.Baseline
		}
		return false
	}
	if t.Status != "In Progress" || old.Key != t.Key || t.Return == "" {
		return false
	}
	switch old.Status {
	case "In Testing":
		t.Return = at.UTC().Format(time.RFC3339Nano)
		t.Baseline = old.Baseline
		t.QAAction = "pending"
		return true
	case "In Progress":
		if old.Return != "" {
			t.Return, t.Baseline, t.QAAction = old.Return, old.Baseline, old.QAAction
		}
	}
	return false
}
func newFeedback(t jira.SprintTicket) bool {
	if t.Baseline == nil || t.Feedback == nil {
		return false
	}
	for _, f := range t.Feedback {
		if !slices.Contains(t.Baseline, f) {
			return true
		}
	}
	return false
}
