package journal

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// CurrentWaits returns the waits recorded by the run's latest attempt, oldest
// first. Waits left over from earlier attempts, such as the losing branch of a
// race, are not included because nothing is waiting on them any more.
func (st RunState) CurrentWaits() []WaitingNode {
	var out []WaitingNode
	for _, w := range st.Waits {
		if w.Attempt == st.ResumeCount {
			out = append(out, w)
		}
	}
	slices.SortFunc(out, func(a, b WaitingNode) int {
		return cmp.Or(cmp.Compare(a.CreatedAt, b.CreatedAt), cmp.Compare(a.Ref().Key(), b.Ref().Key()))
	})
	return out
}

// Decision returns the approval decision that applies to ref. A decision made
// before a step last started was about an earlier interruption, so it does not
// release the step again.
func (st RunState) Decision(ref NodeRef) (ApprovalRecord, bool) {
	rec, ok := st.Approvals[ref.Key()]
	if start, started := st.Started[ref.Key()]; started && rec.Seq < start.Seq {
		return ApprovalRecord{}, false
	}
	return rec, ok
}

// NextSignal returns the delivery of a named signal that releases ref. Inside a
// loop or for_each every round uses up one delivery, in the order they arrived.
// Anywhere else the latest delivery counts, however many steps wait for it.
func (st RunState) NextSignal(ref NodeRef, name string) (SignalRecord, bool) {
	return st.nextSignal(ref, name, nil)
}

func (st RunState) nextSignal(ref NodeRef, name string, taken map[signalUse]string) (SignalRecord, bool) {
	if !ref.Iterated() {
		sig, ok := st.Signals[name]
		return sig, ok
	}
	used := map[uint64]bool{}
	for _, c := range st.Completed {
		if c.NodeID == ref.NodeID && c.SignalSeq != 0 {
			used[c.SignalSeq] = true
		}
	}
	for _, sig := range st.Deliveries[name] {
		owner, reserved := taken[signalUse{ref.NodeID, sig.Seq}]
		if !used[sig.Seq] && (!reserved || owner == ref.Key()) {
			return sig, true
		}
	}
	return SignalRecord{}, false
}

// signalUse is one node's use of one signal delivery.
type signalUse struct {
	nodeID string
	seq    uint64
}

// TakeSignal is NextSignal for an engine that is about to act on the answer. It
// reserves the delivery for ref, so that other items asking at the same time,
// before ref's completion is on record, get another one.
func (l *RunLog) TakeSignal(ref NodeRef, name string) (SignalRecord, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_ = l.syncExternalLocked()
	sig, ok := l.state.nextSignal(ref, name, l.taken)
	if ok && ref.Iterated() {
		if l.taken == nil {
			l.taken = map[signalUse]string{}
		}
		l.taken[signalUse{ref.NodeID, sig.Seq}] = ref.Key()
	}
	return sig, ok
}

// approvable lists the undecided waits that an approval can release.
func (st RunState) approvable() []WaitingNode {
	return slices.DeleteFunc(st.CurrentWaits(), func(w WaitingNode) bool {
		_, decided := st.Decision(w.Ref())
		return decided || (w.Kind != "approve" && w.Ref().Key() != st.WaitingNodeID)
	})
}

// nextApproval picks the wait that an approval without a node ID is about: the
// one the run reports, or the oldest undecided one once that is settled.
func (st RunState) nextApproval() string {
	if st.Status != StatusWaiting {
		return ""
	}
	for _, w := range st.approvable() {
		if w.Kind == "approve" && w.Ref().Key() == st.WaitingNodeID {
			return st.WaitingNodeID
		}
	}
	for _, w := range st.approvable() {
		if w.Kind == "approve" {
			return w.Ref().Key()
		}
	}
	if st.WaitKind == "approve" {
		return st.WaitingNodeID
	}
	return ""
}

// approvalTarget resolves what a person typed, such as a label or a node ID
// without its iteration, to the instance that is waiting.
func (st RunState) approvalTarget(name string) (string, error) {
	var matches []string
	for _, w := range st.approvable() {
		key := w.Ref().Key()
		if key == name {
			return key, nil
		}
		if w.NodeID == name || strings.HasSuffix(w.NodeID, "."+name) || strings.HasSuffix(key, "."+name) {
			matches = append(matches, key)
		}
	}
	switch len(matches) {
	case 0:
		// Nothing is waiting under this name yet. Record it for later.
		return name, nil
	case 1:
		return matches[0], nil
	}
	slices.Sort(matches)
	return "", fmt.Errorf("%d approvals match %q; choose one of %s", len(matches), name, strings.Join(matches, ", "))
}

// ready reports why a wait no longer holds, if it does not.
func (st RunState) ready(w WaitingNode, now time.Time) (RecoveryReason, bool) {
	if w.WakeAt != "" {
		if wakeAt, err := time.Parse(time.RFC3339Nano, w.WakeAt); err == nil && !wakeAt.After(now) {
			return ReasonTimerDue, true
		}
	}
	if w.Kind == "approve" {
		if _, ok := st.Decision(w.Ref()); ok {
			return ReasonApprovalDecide, true
		}
	}
	if (w.Kind == "signal" || w.Kind == "pause" || w.Kind == "") && strings.TrimSpace(w.Signal) != "" {
		if _, ok := st.NextSignal(w.Ref(), w.Signal); ok {
			return ReasonSignalReceived, true
		}
	}
	return "", false
}

// Recoverable reports why a run can be resumed without a person, and the wait
// that is over, if any. active says whether an executor is working on the run.
func (st RunState) Recoverable(now time.Time, active bool) (RecoveryReason, WaitingNode, bool) {
	if active || st.CancelRequested {
		return "", WaitingNode{}, false
	}
	if st.Status == StatusWaiting {
		if st.PauseRequested || st.WaitKind == "manual_pause" {
			return "", WaitingNode{}, false
		}
		for _, w := range st.CurrentWaits() {
			if reason, ok := st.ready(w, now); ok {
				return reason, w, true
			}
		}
	}
	// The executor is gone but never recorded that it stopped.
	if (st.Status == StatusRunning || st.Status == StatusWaiting) && st.ActivePID > 0 {
		return ReasonCrashedPID, st.Waits[st.WaitingNodeID], true
	}
	return "", WaitingNode{}, false
}
