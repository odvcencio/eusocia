package kernel

import (
	"errors"
	"fmt"
	"math"
	"math/rand"
	"slices"
	"testing"

	"github.com/odvcencio/eusocia/journal"
	kd "github.com/odvcencio/eusocia/kernel/kudakernel"
)

var enabled = ShadowConfig{Enabled: true}

func TestDisabled(t *testing.T) {
	var c ShadowConfig
	if c.Enabled {
		t.Fatal("enabled by default")
	}
	if err := c.CheckJournal([]journal.Event{{}}); err != nil {
		t.Fatal(err)
	}
	if b, err := c.CheckSchedule([]Node{{}}, -1, -1); err != nil || len(b.IDs) != 0 {
		t.Fatalf("%+v %v", b, err)
	}
}

func TestJournal(t *testing.T) {
	events := []journal.Event{
		{Kind: journal.EventRunStarted},
		{Kind: journal.EventNodeWaiting, NodeID: "a"},
		{Kind: journal.EventNodeFaulted, NodeID: "a"},
		{Kind: journal.EventApprovalDecide, NodeID: "a"},
		{Kind: journal.EventApprovalDecide, NodeID: "a"},
		{Kind: journal.EventSignalReceived, SignalName: "go"},
		{Kind: journal.EventSignalReceived, SignalName: "go"},
		{Kind: journal.EventSignalReceived, SignalName: "next"},
		{Kind: journal.EventNodeCompleted, NodeID: "a", NodeStatus: journal.StatusDomainFailed, CostMicros: 12},
		{Kind: journal.EventNodeCompleted, NodeID: "b", NodeStatus: journal.StatusOK, CostMicros: 10},
		{Kind: journal.EventNodeCompleted, NodeID: "a", NodeStatus: journal.StatusOK, CostMicros: 3},
		{Kind: journal.EventRunPaused},
		{Kind: journal.EventNodeWaiting, NodeID: "b"},
		{Kind: journal.EventNodeWaiting, NodeID: "__run__"},
		{Kind: journal.EventRunResumed},
		{Kind: journal.EventRunCanceled},
		{Kind: journal.EventRunResumed},
		{Kind: journal.EventRunCompleted, Status: journal.StatusInfraError},
		{Kind: journal.EventRunCompleted, Status: journal.StatusOK, TotalCostMicros: 99},
	}
	var r replay
	for i := range events {
		events[i].Seq = uint64(i + 1)
		if err := r.apply(events[i], r.seq); err != nil {
			t.Fatal(err)
		}
		s := r.state
		switch i + 1 {
		case 9:
			if s.WaitingPlusOne != 0 || s.Waits[0] != 0 || s.Faults[0] != 0 || s.Total != 12 {
				t.Fatal("completion did not clear wait and fault")
			}
		case 11:
			if s.Total != 13 {
				t.Fatal(s.Total)
			}
		case 15:
			if s.Pause != 0 || s.Resumes != 1 || s.Waits[1] != 1 || s.Waits[2] != 0 {
				t.Fatal("incorrect resume")
			}
		case 16:
			if s.Cancel != 1 || s.Status != kd.StatusCanceled {
				t.Fatal("incorrect cancellation")
			}
		case 18:
			if s.Total != 13 || s.Cancel != 1 || s.Resumes != 2 {
				t.Fatal("incorrect final state")
			}
		case 19:
			if s.Total != 99 {
				t.Fatal(s.Total)
			}
		}
	}
	if err := enabled.CheckJournal(events); err != nil {
		t.Fatal(err)
	}
}

func TestRevision(t *testing.T) {
	var r replay
	e := journal.Event{Seq: 5, Kind: journal.EventRunResumed}
	if err := r.apply(e, 0); err != nil {
		t.Fatal(err)
	}
	before := r.state
	for _, tc := range []struct {
		seq, rev uint64
		want     error
	}{{5, 0, nil}, {3, 5, ErrStale}, {6, 4, ErrStale}} {
		e.Seq = tc.seq
		if err := r.apply(e, tc.rev); !errors.Is(err, tc.want) || r.state != before {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
	if err := enabled.CheckJournal([]journal.Event{e, e}); err != nil {
		t.Fatal(err)
	}
	for _, e := range []journal.Event{{}, {Seq: 6, Kind: "unknown"}, {Seq: 6, Kind: journal.EventRunCompleted, Status: "bad"}} {
		if err := r.apply(e, 5); err == nil || r.state != before {
			t.Fatal(e)
		}
	}
}

func TestSchedule(t *testing.T) {
	nodes := []Node{
		{Lanes: 2, CostMicros: 6, Outcome: 3},
		{Lanes: 1, CostMicros: 5, Outcome: 7},
		{Lanes: 2, CostMicros: 1, Outcome: 11},
		{Lanes: 1, CostMicros: 4, Outcome: 13},
		{DependsOn: []int{3, 0}, Lanes: 1, Outcome: 17},
	}
	b, err := enabled.CheckSchedule(nodes, 3, 10)
	if err != nil || !slices.Equal(b.IDs, []int{0, 3}) || b.CostMicros != 10 || b.Lanes != 3 || b.Fold != 106 {
		t.Fatalf("%+v %v", b, err)
	}
	nodes[0].Done = true
	nodes[3].Done = true
	b, err = enabled.CheckSchedule(nodes, 4, 6)
	if err != nil || !slices.Equal(b.IDs, []int{1, 2, 4}) || !slices.Equal(b.Outcomes, []int64{7, 11, 17}) {
		t.Fatalf("%+v %v", b, err)
	}
	nodes[1].CostMicros = math.MaxInt64
	b, err = enabled.CheckSchedule(nodes, 4, math.MaxInt64)
	if err != nil || !slices.Equal(b.IDs, []int{1, 4}) {
		t.Fatalf("%+v %v", b, err)
	}
}

func TestRejectGraph(t *testing.T) {
	for name, nodes := range map[string][]Node{
		"cycle":    {{Lanes: 1}, {Lanes: 1, DependsOn: []int{2}, Done: true}, {Lanes: 1, DependsOn: []int{1}}},
		"self":     {{Lanes: 1, DependsOn: []int{0}}},
		"missing":  {{Lanes: 1, DependsOn: []int{1}}},
		"negative": {{Lanes: 1, DependsOn: []int{-1}}},
		"cost":     {{Lanes: 1, CostMicros: -1}},
		"lanes":    {{Lanes: 0}},
		"size":     make([]Node, 65),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := enabled.CheckSchedule(nodes, 8, 10); !errors.Is(err, ErrGraph) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestBounds(t *testing.T) {
	nodes := make([]Node, 64)
	var events []journal.Event
	for i := range nodes {
		nodes[i] = Node{Lanes: 1, Outcome: int64(i)}
		events = append(events, journal.Event{Seq: uint64(i + 1), Kind: journal.EventNodeCompleted, NodeID: fmt.Sprint(i), CostMicros: 1})
	}
	if err := enabled.CheckJournal(events); err != nil {
		t.Fatal(err)
	}
	if err := enabled.CheckJournal(append(events, journal.Event{Seq: 65, Kind: journal.EventNodeWaiting, NodeID: "extra"})); err == nil {
		t.Fatal("accepted 65 nodes")
	}
	b, err := enabled.CheckSchedule(nodes, 64, 0)
	if err != nil || len(b.IDs) != 64 || b.IDs[63] != 63 {
		t.Fatal(b, err)
	}
	for i := 32; i < 64; i++ {
		nodes[i].DependsOn = []int{0, 1, 2, 3, 4, 5, 6, 7}
	}
	if b, err = enabled.CheckSchedule(nodes, 64, 0); err != nil || len(b.IDs) != 32 {
		t.Fatal(b, err)
	}
	nodes[63].DependsOn = append(nodes[63].DependsOn, 8)
	if _, err = enabled.CheckSchedule(nodes, 64, 0); !errors.Is(err, ErrGraph) {
		t.Fatal(err)
	}
}

func TestThousandDAGs(t *testing.T) {
	for seed := int64(1); seed <= 1000; seed++ {
		rng := rand.New(rand.NewSource(seed))
		nodes := make([]Node, 1+rng.Intn(24))
		order := rng.Perm(len(nodes))
		for p, id := range order {
			n := &nodes[id]
			n.Lanes = int32(1 + rng.Intn(3))
			n.CostMicros = rng.Int63n(100)
			n.Outcome = rng.Int63()
			for _, d := range order[:p] {
				if rng.Intn(5) == 0 {
					n.DependsOn = append(n.DependsOn, d)
				}
			}
		}
		events := []journal.Event{{Kind: journal.EventRunStarted}}
		for remaining := len(nodes); remaining > 0; {
			b, err := enabled.CheckSchedule(nodes, 8, 200)
			if err != nil || len(b.IDs) == 0 {
				t.Fatalf("seed %d stalled: %v", seed, err)
			}
			for _, id := range b.IDs {
				n := &nodes[id]
				name := fmt.Sprint(id)
				if rng.Intn(4) == 0 {
					events = append(events, journal.Event{Kind: journal.EventNodeWaiting, NodeID: name}, journal.Event{Kind: journal.EventRunResumed})
				}
				events = append(events, journal.Event{Kind: journal.EventNodeCompleted, NodeID: name, NodeStatus: journal.StatusOK, CostMicros: n.CostMicros})
				n.Done = true
				remaining--
			}
		}
		events = append(events, journal.Event{Kind: journal.EventRunCompleted, Status: journal.StatusOK})
		for i := range events {
			events[i].Seq = uint64(i + 1)
		}
		if err := enabled.CheckJournal(events); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
	}
}

func TestNoAllocations(t *testing.T) {
	var s kd.State
	e := kd.Event{Kind: kd.Completed}
	g := kd.Graph{Nodes: 1, Lanes: [64]int32{1}}
	var b kd.Batch
	if got := testing.AllocsPerRun(100, func() {
		e.Revision = s.Seq
		e.Seq++
		if kd.Reduce(&s, &e) != 1 || kd.Schedule(&g, &b, 1, 0, 1) != 0 {
			panic("invalid fixture")
		}
	}); got != 0 {
		t.Fatalf("%g allocations", got)
	}
}
