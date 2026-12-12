package bd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHandoffPublicationGapAndRecovery(t *testing.T) {
	// A verified internal commit alone does not assign MR and image publication.
	next := Handoff{Head: "757ca7f1", Next: "Publish MR and verify signed digest", Decisions: "Q32, see ticket", Research: "docs/research/filing.md"}
	rows := [][]string{
		{"ws-build", "closed", "built", HandoffLine(next)},
		{"ws-build", "closed", "built", HandoffLine(Handoff{Checkout: "old interrupted tree"})},
		{"ws-answer", "closed", "answered: retain page order", ""},
		{"ws-study", "closed", "Wrote docs/research/look.md: verify ordering", ""},
		{"ws-old", "closed", "withdrawn: superseded", HandoffLine(Handoff{Checkout: "withdrawn"})},
		{"ws-future", "open", "answered: not settled", ""},
	}
	var out bytes.Buffer
	if err := writeHandoffs(&out, rows, false, nil); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"757ca7f1", "missing-owner", "Q32", "docs/research/filing.md", "retain page order", "docs/research/look.md"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("missing %s: %s", s, out.String())
		}
	}
	for _, s := range []string{"old interrupted", "withdrawn", "not settled"} {
		if strings.Contains(out.String(), s) {
			t.Error(out.String())
		}
	}
	next.Owner = "ws-publish"
	rows[0][3] = HandoffLine(next)
	for _, tc := range []struct{ status, reason, gap string }{
		{"", "", "unknown-owner"}, {"deferred", "", "inactive-owner"}, {"closed", WithdrawnReason, "inactive-owner"}, {"closed", "cancelled: old", "inactive-owner"}, {"closed", "withdrawn: old", "inactive-owner"}, {"open", "", ""}, {"closed", "landed: sha", ""},
	} {
		out.Reset()
		err := writeHandoffs(&out, rows, true, func(ids []string) ([]Bead, error) {
			if len(ids) != 1 || ids[0] != next.Owner {
				t.Fatalf("owner lookup: %v", ids)
			}
			if tc.status == "" {
				return nil, nil
			}
			return []Bead{{ID: next.Owner, Status: tc.status, CloseReason: tc.reason}}, nil
		})
		if err != nil || !strings.Contains(out.String(), tc.gap) || (tc.gap == "") != (out.Len() == 0) {
			t.Errorf("%+v: %v %s", tc, err, out.String())
		}
	}
}

func TestHandoffBounded(t *testing.T) {
	var rows [][]string
	for i := 0; i < 30; i++ {
		rows = append(rows, []string{string(rune('A' + i)), "open", "", "retained checkout\n" + HandoffLine(Handoff{Verification: strings.Repeat("é", 600), Checkout: "/tmp/retained"})})
	}
	var out bytes.Buffer
	if err := writeHandoffs(&out, rows, false, nil); err != nil || out.Len() > 8220 || !strings.Contains(out.String(), "truncated") || !strings.Contains(out.String(), "/tmp/retained") {
		t.Fatalf("bounded report: %v %d", err, out.Len())
	}
}

func TestHandoffRefusesGraphDrift(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "called")
	if err := os.WriteFile(filepath.Join(dir, "bd"), []byte("#!/bin/sh\n: > "+marker+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	restore := Use(nil)
	_, err := handoffRows("ws-b", false)
	restore()
	if err == nil {
		t.Fatal("read sealed CLI")
	}
	defer PinGraph(filepath.Join(dir, ".beads"))()
	t.Setenv("BEADS_DIR", dir)
	if _, err := handoffRows("ws-b", false); err == nil {
		t.Fatal("read unpinned graph")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("unexpected bd exec")
	}
}

func TestDrainedInitiativeIsAGoalCheck(t *testing.T) {
	var out bytes.Buffer
	if err := writeHandoffs(&out, [][]string{{"ws-i", "open", "", HandoffLine(Handoff{Next: "Publish", Owner: "ws-p"})}, {"ws-i", "open", "goal-review", ""}}, true, nil); err != nil || !strings.Contains(out.String(), "check-goal-no-open-child") {
		t.Fatal(err, out.String())
	}
}
