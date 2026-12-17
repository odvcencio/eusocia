//go:build linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/odvcencio/eusocia/journal"
)

func completedRuns(root string, known map[string]string) (map[string]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}

	runDirs := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			continue
		}
		runDirs[entry.Name()] = struct{}{}
	}

	completed := make(map[string]string, len(known))
	for id, status := range known {
		if _, retained := runDirs[id]; retained {
			completed[id] = status
		}
	}

	store, err := journal.NewStore(root)
	if err != nil {
		return nil, err
	}

	for id := range runDirs {
		if _, alreadyKnown := completed[id]; alreadyKnown {
			continue
		}

		var state struct {
			RunID      string `json:"run_id"`
			PipelineID string `json:"pipeline_id"`
			Status     string `json:"status"`
		}
		if err := readJSON(filepath.Join(root, id, "state.json"), &state); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		if state.RunID != id || isMaintenancePipeline(state.PipelineID) {
			continue
		}

		runState := journal.RunState{
			RunID:      state.RunID,
			PipelineID: state.PipelineID,
			Status:     state.Status,
		}
		terminal, err := terminalRun(store, id, runState)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		if terminal {
			completed[id] = state.Status
		}
	}

	return completed, nil
}

func terminalRun(store *journal.Store, id string, state journal.RunState) (bool, error) {
	if state.RunID != id || state.PipelineID == "" || isMaintenancePipeline(state.PipelineID) {
		return false, nil
	}
	switch state.Status {
	case journal.StatusOK, journal.StatusDomainFailed, journal.StatusInfraError:
	default:
		return false, nil
	}

	events, err := store.ReadEvents(id)
	if err != nil {
		return false, err
	}
	if len(events) == 0 {
		return false, nil
	}

	first := events[0]
	if first.Kind != journal.EventRunStarted ||
		first.RunID != id ||
		first.PipelineID != state.PipelineID {
		return false, nil
	}

	var lastCompleted *journal.Event
	for i := range events {
		if events[i].Kind == journal.EventRunCompleted {
			lastCompleted = &events[i]
		}
	}
	return lastCompleted != nil && (lastCompleted.RunID == "" || lastCompleted.RunID == id) && lastCompleted.Status == state.Status, nil
}

func isMaintenancePipeline(pipelineID string) bool {
	base := filepath.Base(pipelineID)
	base = strings.TrimSuffix(base, filepath.Ext(base))
	return base == "improve" || base == "tick" || base == "reeve-pass" || base == "reeve-sync"
}
