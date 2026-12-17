//go:build linux

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func setupWake(t *testing.T) (func(time.Time), func() int) {
	t.Helper()
	sandbox := t.TempDir()
	t.Chdir(sandbox)

	binDir := filepath.Join(sandbox, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	writeExecutable := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(contents), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	writeExecutable("git", `#!/bin/sh
case "$1" in
  branch) printf 'main\n' ;;
  rev-parse) printf '0000000000000000000000000000000000000000\n' ;;
  ls-files|diff) ;;
  *) exit 0 ;;
esac
`)
	marker := filepath.Join(sandbox, "eusocia.marker")
	t.Setenv("WAKE_MARKER", marker)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	if err := os.MkdirAll(filepath.Join(wakeDir, "links"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(".eusocia", "runs"), 0o755); err != nil {
		t.Fatal(err)
	}

	markerCount := func() int {
		t.Helper()
		data, err := os.ReadFile(marker)
		if os.IsNotExist(err) {
			return 0
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(data), "\n")
	}
	reconcile := func(now time.Time) {
		t.Helper()
		if _, err := reconcileWakeWith(context.Background(), now, func(context.Context, *wakeChain, func() error) (bool, error) {
			f, err := os.OpenFile(marker, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
			if err != nil {
				return false, err
			}
			defer f.Close()
			_, err = f.WriteString("wake\n")
			return true, err
		}); err != nil {
			t.Fatal(err)
		}
	}

	return reconcile, markerCount
}
func TestReconcileWake(t *testing.T) {
	reconcile, markerCount := setupWake(t)
	now := time.Now()
	reconcile(now)
	if got := markerCount(); got != 1 {
		t.Fatalf("initial reconciliation wake count = %d, want 1", got)
	}

	reconcile(now.Add(time.Second))
	if got := markerCount(); got != 1 {
		t.Fatalf("unchanged restart wake count = %d, want 1", got)
	}

	if err := requestWake(); err != nil {
		t.Fatal(err)
	}
	reconcile(now.Add(2 * time.Second))
	if got := markerCount(); got != 2 {
		t.Fatalf("requested wake count = %d, want 2", got)
	}
	reconcile(now.Add(3 * time.Second))
	if got := markerCount(); got != 2 {
		t.Fatalf("repeated reconciliation wake count = %d, want 2", got)
	}

	cursorPath := filepath.Join(wakeDir, "cursor.json")
	var cursor wakeCursor
	if err := readJSON(cursorPath, &cursor); err != nil {
		t.Fatalf("read cursor: %v", err)
	}
	cursor.Deadline = now.Add(-time.Minute)
	if err := durableWrite(cursorPath, cursor); err != nil {
		t.Fatalf("write expired cursor deadline: %v", err)
	}

	reconcile(now.Add(4 * time.Second))
	if got := markerCount(); got != 3 {
		t.Fatalf("expired-deadline wake count = %d, want 3", got)
	}
}

func TestReconcileWakeInterruptedPendingNotRetried(t *testing.T) {
	reconcile, markerCount := setupWake(t)
	runsDir := ".eusocia/runs"

	now := time.Now()
	reconcile(now)
	if got := markerCount(); got != 1 {
		t.Fatalf("initial reconciliation wake count = %d, want 1", got)
	}

	const runID = "terminal-run"
	runDir := filepath.Join(runsDir, runID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	state := `{"run_id":"terminal-run","pipeline_id":"test-pipeline","status":"ok"}`
	if err := os.WriteFile(filepath.Join(runDir, "state.json"), []byte(state), 0o644); err != nil {
		t.Fatal(err)
	}

	cursorPath := filepath.Join(wakeDir, "cursor.json")
	var cursor wakeCursor
	if err := readJSON(cursorPath, &cursor); err != nil {
		t.Fatalf("read cursor: %v", err)
	}
	// Model a process that persisted the dispatch intent after observing this
	// terminal run, but exited before it could acknowledge the wake.
	cursor.Runs[runID] = "ok"
	cursor.Pending = true
	cursor.Reasons = []string{"run_completed:" + runID}
	if err := durableWrite(cursorPath, cursor); err != nil {
		t.Fatalf("persist interrupted wake: %v", err)
	}

	// Reopening acknowledges the uncertain dispatch without retrying it.
	reconcile(now.Add(time.Second))
	if got := markerCount(); got != 1 {
		t.Fatalf("interrupted pending wake count = %d, want 1 (no retry)", got)
	}
	if err := readJSON(cursorPath, &cursor); err != nil {
		t.Fatalf("read recovered cursor: %v", err)
	}
	if cursor.Pending {
		t.Fatal("recovered cursor is still pending")
	}

	// A changed manual request is a new reason and must be delivered.
	if err := requestWake(); err != nil {
		t.Fatal(err)
	}
	reconcile(now.Add(2 * time.Second))
	if got := markerCount(); got != 2 {
		t.Fatalf("changed manual request wake count = %d, want 2", got)
	}

	// Reopening again must not redispatch the already-recorded terminal run.
	reconcile(now.Add(3 * time.Second))
	if got := markerCount(); got != 2 {
		t.Fatalf("reopened terminal run wake count = %d, want 2", got)
	}
	if err := readJSON(cursorPath, &cursor); err != nil {
		t.Fatalf("read final cursor: %v", err)
	}
	if got := cursor.Runs[runID]; got != "ok" {
		t.Fatalf("terminal run status in cursor = %q, want %q", got, "ok")
	}
}

func TestReconcileWakeQueuesManualRequestDuringPending(t *testing.T) {
	_, _ = setupWake(t)

	calls := 0
	advance := func(_ context.Context, _ *wakeChain, _ func() error) (bool, error) {
		calls++
		return calls == 3, nil
	}
	reconcile := func(now time.Time) {
		t.Helper()
		if _, err := reconcileWakeWith(context.Background(), now, advance); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now()
	reconcile(now)
	if calls != 1 {
		t.Fatalf("advance calls after starting pending chain = %d, want 1", calls)
	}

	var cursor wakeCursor
	cursorPath := filepath.Join(wakeDir, "cursor.json")
	if err := readJSON(cursorPath, &cursor); err != nil {
		t.Fatalf("read pending cursor: %v", err)
	}
	manualBeforeRequest := cursor.Manual

	if err := requestWake(); err != nil {
		t.Fatal(err)
	}
	var queuedManual string
	if err := readJSON(filepath.Join(wakeDir, "request"), &queuedManual); err != nil {
		t.Fatalf("read queued manual request: %v", err)
	}
	if queuedManual == manualBeforeRequest {
		t.Fatal("manual request did not change")
	}

	reconcile(now.Add(time.Second))
	if calls != 2 {
		t.Fatalf("advance calls while chain remains pending = %d, want 2", calls)
	}
	if err := readJSON(cursorPath, &cursor); err != nil {
		t.Fatalf("read cursor with queued request: %v", err)
	}
	if cursor.Manual != manualBeforeRequest {
		t.Fatalf("pending chain consumed manual request: cursor manual = %q, want %q", cursor.Manual, manualBeforeRequest)
	}
	if err := readJSON(filepath.Join(wakeDir, "request"), &queuedManual); err != nil {
		t.Fatalf("read queued manual request while pending: %v", err)
	}
	if queuedManual == cursor.Manual {
		t.Fatal("queued manual request was acknowledged while the chain was pending")
	}

	reconcile(now.Add(2 * time.Second))
	reconcile(now.Add(3 * time.Second))
	if calls < 4 {
		t.Fatalf("advance calls after pending chain completed = %d, want at least 4 to deliver queued request", calls)
	}
}
