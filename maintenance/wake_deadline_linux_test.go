//go:build linux

package main

import (
	"testing"
	"time"
)

func TestNextDeadlineChoosesEarliestCooldown(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	l := ledger{
		Day: now.Format(time.DateOnly),
		Tried: map[string]time.Time{
			"ordinary":         now.Add(-time.Hour),
			"workload-planner": now.Add(-time.Hour),
		},
	}

	got := nextDeadline(l, now)
	want := now.Add(2 * time.Hour)
	if !got.Equal(want) {
		t.Fatalf("nextDeadline() = %v, want %v", got, want)
	}
}

func TestNextDeadlineUsesBudgetReset(t *testing.T) {
	now := time.Date(2026, 12, 16, 23, 0, 0, 0, time.UTC)
	l := ledger{
		Day:      now.Format(time.DateOnly),
		Requests: allowance - 4,
		Tried:    map[string]time.Time{},
	}

	got := nextDeadline(l, now)
	want := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("nextDeadline() = %v, want %v", got, want)
	}
}

func TestNextDeadlineSuppressesCooldownsWithLowRemainingBudget(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	l := ledger{
		Day:            "2026-12-15",
		Requests:       allowance - 1,
		DesignRequests: designAllowance,
		Tried: map[string]time.Time{
			"ordinary": now,
		},
	}

	if got := nextDeadline(l, now); !got.IsZero() {
		t.Fatalf("nextDeadline() = %v, want zero", got)
	}
}

func TestNextDeadlineIgnoresExpiredCooldownsAndStaleBudgetDay(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	l := ledger{
		Day:      "2026-12-15",
		Requests: allowance,
		Tried: map[string]time.Time{
			"ordinary": now.Add(-24 * time.Hour),
		},
	}

	if got := nextDeadline(l, now); !got.IsZero() {
		t.Fatalf("nextDeadline() = %v, want zero", got)
	}
}
