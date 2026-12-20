// Package journal provides an append-only write-ahead execution log
// (`journal.jsonl`) and atomic state snapshot (`state.json`) for durable
// Eusocia pipeline execution, pause/approval checkpoints, signals, timers,
// and crash recovery.
package journal

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	eusocia "github.com/odvcencio/eusocia"
)

// EventKind identifies one durable execution journal record.
type EventKind string

const (
	EventRunStarted     EventKind = "run_started"
	EventNodeCompleted  EventKind = "node_completed"
	EventNodeWaiting    EventKind = "node_waiting"
	EventNodeFaulted    EventKind = "node_faulted"
	EventApprovalDecide EventKind = "approval_decided"
	EventSignalReceived EventKind = "signal_received"
	EventRunResumed     EventKind = "run_resumed"
	EventRunPaused      EventKind = "run_paused"
	EventRunCanceled    EventKind = "run_canceled"
	EventRunCompleted   EventKind = "run_completed"
)

// Run statuses persisted in state.json.
const (
	StatusRunning      = "running"
	StatusWaiting      = "waiting"
	StatusOK           = "ok"
	StatusDomainFailed = "domain_failed"
	StatusInfraError   = "infra_error"
	StatusCanceled     = "canceled"
)

// Event is one NDJSON line in journal.jsonl.
type Event struct {
	Seq  uint64    `json:"seq"`
	Kind EventKind `json:"kind"`
	At   string    `json:"at"`

	RunID            string                   `json:"run_id,omitempty"`
	PipelineID       string                   `json:"pipeline_id,omitempty"`
	SourcePath       string                   `json:"source_path,omitempty"`
	SemanticPlanHash string                   `json:"semantic_plan_hash,omitempty"`
	BindingHash      string                   `json:"binding_hash,omitempty"`
	Params           map[string]eusocia.Value `json:"params,omitempty"`

	NodeID     string                   `json:"node_id,omitempty"`
	NodeStatus string                   `json:"node_status,omitempty"`
	Outputs    map[string]eusocia.Value `json:"outputs,omitempty"`
	Step       *eusocia.StepDiagnostic  `json:"step,omitempty"`
	CostMicros int64                    `json:"cost_micros,omitempty"`

	WaitKind    string `json:"wait_kind,omitempty"`
	WaitMessage string `json:"wait_message,omitempty"`
	WaitSignal  string `json:"wait_signal,omitempty"`
	WakeAt      string `json:"wake_at,omitempty"`

	FaultKind      string   `json:"fault_kind,omitempty"`
	FaultSummary   string   `json:"fault_summary,omitempty"`
	FaultResources []string `json:"fault_resources,omitempty"`
	FaultDigest    string   `json:"fault_digest,omitempty"`

	Approved  *bool  `json:"approved,omitempty"`
	Reason    string `json:"reason,omitempty"`
	DecidedBy string `json:"decided_by,omitempty"`

	SignalName    string `json:"signal_name,omitempty"`
	SignalPayload string `json:"signal_payload,omitempty"`

	Status          string `json:"status,omitempty"`
	TotalCostMicros int64  `json:"total_cost_micros,omitempty"`
	ActivePID       int    `json:"active_pid,omitempty"`
}

// CompletedNode captures the durable outputs and step diagnostic of a finished node.
type CompletedNode struct {
	NodeID      string                   `json:"node_id"`
	Status      string                   `json:"status"`
	Outputs     map[string]eusocia.Value `json:"outputs,omitempty"`
	Step        eusocia.StepDiagnostic   `json:"step"`
	CostMicros  int64                    `json:"cost_micros,omitempty"`
	CompletedAt string                   `json:"completed_at"`
}

// WaitingNode records an active pause or approval wait point.
type WaitingNode struct {
	NodeID    string `json:"node_id"`
	Kind      string `json:"kind"`
	Message   string `json:"message,omitempty"`
	Signal    string `json:"signal,omitempty"`
	WakeAt    string `json:"wake_at,omitempty"`
	CreatedAt string `json:"created_at"`
}

// ApprovalRecord stores an external human/policy decision for an approve node.
type ApprovalRecord struct {
	NodeID    string `json:"node_id"`
	Approved  bool   `json:"approved"`
	Reason    string `json:"reason,omitempty"`
	DecidedBy string `json:"decided_by,omitempty"`
	DecidedAt string `json:"decided_at"`
}

// SignalRecord stores a named external signal payload delivered to a run.
type SignalRecord struct {
	Name       string `json:"name"`
	Payload    string `json:"payload,omitempty"`
	ReceivedAt string `json:"received_at"`
}

// FaultRecord captures a typed subgraph escalation or scope fault emitted
// during execution so an external conductor can patch and resume the run.
type FaultRecord struct {
	NodeID    string   `json:"node_id"`
	FaultKind string   `json:"fault_kind"`
	Summary   string   `json:"summary,omitempty"`
	Resources []string `json:"resources,omitempty"`
	Digest    string   `json:"digest,omitempty"`
	FaultedAt string   `json:"faulted_at"`
}

// RunMeta initializes a new durable run journal.
type RunMeta struct {
	RunID            string
	PipelineID       string
	SourcePath       string
	SemanticPlanHash string
	BindingHash      string
	Params           map[string]eusocia.Value
	Now              time.Time
	ActivePID        int
}

// RunState is the materialized execution state reconstructed from journal.jsonl.
type RunState struct {
	RunID            string                    `json:"run_id"`
	PipelineID       string                    `json:"pipeline_id"`
	SourcePath       string                    `json:"source_path,omitempty"`
	SemanticPlanHash string                    `json:"semantic_plan_hash"`
	BindingHash      string                    `json:"binding_hash,omitempty"`
	Params           map[string]eusocia.Value  `json:"params,omitempty"`
	Status           string                    `json:"status"`
	StartedAt        string                    `json:"started_at"`
	UpdatedAt        string                    `json:"updated_at"`
	FinishedAt       string                    `json:"finished_at,omitempty"`
	ResumeCount      int                       `json:"resume_count,omitempty"`
	WaitingNodeID    string                    `json:"waiting_node_id,omitempty"`
	WaitKind         string                    `json:"wait_kind,omitempty"`
	WaitMessage      string                    `json:"wait_message,omitempty"`
	WaitSignal       string                    `json:"wait_signal,omitempty"`
	WaitUntil        string                    `json:"wait_until,omitempty"`
	Completed        map[string]CompletedNode  `json:"completed,omitempty"`
	Waits            map[string]WaitingNode    `json:"waits,omitempty"`
	Faults           map[string]FaultRecord    `json:"faults,omitempty"`
	Approvals        map[string]ApprovalRecord `json:"approvals,omitempty"`
	Signals          map[string]SignalRecord   `json:"signals,omitempty"`
	TotalCostMicros  int64                     `json:"total_cost_micros,omitempty"`
	PauseRequested   bool                      `json:"pause_requested,omitempty"`
	PauseReason      string                    `json:"pause_reason,omitempty"`
	CancelRequested  bool                      `json:"cancel_requested,omitempty"`
	CancelReason     string                    `json:"cancel_reason,omitempty"`
	ActivePID        int                       `json:"active_pid,omitempty"`
}

// ListFilter narrows runs returned by ListRuns.
type ListFilter struct {
	Status     string
	PipelineID string
}

// Store manages durable run journals under a root directory.
type Store struct {
	root string
}

// NewStore returns a durable journal Store rooted at runsDir.
func NewStore(runsDir string) (*Store, error) {
	if strings.TrimSpace(runsDir) == "" {
		return nil, fmt.Errorf("journal: runs directory is required")
	}
	abs, err := filepath.Abs(runsDir)
	if err != nil {
		return nil, fmt.Errorf("journal: resolve runs dir %q: %w", runsDir, err)
	}
	return &Store{root: abs}, nil
}

// Root returns the absolute runs directory path.
func (s *Store) Root() string {
	if s == nil {
		return ""
	}
	return s.root
}

func (s *Store) runDir(runID string) (string, error) {
	clean := strings.TrimSpace(runID)
	if clean == "" || strings.ContainsAny(clean, `/\`) || clean == "." || clean == ".." {
		return "", fmt.Errorf("journal: invalid run id %q", runID)
	}
	return filepath.Join(s.root, clean), nil
}

// CreateRun allocates a new run directory, writes the run_started WAL record,
// and returns an open RunLog handle.
func (s *Store) CreateRun(meta RunMeta) (*RunLog, error) {
	if s == nil {
		return nil, fmt.Errorf("journal: nil store")
	}
	if err := os.MkdirAll(s.root, 0o755); err != nil {
		return nil, fmt.Errorf("journal: create runs root: %w", err)
	}
	runID := strings.TrimSpace(meta.RunID)
	if runID == "" {
		runID = newRunID()
	}
	dir, err := s.runDir(runID)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(dir, "journal.jsonl")); err == nil {
		return nil, fmt.Errorf("journal: run %s already exists: journal.jsonl present", runID)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("journal: stat journal for run %s: %w", runID, err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("journal: create run dir %s: %w", runID, err)
	}
	now := meta.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	rl := &RunLog{
		dir:         dir,
		journalPath: filepath.Join(dir, "journal.jsonl"),
		statePath:   filepath.Join(dir, "state.json"),
		state: RunState{
			RunID:            runID,
			PipelineID:       meta.PipelineID,
			SourcePath:       meta.SourcePath,
			SemanticPlanHash: meta.SemanticPlanHash,
			BindingHash:      meta.BindingHash,
			Params:           cloneValues(meta.Params),
			Status:           StatusRunning,
			ActivePID:        meta.ActivePID,
			Completed:        make(map[string]CompletedNode),
			Waits:            make(map[string]WaitingNode),
			Approvals:        make(map[string]ApprovalRecord),
			Signals:          make(map[string]SignalRecord),
		},
	}
	err = rl.appendEvent(Event{
		Kind:             EventRunStarted,
		At:               now.UTC().Format(time.RFC3339Nano),
		RunID:            runID,
		PipelineID:       meta.PipelineID,
		SourcePath:       meta.SourcePath,
		SemanticPlanHash: meta.SemanticPlanHash,
		BindingHash:      meta.BindingHash,
		Params:           cloneValues(meta.Params),
		ActivePID:        meta.ActivePID,
	})
	if err != nil {
		return nil, err
	}
	if info, err := os.Stat(rl.journalPath); err == nil {
		rl.lastSize = info.Size()
	}
	return rl, nil
}

// OpenRun replays journal.jsonl for runID and returns an append-ready RunLog
// plus the reconstructed RunState.
func (s *Store) OpenRun(runID string) (*RunLog, RunState, error) {
	if s == nil {
		return nil, RunState{}, fmt.Errorf("journal: nil store")
	}
	dir, err := s.runDir(runID)
	if err != nil {
		return nil, RunState{}, err
	}
	jpath := filepath.Join(dir, "journal.jsonl")
	state, seq, validEnd, err := replayJournalFile(jpath)
	if err != nil {
		return nil, RunState{}, fmt.Errorf("journal: open run %s: %w", runID, err)
	}
	if state.RunID == "" {
		state.RunID = runID
	}
	info, err := os.Stat(jpath)
	if err != nil {
		return nil, RunState{}, fmt.Errorf("journal: stat journal for run %s: %w", runID, err)
	}
	if validEnd < info.Size() {
		// Torn trailing bytes from a hard crash: truncate to the last
		// valid newline-terminated line and sync before any future
		// append reuses this handle, so appends never glue onto it.
		jf, err := os.OpenFile(jpath, os.O_WRONLY, 0o644)
		if err != nil {
			return nil, RunState{}, fmt.Errorf("journal: open journal for torn-tail truncation run %s: %w", runID, err)
		}
		if err := jf.Truncate(validEnd); err != nil {
			_ = jf.Close()
			return nil, RunState{}, fmt.Errorf("journal: truncate torn tail for run %s: %w", runID, err)
		}
		if err := jf.Sync(); err != nil {
			_ = jf.Close()
			return nil, RunState{}, fmt.Errorf("journal: sync torn-tail truncation for run %s: %w", runID, err)
		}
		if err := jf.Close(); err != nil {
			return nil, RunState{}, fmt.Errorf("journal: close journal for run %s: %w", runID, err)
		}
	}
	rl := &RunLog{
		dir:         dir,
		journalPath: jpath,
		statePath:   filepath.Join(dir, "state.json"),
		nextSeq:     seq,
		lastSize:    validEnd,
		state:       state,
	}
	return rl, cloneRunState(state), nil
}

// LoadState reconstructs the current state for runID from journal.jsonl.
func (s *Store) LoadState(runID string) (RunState, error) {
	_, st, err := s.OpenRun(runID)
	return st, err
}

// ListRuns returns runs matching filter ordered newest-first by StartedAt.
func (s *Store) ListRuns(filter ListFilter) ([]RunState, error) {
	if s == nil {
		return nil, fmt.Errorf("journal: nil store")
	}
	entries, err := os.ReadDir(s.root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("journal: list runs: %w", err)
	}
	wantStatus := strings.ToLower(strings.TrimSpace(filter.Status))
	wantPipeline := strings.TrimSpace(filter.PipelineID)

	var out []RunState
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		st, lerr := s.LoadState(entry.Name())
		if lerr != nil {
			continue
		}
		if wantStatus != "" && !statusMatchesFilter(st.Status, wantStatus) {
			continue
		}
		if wantPipeline != "" && st.PipelineID != wantPipeline {
			continue
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartedAt != out[j].StartedAt {
			return out[i].StartedAt > out[j].StartedAt
		}
		return out[i].RunID > out[j].RunID
	})
	return out, nil
}

func statusMatchesFilter(actual, want string) bool {
	if want == "failed" {
		return actual == StatusDomainFailed || actual == StatusInfraError || actual == StatusCanceled
	}
	return strings.EqualFold(actual, want)
}

// RecordApproval appends an external approval/rejection decision for runID.
// When nodeID is empty, the current WaitingNodeID is targeted.
func (s *Store) RecordApproval(runID, nodeID string, approved bool, reason, decidedBy string) (RunState, error) {
	rl, st, err := s.OpenRun(runID)
	if err != nil {
		return RunState{}, err
	}
	target := strings.TrimSpace(nodeID)
	if target == "" {
		if st.Status != StatusWaiting || st.WaitKind != "approve" || st.WaitingNodeID == "" {
			return RunState{}, fmt.Errorf("journal: run %s is not waiting for approval (status=%q wait_kind=%q); pass --node explicitly", runID, st.Status, st.WaitKind)
		}
		target = st.WaitingNodeID
	} else if st.WaitingNodeID != "" && target != st.WaitingNodeID && strings.HasSuffix(st.WaitingNodeID, "."+target) {
		target = st.WaitingNodeID
	}
	decision := approved
	err = rl.appendEvent(Event{
		Kind:      EventApprovalDecide,
		At:        time.Now().UTC().Format(time.RFC3339Nano),
		NodeID:    target,
		Approved:  &decision,
		Reason:    reason,
		DecidedBy: decidedBy,
	})
	if err != nil {
		return RunState{}, err
	}
	return rl.State(), nil
}

// RecordSignal appends an external named signal and optional payload for runID.
// RecordSignal appends an external named signal and optional payload for runID.
func (s *Store) RecordSignal(runID, name, payload string) (RunState, error) {
	sig := strings.TrimSpace(name)
	if sig == "" {
		return RunState{}, fmt.Errorf("journal: signal name is required")
	}
	rl, _, err := s.OpenRun(runID)
	if err != nil {
		return RunState{}, err
	}
	err = rl.appendEvent(Event{
		Kind:          EventSignalReceived,
		At:            time.Now().UTC().Format(time.RFC3339Nano),
		SignalName:    sig,
		SignalPayload: payload,
	})
	if err != nil {
		return RunState{}, err
	}
	return rl.State(), nil
}

// RecordPause appends a run_paused control event requesting that execution
// pause at the next control checkpoint. Terminal runs cannot be paused.
func (s *Store) RecordPause(runID, reason string) (RunState, error) {
	rl, st, err := s.OpenRun(runID)
	if err != nil {
		return RunState{}, err
	}
	switch st.Status {
	case StatusOK, StatusDomainFailed, StatusInfraError, StatusCanceled:
		return RunState{}, fmt.Errorf("journal: cannot pause run %s in terminal status %q", runID, st.Status)
	}
	if err := rl.appendEvent(Event{
		Kind:   EventRunPaused,
		At:     time.Now().UTC().Format(time.RFC3339Nano),
		Reason: reason,
	}); err != nil {
		return RunState{}, err
	}
	return rl.State(), nil
}

// RecordCancel appends a run_canceled control event. Canceling an already
// canceled run is idempotent; completed runs cannot be canceled.
func (s *Store) RecordCancel(runID, reason string) (RunState, error) {
	rl, st, err := s.OpenRun(runID)
	if err != nil {
		return RunState{}, err
	}
	switch st.Status {
	case StatusOK, StatusDomainFailed, StatusInfraError:
		return RunState{}, fmt.Errorf("journal: cannot cancel run %s in completed status %q", runID, st.Status)
	case StatusCanceled:
		return st, nil
	}
	if err := rl.appendEvent(Event{
		Kind:   EventRunCanceled,
		At:     time.Now().UTC().Format(time.RFC3339Nano),
		Reason: reason,
	}); err != nil {
		return RunState{}, err
	}
	return rl.State(), nil
}

// ReadEvents returns the ordered events recorded in journal.jsonl for runID,
// ignoring blank or malformed trailing lines left by a hard crash.
func (s *Store) ReadEvents(runID string) ([]Event, error) {
	dir, err := s.runDir(runID)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "journal.jsonl")
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("journal: read events for run %s: %w", runID, err)
	}
	defer f.Close()
	var events []Event
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		events = append(events, ev)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("journal: scan events for run %s: %w", runID, err)
	}
	return events, nil
}

// RunLog is a synchronized handle for appending durable events for one run.
type RunLog struct {
	mu          sync.Mutex
	dir         string
	journalPath string
	statePath   string
	nextSeq     uint64
	lastSize    int64
	state       RunState
}

// RunID returns the run's identifier.
func (l *RunLog) RunID() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.state.RunID
}

// State returns a snapshot copy of the current RunState.
func (l *RunLog) State() RunState {
	l.mu.Lock()
	defer l.mu.Unlock()
	return cloneRunState(l.state)
}

// RecordNodeCompleted appends a completed node outcome to the WAL.
func (l *RunLog) RecordNodeCompleted(nodeID, status string, outputs map[string]eusocia.Value, step eusocia.StepDiagnostic, costMicros int64) error {
	stCopy := step
	return l.appendEvent(Event{
		Kind:       EventNodeCompleted,
		At:         time.Now().UTC().Format(time.RFC3339Nano),
		NodeID:     nodeID,
		NodeStatus: status,
		Outputs:    cloneValues(outputs),
		Step:       &stCopy,
		CostMicros: costMicros,
	})
}

// RecordNodeWaiting appends an active wait point (approve, pause, signal, or timer).
func (l *RunLog) RecordNodeWaiting(nodeID, kind, message, signal, wakeAt string) error {
	return l.appendEvent(Event{
		Kind:        EventNodeWaiting,
		At:          time.Now().UTC().Format(time.RFC3339Nano),
		NodeID:      nodeID,
		WaitKind:    kind,
		WaitMessage: message,
		WaitSignal:  signal,
		WakeAt:      wakeAt,
	})
}

// RecordNodeFaulted appends a typed fault trap record for nodeID (e.g. a
// worker scope_fault escalation) so a conductor can patch and resume.
func (l *RunLog) RecordNodeFaulted(nodeID, faultKind, summary string, resources []string, digest string) error {
	return l.appendEvent(Event{
		Kind:           EventNodeFaulted,
		At:             time.Now().UTC().Format(time.RFC3339Nano),
		NodeID:         nodeID,
		FaultKind:      faultKind,
		FaultSummary:   summary,
		FaultResources: append([]string(nil), resources...),
		FaultDigest:    digest,
	})
}

// RecordRunResumed marks a resumed execution attempt in the WAL.
// RecordRunResumed marks a resumed execution attempt in the WAL.
func (l *RunLog) RecordRunResumed() error {
	return l.RecordRunResumedWithPID(0)
}

// RecordRunResumedWithPID marks a resumed execution attempt in the WAL and
// records the PID of the newly active process.
func (l *RunLog) RecordRunResumedWithPID(pid int) error {
	return l.appendEvent(Event{
		Kind:      EventRunResumed,
		At:        time.Now().UTC().Format(time.RFC3339Nano),
		ActivePID: pid,
	})
}

// PollControl syncs any externally appended journal events and reports the
// current pause/cancel requests for this run.
func (l *RunLog) PollControl() (pauseRequested bool, pauseReason string, cancelRequested bool, cancelReason string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.syncExternalLocked()
	return l.state.PauseRequested, l.state.PauseReason, l.state.CancelRequested, l.state.CancelReason
}

// RecordRunCompleted marks terminal run completion in the WAL.
func (l *RunLog) RecordRunCompleted(status string, totalCostMicros int64) error {
	return l.appendEvent(Event{
		Kind:            EventRunCompleted,
		At:              time.Now().UTC().Format(time.RFC3339Nano),
		Status:          status,
		TotalCostMicros: totalCostMicros,
	})
}

func (l *RunLog) syncExternalLocked() {
	info, err := os.Stat(l.journalPath)
	if err != nil || info.Size() == l.lastSize {
		return
	}
	if info.Size() < l.lastSize {
		// File shrank (e.g. torn-tail truncation by another handle or an
		// external rewrite): the tail offset is stale, so fall back to a
		// full replay.
		state, seq, validEnd, rerr := replayJournalFile(l.journalPath)
		if rerr == nil {
			l.state = state
			l.nextSeq = seq
			l.lastSize = validEnd
		}
		return
	}
	// Incremental path: read only bytes appended since lastSize instead of
	// replaying the entire journal on every PollControl tick.
	f, err := os.Open(l.journalPath)
	if err != nil {
		return
	}
	defer f.Close()
	if _, err := f.Seek(l.lastSize, io.SeekStart); err != nil {
		return
	}
	chunks, err := readJournalChunks(f, l.lastSize)
	if err != nil {
		return
	}
	work := cloneRunState(l.state)
	validEnd, seq, err := applyJournalChunks(chunks, &work, l.nextSeq)
	if err != nil {
		return
	}
	l.state = work
	l.nextSeq = seq
	l.lastSize = validEnd
}

func (l *RunLog) appendEvent(ev Event) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	unlock, err := lockJournalFile(l.journalPath)
	if err != nil {
		return err
	}
	defer unlock()

	l.syncExternalLocked()
	if info, err := os.Stat(l.journalPath); err == nil && info.Size() > l.lastSize {
		// Unapplied tail bytes remain after sync (a torn write from a
		// crashed external writer). Drop them before appending so this
		// write never glues onto partial bytes. OpenRun performs the
		// same truncation for freshly opened handles.
		tf, err := os.OpenFile(l.journalPath, os.O_WRONLY, 0o644)
		if err != nil {
			return fmt.Errorf("journal: open journal to drop torn tail %s: %w", l.journalPath, err)
		}
		if err := tf.Truncate(l.lastSize); err != nil {
			_ = tf.Close()
			return fmt.Errorf("journal: truncate torn tail %s: %w", l.journalPath, err)
		}
		if err := tf.Sync(); err != nil {
			_ = tf.Close()
			return fmt.Errorf("journal: sync torn tail truncation %s: %w", l.journalPath, err)
		}
		if err := tf.Close(); err != nil {
			return fmt.Errorf("journal: close journal %s: %w", l.journalPath, err)
		}
	}

	if ev.At == "" {
		ev.At = time.Now().UTC().Format(time.RFC3339Nano)
	}
	l.nextSeq++
	ev.Seq = l.nextSeq

	line, err := json.Marshal(ev)
	if err != nil {
		l.nextSeq--
		return fmt.Errorf("journal: marshal event %s: %w", ev.Kind, err)
	}

	f, err := os.OpenFile(l.journalPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		l.nextSeq--
		return fmt.Errorf("journal: open %s: %w", l.journalPath, err)
	}
	_, werr := f.Write(append(line, '\n'))
	serr := f.Sync()
	cerr := f.Close()
	if werr != nil {
		l.nextSeq--
		return fmt.Errorf("journal: write %s: %w", l.journalPath, werr)
	}
	if serr != nil {
		return fmt.Errorf("journal: sync %s: %w", l.journalPath, serr)
	}
	if cerr != nil {
		return fmt.Errorf("journal: close %s: %w", l.journalPath, cerr)
	}

	if info, statErr := os.Stat(l.journalPath); statErr == nil {
		l.lastSize = info.Size()
	}
	applyEvent(&l.state, ev)
	return l.writeStateLocked()
}

func (l *RunLog) writeStateLocked() error {
	data, err := json.MarshalIndent(l.state, "", "  ")
	if err != nil {
		return fmt.Errorf("journal: marshal state: %w", err)
	}
	tmpFile, err := os.CreateTemp(l.dir, "state.json.tmp.*")
	if err != nil {
		return fmt.Errorf("journal: create state tmp: %w", err)
	}
	tmpPath := tmpFile.Name()
	if _, err := tmpFile.Write(append(data, '\n')); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("journal: write state tmp: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("journal: sync state tmp: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("journal: close state tmp: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("journal: chmod state tmp: %w", err)
	}
	if err := os.Rename(tmpPath, l.statePath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("journal: promote state: %w", err)
	}
	return nil
}

func replayJournalFile(path string) (RunState, uint64, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return RunState{}, 0, 0, err
	}
	defer f.Close()

	chunks, err := readJournalChunks(f, 0)
	if err != nil {
		return RunState{}, 0, 0, err
	}

	state := RunState{
		Completed: make(map[string]CompletedNode),
		Waits:     make(map[string]WaitingNode),
		Faults:    make(map[string]FaultRecord),
		Approvals: make(map[string]ApprovalRecord),
		Signals:   make(map[string]SignalRecord),
	}
	validEnd, maxSeq, err := applyJournalChunks(chunks, &state, 0)
	if err != nil {
		return RunState{}, 0, validEnd, fmt.Errorf("journal: replay %s: %w", path, err)
	}
	if state.RunID == "" && maxSeq == 0 {
		return RunState{}, 0, validEnd, fmt.Errorf("empty journal %s", path)
	}
	return state, maxSeq, validEnd, nil
}

// journalChunk is one physical line (with its terminating newline, if any)
// read from journal.jsonl, together with its absolute byte offsets.
type journalChunk struct {
	start int64
	end   int64
	hasNL bool
	raw   []byte
}

// readJournalChunks reads newline-delimited chunks from r starting at the
// absolute file offset start. The final chunk may lack a trailing newline
// when the writer stopped mid-line.
func readJournalChunks(r io.Reader, start int64) ([]journalChunk, error) {
	br := bufio.NewReader(r)
	var chunks []journalChunk
	offset := start
	for {
		raw, err := br.ReadBytes('\n')
		if len(raw) > 0 {
			chunks = append(chunks, journalChunk{
				start: offset,
				end:   offset + int64(len(raw)),
				hasNL: raw[len(raw)-1] == '\n',
				raw:   raw,
			})
			offset += int64(len(raw))
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return chunks, nil
}

// applyJournalChunks applies chunks to st in order and returns the byte
// offset just after the last valid newline-terminated line (validEnd),
// along with the highest sequence seen. A malformed final non-empty line
// is treated as a torn write left by a hard crash: it is not applied, does
// not advance validEnd, and is not an error. A malformed non-final line is
// corruption and returns an error; callers should discard the working
// state in that case.
func applyJournalChunks(chunks []journalChunk, st *RunState, maxSeq uint64) (int64, uint64, error) {
	var validEnd int64
	if len(chunks) > 0 {
		validEnd = chunks[0].start
	}
	lastNonEmpty := -1
	for i, ch := range chunks {
		if strings.TrimSpace(string(ch.raw)) != "" {
			lastNonEmpty = i
		}
	}
	for i, ch := range chunks {
		line := strings.TrimSpace(string(ch.raw))
		if line == "" {
			if ch.hasNL {
				validEnd = ch.end
			}
			continue
		}
		if !ch.hasNL {
			// Unterminated trailing bytes are an incomplete write: the
			// newline is the commit terminator for a journal line, so
			// do not apply or advance past them.
			break
		}
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			if i == lastNonEmpty {
				// Torn trailing line at EOF.
				break
			}
			return validEnd, maxSeq, fmt.Errorf("journal: corrupt event at byte %d: %w", ch.start, err)
		}
		if ev.Seq > maxSeq {
			maxSeq = ev.Seq
		}
		applyEvent(st, ev)
		validEnd = ch.end
	}
	return validEnd, maxSeq, nil
}

func applyEvent(st *RunState, ev Event) {
	ensureStateMaps(st)
	if ev.At != "" {
		st.UpdatedAt = ev.At
	}
	switch ev.Kind {
	case EventRunStarted:
		if ev.RunID != "" {
			st.RunID = ev.RunID
		}
		st.PipelineID = ev.PipelineID
		st.SourcePath = ev.SourcePath
		st.SemanticPlanHash = ev.SemanticPlanHash
		st.BindingHash = ev.BindingHash
		if ev.Params != nil {
			st.Params = cloneValues(ev.Params)
		}
		st.Status = StatusRunning
		st.ActivePID = ev.ActivePID
		st.PauseRequested = false
		st.PauseReason = ""
		st.CancelRequested = false
		st.CancelReason = ""
		if st.StartedAt == "" {
			st.StartedAt = ev.At
		}
	case EventNodeCompleted:
		var step eusocia.StepDiagnostic
		if ev.Step != nil {
			step = *ev.Step
		}
		// Re-completing a node replaces its previous cost contribution
		// instead of double-counting it in TotalCostMicros.
		if prev, ok := st.Completed[ev.NodeID]; ok {
			st.TotalCostMicros -= prev.CostMicros
		}
		st.Completed[ev.NodeID] = CompletedNode{
			NodeID:      ev.NodeID,
			Status:      ev.NodeStatus,
			Outputs:     cloneValues(ev.Outputs),
			Step:        step,
			CostMicros:  ev.CostMicros,
			CompletedAt: ev.At,
		}
		delete(st.Waits, ev.NodeID)
		delete(st.Faults, ev.NodeID)
		if st.WaitingNodeID == ev.NodeID {
			st.WaitingNodeID = ""
			st.WaitKind = ""
			st.WaitMessage = ""
			st.WaitSignal = ""
			st.WaitUntil = ""
		}
		st.TotalCostMicros += ev.CostMicros
	case EventNodeWaiting:
		st.Status = StatusWaiting
		st.WaitingNodeID = ev.NodeID
		st.WaitKind = ev.WaitKind
		st.WaitMessage = ev.WaitMessage
		st.WaitSignal = ev.WaitSignal
		st.WaitUntil = ev.WakeAt
		st.ActivePID = 0
		st.Waits[ev.NodeID] = WaitingNode{
			NodeID:    ev.NodeID,
			Kind:      ev.WaitKind,
			Message:   ev.WaitMessage,
			Signal:    ev.WaitSignal,
			WakeAt:    ev.WakeAt,
			CreatedAt: ev.At,
		}
	case EventNodeFaulted:
		st.Faults[ev.NodeID] = FaultRecord{
			NodeID:    ev.NodeID,
			FaultKind: ev.FaultKind,
			Summary:   ev.FaultSummary,
			Resources: append([]string(nil), ev.FaultResources...),
			Digest:    ev.FaultDigest,
			FaultedAt: ev.At,
		}
	case EventApprovalDecide:
		approved := false
		if ev.Approved != nil {
			approved = *ev.Approved
		}
		st.Approvals[ev.NodeID] = ApprovalRecord{
			NodeID:    ev.NodeID,
			Approved:  approved,
			Reason:    ev.Reason,
			DecidedBy: ev.DecidedBy,
			DecidedAt: ev.At,
		}
	case EventSignalReceived:
		st.Signals[ev.SignalName] = SignalRecord{
			Name:       ev.SignalName,
			Payload:    ev.SignalPayload,
			ReceivedAt: ev.At,
		}
	case EventRunPaused:
		st.PauseRequested = true
		st.PauseReason = ev.Reason
	case EventRunCanceled:
		st.CancelRequested = true
		st.CancelReason = ev.Reason
		st.Status = StatusCanceled
		st.FinishedAt = ev.At
		st.ActivePID = 0
		st.WaitingNodeID = ""
		st.WaitKind = ""
		st.WaitMessage = ""
		st.WaitSignal = ""
		st.WaitUntil = ""
	case EventRunResumed:
		st.Status = StatusRunning
		st.ResumeCount++
		st.PauseRequested = false
		st.PauseReason = ""
		st.ActivePID = ev.ActivePID
		delete(st.Waits, "__run__")
		st.FinishedAt = ""
		st.WaitingNodeID = ""
		st.WaitKind = ""
		st.WaitMessage = ""
		st.WaitSignal = ""
		st.WaitUntil = ""
	case EventRunCompleted:
		st.Status = ev.Status
		st.ActivePID = 0
		if ev.TotalCostMicros > 0 {
			st.TotalCostMicros = ev.TotalCostMicros
		}
		st.FinishedAt = ev.At
		st.WaitingNodeID = ""
		st.WaitKind = ""
		st.WaitMessage = ""
		st.WaitSignal = ""
		st.WaitUntil = ""
	}
}

func ensureStateMaps(st *RunState) {
	if st.Completed == nil {
		st.Completed = make(map[string]CompletedNode)
	}
	if st.Waits == nil {
		st.Waits = make(map[string]WaitingNode)
	}
	if st.Faults == nil {
		st.Faults = make(map[string]FaultRecord)
	}
	if st.Approvals == nil {
		st.Approvals = make(map[string]ApprovalRecord)
	}
	if st.Signals == nil {
		st.Signals = make(map[string]SignalRecord)
	}
}

func cloneValues(in map[string]eusocia.Value) map[string]eusocia.Value {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]eusocia.Value, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneRunState(st RunState) RunState {
	out := st
	out.Params = cloneValues(st.Params)
	out.Completed = make(map[string]CompletedNode, len(st.Completed))
	for k, v := range st.Completed {
		cp := v
		cp.Outputs = cloneValues(v.Outputs)
		out.Completed[k] = cp
	}
	out.Waits = make(map[string]WaitingNode, len(st.Waits))
	for k, v := range st.Waits {
		out.Waits[k] = v
	}
	out.Approvals = make(map[string]ApprovalRecord, len(st.Approvals))
	for k, v := range st.Approvals {
		out.Approvals[k] = v
	}
	out.Signals = make(map[string]SignalRecord, len(st.Signals))
	for k, v := range st.Signals {
		out.Signals[k] = v
	}
	return out
}

func newRunID() string {
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	return fmt.Sprintf("run-%s-%s", time.Now().UTC().Format("20060102T150405Z"), hex.EncodeToString(rnd[:]))
}
