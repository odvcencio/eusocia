//go:build linux

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const (
	watchTestWakeTimeout = 5 * time.Second
	watchTestQuietPeriod = 400 * time.Millisecond
	watchTestAddDelay    = 150 * time.Millisecond
)

func watchTestSetup(t *testing.T) string {
	t.Helper()

	root := t.TempDir()
	t.Chdir(root)

	for _, dir := range []string{
		filepath.Join(".git", "refs"),
		filepath.Join(wakeDir, "links"),
		filepath.Join(".eusocia", "runs"),
		"workspace",
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("create %s: %v", dir, err)
		}
	}
	return root
}

func watchTestWaitForWake(t *testing.T, changes <-chan struct{}, errs <-chan error) {
	t.Helper()

	timer := time.NewTimer(watchTestWakeTimeout)
	defer timer.Stop()

	select {
	case <-changes:
	case err := <-errs:
		if err != nil {
			t.Fatalf("watchChanges error: %v", err)
		}
		t.Fatal("watchChanges error channel closed")
	case <-timer.C:
		t.Fatal("timed out waiting for watchChanges notification")
	}
}

func watchTestDrain(t *testing.T, changes <-chan struct{}, errs <-chan error, quiet time.Duration) {
	t.Helper()

	timer := time.NewTimer(quiet)
	defer timer.Stop()

	for {
		select {
		case <-changes:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(quiet)
		case err := <-errs:
			if err != nil {
				t.Fatalf("watchChanges error: %v", err)
			}
			t.Fatal("watchChanges error channel closed")
		case <-timer.C:
			return
		}
	}
}

func TestWatchChanges(t *testing.T) {
	watchTestSetup(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	changes, errs, err := watchChanges(ctx)
	if err != nil {
		t.Fatalf("watchChanges: %v", err)
	}
	watchTestDrain(t, changes, errs, watchTestQuietPeriod)

	requestPath := filepath.Join(wakeDir, "request")
	if err := durableWrite(requestPath, map[string]any{"request": "wake"}); err != nil {
		t.Fatalf("write request: %v", err)
	}
	watchTestWaitForWake(t, changes, errs)
	watchTestDrain(t, changes, errs, watchTestQuietPeriod)

	cursorPath := filepath.Join(wakeDir, "cursor.json")
	if err := durableWrite(cursorPath, map[string]any{"cursor": "ignored"}); err != nil {
		t.Fatalf("write cursor: %v", err)
	}
	select {
	case <-changes:
		t.Fatal("cursor.json write unexpectedly triggered a notification")
	case err := <-errs:
		if err != nil {
			t.Fatalf("watchChanges error: %v", err)
		}
		t.Fatal("watchChanges error channel closed")
	case <-time.After(watchTestQuietPeriod):
	}

	newWorkspace := filepath.Join("workspace", "new")
	if err := os.Mkdir(newWorkspace, 0o700); err != nil {
		t.Fatalf("create new workspace: %v", err)
	}
	time.Sleep(watchTestAddDelay)
	watchTestDrain(t, changes, errs, watchTestQuietPeriod)

	nestedWorkspace := filepath.Join(newWorkspace, "nested")
	if err := os.Mkdir(nestedWorkspace, 0o700); err != nil {
		t.Fatalf("create nested workspace: %v", err)
	}
	time.Sleep(watchTestAddDelay)
	watchTestDrain(t, changes, errs, watchTestQuietPeriod)

	sourcePath := filepath.Join(nestedWorkspace, "main.go")
	if err := os.WriteFile(sourcePath, []byte("package example\n"), 0o600); err != nil {
		t.Fatalf("write new workspace source: %v", err)
	}
	watchTestWaitForWake(t, changes, errs)
	watchTestDrain(t, changes, errs, watchTestQuietPeriod)

	if err := os.WriteFile(sourcePath, []byte("package example\n\nfunc changed() {}\n"), 0o600); err != nil {
		t.Fatalf("modify nested source: %v", err)
	}
	watchTestWaitForWake(t, changes, errs)
	watchTestDrain(t, changes, errs, watchTestQuietPeriod)

	runDir := filepath.Join(".eusocia", "runs", "watch-test-run")
	if err := os.Mkdir(runDir, 0o700); err != nil {
		t.Fatalf("create run directory: %v", err)
	}
	time.Sleep(watchTestAddDelay)
	watchTestDrain(t, changes, errs, watchTestQuietPeriod)

	statePath := filepath.Join(runDir, "state.json")
	if err := durableWrite(statePath, map[string]any{"status": "completed"}); err != nil {
		t.Fatalf("write run state: %v", err)
	}
	watchTestWaitForWake(t, changes, errs)
}

func TestWakeLockRejectsConcurrentAcquisition(t *testing.T) {
	watchTestSetup(t)

	lockPath := filepath.Join(wakeDir, "lock")
	unlock, err := wakeLock(lockPath)
	if err != nil {
		t.Fatalf("acquire first lock: %v", err)
	}
	defer unlock()

	secondUnlock, err := wakeLock(lockPath)
	if err == nil {
		secondUnlock()
		t.Fatal("concurrent lock acquisition unexpectedly succeeded")
	}
}
