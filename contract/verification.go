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
	Services  *ServiceProgress
	ID        string
	Attempt   int
	Passed    bool
	Alternate bool     // Every input lacks a mapper. Separate evidence is mandatory.
	Unmapped  []string // Require separate evidence for each unmatched source file.
}

func CommandKey(argv []string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(argv, "\x00"))))
}

// LocalTest is a worker's request to run verification on its committed effort.
type LocalTest struct {
	Head    string
	Argv    []string
	Attempt int
}

// LocalTestYield ends a model turn without completing or failing its stage.
type LocalTestYield struct{ LocalTest }

func (*LocalTestYield) Error() string { return "waiting for local verification" }

type LocalTestReceipt struct {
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
