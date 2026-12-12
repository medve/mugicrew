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
	ID      string
	Head    string
	Argv    []string
	Attempt int
	Exit    int
	Log     string
	Error   string
}

// LocalVerification is provided by a dispatcher capable of yielding the stage.
type LocalVerification interface {
	VerificationQueue() (enabled bool, receipt *LocalTestReceipt)
}

// LocalVerificationRuntime is an optional harness capability for an explicitly
// delegated local runtime. A controller must not lift a harness sandbox for a test.
type LocalVerificationRuntime interface {
	VerificationRuntime() string
}
