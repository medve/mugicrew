package contract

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
