package journal

import (
	"sort"
	"strings"
	"time"
)

// RecoveryReason identifies why a durable journal run is eligible for automated recovery.
type RecoveryReason string

const (
	ReasonCrashedPID     RecoveryReason = "crashed_pid"
	ReasonTimerDue       RecoveryReason = "timer_due"
	ReasonApprovalDecide RecoveryReason = "approval_decided"
	ReasonSignalReceived RecoveryReason = "signal_received"
)

// RecoveryCandidate describes one durable run ready to be resumed or reconciled.
type RecoveryCandidate struct {
	RunID         string         `json:"run_id"`
	PipelineID    string         `json:"pipeline_id"`
	SourcePath    string         `json:"source_path,omitempty"`
	Status        string         `json:"status"`
	Reason        RecoveryReason `json:"reason"`
	ActivePID     int            `json:"active_pid,omitempty"`
	WaitingNodeID string         `json:"waiting_node_id,omitempty"`
	WaitKind      string         `json:"wait_kind,omitempty"`
	WaitSignal    string         `json:"wait_signal,omitempty"`
	WaitUntil     string         `json:"wait_until,omitempty"`
	UpdatedAt     string         `json:"updated_at,omitempty"`
}

// ScanRecoverable scans all durable runs in Store and returns runs ready to be
// resumed due to a crashed worker PID, an elapsed sleep/timer, a recorded
// approval decision, or an arrived named signal. It does not mutate state.
func (s *Store) ScanRecoverable(now time.Time, aliveFn func(int) bool) ([]RecoveryCandidate, error) {
	if s == nil {
		return nil, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if aliveFn == nil {
		aliveFn = ProcessAlive
	}
	runs, err := s.ListRuns(ListFilter{})
	if err != nil {
		return nil, err
	}

	var out []RecoveryCandidate
	for _, st := range runs {
		if st.CancelRequested {
			continue
		}
		var reason RecoveryReason
		switch st.Status {
		case StatusRunning:
			if st.ActivePID > 0 && !aliveFn(st.ActivePID) {
				reason = ReasonCrashedPID
			}
		case StatusWaiting:
			if st.PauseRequested || st.WaitKind == "manual_pause" {
				continue
			}
			if st.WaitUntil != "" {
				if wakeAt, perr := time.Parse(time.RFC3339Nano, st.WaitUntil); perr == nil && !wakeAt.After(now) {
					reason = ReasonTimerDue
				}
			}
			if reason == "" && st.WaitKind == "approve" && hasRecordedApproval(st) {
				reason = ReasonApprovalDecide
			}
			if reason == "" && (st.WaitKind == "signal" || st.WaitKind == "pause" || st.WaitKind == "") && strings.TrimSpace(st.WaitSignal) != "" {
				if _, ok := st.Signals[st.WaitSignal]; ok {
					reason = ReasonSignalReceived
				}
			}
		}
		if reason == "" {
			continue
		}
		out = append(out, RecoveryCandidate{
			RunID:         st.RunID,
			PipelineID:    st.PipelineID,
			SourcePath:    st.SourcePath,
			Status:        st.Status,
			Reason:        reason,
			ActivePID:     st.ActivePID,
			WaitingNodeID: st.WaitingNodeID,
			WaitKind:      st.WaitKind,
			WaitSignal:    st.WaitSignal,
			WaitUntil:     st.WaitUntil,
			UpdatedAt:     st.UpdatedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].RunID < out[j].RunID
	})
	return out, nil
}

func hasRecordedApproval(st RunState) bool {
	if len(st.Approvals) == 0 {
		return false
	}
	if st.WaitingNodeID != "" {
		if _, ok := st.Approvals[st.WaitingNodeID]; ok {
			return true
		}
	}
	if w, ok := st.Waits[st.WaitingNodeID]; ok && w.NodeID != "" {
		if _, ok := st.Approvals[w.NodeID]; ok {
			return true
		}
	}
	return false
}
