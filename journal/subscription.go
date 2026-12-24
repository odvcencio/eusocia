package journal

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

	// A line can be read before the writer has synced it. Acting on it is safe
	// only once it would survive a power failure.
	if err := syncFile(journalPath); err != nil {
		return false, fmt.Errorf("journal: sync source journal: %w", err)
	}

	active := state.Status == StatusRunning || state.Status == StatusWaiting
	if sourceNodeID != "" {
		completed, repeated, ok := state.latestOutcome(sourceNodeID)
		switch {
		case ok && completed.Status == StatusOK && (!repeated || state.Status == StatusOK):
			return true, nil
		case ok && !repeated && !(active && completed.Provisional):
			switch completed.Status {
			case "failed", "skipped", StatusDomainFailed, StatusInfraError, StatusCanceled:
				return false, fmt.Errorf("journal: source node %q did not succeed (status %q)", sourceNodeID, completed.Status)
			}
			return false, fmt.Errorf("journal: invalid source node status %q for %q", completed.Status, sourceNodeID)
		case active:
			return false, nil
		case ok && state.Status == StatusOK:
			// Some rounds or items failed, and the run went on regardless.
			return true, nil
		}
		return false, fmt.Errorf("journal: terminal source run %q has no completion for node %q", sourceRunID, sourceNodeID)
	}

	switch {
	case active:
		return false, nil
	case state.Status != StatusOK:
		return false, fmt.Errorf("journal: source run %q did not succeed (status %q)", sourceRunID, state.Status)
	}
	return true, nil
}

// latestOutcome returns the newest completion of a node. repeated says that the
// node runs once for each round or item, so that no single completion settles it.
func (st RunState) latestOutcome(nodeID string) (latest CompletedNode, repeated, ok bool) {
	for _, c := range st.Completed {
		if c.NodeID != nodeID {
			continue
		}
		ref := NodeRef{NodeID: c.NodeID, InstanceID: c.InstanceID}
		repeated = repeated || strings.Contains(ref.Iteration(), "[")
		if !ok || c.Seq > latest.Seq {
			latest, ok = c, true
		}
	}
	return latest, repeated, ok
}

func syncFile(path string) error {
	// Windows only syncs files that are open for writing.
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
