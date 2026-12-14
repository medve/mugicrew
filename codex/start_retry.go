package codex

import (
	"errors"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"syscall"
	"time"

	"jayulabs.org/mugicrew/internal/retry"
)

var waitBeforeStartRetry = time.Sleep

// RetryStart repeats only a fork/exec refusal that proves the Codex executable
// never ran.
func RetryStart(once, beforeRetry func() error) error {
	if beforeRetry == nil {
		return once()
	}
	return retry.Do(once, launchRefused, waitBeforeStartRetry, beforeRetry)
}

func launchRefused(err error) bool {
	var pathErr *os.PathError
	return errors.As(err, &pathErr) && pathErr.Op == "fork/exec" &&
		(errors.Is(pathErr.Err, syscall.EAGAIN) || errors.Is(pathErr.Err, syscall.ETXTBSY))
}

var routingTimeoutLine = regexp.MustCompile(`^Error: account/read failed(?: during TUI bootstrap)?: (?:account/read failed: )?workspace routing discovery timed out \(code -32603\)$`)

// RetryInteractiveStart also recognizes the native account/read bootstrap
// abort before the TUI can start a thread or submit its initial prompt. Require
// a newly printed diagnostic and an unchanged detached pane at retry time.
func RetryInteractiveStart(once, beforeRetry func() error, readPane func() (string, bool)) error {
	var failedPane string
	return retry.Do(func() error {
		before, ok := readPane()
		if failedPane != "" && (!ok || before != failedPane) {
			failedPane = ""
			return errors.New("startup retry refused: Codex pane changed during claim check")
		}
		failedPane = ""
		err := once()
		var status *exec.ExitError
		if ok && errors.As(err, &status) && status.ExitCode() == 1 {
			if after, ok := readPane(); ok && newRoutingTimeout(before, after) {
				failedPane = after
			}
		}
		return err
	}, func(err error) bool {
		return launchRefused(err) || failedPane != ""
	}, waitBeforeStartRetry, func() error {
		if failedPane != "" {
			if current, ok := readPane(); !ok || current != failedPane {
				return errors.New("startup retry refused: Codex pane changed")
			}
		}
		return beforeRetry()
	})
}

func newRoutingTimeout(before, after string) bool {
	prior, current := visibleRows(before), visibleRows(after)
	return len(current) == len(prior)+1 && slices.Equal(current[:len(prior)], prior) && routingTimeoutLine.MatchString(current[len(prior)].plain)
}
