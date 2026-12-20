package local

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/journal"
)

const statusWaiting = "waiting"

// Resume resumes a previously paused, suspended, or interrupted durable execution
// runID from its WAL journal without re-running already-completed nodes.
func (e *Executor) Resume(ctx context.Context, runID string, plan eusocia.Plan, rt eusocia.Runtime) (eusocia.Receipt, error) {
	var opts LocalOptions
	if e != nil {
		opts = e.opts
	}
	opts.ResumeRunID = strings.TrimSpace(runID)
	if opts.ResumeRunID == "" {
		return eusocia.Receipt{TargetID: TargetID}, fmt.Errorf("local-shell: resume: run id is required")
	}
	resumedExec := &Executor{opts: opts}
	return resumedExec.Execute(ctx, plan, rt)
}

func resolveRunsDir(rt eusocia.Runtime, opts LocalOptions) string {
	if s := strings.TrimSpace(rt.RunsDir); s != "" {
		return s
	}
	if s := strings.TrimSpace(opts.RunsDir); s != "" {
		return s
	}
	if s := strings.TrimSpace(rt.WorkDir); s != "" {
		return filepath.Join(s, ".eusocia", "runs")
	}
	return ""
}

func (st *execState) nowTime() time.Time {
	if st != nil && st.opts.Now != nil {
		return st.opts.Now().UTC()
	}
	return time.Now().UTC()
}

func (st *execState) noteWait(nodeID, kind, message, signal, wakeAt string) error {
	if st == nil {
		return nil
	}
	if kind == "manual_pause" {
		if wn, _, _, _ := st.currentWait(); wn != "" && wn != nodeID {
			return nil
		}
	}
	var persistErr error
	if st.runLog != nil {
		persistErr = st.runLog.RecordNodeWaiting(nodeID, kind, message, signal, wakeAt)
	}
	st.mu.Lock()
	if st.waitNodeID == "" {
		st.waitNodeID = nodeID
		st.waitKind = kind
		st.waitSignal = signal
		st.waitUntil = wakeAt
	}
	st.mu.Unlock()
	return persistErr
}

func (st *execState) currentWait() (nodeID, kind, signal, until string) {
	if st == nil {
		return "", "", "", ""
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.waitNodeID, st.waitKind, st.waitSignal, st.waitUntil
}

// lookupApproval returns an approval decision for node from the live
// journal state (polled for externally recorded events) unioned with the
// replay snapshot taken at resume time. Live state takes precedence.
func (st *execState) lookupApproval(node *eusocia.Node) (journal.ApprovalRecord, bool) {
	if st == nil || node == nil {
		return journal.ApprovalRecord{}, false
	}
	if st.runLog != nil {
		st.runLog.PollControl()
		live := st.runLog.State()
		if rec, ok := live.Approvals[node.ID]; ok {
			return rec, true
		}
		if node.Label != "" {
			if rec, ok := live.Approvals[node.Label]; ok {
				return rec, true
			}
		}
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if rec, ok := st.replayState.Approvals[node.ID]; ok {
		return rec, true
	}
	if node.Label != "" {
		if rec, ok := st.replayState.Approvals[node.Label]; ok {
			return rec, true
		}
	}
	return journal.ApprovalRecord{}, false
}

// lookupSignal returns a recorded signal from the live journal state
// unioned with the replay snapshot.
func (st *execState) lookupSignal(name string) (journal.SignalRecord, bool) {
	if st == nil {
		return journal.SignalRecord{}, false
	}
	if st.runLog != nil {
		st.runLog.PollControl()
		live := st.runLog.State()
		if sig, ok := live.Signals[name]; ok {
			return sig, true
		}
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	sig, ok := st.replayState.Signals[name]
	return sig, ok
}

// lookupWait returns a persisted wait for nodeID from the live journal
// state unioned with the replay snapshot.
func (st *execState) lookupWait(nodeID string) (journal.WaitingNode, bool) {
	if st == nil {
		return journal.WaitingNode{}, false
	}
	if st.runLog != nil {
		st.runLog.PollControl()
		live := st.runLog.State()
		if wait, ok := live.Waits[nodeID]; ok {
			return wait, true
		}
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	wait, ok := st.replayState.Waits[nodeID]
	return wait, ok
}

func (st *execState) checkControl(ctx context.Context) (string, bool) {
	if ctx != nil && ctx.Err() != nil {
		return statusCanceled, true
	}
	if st != nil && st.runLog != nil {
		pauseReq, pauseReason, cancelReq, _ := st.runLog.PollControl()
		if cancelReq {
			return statusCanceled, true
		}
		if pauseReq {
			// Do not overwrite an active node wait (approve/pause) with the
			// run-level manual_pause pointer.
			preserveWait := false
			if wn, _, _, _ := st.currentWait(); wn != "" && wn != "__run__" {
				preserveWait = true
			}
			if !preserveWait {
				if live := st.runLog.State(); live.WaitingNodeID != "" && live.WaitingNodeID != "__run__" {
					preserveWait = true
				}
			}
			if !preserveWait {
				if wn, _, _, _ := st.currentWait(); wn == "" {
					st.noteWait("__run__", "manual_pause", pauseReason, "", "")
				}
			}
			return statusWaiting, true
		}
	}
	return "", false
}

func (st *execState) tryReplayNode(node *eusocia.Node) (string, bool) {
	if st == nil || !st.isResuming || node == nil {
		return "", false
	}
	st.mu.Lock()
	comp, ok := st.replayState.Completed[node.ID]
	st.mu.Unlock()
	if !ok {
		return "", false
	}
	if comp.Status != statusOK && comp.Status != statusSkipped {
		return "", false
	}
	// A scope-only cell/container wrapping child steps has no inline command and
	// must re-instantiate its ephemeral sandbox in case uncompleted child nodes remain.
	kind := kindName(node)
	if kind == "cell" || kind == "container" {
		if _, hasCmd := configExprOf(node, "command"); !hasCmd {
			if _, hasArgv := configExprOf(node, "argv"); !hasArgv {
				return "", false
			}
		}
	}

	if len(comp.Outputs) > 0 {
		st.storeNodeOutputs(node.ID, comp.Outputs, comp.Status)
	} else {
		st.setNodeStatus(node.ID, comp.Status)
	}
	step := comp.Step
	if step.NodeID == "" {
		step.NodeID = node.ID
		step.Kind = kind
		step.Status = comp.Status
	}
	st.recordStep(step)
	st.addCost(comp.CostMicros)
	return comp.Status, true
}

func (st *execState) journalNodeCompletion(node *eusocia.Node, resStatus string, resOutputs map[string]eusocia.Value, costMicros int64) {
	if st == nil || st.runLog == nil || node == nil {
		return
	}
	if resStatus != statusOK && resStatus != statusSkipped && resStatus != statusDomain {
		return
	}
	var lastStep eusocia.StepDiagnostic
	st.mu.Lock()
	for i := len(st.steps) - 1; i >= 0; i-- {
		if st.steps[i].NodeID == node.ID {
			lastStep = st.steps[i]
			break
		}
	}
	st.mu.Unlock()
	_ = st.runLog.RecordNodeCompleted(node.ID, resStatus, resOutputs, lastStep, costMicros)
}

func execApproveNode(node *eusocia.Node, ec evalCtx) nodeResult {
	st := ec.st
	msg, _, _ := ec.attrString(node, "message")

	rec, decided := st.lookupApproval(node)

	if decided {
		outputs := map[string]eusocia.Value{
			"ok":         boolVal(rec.Approved),
			"approved":   boolVal(rec.Approved),
			"reason":     strVal(rec.Reason),
			"decided_by": strVal(rec.DecidedBy),
			"evidence":   strVal(rec.Reason),
		}
		if rec.Approved {
			return nodeResult{status: statusOK, outputs: outputs}
		}
		return nodeResult{status: statusDomain, outputs: outputs}
	}

	st.noteWait(node.ID, "approve", msg, "", "")
	return nodeResult{
		status: statusWaiting,
		outputs: map[string]eusocia.Value{
			"ok":       boolVal(false),
			"approved": boolVal(false),
		},
	}
}

func execSubscribeNode(node *eusocia.Node, ec evalCtx) nodeResult {
	st := ec.st
	if st == nil || st.ir == nil {
		return infraResult(fmt.Errorf("subscribe: execution state is required"))
	}

	source, present, err := ec.attrString(node, "run")
	if err != nil {
		return infraResult(fmt.Errorf("subscribe: read run: %w", err))
	}
	if !present {
		return infraResult(fmt.Errorf("subscribe: run is required"))
	}
	if source == st.runID {
		return infraResult(fmt.Errorf("subscribe: cannot subscribe to the current run"))
	}

	sourceNode, hasNode, err := ec.attrString(node, "node")
	if err != nil {
		return infraResult(fmt.Errorf("subscribe: read node: %w", err))
	}
	if hasNode && sourceNode == "" {
		return infraResult(fmt.Errorf("subscribe: empty source node"))
	}
	if st.runLog == nil {
		return infraResult(fmt.Errorf("subscribe: durable journal required"))
	}
	signal := journal.SubscriptionKey(source, sourceNode)
	if prior, ok := st.replayState.Waits[node.ID]; ok {
		if prior.Kind != "subscribe" || prior.Signal != signal {
			return infraResult(fmt.Errorf("subscribe: prior wait for node %q does not match this subscription", node.ID))
		}
	}

	runsDir := resolveRunsDir(st.rt, st.opts)
	if strings.TrimSpace(runsDir) == "" {
		return infraResult(fmt.Errorf("subscribe: local runs directory is required"))
	}
	store, err := journal.NewStore(runsDir)
	if err != nil {
		return infraResult(fmt.Errorf("subscribe: open runs store: %w", err))
	}

	ready, err := journal.SubscriptionReady(store, source, sourceNode)
	if err != nil {
		return infraResult(fmt.Errorf("subscribe: check source readiness: %w", err))
	}
	if ready {
		return nodeResult{
			status: statusOK,
			outputs: map[string]eusocia.Value{
				"ok":      boolVal(true),
				"run_id":  strVal(source),
				"node_id": strVal(sourceNode),
				"payload": strVal(source),
			},
		}
	}

	if err := st.noteWait(node.ID, "subscribe", "", signal, ""); err != nil {
		return infraResult(fmt.Errorf("subscribe: persist wait: %w", err))
	}
	if err := journal.RegisterSubscription(store, st.runLog.State(), source, sourceNode, st.ir.Metadata.SourceDigest); err != nil {
		return infraResult(fmt.Errorf("subscribe: register service link: %w", err))
	}
	return nodeResult{
		status: statusWaiting,
		outputs: map[string]eusocia.Value{
			"ok":      boolVal(false),
			"run_id":  strVal(source),
			"node_id": strVal(sourceNode),
			"payload": strVal(source),
		},
	}
}

func execPauseNode(node *eusocia.Node, ec evalCtx) nodeResult {
	st := ec.st
	msg, _, _ := ec.attrString(node, "message")
	sigName, _, _ := ec.attrString(node, "signal")

	if strings.TrimSpace(sigName) != "" {
		if sig, received := st.lookupSignal(sigName); received {
			return nodeResult{
				status: statusOK,
				outputs: map[string]eusocia.Value{
					"ok":         boolVal(true),
					"payload":    strVal(sig.Payload),
					"resumed_by": strVal("signal"),
					"evidence":   strVal(sig.Payload),
				},
			}
		}
		st.noteWait(node.ID, "pause", msg, sigName, "")
		return nodeResult{
			status:  statusWaiting,
			outputs: map[string]eusocia.Value{"ok": boolVal(false)},
		}
	}

	wakeAt, hasTimer, err := resolvePauseWakeTime(node, ec)
	if err != nil {
		return infraResult(fmt.Errorf("local-shell: pause %q: %w", node.ID, err))
	}
	if hasTimer {
		now := st.nowTime()
		if !now.Before(wakeAt) {
			return nodeResult{
				status: statusOK,
				outputs: map[string]eusocia.Value{
					"ok":         boolVal(true),
					"resumed_by": strVal("timer"),
					"evidence":   strVal(wakeAt.UTC().Format(time.RFC3339Nano)),
				},
			}
		}
		wakeStr := wakeAt.UTC().Format(time.RFC3339Nano)
		st.noteWait(node.ID, "pause", msg, "", wakeStr)
		return nodeResult{
			status:  statusWaiting,
			outputs: map[string]eusocia.Value{"ok": boolVal(false)},
		}
	}

	_, previouslyPaused := st.lookupWait(node.ID)
	st.mu.Lock()
	resuming := st.isResuming
	st.mu.Unlock()
	if resuming && previouslyPaused {
		return nodeResult{
			status: statusOK,
			outputs: map[string]eusocia.Value{
				"ok":         boolVal(true),
				"resumed_by": strVal("manual"),
				"evidence":   strVal("resumed"),
			},
		}
	}

	st.noteWait(node.ID, "pause", msg, "", "")
	return nodeResult{
		status:  statusWaiting,
		outputs: map[string]eusocia.Value{"ok": boolVal(false)},
	}
}

func resolvePauseWakeTime(node *eusocia.Node, ec evalCtx) (time.Time, bool, error) {
	// If this node previously persisted a WakeAt deadline, keep it stable across resumes.
	if ec.st != nil {
		prevWait, ok := ec.st.lookupWait(node.ID)
		if ok && strings.TrimSpace(prevWait.WakeAt) != "" {
			t, err := parseTimestamp(prevWait.WakeAt)
			if err != nil {
				return time.Time{}, false, fmt.Errorf("invalid persisted wake_at %q: %w", prevWait.WakeAt, err)
			}
			return t, true, nil
		}
	}

	if v, ok, err := ec.attr(node, "until"); err == nil && ok {
		raw := strings.TrimSpace(valueToString(v))
		if raw != "" {
			t, perr := parseTimestamp(raw)
			if perr != nil {
				return time.Time{}, false, fmt.Errorf("invalid until timestamp %q: %w", raw, perr)
			}
			return t, true, nil
		}
	}

	for _, attr := range []string{"delay", "for"} {
		if v, ok, err := ec.attr(node, attr); err == nil && ok {
			d, derr := parseDurableDuration(v)
			if derr != nil {
				return time.Time{}, false, fmt.Errorf("invalid %s duration: %w", attr, derr)
			}
			if d > 0 {
				return ec.st.nowTime().Add(d), true, nil
			}
		}
	}
	return time.Time{}, false, nil
}

func parseTimestamp(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC(), nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}

func parseDurableDuration(v eusocia.Value) (time.Duration, error) {
	if v.Kind == eusocia.ValueDuration {
		return v.Duration, nil
	}
	if v.Kind == eusocia.ValueInt {
		const maxSeconds = int64(^uint64(0)>>1) / int64(time.Second)
		if v.Int > maxSeconds || v.Int < -maxSeconds {
			return 0, fmt.Errorf("duration seconds %d overflows time.Duration", v.Int)
		}
		return time.Duration(v.Int) * time.Second, nil
	}
	s := strings.TrimSpace(valueToString(v))
	if s == "" {
		return 0, nil
	}
	return time.ParseDuration(s)
}

func predHasWaiting(u *unit, predStatuses []string) bool {
	if u == nil {
		return false
	}
	for from := range u.preds {
		if from >= 0 && from < len(predStatuses) && predStatuses[from] == statusWaiting {
			return true
		}
	}
	return false
}

func mergeCompletedReplayState(rl *journal.RunLog) (journal.RunState, bool) {
	if rl == nil {
		return journal.RunState{}, false
	}
	return rl.State(), true
}
