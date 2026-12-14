package loop

import (
	"fmt"
	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/jira"
	"slices"
	"strings"
)

// A status history match alone is a hint. Only a newly observed transition
// with new attributed comment metadata may file a verification Signal.
func qaChanged(old, t jira.SprintTicket) bool {
	return old.Key == t.Key && old.Status == "In Testing" && t.Status == "In Progress" && t.Return != "" && len(t.Feedback) > 0 && !slices.Equal(t.Feedback, old.Feedback)
}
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
		title := fmt.Sprintf("%s verify QA return %s", t.Key, t.Return)
		kids, err := bd.ListChildren(owner)
		if err != nil {
			return err
		}
		for _, k := range kids {
			if k.Title == title {
				return nil
			}
			if k.Unclosed() && !k.Event {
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
