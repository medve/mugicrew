package dispatch

import (
	"errors"
	"log/slog"
	"os"
	"slices"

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
	entries, err := q.Entries()
	if err != nil {
		return in, "", nil, err
	}
	var e testqueue.Entry
	for _, entry := range slices.Backward(entries) {
		if entry.Owner == b.ID {
			e = entry
			break
		}
	}
	if e.ID != "" && e.Status != testqueue.Done {
		in.Test = &e.Request
		return in, "", nil, nil
	}
	if e.ID != "" {
		wt, teardown, err = session.ResumeVerificationTree(b, e.Root)
		if err != nil {
			return in, wt, teardown, err
		}
	}
	var resumed string
	matches := !session.BuildKind(b.Kind)
	if wt != "" && !matches {
		dir, verifyErr := session.VerificationRepo(b, wt, e.Head)
		matches = verifyErr == nil && dir == e.Dir
	}
	if e.ID != "" && matches {
		resumed = e.ID
		in.TestReceipt = &contract.LocalTestReceipt{
			ID: e.ID, Head: e.Head, Argv: e.Argv, Attempt: e.Attempt,
			Exit: e.Result.Exit, Log: e.Result.Log, Error: e.Result.Error,
		}
		// A later focused check must not erase a gate for the same checkout.
		for _, prior := range slices.Backward(entries) {
			if prior.Owner == e.Owner && prior.Dir == e.Dir && prior.Head == e.Head && prior.Runtime == e.Runtime && slices.Equal(prior.Argv, []string{"make", "test-db"}) {
				_, valid := q.HistoryEntry(prior)
				in.TestReceipt.CorpusDB = valid && prior.Result.Exit == 0 && prior.Result.Error == "" && prior.Result.CorpusDB
				break
			}
		}
		if testqueue.SuiteLabel(e.Argv) == "test-run.sh" {
			in.TestReceipt.Summary = testqueue.HelperSummary(e.Result.Log)
			if e.Result.Exit == 1 {
				in.TestReceipt.FailedCommand = testqueue.FailedFiles(e.Argv, e.Dir, e.Result.Log)
			}
		}
	}
	if session.BuildKind(b.Kind) && len(entries) != 0 {
		in.TestHistory = verificationHistory(b, q, entries, resumed)
	}
	return in, wt, teardown, nil
}

func verificationHistory(b bd.Bead, q testqueue.Queue, entries []testqueue.Entry, resumed string) []contract.LocalTestHistoryEntry {
	var prior, siblings []contract.LocalTestHistoryEntry
	owners := make(map[string]bool)
	if b.Parent != "" && slices.ContainsFunc(entries, func(e testqueue.Entry) bool {
		return e.Owner != b.ID && e.Status == testqueue.Done
	}) {
		children, err := bd.ListChildren(b.Parent)
		if err != nil {
			slog.Debug("test_queue.history_unavailable", "bead", b.ID, "error", err)
		}
		for _, child := range children {
			if child.ID != b.ID && child.Parent == b.Parent && session.BuildKind(child.Kind) && !child.Draft() &&
				(child.Status == "closed" || slices.Contains(b.BlockedBy, child.ID) || slices.Contains(b.DiscoveredFrom, child.ID)) {
				owners[child.ID] = true
			}
		}
	}
	const perGroup = 3
	for _, entry := range slices.Backward(entries) {
		if len(prior) == perGroup && len(siblings) == perGroup {
			break
		}
		if entry.ID == resumed {
			continue
		}
		if entry.Owner == b.ID && len(prior) < perGroup {
			if receipt, ok := q.HistoryEntry(entry); ok {
				prior = append(prior, receipt)
			}
		} else if owners[entry.Owner] && len(siblings) < perGroup {
			if receipt, ok := q.HistoryEntry(entry); ok {
				siblings = append(siblings, receipt)
			}
		}
	}
	return append(prior, siblings...)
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
