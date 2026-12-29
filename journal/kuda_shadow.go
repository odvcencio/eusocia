package journal

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	eusocia "github.com/odvcencio/eusocia"
	kd "github.com/odvcencio/eusocia/internal/kudajournal"
)

// ShadowRecord retains the exact committed line, including its newline and
// fields this version of Event might not know about. Revision counts accepted
// records, independent of the writer's Seq.
type ShadowRecord struct {
	RunID         string
	Seq           uint64
	Revision      uint32
	Kind          EventKind
	PayloadSHA256 [32]byte
	Raw           string
}

// ShadowReport describes a verified replay of one run's journal prefix.
// State is reconstructed from the Kuda projection. The live run is unchanged.
type ShadowReport struct {
	State      RunState
	Revisions  uint32
	MaxSeq     uint64
	ValidBytes int64
	bySeq      map[uint64][]ShadowRecord
}

// Records returns all records written with seq, in physical journal order.
func (r ShadowReport) Records(seq uint64) []ShadowRecord {
	return slices.Clone(r.bySeq[seq])
}

const (
	shadowBytes   = 16 << 20
	shadowLines   = 16384
	shadowRecords = 2048
	shadowSlots   = 4096
)

// ReplayShadow checks every accepted event against the authoritative reducer.
// It reads only journal.jsonl, without claiming, repairing or checkpointing
// the run. This diagnostic replay is bounded to 16 MiB, 16,384 physical lines,
// 2,048 events and 4,096 distinct keys (including the run-wide wait).
// A single start can supply at most 4,096 resource names. Raw completions
// must include their output map, as the journal writer always does.
func (s *Store) ReplayShadow(runID string) (ShadowReport, error) {
	if s == nil {
		return ShadowReport{}, fmt.Errorf("journal: nil store")
	}
	dir, err := s.runDir(runID)
	if err != nil {
		return ShadowReport{}, err
	}
	f, err := os.Open(filepath.Join(dir, "journal.jsonl"))
	if err != nil {
		return ShadowReport{}, fmt.Errorf("journal: open shadow %s: %w", runID, err)
	}
	defer f.Close()
	report, err := replayShadow(runID, f)
	if err != nil {
		return ShadowReport{}, fmt.Errorf("journal: shadow %s: %w", runID, err)
	}
	return report, nil
}

func replayShadow(runID string, src io.Reader) (ShadowReport, error) {
	data, err := io.ReadAll(io.LimitReader(src, shadowBytes+1))
	if err != nil {
		return ShadowReport{}, fmt.Errorf("read journal: %w", err)
	}
	if len(data) > shadowBytes || bytes.Count(data, []byte{'\n'}) > shadowLines {
		return ShadowReport{}, fmt.Errorf("journal exceeds shadow byte or line limit")
	}
	chunks, err := readJournalChunks(bytes.NewReader(data), 0)
	if err != nil {
		return ShadowReport{}, err
	}

	// Revision zero is a sentinel, so an absent reference reads a zero Event.
	p := shadowProjection{keys: make(map[string]uint32), events: []Event{{}}}
	p.intern("__run__")
	report := ShadowReport{bySeq: make(map[uint64][]ShadowRecord)}
	run := digestWords(sha256.Sum256([]byte(runID)))
	var want RunState
	for i, ch := range chunks {
		if !ch.hasNL {
			break
		}
		line := bytes.TrimSpace(ch.raw)
		if len(line) == 0 {
			report.ValidBytes = ch.end
			continue
		}
		var ev Event
		if err := json.Unmarshal(line, &ev); err != nil {
			// Let the real reader distinguish interior corruption from a
			// malformed final event left behind by an interrupted append.
			if _, _, err := applyJournalChunks(chunks[i:], &want, report.MaxSeq); err != nil {
				return ShadowReport{}, err
			}
			break
		}
		if ev.Kind == EventNodeCompleted && len(ev.Raw) != 0 && len(ev.Outputs) == 0 {
			return ShadowReport{}, fmt.Errorf("raw node output without outputs at byte %d", ch.start)
		}
		if report.Revisions >= shadowRecords {
			return ShadowReport{}, fmt.Errorf("journal exceeds %d shadow events", shadowRecords)
		}
		record := ShadowRecord{
			RunID: runID, Seq: ev.Seq, Revision: report.Revisions + 1,
			Kind: ev.Kind, PayloadSHA256: sha256.Sum256(ch.raw), Raw: string(ch.raw),
		}
		if err := p.reduce(ev, run, record); err != nil {
			return ShadowReport{}, fmt.Errorf("revision %d (seq %d): %w", record.Revision, ev.Seq, err)
		}
		applyEvent(&want, ev)
		report.State = p.snapshot()
		report.Revisions = record.Revision
		report.MaxSeq = max(report.MaxSeq, ev.Seq)
		report.ValidBytes = ch.end
		if p.state.MaxSeq != report.MaxSeq || p.state.Revision != report.Revisions || !reflect.DeepEqual(want, report.State) {
			return ShadowReport{}, fmt.Errorf("state diverged at revision %d (seq %d, kind %s)", record.Revision, ev.Seq, ev.Kind)
		}
		report.bySeq[ev.Seq] = append(report.bySeq[ev.Seq], record)
	}
	if report.State.RunID == "" {
		if report.MaxSeq == 0 {
			return ShadowReport{}, fmt.Errorf("empty journal")
		}
		report.State.RunID = runID
	}
	return report, nil
}

type shadowProjection struct {
	state    kd.State
	slots    []kd.Slot
	keys     map[string]uint32
	events   []Event
	previous [shadowRecords]uint32
}

func digestWords(d [32]byte) (words [4]uint64) {
	for i := range words {
		words[i] = binary.BigEndian.Uint64(d[i*8:])
	}
	return words
}

func (p *shadowProjection) intern(key string) uint32 {
	if id, ok := p.keys[key]; ok {
		return id
	}
	id := uint32(len(p.slots))
	if id < shadowSlots {
		p.keys[key] = id
		p.slots = append(p.slots, kd.Slot{})
	}
	return id
}

var shadowKinds = map[EventKind]uint32{
	EventRunStarted: kd.RunStarted, EventRunResumed: kd.RunResumed,
	EventRunSuspended: kd.RunSuspended, EventRunPaused: kd.RunPaused,
	EventRunCanceled: kd.RunCanceled, EventRunCompleted: kd.RunCompleted,
	EventNodeStarted: kd.NodeStarted, EventNodeStopped: kd.NodeStopped,
	EventNodeCompleted: kd.NodeCompleted, EventNodeFaulted: kd.NodeFaulted,
	EventNodeWaiting: kd.NodeWaiting, EventSignalReceived: kd.SignalReceived,
	EventApprovalDecide: kd.ApprovalDecided, EventRaceWon: kd.RaceWon,
	EventRegionAttempt: kd.RegionAttempt, EventRegionExpanded: kd.RegionExpanded,
}

var shadowStatuses = map[string]uint32{
	StatusRunning: kd.Running, StatusWaiting: kd.Waiting, StatusCanceled: kd.Canceled,
	StatusDomainFailed: kd.DomainFailed, StatusInfraError: kd.InfraError,
	StatusOK: kd.Ok, "skipped": kd.Skipped,
}

// Translate names, status spellings and variable-size data into bounded
// handles. The Kuda module owns all state transitions.
func (p *shadowProjection) reduce(ev Event, run [4]uint64, line ShadowRecord) error {
	key, status := "__run__", ev.Status
	switch ev.Kind {
	case EventNodeStarted, EventNodeStopped, EventNodeCompleted, EventNodeFaulted, EventNodeWaiting:
		key, status = ev.ref().Key(), ev.NodeStatus
	case EventRegionAttempt, EventRegionExpanded, EventRaceWon:
		key = ev.RegionID
	case EventApprovalDecide:
		key = ev.NodeID
	case EventSignalReceived:
		key = ev.SignalName
	}
	r := kd.Record{
		Run: run, Digest: digestWords(line.PayloadSHA256), Revision: line.Revision,
		Seq: ev.Seq, Kind: shadowKinds[ev.Kind], Key: p.intern(key), Status: shadowStatuses[status],
		Cost: ev.CostMicros, Total: ev.TotalCostMicros, Attempt: int64(ev.Attempt), PID: int64(ev.ActivePID),
		Owner: ev.OwnerLock, Unattended: ev.Unattended, Interrupted: ev.Interrupted,
		HasParams: ev.Params != nil, HasRunID: ev.RunID != "", HasTime: ev.At != "", HasToken: ev.Token != "",
	}
	var ids []uint32
	if ev.Kind == EventNodeStarted {
		if len(ev.Secrets) > shadowSlots {
			return fmt.Errorf("too many resource names")
		}
		for _, name := range ev.Secrets {
			ids = append(ids, p.intern(name))
		}
	}
	if code := kd.PureGoReduce(&p.state, p.slots, p.previous[:], &r, ids); code != kd.Accepted {
		if code == kd.OutOfBounds {
			return fmt.Errorf("journal exceeds %d shadow keys", shadowSlots)
		}
		return fmt.Errorf("Kuda reducer rejected record (code %d)", code)
	}
	// Decode large immutable payloads only once, even if a completion
	// survives many prefix comparisons. Keep the original WAL bytes intact.
	switch ev.Kind {
	case EventRunStarted:
		ev.Params = cloneValues(ev.Params)
	case EventNodeCompleted:
		ev.Outputs = cloneValues(ev.Outputs)
		for name, raw := range ev.Raw {
			ev.Outputs[name] = eusocia.Value{Kind: eusocia.ValueString, String: string(raw)}
		}
		ev.Raw = nil
	case EventNodeFaulted:
		ev.FaultResources = append([]string(nil), ev.FaultResources...)
	}
	p.events = append(p.events, ev)
	return nil
}

// Decode revision references without replaying any event transitions.
func (p *shadowProjection) snapshot() RunState {
	s, events := &p.state, p.events
	header := &events[s.Header]
	wait := &events[s.Wait]
	st := RunState{
		RunID: events[s.RunID].RunID, PipelineID: header.PipelineID,
		SourcePath: header.SourcePath, SemanticPlanHash: header.SemanticPlanHash,
		BindingHash: header.BindingHash, Params: events[s.Params].Params,
		Format: header.Format, OwnerLock: s.Owner, ActivePID: int(s.PID), Token: events[s.Token].Token,
		StartedAt: events[s.Started].At, UpdatedAt: events[s.Updated].At, FinishedAt: events[s.Finished].At,
		Status: events[s.Finished].Status, TotalCostMicros: s.Cost, ResumeCount: int(s.Resumes),
		PauseRequested: s.Pause != 0, PauseReason: events[s.Pause].Reason,
		CancelRequested: s.Cancel != 0, CancelReason: events[s.Cancel].Reason,
		WaitingNodeID: wait.ref().Key(), WaitKind: wait.WaitKind, WaitMessage: wait.WaitMessage,
		WaitSignal: wait.WaitSignal, WaitUntil: wait.WakeAt,
	}
	switch s.Status {
	case kd.Running:
		st.Status = StatusRunning
	case kd.Waiting:
		st.Status = StatusWaiting
	case kd.Canceled:
		st.Status = StatusCanceled
	}
	ensureStateMaps(&st)
	if s.SecretCount != 0 {
		st.Secrets = make([]string, s.SecretCount)
	}
	for key, id := range p.keys {
		r := &p.slots[id]
		if r.Secret != 0 {
			st.Secrets[r.Secret-1] = key
		}
		if r.Start != 0 {
			st.Started[key] = shadowStart(&events[r.Start], r.StartSeq)
		}
		if r.Completion != 0 {
			ev := &events[r.Completion]
			c := CompletedNode{NodeID: ev.NodeID, InstanceID: ev.InstanceID, SignalSeq: ev.SignalSeq, Status: ev.NodeStatus,
				Outputs: ev.Outputs, CostMicros: r.Cost, CompletedAt: ev.At, Seq: ev.Seq, Provisional: ev.Provisional}
			if ev.Step != nil {
				c.Step = *ev.Step
			}
			if r.Interrupted != 0 {
				start := shadowStart(&events[r.Interrupted], r.InterruptedSeq)
				c.Interrupted = &start
			}
			st.Completed[key] = c
		}
		if r.HasTry {
			st.Tries[key] = Attempts{Done: int(r.Done), CostMicros: r.TryCost}
		}
		if r.Region != 0 {
			st.RegionTries[key] = Attempts{Done: int(r.RegionDone), Base: int(r.RegionBase), CostMicros: events[r.Region].CostMicros}
		}
		if r.Winner != 0 {
			st.Races[key] = events[r.Winner].Winner
		}
		if r.Expansion != 0 {
			st.Expansions[key] = events[r.Expansion].Items
		}
		if r.Wait != 0 {
			ev := &events[r.Wait]
			st.Waits[key] = WaitingNode{NodeID: ev.NodeID, InstanceID: ev.InstanceID, Kind: ev.WaitKind,
				Message: ev.WaitMessage, Signal: ev.WaitSignal, WakeAt: ev.WakeAt, CreatedAt: ev.At, Attempt: int(r.WaitAttempt)}
		}
		if r.Fault != 0 {
			ev := &events[r.Fault]
			st.Faults[key] = FaultRecord{NodeID: ev.NodeID, FaultKind: ev.FaultKind, Summary: ev.FaultSummary,
				Resources: ev.FaultResources, Digest: ev.FaultDigest, FaultedAt: ev.At}
		}
		if r.Approval != 0 {
			ev := &events[r.Approval]
			st.Approvals[key] = ApprovalRecord{NodeID: ev.NodeID, Approved: ev.Approved != nil && *ev.Approved,
				Reason: ev.Reason, DecidedBy: ev.DecidedBy, DecidedAt: ev.At, Seq: ev.Seq}
		}
		if r.Signal != 0 {
			var records []SignalRecord
			for n := r.Signal; n != 0; n = p.previous[n-1] {
				ev := &events[n]
				records = append(records, SignalRecord{Name: ev.SignalName, Payload: ev.SignalPayload, ReceivedAt: ev.At, Seq: ev.Seq})
			}
			st.Signals[key] = records[0]
			slices.Reverse(records)
			st.Deliveries[key] = records
		}
	}
	return st
}

func shadowStart(ev *Event, seq uint64) StartedNode {
	return StartedNode{NodeID: ev.NodeID, InstanceID: ev.InstanceID, IdempotencyKey: ev.IdempotencyKey, StartedAt: ev.At, Seq: seq}
}
