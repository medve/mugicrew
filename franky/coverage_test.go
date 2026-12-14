package franky

import (
	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/contract"
	"testing"
)

func TestOnlyOrderedBuildCanDefer(t *testing.T) {
	b := bd.Bead{ID: "a", Parent: "p", Kind: contract.KindBuild}
	next := bd.Bead{ID: "b", Parent: "p", Kind: contract.KindBuild, Status: "open", BlockedBy: []string{"a"}}
	if downstream(b, []bd.Bead{next}) != "b" {
		t.Fatal("lost successor")
	}
	next.CondBlockedBy = []string{"a"}
	if downstream(b, []bd.Bead{next}) != "" {
		t.Fatal("conditional successor")
	}
	next.BlockedBy = nil
	if downstream(b, []bd.Bead{next}) != "" {
		t.Fatal("parallel sibling")
	}
	if checkProblem("full_suite", &buildCheck{Status: "deferred", Evidence: "run all on b"}, false) != "" || checkProblem("build_check", &buildCheck{Status: "deferred", Evidence: "later"}, false) == "" {
		t.Fatal("defer contract")
	}
}

func TestNoRepeatOfUnchangedFailedPlan(t *testing.T) {
	if _, err := focusedRetry("job", "same", &contract.LocalTestReceipt{Head: "same"}); err == nil {
		t.Fatal("offered stale failing receipt")
	}
}
