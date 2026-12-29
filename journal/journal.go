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
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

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

	// EventNodeStarted is written before a step with outside effects runs, and
	// EventNodeStopped when such a step ends without a completion. A start with
	// neither a stop nor a completion was interrupted by a crash.
	EventNodeStarted EventKind = "node_started"
	EventNodeStopped EventKind = "node_stopped"
	// EventRegionExpanded fixes the items of a for_each, so a resume works
	// through the same items even if their source has changed.
	EventRegionExpanded EventKind = "region_expanded"
	// EventRunSuspended is the last event of an attempt that ends waiting.
	EventRunSuspended EventKind = "run_suspended"
	// EventRegionAttempt begins a repeated attempt at a region, and
	// EventRaceWon names the unit that decided a race. A resume continues from
	// these decisions instead of making them again.
	EventRegionAttempt EventKind = "region_attempt"
	EventRaceWon       EventKind = "race_won"
)

// FormatInstances is the journal format that records each iteration of a loop
// or for_each separately. Older journals carry no format number.
const FormatInstances = 2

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
	InstanceID string                   `json:"instance_id,omitempty"`
	NodeStatus string                   `json:"node_status,omitempty"`
	Outputs    map[string]eusocia.Value `json:"outputs,omitempty"`
	Step       *eusocia.StepDiagnostic  `json:"step,omitempty"`
	CostMicros int64                    `json:"cost_micros,omitempty"`
	// Raw holds the outputs that are not valid UTF-8, which JSON strings
	// cannot carry unchanged.
	Raw map[string][]byte `json:"raw,omitempty"`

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
	SignalSeq     uint64 `json:"signal_seq,omitempty"`

	IdempotencyKey string          `json:"idempotency_key,omitempty"`
	RegionID       string          `json:"region_id,omitempty"`
	Items          []eusocia.Value `json:"items,omitempty"`
	Format         int             `json:"format,omitempty"`
	OwnerLock      bool            `json:"owner_lock,omitempty"`
	// Attempt counts the attempts at a step or region that are over.
	Attempt     int      `json:"attempt,omitempty"`
	Winner      string   `json:"winner,omitempty"`
	Provisional bool     `json:"provisional,omitempty"`
	Interrupted bool     `json:"interrupted,omitempty"`
	Unattended  bool     `json:"unattended,omitempty"`
	Token       string   `json:"token,omitempty"`
	Secrets     []string `json:"secrets,omitempty"`

	Status          string `json:"status,omitempty"`
	TotalCostMicros int64  `json:"total_cost_micros,omitempty"`
	ActivePID       int    `json:"active_pid,omitempty"`
}

// NodeRef names one execution of a node. InstanceID differs from NodeID only
// inside a loop, for_each or region retry, where the node runs more than once:
// node "root.p.for_row.work" has instances "root.p.for_row[0].work" and so on.
type NodeRef struct {
	NodeID     string
	InstanceID string
}

// Key returns the ID that journal state is indexed by.
func (r NodeRef) Key() string {
	if r.InstanceID != "" {
		return r.InstanceID
	}
	return r.NodeID
}

// Iterated reports whether the node can run more than once in the run.
func (r NodeRef) Iterated() bool { return r.InstanceID != "" && r.InstanceID != r.NodeID }

// Iteration returns the part of the instance ID that says which item, round or
// retry it is, such as "[3]" or "[3][0]", or "" for a node that runs once.
func (r NodeRef) Iteration() string {
	if !r.Iterated() {
		return ""
	}
	var tags []byte
	node := 0
	for i := range len(r.InstanceID) {
		// Tags sit where the node ID has a dot or has ended.
		if node < len(r.NodeID) && r.InstanceID[i] == r.NodeID[node] {
			node++
			continue
		}
		tags = append(tags, r.InstanceID[i])
	}
	return string(tags)
}

func (r NodeRef) event(kind EventKind) Event {
	ev := Event{Kind: kind, At: time.Now().UTC().Format(time.RFC3339Nano), NodeID: r.NodeID}
	if r.Iterated() {
		ev.InstanceID = r.InstanceID
	}
	return ev
}

func (ev Event) ref() NodeRef { return NodeRef{NodeID: ev.NodeID, InstanceID: ev.InstanceID} }

// StartedNode is a step that began and has no recorded outcome.
type StartedNode struct {
	NodeID         string `json:"node_id"`
	InstanceID     string `json:"instance_id,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
	StartedAt      string `json:"started_at"`
	Seq            uint64 `json:"seq,omitempty"`
}

// CompletedNode captures the durable outputs and step diagnostic of a finished node.
type CompletedNode struct {
	NodeID      string                   `json:"node_id"`
	InstanceID  string                   `json:"instance_id,omitempty"`
	SignalSeq   uint64                   `json:"signal_seq,omitempty"`
	Status      string                   `json:"status"`
	Outputs     map[string]eusocia.Value `json:"outputs,omitempty"`
	Step        eusocia.StepDiagnostic   `json:"step"`
	CostMicros  int64                    `json:"cost_micros,omitempty"`
	CompletedAt string                   `json:"completed_at"`
	Seq         uint64                   `json:"seq,omitempty"`
	// Provisional marks a failure inside a region that can still be retried.
	Provisional bool `json:"provisional,omitempty"`
	// Interrupted is the start that a crash cut off, if the step was failed
	// for that reason and not run again.
	Interrupted *StartedNode `json:"interrupted,omitempty"`
}

// Attempts is the progress of a step or region that is tried more than once.
type Attempts struct {
	// Done counts the attempts that are over.
	Done int `json:"done,omitempty"`
	// Base is how many of them were made before a person last resumed the
	// failed run, which allows the full number of attempts again.
	Base int `json:"base,omitempty"`
	// CostMicros is what the attempts counted in Done have cost.
	CostMicros int64 `json:"cost_micros,omitempty"`
}

// WaitingNode records an active pause or approval wait point.
type WaitingNode struct {
	NodeID     string `json:"node_id"`
	InstanceID string `json:"instance_id,omitempty"`
	Kind       string `json:"kind"`
	Message    string `json:"message,omitempty"`
	Signal     string `json:"signal,omitempty"`
	WakeAt     string `json:"wake_at,omitempty"`
	CreatedAt  string `json:"created_at"`
	// Attempt is the run's resume count when the wait was recorded. A wait
	// from an earlier attempt that was not reached again is out of date.
	Attempt int `json:"attempt,omitempty"`
}

// Ref names the instance that is waiting.
func (w WaitingNode) Ref() NodeRef { return NodeRef{NodeID: w.NodeID, InstanceID: w.InstanceID} }

// ApprovalRecord stores an external human/policy decision for an approve node.
type ApprovalRecord struct {
	NodeID    string `json:"node_id"`
	Approved  bool   `json:"approved"`
	Reason    string `json:"reason,omitempty"`
	DecidedBy string `json:"decided_by,omitempty"`
	DecidedAt string `json:"decided_at"`
	Seq       uint64 `json:"seq,omitempty"`
}

// SignalRecord stores a named external signal payload delivered to a run.
type SignalRecord struct {
	Name       string `json:"name"`
	Payload    string `json:"payload,omitempty"`
	ReceivedAt string `json:"received_at"`
	Seq        uint64 `json:"seq,omitempty"`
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
	Started          map[string]StartedNode    `json:"started,omitempty"`
	Format           int                       `json:"format,omitempty"`
	// OwnerLock means the executing process holds the run's claim, so the
	// claim, not ActivePID, says whether the run is executing.
	OwnerLock bool `json:"owner_lock,omitempty"`

	// Expansions are replayed from the journal and left out of state.json,
	// which is rewritten on every event.
	Expansions map[string][]eusocia.Value `json:"-"`
	// Deliveries holds every signal in order, where Signals has the latest.
	Deliveries map[string][]SignalRecord `json:"deliveries,omitempty"`

	// Tries holds steps with attempts behind them and no outcome yet.
	Tries map[string]Attempts `json:"tries,omitempty"`
	// RegionTries holds the regions that are past their first attempt.
	RegionTries map[string]Attempts `json:"region_tries,omitempty"`
	// Races maps each decided race to the instance ID of its winner.
	Races map[string]string `json:"races,omitempty"`
	// Secrets names the secrets that steps of the run have used.
	Secrets []string `json:"secrets,omitempty"`
	// Token is a random name for the run that no other run shares, not even
	// one with the same ID in another directory.
	Token string `json:"token,omitempty"`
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
//
// CreateRun does not claim the run. Executors use StartRun.
func (s *Store) CreateRun(meta RunMeta) (*RunLog, error) {
	return s.createRun(meta, nil)
}

func (s *Store) createRun(meta RunMeta, release func()) (*RunLog, error) {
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
		release:     release,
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
		Format:           FormatInstances,
	})
	if err != nil {
		return nil, err
	}
	return rl, nil
}

// OpenRun replays journal.jsonl for runID and returns an append-ready RunLog
// plus the reconstructed RunState. It never changes the file: bytes after the
// last complete line may be another process's append in progress. The next
// append drops them, under the journal lock, if they turn out to be torn.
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
		if target = st.nextApproval(); target == "" {
			return RunState{}, fmt.Errorf("journal: run %s is not waiting for approval (status=%q wait_kind=%q); pass --node explicitly", runID, st.Status, st.WaitKind)
		}
	} else if target, err = st.approvalTarget(target); err != nil {
		return RunState{}, fmt.Errorf("journal: run %s: %w", runID, err)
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
	release     func()

	// file and commit are set while this handle holds the claim on the run.
	file   *os.File
	commit *committer
	// About state.json: what it covers, when and how fast it was last written,
	// how often, and whether a rewrite is scheduled.
	snapshotSeq  uint64
	snapshotAt   time.Time
	snapshotCost time.Duration
	snapshots    int
	snapshotDue  bool
	// taken holds the signal deliveries that TakeSignal has given out.
	taken map[signalUse]string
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

// Inspect calls f with the current state, including what other processes have
// just appended. State copies all of it, which adds up when every step asks. f
// must not change or keep the state, or use l.
func (l *RunLog) Inspect(f func(*RunState)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_ = l.syncExternalLocked()
	f(&l.state)
}

// Observe applies new journal entries and reads the current state under the
// log lock. Unlike Inspect it reports read failures instead of serving stale
// data. The callback must not mutate or retain state or call methods on l.
func (l *RunLog) Observe(f func(*RunState)) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.syncExternalLocked(); err != nil {
		return err
	}
	f(&l.state)
	return nil
}

// RecordNodeCompleted appends a completed node outcome to the WAL.
func (l *RunLog) RecordNodeCompleted(nodeID, status string, outputs map[string]eusocia.Value, step eusocia.StepDiagnostic, costMicros int64) error {
	return l.RecordCompletion(NodeRef{NodeID: nodeID}, Completion{Status: status, Outputs: outputs, Step: step, CostMicros: costMicros})
}

// Completion is the outcome of one node instance.
type Completion struct {
	Status  string
	Outputs map[string]eusocia.Value
	Step    eusocia.StepDiagnostic
	// CostMicros is the cost of all attempts at the instance.
	CostMicros int64
	// SignalSeq names the signal delivery that the instance used up, if any.
	SignalSeq uint64
	// Provisional says that an enclosing region may still be retried.
	Provisional bool
	// Interrupted says that the step was not run again after a crash.
	Interrupted bool
}

// RecordCompletion appends the outcome of one node instance.
func (l *RunLog) RecordCompletion(ref NodeRef, c Completion) error {
	ev := ref.event(EventNodeCompleted)
	ev.NodeStatus = c.Status
	ev.Outputs = cloneValues(c.Outputs)
	ev.Step = &c.Step
	ev.CostMicros = c.CostMicros
	ev.SignalSeq = c.SignalSeq
	ev.Provisional = c.Provisional
	ev.Interrupted = c.Interrupted
	for name, v := range c.Outputs {
		if v.Kind == eusocia.ValueString && !utf8.ValidString(v.String) {
			if ev.Raw == nil {
				ev.Raw = map[string][]byte{}
			}
			ev.Raw[name] = []byte(v.String)
		}
	}
	return l.appendEvent(ev)
}

// RecordStarted appends the start of a step that has outside effects. Callers
// must not run the step if it fails. secrets names the secrets that the run has
// used and not recorded yet.
func (l *RunLog) RecordStarted(ref NodeRef, idempotencyKey string, secrets ...string) error {
	ev := ref.event(EventNodeStarted)
	ev.IdempotencyKey = idempotencyKey
	ev.Secrets = secrets
	return l.appendEvent(ev)
}

// RecordStopped closes a start whose step has no outcome yet, for example
// because it was canceled or is about to be retried. attempts and costMicros
// cover everything the instance has tried so far.
func (l *RunLog) RecordStopped(ref NodeRef, status string, attempts int, costMicros int64) error {
	ev := ref.event(EventNodeStopped)
	ev.NodeStatus = status
	ev.Attempt = attempts
	ev.CostMicros = costMicros
	return l.appendEvent(ev)
}

// InFlight reports whether a step has started and has no recorded end.
func (l *RunLog) InFlight(ref NodeRef) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.state.Started[ref.Key()]
	return ok
}

// RecordRegionAttempt begins another attempt at a region. attempts counts the
// earlier ones, and costMicros is what they cost.
func (l *RunLog) RecordRegionAttempt(regionID string, attempts int, costMicros int64) error {
	return l.appendEvent(Event{Kind: EventRegionAttempt, RegionID: regionID, Attempt: attempts, CostMicros: costMicros})
}

// RecordRaceWon settles a race for good.
func (l *RunLog) RecordRaceWon(regionID, winner string) error {
	return l.appendEvent(Event{Kind: EventRaceWon, RegionID: regionID, Winner: winner})
}

// RecordExpansion appends the items that a for_each will work through.
func (l *RunLog) RecordExpansion(regionID string, items []eusocia.Value) error {
	return l.appendEvent(Event{Kind: EventRegionExpanded, RegionID: regionID, Items: items})
}

// RecordRunSuspended marks the end of an attempt that stopped to wait.
func (l *RunLog) RecordRunSuspended() error {
	return l.appendEvent(Event{Kind: EventRunSuspended})
}

// RecordNodeWaiting appends an active wait point (approve, pause, signal, or timer).
func (l *RunLog) RecordNodeWaiting(nodeID, kind, message, signal, wakeAt string) error {
	return l.RecordWaiting(NodeRef{NodeID: nodeID}, kind, message, signal, wakeAt)
}

// RecordWaiting appends the wait point of one node instance.
func (l *RunLog) RecordWaiting(ref NodeRef, kind, message, signal, wakeAt string) error {
	ev := ref.event(EventNodeWaiting)
	ev.WaitKind = kind
	ev.WaitMessage = message
	ev.WaitSignal = signal
	ev.WakeAt = wakeAt
	return l.appendEvent(ev)
}

// RecordNodeFaulted appends a typed fault trap record for nodeID (e.g. a
// worker scope_fault escalation) so a conductor can patch and resume.
func (l *RunLog) RecordNodeFaulted(nodeID, faultKind, summary string, resources []string, digest string) error {
	return l.RecordFaulted(NodeRef{NodeID: nodeID}, faultKind, summary, resources, digest)
}

// RecordFaulted appends the fault trap record of one node instance.
func (l *RunLog) RecordFaulted(ref NodeRef, faultKind, summary string, resources []string, digest string) error {
	ev := ref.event(EventNodeFaulted)
	ev.FaultKind = faultKind
	ev.FaultSummary = summary
	ev.FaultResources = append([]string(nil), resources...)
	ev.FaultDigest = digest
	return l.appendEvent(ev)
}

// RecordRunResumed marks a resumed execution attempt in the WAL.
func (l *RunLog) RecordRunResumed() error {
	return l.RecordRunResumedWithPID(0)
}

// RecordRunResumedWithPID marks a resumed execution attempt in the WAL and
// records the PID of the newly active process.
func (l *RunLog) RecordRunResumedWithPID(pid int) error {
	return l.RecordResumed(pid, false)
}

// RecordResumed marks a resumed execution attempt. An unattended one, which no
// person asked for, leaves a pause request in force.
func (l *RunLog) RecordResumed(pid int, unattended bool) error {
	return l.appendEvent(Event{Kind: EventRunResumed, ActivePID: pid, Unattended: unattended})
}

// PollControl syncs any externally appended journal events and reports the
// current pause/cancel requests for this run.
func (l *RunLog) PollControl() (pauseRequested bool, pauseReason string, cancelRequested bool, cancelReason string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_ = l.syncExternalLocked()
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

// syncExternalLocked applies events that other handles appended. It returns an
// error when the journal holds a damaged line that is followed by more events.
func (l *RunLog) syncExternalLocked() error {
	info, err := os.Stat(l.journalPath)
	if errors.Is(err, os.ErrNotExist) && l.lastSize == 0 {
		return nil
	}
	if err != nil {
		return fmt.Errorf("journal: stat %s: %w", l.journalPath, err)
	}
	if info.Size() == l.lastSize {
		return nil
	}
	if info.Size() < l.lastSize {
		// File shrank (e.g. an external rewrite): the tail offset is stale,
		// so fall back to a full replay.
		state, seq, validEnd, err := replayJournalFile(l.journalPath)
		if err != nil {
			return err
		}
		l.state = state
		l.nextSeq = seq
		l.lastSize = validEnd
		return nil
	}
	// Incremental path: read only bytes appended since lastSize instead of
	// replaying the entire journal on every PollControl tick.
	f, err := os.Open(l.journalPath)
	if err != nil {
		return fmt.Errorf("journal: open %s: %w", l.journalPath, err)
	}
	defer f.Close()
	if _, err := f.Seek(l.lastSize, io.SeekStart); err != nil {
		return fmt.Errorf("journal: seek %s: %w", l.journalPath, err)
	}
	chunks, err := readJournalChunks(f, l.lastSize)
	if err != nil {
		return fmt.Errorf("journal: read %s: %w", l.journalPath, err)
	}
	work := cloneRunState(l.state)
	validEnd, seq, err := applyJournalChunks(chunks, &work, l.nextSeq)
	if err != nil {
		return err
	}
	l.state = work
	l.nextSeq = seq
	l.lastSize = validEnd
	return nil
}

func (l *RunLog) appendEvent(ev Event) error {
	l.mu.Lock()
	seq, commit, err := l.appendLocked(ev)
	l.mu.Unlock()
	if err == nil && commit != nil && ev.Kind == EventNodeStarted {
		return commit.wait(seq)
	}
	return err
}

func (l *RunLog) appendLocked(ev Event) (uint64, *committer, error) {
	unlock, err := lockJournalFile(l.journalPath)
	if err != nil {
		return 0, nil, err
	}
	defer unlock()

	if l.release != nil && l.file == nil {
		if err := l.openForOwner(); err != nil {
			return 0, nil, err
		}
	}
	if l.commit != nil {
		if err := l.commit.failure(); err != nil {
			return 0, nil, err
		}
	}
	if err := l.syncExternalLocked(); err != nil {
		return 0, nil, fmt.Errorf("journal: refuse to append: %w", err)
	}
	if err := l.dropTornTail(); err != nil {
		return 0, nil, err
	}

	if ev.At == "" {
		ev.At = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if ev.Kind == EventRunStarted || ev.Kind == EventRunResumed {
		ev.OwnerLock = l.release != nil
		if l.state.Token == "" {
			ev.Token = randomHex(12)
		}
	}
	ev.Seq = l.nextSeq + 1
	line, err := json.Marshal(ev)
	if err != nil {
		return 0, nil, fmt.Errorf("journal: marshal event %s: %w", ev.Kind, err)
	}
	line = append(line, '\n')
	if err := l.write(line, ev.Seq); err != nil {
		return 0, nil, err
	}
	l.nextSeq = ev.Seq
	l.lastSize += int64(len(line))
	applyEvent(&l.state, ev)

	if l.commit == nil {
		return ev.Seq, nil, l.writeStateLocked(true)
	}
	switch ev.Kind {
	case EventRunStarted, EventRunResumed, EventRunSuspended, EventRunCompleted, EventRunPaused, EventRunCanceled:
		if err := l.commit.wait(ev.Seq); err != nil {
			return 0, nil, err
		}
		return ev.Seq, l.commit, l.writeStateLocked(true)
	}
	l.snapshotSoon()
	return ev.Seq, l.commit, nil
}

// write appends one line. The owner of the run leaves syncing to its committer.
func (l *RunLog) write(line []byte, seq uint64) error {
	if l.file != nil {
		if _, err := l.file.Write(line); err != nil {
			return fmt.Errorf("journal: write %s: %w", l.journalPath, err)
		}
		l.commit.wrote(seq)
		return nil
	}
	f, err := os.OpenFile(l.journalPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("journal: open %s: %w", l.journalPath, err)
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return fmt.Errorf("journal: write %s: %w", l.journalPath, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("journal: sync %s: %w", l.journalPath, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("journal: close %s: %w", l.journalPath, err)
	}
	return nil
}

// dropTornTail cuts off bytes that are not a complete event. Appends happen only
// under the journal lock, which the caller holds, so they are what a crashed
// writer left and not a write in progress. The next line must not be glued to
// them.
func (l *RunLog) dropTornTail() error {
	info, err := os.Stat(l.journalPath)
	if err != nil || info.Size() <= l.lastSize {
		return nil
	}
	f, err := os.OpenFile(l.journalPath, os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("journal: open journal to drop torn tail %s: %w", l.journalPath, err)
	}
	if err := f.Truncate(l.lastSize); err != nil {
		_ = f.Close()
		return fmt.Errorf("journal: truncate torn tail %s: %w", l.journalPath, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("journal: sync torn tail truncation %s: %w", l.journalPath, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("journal: close journal %s: %w", l.journalPath, err)
	}
	return nil
}

// writeStateLocked replaces state.json. A snapshot that is not durable may be
// lost in a power failure, which ClaimRun repairs.
func (l *RunLog) writeStateLocked(durable bool) error {
	begin := time.Now()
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
	if durable {
		if err := tmpFile.Sync(); err != nil {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
			return fmt.Errorf("journal: sync state tmp: %w", err)
		}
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
	l.snapshots++
	l.snapshotSeq = l.nextSeq
	l.snapshotAt = time.Now()
	l.snapshotCost = l.snapshotAt.Sub(begin)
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

	var state RunState
	ensureStateMaps(&state)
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

// replaceCost sets what one instance has cost so far. Later records of the same
// instance include the earlier ones, so they must not be added up.
func (st *RunState) replaceCost(key string, micros int64) {
	st.TotalCostMicros += micros - st.Completed[key].CostMicros - st.Tries[key].CostMicros
}

// retryFailures reopens what failed in a run that is resumed after it ended.
// The failures of a run that was only cut off stand: the run has already acted
// on them.
func (st *RunState) retryFailures(resumed Event) {
	for key, c := range st.Completed {
		if c.Status == StatusOK || c.Status == "skipped" {
			continue
		}
		delete(st.Completed, key)
		if c.CostMicros != 0 {
			st.Tries[key] = Attempts{CostMicros: c.CostMicros}
		}
		if c.Interrupted != nil {
			// Whether this step took effect is still unknown. A decision not to
			// repeat it was about the last resume, not this one.
			start := *c.Interrupted
			start.Seq = resumed.Seq
			st.Started[key] = start
		}
	}
	for key, t := range st.Tries {
		st.Tries[key] = Attempts{CostMicros: t.CostMicros}
	}
	for id, t := range st.RegionTries {
		t.Base = t.Done
		st.RegionTries[id] = t
	}
}

func applyEvent(st *RunState, ev Event) {
	ensureStateMaps(st)
	if ev.Token != "" {
		st.Token = ev.Token
	}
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
		st.OwnerLock = ev.OwnerLock
		st.Format = ev.Format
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
		key := ev.ref().Key()
		outputs := cloneValues(ev.Outputs)
		for name, raw := range ev.Raw {
			outputs[name] = eusocia.Value{Kind: eusocia.ValueString, String: string(raw)}
		}
		var interrupted *StartedNode
		if start, ok := st.Started[key]; ok && ev.Interrupted {
			interrupted = &start
		}
		st.replaceCost(key, ev.CostMicros)
		st.Completed[key] = CompletedNode{
			NodeID:      ev.NodeID,
			InstanceID:  ev.InstanceID,
			SignalSeq:   ev.SignalSeq,
			Status:      ev.NodeStatus,
			Outputs:     outputs,
			Step:        step,
			CostMicros:  ev.CostMicros,
			CompletedAt: ev.At,
			Seq:         ev.Seq,
			Provisional: ev.Provisional,
			Interrupted: interrupted,
		}
		delete(st.Tries, key)
		delete(st.Waits, key)
		delete(st.Faults, key)
		delete(st.Started, key)
		if st.WaitingNodeID == key {
			st.WaitingNodeID = ""
			st.WaitKind = ""
			st.WaitMessage = ""
			st.WaitSignal = ""
			st.WaitUntil = ""
		}
	case EventNodeStarted:
		st.Started[ev.ref().Key()] = StartedNode{
			NodeID:         ev.NodeID,
			InstanceID:     ev.InstanceID,
			IdempotencyKey: ev.IdempotencyKey,
			StartedAt:      ev.At,
			Seq:            ev.Seq,
		}
		for _, name := range ev.Secrets {
			if !slices.Contains(st.Secrets, name) {
				st.Secrets = append(slices.Clip(st.Secrets), name)
			}
		}
	case EventNodeStopped:
		key := ev.ref().Key()
		delete(st.Started, key)
		st.replaceCost(key, ev.CostMicros)
		st.Tries[key] = Attempts{Done: ev.Attempt, CostMicros: ev.CostMicros}
	case EventRegionAttempt:
		st.RegionTries[ev.RegionID] = Attempts{Done: ev.Attempt, Base: st.RegionTries[ev.RegionID].Base, CostMicros: ev.CostMicros}
	case EventRaceWon:
		st.Races[ev.RegionID] = ev.Winner
	case EventRegionExpanded:
		st.Expansions[ev.RegionID] = ev.Items
	case EventNodeWaiting:
		key := ev.ref().Key()
		if !st.CancelRequested {
			st.Status = StatusWaiting
			st.WaitingNodeID = key
			st.WaitKind = ev.WaitKind
			st.WaitMessage = ev.WaitMessage
			st.WaitSignal = ev.WaitSignal
			st.WaitUntil = ev.WakeAt
		}
		if !st.OwnerLock {
			// Older writers record no suspension, so the wait has to stand in
			// for it. Claimed runs can still be executing other steps.
			st.ActivePID = 0
		}
		st.Waits[key] = WaitingNode{
			NodeID:     ev.NodeID,
			InstanceID: ev.InstanceID,
			Kind:       ev.WaitKind,
			Message:    ev.WaitMessage,
			Signal:     ev.WaitSignal,
			WakeAt:     ev.WakeAt,
			CreatedAt:  ev.At,
			Attempt:    st.ResumeCount,
		}
	case EventRunSuspended:
		// A run that was stopped while it was suspending stays stopped.
		if !st.CancelRequested {
			st.Status = StatusWaiting
		}
		st.ActivePID = 0
	case EventNodeFaulted:
		st.Faults[ev.ref().Key()] = FaultRecord{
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
			Seq:       ev.Seq,
		}
	case EventSignalReceived:
		sig := SignalRecord{
			Name:       ev.SignalName,
			Payload:    ev.SignalPayload,
			ReceivedAt: ev.At,
			Seq:        ev.Seq,
		}
		st.Signals[ev.SignalName] = sig
		st.Deliveries[ev.SignalName] = append(st.Deliveries[ev.SignalName], sig)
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
		if st.Status == StatusDomainFailed || st.Status == StatusInfraError {
			st.retryFailures(ev)
		}
		st.Status = StatusRunning
		st.ResumeCount++
		if !ev.Unattended {
			st.PauseRequested = false
			st.PauseReason = ""
		}
		st.ActivePID = ev.ActivePID
		st.OwnerLock = ev.OwnerLock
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
	if st.Started == nil {
		st.Started = make(map[string]StartedNode)
	}
	if st.Expansions == nil {
		st.Expansions = make(map[string][]eusocia.Value)
	}
	if st.Deliveries == nil {
		st.Deliveries = make(map[string][]SignalRecord)
	}
	if st.Tries == nil {
		st.Tries = make(map[string]Attempts)
	}
	if st.RegionTries == nil {
		st.RegionTries = make(map[string]Attempts)
	}
	if st.Races == nil {
		st.Races = make(map[string]string)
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
	// Entries of the remaining maps are replaced, never edited in place, and
	// Deliveries only grows, so copying the maps themselves is enough.
	out.Waits = cloneMap(st.Waits)
	out.Faults = cloneMap(st.Faults)
	out.Approvals = cloneMap(st.Approvals)
	out.Signals = cloneMap(st.Signals)
	out.Started = cloneMap(st.Started)
	out.Expansions = cloneMap(st.Expansions)
	out.Tries = cloneMap(st.Tries)
	out.RegionTries = cloneMap(st.RegionTries)
	out.Races = cloneMap(st.Races)
	out.Secrets = slices.Clip(st.Secrets)
	out.Deliveries = make(map[string][]SignalRecord, len(st.Deliveries))
	for name, sigs := range st.Deliveries {
		out.Deliveries[name] = slices.Clip(sigs)
	}
	return out
}

func cloneMap[V any](in map[string]V) map[string]V {
	out := make(map[string]V, len(in))
	maps.Copy(out, in)
	return out
}

func newRunID() string {
	return fmt.Sprintf("run-%s-%s", time.Now().UTC().Format("20060102T150405Z"), randomHex(4))
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
