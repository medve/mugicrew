package contract

import (
	"crypto/sha256"
	"fmt"
	"strings"
)

// ServiceProgress records ordered exits for diagnosis. Only the enclosing
// command can attest an unfiltered gate.
type ServiceProgress struct {
	Completed []string `json:"completed"`
	Remaining []string `json:"remaining"`
}
type CheckReceipt struct {
	Completed   []string // Verified Project test IDs on this revision.
	Remaining   []string // Strictly narrower, directly selectable helper argv.
	Services    *ServiceProgress
	ID          string
	Attempt     int
	NeedsChange bool // A changed test also passed on the comparison base.
	Passed      bool
	Alternate   bool     // Mapped work finished. Separate evidence remains mandatory.
	Unmapped    []string // Require separate evidence for each unmatched source file.
}

// A reason is attached to a specific previous receipt, never to the stage.
func RetryExplained(id, detail string) bool {
	ref, reason, ok := strings.Cut(detail, ":")
	return ok && len(ref) >= 8 && strings.HasPrefix(id, ref) && len(strings.Fields(reason)) >= 3 && len(detail) <= 512
}

func CommandKey(argv []string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(argv, "\x00"))))
}

// LocalTest is a worker's request to run verification on its committed effort.
type LocalTest struct {
	Report       string // Pending worker evidence, never proof of a passing suite.
	Continuation string // Recomputed from the reviewed plan, checkout and command order.
	RetryReason  string
	Head         string
	Argv         []string
	Attempt      int
}

// LocalTestYield ends a model turn without completing or failing its stage.
type LocalTestYield struct{ LocalTest }

func (*LocalTestYield) Error() string { return "waiting for local verification" }

type LocalTestReceipt struct {
	Report        string
	Continuation  string
	Results       map[string]CheckReceipt
	CorpusDB      bool // Successful native unfiltered gate on this effort HEAD.
	Summary       string
	FailedCommand []string
	ID            string
	Head          string
	Argv          []string
	Attempt       int
	Exit          int
	Log           string
	Error         string
}

// LocalVerification is provided by a dispatcher capable of yielding the stage.
type LocalVerification interface {
	VerificationQueue() (enabled bool, receipt *LocalTestReceipt)
}

// LocalTestHistoryEntry is a diagnostic pointer to an earlier queue result.
// It carries no command arguments or runner output.
type LocalTestHistoryEntry struct {
	ID, Owner, Head, Signature, Log string
	Attempt, Exit                   int
}

type LocalVerificationHistory interface {
	VerificationHistory() []LocalTestHistoryEntry
}

// LocalVerificationRuntime is an optional harness capability for an explicitly
// delegated local runtime. A controller must not lift a harness sandbox for a test.
type LocalVerificationRuntime interface {
	VerificationRuntime() string
}
