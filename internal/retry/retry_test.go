package retry

import (
	"testing"
	"time"
)

func TestBackoffNearSchedule(t *testing.T) {
	for i, base := range []time.Duration{200 * time.Millisecond, 500 * time.Millisecond} {
		for range 50 {
			if d := backoff(i); d < base/2 || d >= base*3/2 {
				t.Errorf("backoff(%d)=%v outside ±50%% of %v", i, d, base)
			}
		}
	}
}
