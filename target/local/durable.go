package local

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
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

func (st *execState) noteWait(ref journal.NodeRef, kind, message, signal, wakeAt string) error {
	if st == nil {
		return nil
	}
	nodeID := ref.Key()
	if kind == "manual_pause" {
		if wn, _, _, _ := st.currentWait(); wn != "" && wn != nodeID {
			return nil
		}
	}
	var persistErr error
	if st.runLog != nil {
		persistErr = st.runLog.RecordWaiting(ref, kind, message, signal, wakeAt)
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

// lookupApproval returns the decision that applies to one approve instance.
func (st *execState) lookupApproval(ref journal.NodeRef, label string) (rec journal.ApprovalRecord, decided bool) {
	if st.runLog == nil {
		return rec, false
	}
	st.runLog.Inspect(func(live *journal.RunState) {
		rec, decided = live.Decision(ref)
		// A decision can be recorded by label before the run gets here. That only
		// means something when the label can refer to a single approval.
		if !decided && label != "" && !ref.Iterated() && st.countApprovals(label) == 1 {
			rec, decided = live.Approvals[label]
		}
	})
	return rec, decided
}

func (st *execState) countApprovals(label string) int {
	count := 0
	var walk func(r *eusocia.Region)
	walk = func(r *eusocia.Region) {
		for i := range r.Nodes {
			if n := &r.Nodes[i]; n.Label == label && kindName(n) == "approve" {
				count++
			}
		}
		for i := range r.Children {
			walk(&r.Children[i])
		}
	}
	if st.ir != nil {
		walk(&st.ir.Root)
	}
	return count
}

// lookupSignal takes the signal delivery that releases one instance.
func (st *execState) lookupSignal(ref journal.NodeRef, name string) (journal.SignalRecord, bool) {
	if st.runLog == nil {
		return journal.SignalRecord{}, false
	}
	return st.runLog.TakeSignal(ref, name)
}

// lookupWait returns the wait recorded for one instance.
func (st *execState) lookupWait(ref journal.NodeRef) (wait journal.WaitingNode, ok bool) {
	if st.runLog != nil {
		st.runLog.Inspect(func(live *journal.RunState) { wait, ok = live.Waits[ref.Key()] })
	}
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
				st.runLog.Inspect(func(live *journal.RunState) {
					preserveWait = live.WaitingNodeID != "" && live.WaitingNodeID != "__run__"
				})
			}
			if !preserveWait {
				if wn, _, _, _ := st.currentWait(); wn == "" {
					st.noteWait(journal.NodeRef{NodeID: "__run__"}, "manual_pause", pauseReason, "", "")
				}
			}
			return statusWaiting, true
		}
	}
	return "", false
}

// tryReplayNode reuses the recorded outcome of an instance instead of running
// it again.
func (st *execState) tryReplayNode(ctx context.Context, ref journal.NodeRef, node *eusocia.Node) (string, bool) {
	if st == nil || !st.isResuming || node == nil {
		return "", false
	}
	st.mu.Lock()
	comp, ok := st.replayState.Completed[ref.Key()]
	st.mu.Unlock()
	if !ok {
		return "", false
	}
	switch comp.Status {
	case statusOK, statusSkipped:
	case statusDomain, statusInfra:
		// The run went on after this failure, so it already decided which way
		// the rest went. Resuming a run that ended in failure is different: the
		// journal drops its failures then, and they are retried.
		if !st.replayFailures {
			return "", false
		}
	default:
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
		st.results(ctx).store(node.ID, comp.Outputs, comp.Status)
	} else {
		st.results(ctx).setStatus(node.ID, comp.Status)
	}
	step := comp.Step
	if step.NodeID == "" {
		step.NodeID = node.ID
		step.InstanceID = ref.InstanceID
		step.Kind = kind
		step.Status = comp.Status
	}
	st.recordStep(step)
	st.spend(ctx, comp.CostMicros)
	if comp.Status == statusInfra {
		st.noteInfra(fmt.Errorf("local-shell: node %q: %s", ref.Key(), cmp.Or(step.Error, "failed before the run was resumed")))
	}
	return comp.Status, true
}

// pastTries returns the attempts at an instance that are on record without
// settling it.
func (st *execState) pastTries(ref journal.NodeRef) journal.Attempts {
	st.mu.Lock()
	defer st.mu.Unlock()
	if c, ok := st.replayState.Completed[ref.Key()]; ok {
		return journal.Attempts{CostMicros: c.CostMicros}
	}
	return st.replayState.Tries[ref.Key()]
}

// journalAttempt records that an attempt is over and another one follows.
func (st *execState) journalAttempt(ref journal.NodeRef, status string, attempts int, costMicros int64) error {
	if st.runLog == nil || st.interrupted() || !st.runLog.InFlight(ref) {
		return nil
	}
	return st.runLog.RecordStopped(ref, status, attempts, costMicros)
}

// journalOutcome records how an instance ended. A step whose outcome cannot be
// recorded would run again after a crash, so callers must treat an error as a
// failure of the run, not carry on. attempts counts those before the last one.
func (st *execState) journalOutcome(ctx context.Context, ref journal.NodeRef, res nodeResult, attempts int, costMicros int64) error {
	if st == nil || st.runLog == nil {
		return nil
	}
	good := res.status == statusOK || res.status == statusSkipped
	if !good && st.interrupted() {
		// The engine cut the step off, so its result says nothing. Leave it
		// in flight, as a crash would.
		return nil
	}
	if !good && res.status != statusDomain && res.status != statusInfra {
		if !st.runLog.InFlight(ref) {
			return nil
		}
		return st.runLog.RecordStopped(ref, res.status, attempts, costMicros)
	}
	provisional, _ := ctx.Value(provisionalKey{}).(bool)
	return st.runLog.RecordCompletion(ref, journal.Completion{
		Status: res.status, Outputs: res.outputs, Step: st.lastStep(ref), CostMicros: costMicros,
		SignalSeq: res.signalSeq, Provisional: provisional && !good, Interrupted: res.cutOff,
	})
}

func (st *execState) lastStep(ref journal.NodeRef) eusocia.StepDiagnostic {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, step := range slices.Backward(st.steps) {
		if step.NodeID == ref.NodeID && (step.InstanceID == "" || step.InstanceID == ref.InstanceID) {
			return step
		}
	}
	return eusocia.StepDiagnostic{}
}

// beginStep records that a step with outside effects is about to run and
// returns its idempotency key.
func (st *execState) beginStep(ref journal.NodeRef) (string, error) {
	key := idempotencyKey(st.runID, ref)
	if st.runLog == nil {
		return key, nil
	}
	if err := st.runLog.RecordStarted(ref, key, st.unrecordedSecrets()...); err != nil {
		return "", fmt.Errorf("local-shell: node %q not started: %w", ref.Key(), err)
	}
	return key, nil
}

// interruptPolicy decides what to do with a step that started in an earlier
// attempt and never finished. The engine cannot know whether the step took
// effect. It returns done=false when the step should run.
func (st *execState) interruptPolicy(ec evalCtx, ref journal.NodeRef, node *eusocia.Node) (res nodeResult, done bool) {
	st.mu.Lock()
	start, cutOff := st.replayState.Started[ref.Key()]
	delete(st.replayState.Started, ref.Key())
	st.mu.Unlock()
	if !cutOff {
		return nodeResult{}, false
	}
	policy, _, _ := ec.attrString(node, "on_interrupt")
	failed := func(why string) (nodeResult, bool) {
		msg := fmt.Sprintf("interrupted after it started at %s, and %s", start.StartedAt, why)
		return nodeResult{status: statusDomain, cutOff: true, stepError: msg, outputs: map[string]eusocia.Value{
			"ok": boolVal(false), "exit_code": intVal(-1), "error": strVal(msg),
		}}, true
	}
	switch policy {
	case "fail":
		return failed("its on_interrupt policy is fail")
	case "ask":
		var rec journal.ApprovalRecord
		var decided bool
		if st.runLog != nil {
			st.runLog.Inspect(func(live *journal.RunState) { rec, decided = live.Decision(ref) })
		}
		if decided && rec.Approved {
			return nodeResult{}, false
		}
		if decided {
			return failed("running it again was rejected")
		}
		msg := fmt.Sprintf("%s was interrupted after it started at %s. It may have taken effect. Run it again?", ref.Key(), start.StartedAt)
		if err := st.noteWait(ref, "approve", msg, "", ""); err != nil {
			return infraResult(err), true
		}
		return nodeResult{status: statusWaiting, outputs: map[string]eusocia.Value{"ok": boolVal(false)}}, true
	}
	return nodeResult{}, false
}

func execApproveNode(node *eusocia.Node, ec evalCtx) nodeResult {
	st := ec.st
	msg, _, _ := ec.attrString(node, "message")

	rec, decided := st.lookupApproval(ec.ref(node), node.Label)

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

	st.noteWait(ec.ref(node), "approve", msg, "", "")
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
	if prior, ok := st.replayState.Waits[ec.ref(node).Key()]; ok {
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

	if err := st.noteWait(ec.ref(node), "subscribe", "", signal, ""); err != nil {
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
		if sig, received := st.lookupSignal(ec.ref(node), sigName); received {
			return nodeResult{
				status: statusOK,
				outputs: map[string]eusocia.Value{
					"ok":         boolVal(true),
					"payload":    strVal(sig.Payload),
					"resumed_by": strVal("signal"),
					"evidence":   strVal(sig.Payload),
				},
				signalSeq: sig.Seq,
			}
		}
		st.noteWait(ec.ref(node), "pause", msg, sigName, "")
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
		st.noteWait(ec.ref(node), "pause", msg, "", wakeStr)
		return nodeResult{
			status:  statusWaiting,
			outputs: map[string]eusocia.Value{"ok": boolVal(false)},
		}
	}

	// A person resuming the run is what ends a plain pause. The engine coming
	// back after a crash, or for another branch's timer, is not.
	if _, paused := st.lookupWait(ec.ref(node)); paused && st.releasePauses {
		return nodeResult{
			status: statusOK,
			outputs: map[string]eusocia.Value{
				"ok":         boolVal(true),
				"resumed_by": strVal("manual"),
				"evidence":   strVal("resumed"),
			},
		}
	}

	st.noteWait(ec.ref(node), "pause", msg, "", "")
	return nodeResult{
		status:  statusWaiting,
		outputs: map[string]eusocia.Value{"ok": boolVal(false)},
	}
}

func resolvePauseWakeTime(node *eusocia.Node, ec evalCtx) (time.Time, bool, error) {
	// If this node previously persisted a WakeAt deadline, keep it stable across resumes.
	if ec.st != nil {
		prevWait, ok := ec.st.lookupWait(ec.ref(node))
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
