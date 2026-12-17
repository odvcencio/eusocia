package journal

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// SubscriptionReady reads a source journal without opening a writer or
// truncating an in-progress append. A false result without error means wait.
func SubscriptionReady(store *Store, sourceRunID, sourceNodeID string) (bool, error) {
	if store == nil {
		return false, fmt.Errorf("journal: nil store")
	}
	if !safeSubscriptionNode(sourceRunID) {
		return false, fmt.Errorf("journal: invalid run id %q", sourceRunID)
	}
	if sourceNodeID != "" && !safeSubscriptionNode(sourceNodeID) {
		return false, fmt.Errorf("journal: invalid node id %q", sourceNodeID)
	}

	runDir, err := store.runDir(sourceRunID)
	if err != nil {
		return false, err
	}
	runInfo, err := os.Lstat(runDir)
	if err != nil {
		return false, fmt.Errorf("journal: inspect source run directory: %w", err)
	}
	if runInfo.Mode()&os.ModeSymlink != 0 || !runInfo.IsDir() {
		return false, fmt.Errorf("journal: invalid source run directory %q", runDir)
	}

	journalPath := filepath.Join(runDir, "journal.jsonl")
	journalInfo, err := os.Lstat(journalPath)
	if err != nil {
		return false, fmt.Errorf("journal: inspect source journal: %w", err)
	}
	if journalInfo.Mode()&os.ModeSymlink != 0 || !journalInfo.Mode().IsRegular() {
		return false, fmt.Errorf("journal: invalid source journal %q", journalPath)
	}

	state, _, _, err := replayJournalFile(journalPath)
	if err != nil {
		return false, fmt.Errorf("journal: replay source run %q: %w", sourceRunID, err)
	}
	if state.RunID != sourceRunID {
		return false, fmt.Errorf("journal: source run identity mismatch: got %q, want %q", state.RunID, sourceRunID)
	}

	switch state.Status {
	case StatusRunning, StatusWaiting, StatusOK, StatusDomainFailed, StatusInfraError, StatusCanceled:
	default:
		return false, fmt.Errorf("journal: invalid source run status %q", state.Status)
	}

	if sourceNodeID != "" {
		if completed, ok := state.Completed[sourceNodeID]; ok {
			if completed.NodeID != sourceNodeID {
				return false, fmt.Errorf("journal: source node identity mismatch for %q", sourceNodeID)
			}
			switch completed.Status {
			case StatusOK:
				return true, nil
			case "failed", "skipped", StatusDomainFailed, StatusInfraError, StatusCanceled:
				return false, fmt.Errorf("journal: source node %q did not succeed (status %q)", sourceNodeID, completed.Status)
			default:
				return false, fmt.Errorf("journal: invalid source node status %q for %q", completed.Status, sourceNodeID)
			}
		}

		switch state.Status {
		case StatusRunning, StatusWaiting:
			return false, nil
		default:
			return false, fmt.Errorf("journal: terminal source run %q has no completion for node %q", sourceRunID, sourceNodeID)
		}
	}

	switch state.Status {
	case StatusRunning, StatusWaiting:
		return false, nil
	case StatusDomainFailed, StatusInfraError, StatusCanceled:
		return false, fmt.Errorf("journal: source run %q did not succeed (status %q)", sourceRunID, state.Status)
	case StatusOK:
	}

	statePath := filepath.Join(runDir, "state.json")
	stateInfo, err := os.Lstat(statePath)
	if err != nil {
		return false, fmt.Errorf("journal: inspect source state: %w", err)
	}
	if stateInfo.Mode()&os.ModeSymlink != 0 || !stateInfo.Mode().IsRegular() {
		return false, fmt.Errorf("journal: invalid source state %q", statePath)
	}
	stateData, err := os.ReadFile(statePath)
	if err != nil {
		return false, fmt.Errorf("journal: read source state: %w", err)
	}
	var durableState RunState
	if err := json.Unmarshal(stateData, &durableState); err != nil {
		return false, fmt.Errorf("journal: decode source state: %w", err)
	}
	if durableState.RunID != sourceRunID {
		return false, fmt.Errorf("journal: durable source run identity mismatch: got %q, want %q", durableState.RunID, sourceRunID)
	}
	if durableState.Status == StatusRunning || durableState.Status == StatusWaiting {
		return false, nil
	}
	if durableState.Status != StatusOK {
		return false, fmt.Errorf("journal: durable source run %q is not successful (status %q)", sourceRunID, durableState.Status)
	}
	return true, nil
}
