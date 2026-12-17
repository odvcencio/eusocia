//go:build reeve

package local

import (
	"testing"
	"time"
)

func TestReeveRuntime_backoffDelay(t *testing.T) {
	const limit = 30 * time.Second
	for _, base := range []time.Duration{0, 1, time.Millisecond, 15*time.Second - 1, 15 * time.Second, limit, limit + 1, 1 << 62, 1<<63 - 1} {
		want := base
		for attempt := 1; attempt <= 68; attempt++ {
			if got := backoffDelay(base, attempt); got != want {
				t.Fatalf("reeve: Preserve the initial delay on attempt 1. On later attempts double the delay capped at 30 seconds, saturating before overflow. Keep nonpositive inputs unchanged. base=%d attempt=%d got=%d want=%d", base, attempt, got, want)
			}
			want = 2 * min(want, limit/2)
		}
	}
}
