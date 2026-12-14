package dispatch

import (
	"errors"
	"log/slog"
	"os"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/codex"
	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/session"
	"jayulabs.org/mugicrew/testqueue"
)

type verificationContext struct {
	contract.Ctx
	queue testqueue.Queue
}

// WithTestQueue enables yielding only when the native loop can service it.
func WithTestQueue(ctx contract.Ctx, common string) contract.Ctx {
	return verificationContext{ctx, testqueue.AtCommon(common)}
}

func verificationInput(b bd.Bead, q testqueue.Queue) (in intent, wt string, teardown func(), err error) {
	in.TestEnabled = q.Dir != ""
	if !in.TestEnabled {
		// Run-now must respect a checkout retained by the loop for a test.
		common, _ := git.CommonDirOf(".")
		q = testqueue.AtCommon(common)
	}
	e, err := q.Latest(b.ID)
	if err != nil || e.ID == "" {
		return in, "", nil, err
	}
	if e.Status != testqueue.Done {
		in.Test = &e.Request
		return in, "", nil, nil
	}
	wt, teardown, err = session.ResumeVerificationTree(b, e.Root)
	if err != nil {
		return in, wt, teardown, err
	}
	in.TestReceipt = &contract.LocalTestReceipt{
		ID: e.ID, Head: e.Head, Argv: e.Argv, Attempt: e.Attempt,
		Exit: e.Result.Exit, Log: e.Result.Log, Error: e.Result.Error,
	}
	return in, wt, teardown, nil
}

func verificationRuntime(h contract.Harness) string {
	if runtime, ok := h.(contract.LocalVerificationRuntime); ok {
		return runtime.VerificationRuntime()
	}
	return ""
}

func (h sessionHarness) VerificationRuntime() string {
	return verificationRuntime(h.Harness)
}

func handOverVerification(path string, b bd.Bead, test contract.LocalTest, runtime string) error {
	wt, err := os.Getwd()
	if err != nil {
		return err
	}
	dir, err := session.VerificationRepo(b, wt, test.Head)
	if err != nil {
		return err
	}
	r := testqueue.Request{Owner: b.ID, Head: test.Head, Root: wt, Dir: dir, Argv: test.Argv, Attempt: test.Attempt, Runtime: runtime}
	return writeIntent(path, intent{Test: &r})
}

func submitVerification(b bd.Bead, wt string, q testqueue.Queue, r testqueue.Request) error {
	if q.Dir == "" {
		return errors.New("this dispatch has no local test queue")
	}
	if r.Owner != b.ID || r.Root != wt || r.Runtime == "" {
		return errors.New("test request does not own this effort checkout")
	}
	dir, err := session.VerificationRepo(b, wt, r.Head)
	if err != nil {
		return err
	}
	if dir != r.Dir {
		return errors.New("test request names a different repository")
	}
	if rejected := testqueue.ToolPreflight(r, codex.VerifyVerificationRuntime); rejected.Cause != "" {
		_, err := q.SubmitRejected(r, rejected)
		return err
	}
	id, err := q.Submit(r)
	if err != nil {
		return err
	}
	slog.Info("test_queue.queued", append(eventlog.BeadAttrs(b), "request", id, "head", r.Head)...)
	return nil
}
