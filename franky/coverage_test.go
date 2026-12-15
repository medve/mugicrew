package franky

import (
	"jayulabs.org/mugicrew/contract"
	"testing"
)

func TestDeferredAppliesOnlyToSuite(t *testing.T) {
	if checkProblem("full_suite", &buildCheck{Status: "deferred", Evidence: "run all on b"}, false) != "" || checkProblem("build_check", &buildCheck{Status: "deferred", Evidence: "later"}, false) == "" {
		t.Fatal("defer contract")
	}
}

func TestNoRepeatOfUnchangedFailedPlan(t *testing.T) {
	if _, err := focusedRetry("job", "same", &contract.LocalTestReceipt{Head: "same"}); err == nil {
		t.Fatal("offered stale failing receipt")
	}
}
