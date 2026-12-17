package runui

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/odvcencio/eusocia/journal"
)

func TestControlCenter_StateCacheHitUpdateAndPrune(t *testing.T) {
	dir := t.TempDir()
	runsDir := filepath.Join(dir, ".eusocia", "runs")
	cc, err := NewControlCenter(context.Background(), ControlOptions{
		Dir:     dir,
		RunsDir: runsDir,
	})
	if err != nil {
		t.Fatalf("NewControlCenter: %v", err)
	}

	runDir := filepath.Join(runsDir, "run-001")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatalf("mkdir runDir: %v", err)
	}
	statePath := filepath.Join(runDir, "state.json")
	writeState := func(status string) {
		t.Helper()
		raw, err := json.Marshal(journal.RunState{RunID: "run-001", Status: status})
		if err != nil {
			t.Fatalf("marshal state: %v", err)
		}
		if err := os.WriteFile(statePath, raw, 0o644); err != nil {
			t.Fatalf("write state.json: %v", err)
		}
	}

	writeState("running")
	states, err := cc.readAllStates()
	if err != nil || len(states) != 1 || states[0].Status != "running" {
		t.Fatalf("first readAllStates = %+v, err=%v", states, err)
	}

	// Corrupt bytes on disk while preserving identical mtime & size -> cache hit!
	info, err := os.Stat(statePath)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if err := os.WriteFile(statePath, []byte(`{"not":"same"`), 0o644); err == nil {
		// Force exact length & mtime match to prove cache hit avoids re-parse.
		pad := make([]byte, info.Size())
		for i := range pad {
			pad[i] = ' '
		}
		_ = os.WriteFile(statePath, pad, 0o644)
		_ = os.Chtimes(statePath, info.ModTime(), info.ModTime())
		states, err = cc.readAllStates()
		if err != nil || len(states) != 1 || states[0].Status != "running" {
			t.Fatalf("expected cached read on unchanged mtime+size, got %+v err=%v", states, err)
		}
	}

	// Update with newer mtime & new status -> cache refreshes cleanly.
	writeState("completed")
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(statePath, future, future)
	states, err = cc.readAllStates()
	if err != nil || len(states) != 1 || states[0].Status != "completed" {
		t.Fatalf("expected refreshed state after mtime update, got %+v err=%v", states, err)
	}

	// Remove run dir -> cache entry is pruned.
	if err := os.RemoveAll(runDir); err != nil {
		t.Fatalf("remove runDir: %v", err)
	}
	states, err = cc.readAllStates()
	if err != nil || len(states) != 0 {
		t.Fatalf("expected 0 states after delete, got %+v err=%v", states, err)
	}
	cc.stateCacheMu.Lock()
	cacheLen := len(cc.stateCache)
	cc.stateCacheMu.Unlock()
	if cacheLen != 0 {
		t.Fatalf("expected pruned stateCache, got %d entries", cacheLen)
	}
}
