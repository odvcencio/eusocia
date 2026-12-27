// Package kernel checks in-memory journal and scheduler results on request.
//
//go:generate kuda build --target=gopkg --purego --pkg=kudakernel -o ./kudakernel .
package kernel

import (
	"errors"
	"fmt"
	"slices"
	_ "unsafe" // link the journal's private in-memory reducer

	"github.com/odvcencio/eusocia/journal"
	kd "github.com/odvcencio/eusocia/kernel/kudakernel"
)

// The store API writes files. Keep this signature in sync with journal/journal.go.
//
//go:linkname applyEvent github.com/odvcencio/eusocia/journal.applyEvent
func applyEvent(*journal.RunState, journal.Event)

type ShadowConfig struct{ Enabled bool }

var ErrStale = errors.New("stale sequence or revision")
var ErrGraph = errors.New("invalid graph or budget")

var kinds = map[journal.EventKind]int32{
	journal.EventRunStarted: kd.Started, journal.EventNodeCompleted: kd.Completed,
	journal.EventNodeWaiting: kd.Waiting, journal.EventNodeFaulted: kd.Faulted,
	journal.EventApprovalDecide: kd.Approval, journal.EventSignalReceived: kd.Signal,
	journal.EventRunResumed: kd.Resumed, journal.EventRunPaused: kd.Paused,
	journal.EventRunCanceled: kd.Canceled, journal.EventRunCompleted: kd.Finished,
}
var statuses = []string{"", journal.StatusRunning, journal.StatusWaiting, journal.StatusOK, journal.StatusDomainFailed, journal.StatusInfraError, journal.StatusCanceled}

type replay struct {
	state          kd.State
	oracle         journal.RunState
	seq            uint64
	nodes, signals []string
}

// CheckJournal compares each prefix, then rebuilds both states from scratch.
func (c ShadowConfig) CheckJournal(events []journal.Event) error {
	if !c.Enabled {
		return nil
	}
	var first kd.State
	for pass := 0; pass < 2; pass++ {
		var r replay
		for i, e := range events {
			if err := r.apply(e, r.seq); err != nil {
				return fmt.Errorf("replay %d event %d seq %d: %w", pass, i, e.Seq, err)
			}
		}
		if pass == 0 {
			first = r.state
		} else if first != r.state {
			return errors.New("restart changed journal state")
		}
	}
	return nil
}

func slot(names []string, name string) int32 {
	if i := slices.Index(names, name); i >= 0 {
		return int32(i)
	}
	return int32(len(names))
}

func (r *replay) apply(e journal.Event, revision uint64) error {
	in := kd.Event{Seq: e.Seq, Revision: revision, Kind: kinds[e.Kind], RunSlot: int32(slices.Index(r.nodes, "__run__"))}
	var names *[]string
	var name string
	switch in.Kind {
	case kd.Completed, kd.Waiting, kd.Faulted, kd.Approval:
		names, name = &r.nodes, e.NodeID
		if in.Kind == kd.Completed {
			in.CostMicros = e.CostMicros
			in.Status = int32(slices.Index(statuses, e.NodeStatus))
		}
	case kd.Signal:
		names, name = &r.signals, e.SignalName
	case kd.Finished:
		in.CostMicros = e.TotalCostMicros
		in.Status = int32(slices.Index(statuses, e.Status))
	}
	if names != nil {
		in.Slot = slot(*names, name)
	}
	result := kd.Reduce(&r.state, &in)
	switch {
	case e.Seq == 0:
		return errors.New("zero sequence")
	case e.Seq == r.seq:
		if result != 0 {
			return fmt.Errorf("duplicate returned %d", result)
		}
	case e.Seq < r.seq || revision != r.seq:
		if result != -1 {
			return fmt.Errorf("stale event returned %d", result)
		}
		if err := r.compare(); err != nil {
			return err
		}
		return ErrStale
	default:
		if result != 1 {
			return fmt.Errorf("reducer returned %d for %s slot %d status %d", result, e.Kind, in.Slot, in.Status)
		}
		if names != nil && in.Slot == int32(len(*names)) {
			*names = append(*names, name)
		}
		applyEvent(&r.oracle, e)
		r.seq = e.Seq
	}
	return r.compare()
}

func bit(b bool) int32 {
	if b {
		return 1
	}
	return 0
}

func (r *replay) compare() error {
	o := &r.oracle
	want := kd.State{Seq: r.seq, Status: int32(slices.Index(statuses, o.Status)), Total: o.TotalCostMicros,
		Resumes: uint64(o.ResumeCount), Pause: bit(o.PauseRequested), Cancel: bit(o.CancelRequested)}
	if o.WaitingNodeID != "" {
		want.WaitingPlusOne = 1 + slot(r.nodes, o.WaitingNodeID)
	}
	// Compare entire membership arrays, including unused slots, so a wrong
	// node cannot hide behind matching counts.
	for i, id := range r.nodes {
		node, done := o.Completed[id]
		_, waiting := o.Waits[id]
		_, fault := o.Faults[id]
		_, approved := o.Approvals[id]
		want.Done[i], want.Waits[i], want.Faults[i], want.Approvals[i] = bit(done), bit(waiting), bit(fault), bit(approved)
		want.Statuses[i] = int32(slices.Index(statuses, node.Status))
		want.Costs[i] = node.CostMicros
	}
	for i, name := range r.signals {
		_, ok := o.Signals[name]
		want.Signals[i] = bit(ok)
	}
	counts := [5]int{}
	for i := range r.state.Done {
		counts[0] += int(r.state.Done[i])
		counts[1] += int(r.state.Waits[i])
		counts[2] += int(r.state.Faults[i])
		counts[3] += int(r.state.Approvals[i])
		counts[4] += int(r.state.Signals[i])
	}
	expected := [5]int{len(o.Completed), len(o.Waits), len(o.Faults), len(o.Approvals), len(o.Signals)}
	if counts != expected {
		return fmt.Errorf("completed/waits/faults/approvals/signals: got %v want %v", counts, expected)
	}
	if r.state != want {
		return fmt.Errorf("journal mismatch at seq %d: got %+v want %+v", r.seq, r.state, want)
	}
	return nil
}

// Node IDs are slice indices. DependsOn lists prerequisite IDs.
// Lanes and CostMicros are reservations for the current ready set.
type Node struct {
	DependsOn           []int
	Done                bool
	Lanes               int32
	CostMicros, Outcome int64
}

type Batch struct {
	IDs        []int
	Outcomes   []int64
	Lanes      int32
	CostMicros int64
	Fold       uint64
}

// CheckSchedule checks one ready set at four worker counts. The caller
// controls the reservation limits independently of the number of workers.
func (c ShadowConfig) CheckSchedule(nodes []Node, lanes int32, budget int64) (Batch, error) {
	if !c.Enabled {
		return Batch{}, nil
	}
	if len(nodes) > int(kd.MaxNodes) {
		return Batch{}, ErrGraph
	}
	g := kd.Graph{Nodes: int32(len(nodes))}
	for i, n := range nodes {
		g.Done[i], g.Lanes[i], g.Costs[i], g.Outcomes[i] = bit(n.Done), n.Lanes, n.CostMicros, n.Outcome
		for _, dep := range n.DependsOn {
			if g.Edges == kd.MaxEdges || int(int32(dep)) != dep {
				return Batch{}, ErrGraph
			}
			g.From[g.Edges], g.To[g.Edges] = int32(dep), int32(i)
			g.Edges++
		}
	}
	want, code := reference(nodes, lanes, budget)
	for _, workers := range []int32{1, 2, 4, 8} {
		var b kd.Batch
		if got := kd.Schedule(&g, &b, lanes, budget, workers); got != code {
			return Batch{}, fmt.Errorf("%d workers: scheduler returned %d want %d", workers, got, code)
		}
		if code != 0 {
			continue
		}
		if int(b.Count) != len(want.IDs) || b.ReservedLanes != want.Lanes || b.ReservedCost != want.CostMicros || b.Fold != want.Fold {
			return Batch{}, fmt.Errorf("%d workers: got count %d lanes %d cost %d fold %d want %+v", workers, b.Count, b.ReservedLanes, b.ReservedCost, b.Fold, want)
		}
		for i, id := range want.IDs {
			if int(b.IDs[i]) != id || b.Values[i] != want.Outcomes[i] {
				return Batch{}, fmt.Errorf("%d workers: mismatch at ready index %d", workers, i)
			}
		}
	}
	if code != 0 {
		return Batch{}, ErrGraph
	}
	return want, nil
}

// Use depth-first traversal independently of the kernel's indegree queue.
func reference(nodes []Node, lanes int32, budget int64) (Batch, int32) {
	var out Batch
	if lanes < 0 || budget < 0 {
		return out, -1
	}
	for i, n := range nodes {
		if n.Lanes < 1 || n.CostMicros < 0 {
			return out, -1
		}
		for _, d := range n.DependsOn {
			if d < 0 || d >= len(nodes) || d == i {
				return out, -1
			}
		}
	}
	seen := make([]byte, len(nodes))
	var visit func(int) bool
	visit = func(i int) bool {
		if seen[i] != 0 {
			return seen[i] == 2
		}
		seen[i] = 1
		for _, d := range nodes[i].DependsOn {
			if !visit(d) {
				return false
			}
		}
		seen[i] = 2
		return true
	}
	for i := range nodes {
		if !visit(i) {
			return out, -2
		}
	}
next:
	for i, n := range nodes {
		if n.Done || n.Lanes > lanes || n.CostMicros > budget {
			continue
		}
		for _, d := range n.DependsOn {
			if !nodes[d].Done {
				continue next
			}
		}
		lanes -= n.Lanes
		budget -= n.CostMicros
		out.Lanes += n.Lanes
		out.CostMicros += n.CostMicros
		out.IDs = append(out.IDs, i)
		out.Outcomes = append(out.Outcomes, n.Outcome)
		out.Fold = 31*out.Fold + uint64(n.Outcome)
	}
	return out, 0
}
