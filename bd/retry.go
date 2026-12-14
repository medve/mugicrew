package bd

import (
	"errors"
	"os/exec"
	"strings"
	"time"
)

// sleep is a var so a test skips the real backoff.
var sleep = time.Sleep

var (
	// neverRetry names a failure whose write may have landed; checked first, so
	// an indeterminate error that also names 1213 is attempted once.
	neverRetry = []string{"indeterminate", "stage and commit after regular SQL commit"}
	// retryOn names a clean, replay-safe conflict or a transient server outage.
	retryOn = []string{"1213 (40001)", "already exists", "connection refused", "circuit breaker is open"}
)

// retryable preserves ADR 0153 and recognizes the observed Dolt read timeout
// for the graph-identity SELECT only. A lost connection after a write may hide
// a committed update.
func retryable(err error, rootRead bool) bool {
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return false
	}
	msg := err.Error()
	for _, s := range neverRetry {
		if strings.Contains(msg, s) {
			return false
		}
	}
	for _, s := range retryOn {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return rootRead && strings.Contains(msg, "[mysql] ") && strings.Contains(msg, "read tcp ") &&
		strings.Contains(msg, ": i/o timeout") && strings.Contains(msg, "Error: query error: invalid connection")
}
