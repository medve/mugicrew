package codex

import (
	"errors"
	"os"
	"os/exec"
	"regexp"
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
		failedPane = ""
		before, ok := readPane()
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
	current := visibleRows(after)
	if len(current) == 0 || !routingTimeoutLine.MatchString(current[len(current)-1].plain) {
		return false
	}
	count := func(rows []terminalRow) int {
		n := 0
		for _, row := range rows {
			if routingTimeoutLine.MatchString(row.plain) {
				n++
			}
		}
		return n
	}
	return count(current) > count(visibleRows(before))
}
