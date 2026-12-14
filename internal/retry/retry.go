// Package retry applies MugiCrew's bounded backoff to operations whose callers
// can prove are safe to repeat.
package retry

import (
	"errors"
	"math/rand/v2"
	"time"
)

// attempts includes the initial call (ADR 0153).
const attempts = 3

// Do retries a recognized failure after jittered backoff. BeforeRetry may
// veto a repeat if the conditions that made it safe no longer hold.
func Do(once func() error, retryable func(error) bool, wait func(time.Duration), beforeRetry func() error) error {
	for attempt := 0; ; attempt++ {
		err := once()
		if err == nil || attempt+1 == attempts || !retryable(err) {
			return err
		}
		wait(backoff(attempt))
		if beforeRetry != nil {
			if guardErr := beforeRetry(); guardErr != nil {
				return errors.Join(err, guardErr)
			}
		}
	}
}

// Jitter spreads concurrent retriers out of lockstep by ±50%.
func backoff(attempt int) time.Duration {
	base := [...]time.Duration{200 * time.Millisecond, 500 * time.Millisecond}[attempt]
	return base/2 + rand.N(base)
}
