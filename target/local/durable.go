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

func (st *execState) noteWait(nodeID, kind, message, signal, wakeAt string) {
	if st == nil {
		return
	}
	if st.runLog != nil {
		_ = st.runLog.RecordNodeWaiting(nodeID, kind, message, signal, wakeAt)
	}
	st.mu.Lock()
	if st.waitNodeID == "" {
		st.waitNodeID = nodeID
		st.waitKind = kind
		st.waitSignal = signal
		st.waitUntil = wakeAt
	}
	st.mu.Unlock()
}

func (st *execState) currentWait() (nodeID, kind, signal, until string) {
	if st == nil {
		return "", "", "", ""
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.waitNodeID, st.waitKind, st.waitSignal, st.waitUntil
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
			st.noteWait("__run__", "manual_pause", pauseReason, "", "")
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

	st.mu.Lock()
	rec, decided := st.replayState.Approvals[node.ID]
	if !decided && node.Label != "" {
		rec, decided = st.replayState.Approvals[node.Label]
	}
	st.mu.Unlock()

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

func execPauseNode(node *eusocia.Node, ec evalCtx) nodeResult {
	st := ec.st
	msg, _, _ := ec.attrString(node, "message")
	sigName, _, _ := ec.attrString(node, "signal")

	if strings.TrimSpace(sigName) != "" {
		st.mu.Lock()
		sig, received := st.replayState.Signals[sigName]
		st.mu.Unlock()
		if received {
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

	st.mu.Lock()
	_, previouslyPaused := st.replayState.Waits[node.ID]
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
		ec.st.mu.Lock()
		prevWait, ok := ec.st.replayState.Waits[node.ID]
		ec.st.mu.Unlock()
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
