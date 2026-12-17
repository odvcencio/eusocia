//go:build linux

package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"sort"
	"time"
)

type wakeCursor struct {
	Version   int               `json:"version"`
	Workspace string            `json:"workspace"`
	Manual    string            `json:"manual"`
	Runs      map[string]string `json:"runs"`
	Deadline  time.Time         `json:"deadline"`

	Pending bool       `json:"pending"`
	Last    time.Time  `json:"last"`
	Reasons []string   `json:"reasons"`
	Chain   *wakeChain `json:"chain,omitempty"`
}

func reconcileWake(ctx context.Context, now time.Time) (time.Time, error) {
	return reconcileWakeWith(ctx, now, advanceWake)
}

func reconcileWakeWith(ctx context.Context, now time.Time, advance func(context.Context, *wakeChain, func() error) (bool, error)) (time.Time, error) {
	branch, err := exec.CommandContext(ctx, "git", "branch", "--show-current").Output()
	if err != nil {
		return time.Time{}, fmt.Errorf("read current git branch: %w", err)
	}
	if string(branch) != "main\n" && string(branch) != "main" {
		l, err := loadLedger(wakeDir, now)
		if err != nil {
			return time.Time{}, err
		}
		return nextDeadline(l, now), nil
	}

	workspace, _, err := snapshot()
	if err != nil {
		return time.Time{}, err
	}

	cursorPath := wakeDir + "/cursor.json"
	var cursor wakeCursor
	cursorExists := false
	if _, err := os.Stat(cursorPath); err == nil {
		cursorExists = true
		if err := readJSON(cursorPath, &cursor); err != nil {
			return time.Time{}, err
		}
		if cursor.Version != 1 || cursor.Workspace == "" {
			return time.Time{}, fmt.Errorf("invalid wake cursor")
		}
		if cursor.Runs == nil {
			cursor.Runs = make(map[string]string)
		}
	} else if !os.IsNotExist(err) {
		return time.Time{}, err
	}

	runs, err := completedRuns(".eusocia/runs", cursor.Runs)
	if err != nil {
		return time.Time{}, err
	}
	l, err := loadLedger(wakeDir, now)
	if err != nil {
		return time.Time{}, err
	}
	refreshedDeadline := nextDeadline(l, now)

	// Keep the old snapshot while the subscriber is pending. Once it
	// finishes, compare it with the current snapshot to drain queued events.
	finish := func() (bool, error) {
		done, advanceErr := advance(ctx, cursor.Chain, func() error { return durableWrite(cursorPath, cursor) })
		if !done || ctx.Err() != nil {
			return false, advanceErr
		}
		completedAt := time.Now().UTC()
		ledger, err := loadLedger(wakeDir, completedAt)
		if err != nil {
			return false, err
		}
		cursor.Deadline = nextDeadline(ledger, completedAt)
		cursor.Pending = false
		cursor.Chain = nil
		if advanceErr == nil {
			cursor.Last = completedAt
		}
		if err := durableWrite(cursorPath, cursor); err != nil {
			return false, err
		}
		log.Printf("maintenance wake reconciled: reasons=%v next_deadline=%s", cursor.Reasons, cursor.Deadline.UTC().Format(time.RFC3339))
		return true, advanceErr
	}
	if cursor.Chain != nil {
		if done, err := finish(); !done || err != nil {
			return time.Time{}, err
		}
		refreshedDeadline = cursor.Deadline
	}

	// Preserve the legacy interrupted-dispatch behavior for pending cursors
	// written before durable chains were introduced.
	if cursorExists && cursor.Pending {
		cursor.Pending = false
		cursor.Deadline = refreshedDeadline
		if !cursor.Deadline.IsZero() && !cursor.Deadline.After(now) {
			cursor.Deadline = time.Time{}
		}
		log.Printf("previous wake interrupted, not repeating uncertain dispatch: %v", cursor.Reasons)
		cursor.Reasons = []string{"interrupted"}
		if err := durableWrite(cursorPath, cursor); err != nil {
			return time.Time{}, err
		}
	}

	hookDeadline, err := reconcileHooks(ctx, now)
	if err != nil {
		log.Printf("maintenance hooks unavailable: %v", err)
		hookDeadline = now.Add(5 * time.Minute)
	}
	l, err = loadLedger(wakeDir, now)
	if err != nil {
		return time.Time{}, err
	}
	refreshedDeadline = nextDeadline(l, now)

	manual := ""
	if _, err := os.Stat(wakeDir + "/request"); err == nil {
		if err := readJSON(wakeDir+"/request", &manual); err != nil {
			return time.Time{}, err
		}
	} else if !os.IsNotExist(err) {
		return time.Time{}, err
	}

	reasons := make([]string, 0, 4)
	if !cursorExists {
		reasons = append(reasons, "startup")
	} else {
		if workspace != cursor.Workspace {
			reasons = append(reasons, "source_changed")
		}
		if manual != cursor.Manual {
			reasons = append(reasons, "manual_request")
		}
		newIDs := make([]string, 0)
		for id := range runs {
			if _, seen := cursor.Runs[id]; !seen {
				newIDs = append(newIDs, id)
			}
		}
		sort.Strings(newIDs)
		for _, id := range newIDs {
			reasons = append(reasons, "run_completed:"+id)
		}
		if !cursor.Deadline.IsZero() && !now.Before(cursor.Deadline) {
			reasons = append(reasons, "deadline")
		}
	}

	if len(reasons) == 0 {
		if !cursor.Deadline.Equal(refreshedDeadline) ||

			len(cursor.Runs) != len(runs) {
			cursor.Deadline = refreshedDeadline

			cursor.Runs = runs
			if err := durableWrite(cursorPath, cursor); err != nil {
				return time.Time{}, err
			}
		}
		return earliestWakeDeadline(cursor.Deadline, hookDeadline), nil
	}

	cursor.Version = 1
	cursor.Workspace = workspace
	cursor.Manual = manual
	cursor.Runs = runs
	cursor.Pending = true
	cursor.Reasons = reasons
	cursor.Chain = &wakeChain{SourceNode: passNode}
	if err := durableWrite(cursorPath, cursor); err != nil {
		return time.Time{}, err
	}

	log.Printf("starting maintenance: %v", reasons)
	if done, err := finish(); !done || err != nil {
		return time.Time{}, err
	}

	return earliestWakeDeadline(cursor.Deadline, hookDeadline), nil
}

func earliestWakeDeadline(deadlines ...time.Time) time.Time {
	var earliest time.Time
	for _, deadline := range deadlines {
		if !deadline.IsZero() && (earliest.IsZero() || deadline.Before(earliest)) {
			earliest = deadline
		}
	}
	return earliest
}
