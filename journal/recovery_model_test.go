package journal

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

// Exercise every pair of interruption decisions and both completion orders
// for two signal consumers. Each subtest name identifies a replayable trace.
func TestRecoveryModel(t *testing.T) {
	for bits := range 4 {
		decisions := []bool{bits&1 != 0, bits&2 != 0, true}
		for first := range 2 {
			name := fmt.Sprintf("approve_%t_%t_then_yes/commit_%d_first", decisions[0], decisions[1], first)
			t.Run(name, func(t *testing.T) { runRecoveryTrace(t, decisions, first) })
		}
	}
}

// The model uses a pending decision, a deadline and a queue of payloads. It
// has no journal sequence numbers, attempt counters or event replay logic.
type recoveryModel struct {
	now, deadline time.Time
	wait          string
	decision      *bool
	pending       []string
	started       bool
}

func (m recoveryModel) reason() RecoveryReason {
	switch m.wait {
	case "charge":
		if m.decision != nil {
			return ReasonApprovalDecide
		}
	case "timer":
		if !m.now.Before(m.deadline) {
			return ReasonTimerDue
		}
	case "items[0]":
		if len(m.pending) > 0 {
			return ReasonSignalReceived
		}
	}
	return ""
}

func runRecoveryTrace(t *testing.T, decisions []bool, first int) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	m := recoveryModel{now: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)}
	store, err := NewStore(t.TempDir())
	must(err)
	log, err := store.CreateRun(RunMeta{RunID: "r", Now: m.now, ActivePID: 1234})
	must(err)
	charge := NodeRef{NodeID: "charge"}
	items := [2]NodeRef{{NodeID: "items", InstanceID: "items[0]"}, {NodeID: "items", InstanceID: "items[1]"}}
	check := func(action string) {
		t.Helper()
		replay, err := store.LoadState("r")
		must(err)
		compare := func(st *RunState) {
			t.Helper()
			waits := st.CurrentWaits()
			if (m.wait == "" && len(waits) != 0) || (m.wait != "" && (len(waits) != 1 || waits[0].Ref().Key() != m.wait)) {
				t.Fatalf("%s: waits %+v, want %q", action, waits, m.wait)
			}
			if rec, ok := st.Decision(charge); m.started && (ok != (m.decision != nil) || (ok && rec.Approved != *m.decision)) {
				t.Fatalf("%s: unexpected decision %+v, present=%t", action, rec, ok)
			}
			if start, ok := st.Started[charge.Key()]; ok != m.started || (ok && start.IdempotencyKey != "key") {
				t.Fatalf("%s: unexpected in-flight step %+v", action, start)
			}
			if sig, ok := st.NextSignal(items[0], "go"); ok != (len(m.pending) > 0) || (ok && sig.Payload != m.pending[0]) {
				t.Fatalf("%s: next delivery %+v, queue %v", action, sig, m.pending)
			}
			why, w, ready := st.Recoverable(m.now, false)
			if why != m.reason() || ready != (m.reason() != "") || ready && w.Ref().Key() != m.wait {
				t.Fatalf("%s: recovery %q on %q, want %q on %q", action, why, w.Ref().Key(), m.reason(), m.wait)
			}
			if _, _, ready := st.Recoverable(m.now, true); ready {
				t.Fatalf("%s: active run offered for recovery", action)
			}
		}
		log.Inspect(compare)
		compare(&replay)
	}
	restart := func() {
		var err error
		log, _, err = store.OpenRun("r")
		must(err)
		must(log.RecordRunResumed())
		m.wait = ""
	}
	must(log.RecordStarted(charge, "key"))
	m.started = true
	if why, _, ready := log.State().Recoverable(m.now, false); !ready || why != ReasonCrashedPID {
		t.Fatalf("lost worker: recovery=%q ready=%t", why, ready)
	}
	for i, approved := range decisions {
		restart()
		m.decision = nil
		check("recover interrupted step")
		must(log.RecordWaiting(charge, "approve", "", "", ""))
		must(log.RecordRunSuspended())
		m.wait = "charge"
		check("await fresh decision")
		_, err = store.RecordApproval("r", "", approved, "", "")
		must(err)
		m.decision = &approved
		check("decide")
		restart()
		check("resume after decision")
		if !approved {
			must(log.RecordCompletion(charge, Completion{Status: StatusDomainFailed, Interrupted: true}))
			must(log.RecordRunCompleted(StatusDomainFailed, 0))
			m.started = false
			check("decline")
			// A manual retry restores the unresolved interruption.
			m.started = true
		} else {
			must(log.RecordStarted(charge, "key"))
			m.decision = nil
			check("start authorized attempt")
			if i == len(decisions)-1 {
				must(log.RecordCompletion(charge, Completion{Status: StatusOK}))
				m.started = false
			}
		}
	}

	m.deadline = m.now.Add(time.Minute)
	m.wait = "timer"
	must(log.RecordNodeWaiting("timer", "pause", "", "", m.deadline.Format(time.RFC3339Nano)))
	must(log.RecordRunSuspended())
	m.now = m.deadline.Add(-time.Nanosecond)
	check("before deadline")
	m.now = m.deadline
	check("at deadline")
	restart()
	must(log.RecordCompletion(NodeRef{NodeID: "timer"}, Completion{Status: StatusOK}))
	m.wait = "items[0]"
	must(log.RecordWaiting(items[0], "signal", "", "go", ""))
	must(log.RecordRunSuspended())
	check("wait for signal")
	for _, payload := range []string{"a", "b"} {
		_, err = store.RecordSignal("r", "go", payload)
		must(err)
		m.pending = append(m.pending, payload)
		check("deliver " + payload)
	}
	restart()
	take := func(i int, want string) SignalRecord {
		t.Helper()
		got, ok := log.TakeSignal(items[i], "go")
		if !ok || got.Payload != want {
			t.Fatalf("item %d reserved %+v, want %s", i, got, want)
		}
		return got
	}
	reservations := []SignalRecord{take(0, "a"), take(1, "b")}
	must(log.RecordCompletion(items[first], Completion{Status: StatusOK, SignalSeq: reservations[first].Seq}))
	m.pending = slices.Delete(m.pending, first, first+1)
	restart() // Only the completed item keeps its delivery.
	check("recover partial consumption")
	next := take(1-first, m.pending[0])
	must(log.RecordCompletion(items[1-first], Completion{Status: StatusOK, SignalSeq: next.Seq}))
	m.pending = nil
	must(log.RecordRunCompleted(StatusOK, 0))
	check("queue exhausted")
}
