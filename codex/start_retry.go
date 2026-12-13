package codex

import (
	"errors"
	"os"
	"syscall"
	"time"

	"jayulabs.org/mugicrew/internal/retry"
)

var waitBeforeStartRetry = time.Sleep

// RetryStart repeats only a fork/exec refusal that proves the Codex executable
// never ran. A provider exit, including an interactive account/read timeout,
// carries no equivalent proof and must retain its existing failure handling.
func RetryStart(once, beforeRetry func() error) error {
	if beforeRetry == nil {
		return once()
	}
	return retry.Do(once, func(err error) bool {
		var pathErr *os.PathError
		return errors.As(err, &pathErr) && pathErr.Op == "fork/exec" &&
			(errors.Is(pathErr.Err, syscall.EAGAIN) || errors.Is(pathErr.Err, syscall.ETXTBSY))
	}, waitBeforeStartRetry, beforeRetry)
}
