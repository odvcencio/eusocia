//go:build linux

package main

import (
	"strings"
	"time"
)

func nextDeadline(l ledger, now time.Time) time.Time {
	var next time.Time
	consider := func(deadline time.Time) {
		if deadline.After(now) && (next.IsZero() || deadline.Before(next)) {
			next = deadline
		}
	}

	if allowance-l.Requests >= 2 {
		for key, tried := range l.Tried {
			if strings.HasPrefix(key, "hook-") {
				continue
			}
			cooldown := 24 * time.Hour
			if key == "workload-planner" {
				cooldown = 3 * time.Hour
			}
			consider(tried.Add(cooldown))
		}
	}

	if l.Day == now.UTC().Format(time.DateOnly) &&
		(l.Requests > allowance-5 || l.DesignRequests > designAllowance-5) {
		utc := now.UTC()
		consider(time.Date(utc.Year(), utc.Month(), utc.Day()+1, 0, 0, 0, 0, time.UTC))
	}

	return next
}
