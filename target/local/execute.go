package local

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/adapter/stdio"
	"github.com/odvcencio/eusocia/cache"
	"github.com/odvcencio/eusocia/dataset"
	"github.com/odvcencio/eusocia/execution"
	"github.com/odvcencio/eusocia/history"
	"github.com/odvcencio/eusocia/internal/barrier"
	"github.com/odvcencio/eusocia/internal/effects"
	"github.com/odvcencio/eusocia/internal/stepenv"
	"github.com/odvcencio/eusocia/journal"
)

// Step and run statuses recorded in diagnostics. "ok", "domain_failed"
// and "infra_error" deliberately match the adapter status strings so
// history rollups classify local steps exactly like adapter steps.
const (
	statusOK       = "ok"
	statusDomain   = "domain_failed"
	statusInfra    = "infra_error"
	statusCanceled = "canceled"
	statusSkipped  = "skipped"
	statusBlocked  = "blocked"
)

// Execute executes a local-shell plan: it walks the IR region tree, starts
// each step as soon as the steps and stages it depends on are done, as far as
// the limits on parallelism allow,
// runs each node as a shell command, a structured argv process, a
// verify/gate check, or a pinned BYO stdio adapter, and records the run
// (with per-step diagnostics) into the history store rooted at
// rt.HistoryDir. A domain failure is reported in the Receipt with a nil
// error; infra failures and cancellation return a non-nil error.
func (e *Executor) Execute(ctx context.Context, plan eusocia.Plan, rt eusocia.Runtime) (eusocia.Receipt, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var opts LocalOptions
	if e != nil {
		opts = e.opts
	}
	ir, hash, params := resolvePlan(plan)
	if ir == nil {
		return eusocia.Receipt{TargetID: TargetID, PlanHash: hash}, fmt.Errorf("local-shell: execute: nil IR in plan")
	}
	if hash == "" {
		hash, _ = ir.SemanticHash()
	}
	if ir.Lifecycle != nil && ir.Lifecycle.Status == eusocia.LifecycleSunset && !opts.AllowSunset {
		return eusocia.Receipt{TargetID: TargetID, PlanHash: hash},
			fmt.Errorf("local-shell: execute: lifecycle status is \"sunset\" (EUS1702): pass AllowSunset to execute a sunset configuration")
	}

	if err := preflightIR(ctx, &ir.Root, rt); err != nil {
		return eusocia.Receipt{TargetID: TargetID, PlanHash: hash}, err
	}
	if err := checkIDs(&ir.Root); err != nil {
		return eusocia.Receipt{TargetID: TargetID, PlanHash: hash}, err
	}
	var remoteCache cache.RemoteStore
	if !opts.NoCache && strings.TrimSpace(opts.RemoteCacheURL) != "" {
		var rerr error
		remoteCache, rerr = cache.NewHTTPRemote(opts.RemoteCacheURL, cache.HTTPRemoteOptions{
			Token:    opts.RemoteCacheToken,
			ReadOnly: opts.RemoteCacheReadOnly,
		})
		if rerr != nil {
			return eusocia.Receipt{TargetID: TargetID, PlanHash: hash}, fmt.Errorf("local-shell: configure remote cache: %w", rerr)
		}
	}

	lf, err := resolveLockfile(opts, rt.WorkDir)
	if err != nil {
		return eusocia.Receipt{TargetID: TargetID, PlanHash: hash}, err
	}

	start := time.Now()
	st := newExecState(rt, opts, lf, ir, params, remoteCache)
	st.interrupted = func() bool { return st.runLog != nil && errors.Is(context.Cause(ctx), ErrInterrupted) }
	defer func() { st.closeCells(st.rootResults) }()
	defer st.closeAdapterPool()

	pipelineID := pipelineIDFor(ir, opts)
	sourcePath := opts.SourcePath
	if sourcePath == "" {
		sourcePath = firstOriginFile(&ir.Root)
	}
	bindingHash := execution.BindingHash(st.baseVars)

	if runsDir := resolveRunsDir(rt, opts); runsDir != "" {
		jstore, jerr := journal.NewStore(runsDir)
		if jerr != nil {
			return eusocia.Receipt{TargetID: TargetID, PlanHash: hash}, fmt.Errorf("local-shell: open journal store: %w", jerr)
		}
		if strings.TrimSpace(opts.ResumeRunID) != "" {
			rl, prevState, oerr := jstore.ClaimRun(opts.ResumeRunID)
			if oerr != nil {
				return eusocia.Receipt{RunID: opts.ResumeRunID, TargetID: TargetID, PlanHash: hash}, fmt.Errorf("local-shell: resume %s: %w", opts.ResumeRunID, oerr)
			}
			defer rl.Release()
			if prevState.Status == journal.StatusOK {
				return eusocia.Receipt{RunID: prevState.RunID, TargetID: TargetID, PlanHash: hash}, fmt.Errorf("local-shell: resume %s: run already completed successfully (status=%q) and cannot be resumed", prevState.RunID, prevState.Status)
			}
			if prevState.Status == journal.StatusCanceled || prevState.CancelRequested {
				return eusocia.Receipt{RunID: prevState.RunID, TargetID: TargetID, PlanHash: hash}, fmt.Errorf("local-shell: resume %s: run was canceled and cannot be resumed", prevState.RunID)
			}
			if !opts.AllowPlanPatch && prevState.SemanticPlanHash != "" && hash != "" && prevState.SemanticPlanHash != hash {
				return eusocia.Receipt{RunID: prevState.RunID, TargetID: TargetID, PlanHash: hash},
					fmt.Errorf("local-shell: resume %s: plan semantic hash mismatch (recorded=%s current=%s)", prevState.RunID, prevState.SemanticPlanHash, hash)
			}
			if prevState.BindingHash != "" && bindingHash != "" && prevState.BindingHash != bindingHash {
				return eusocia.Receipt{RunID: prevState.RunID, TargetID: TargetID, PlanHash: hash},
					fmt.Errorf("local-shell: resume %s: input binding hash mismatch (recorded=%s current=%s)", prevState.RunID, prevState.BindingHash, bindingHash)
			}
			if prevState.Format < journal.FormatInstances {
				if id := ambiguousCompletion(prevState, &ir.Root); id != "" {
					return eusocia.Receipt{RunID: prevState.RunID, TargetID: TargetID, PlanHash: hash},
						fmt.Errorf("local-shell: resume %s: an older eusocia recorded step %q without saying which item or round it was for, so resuming could repeat or skip work: start a new run", prevState.RunID, id)
				}
			}
			if serr := StopLeftovers(ctx, prevState); serr != nil {
				return eusocia.Receipt{RunID: prevState.RunID, TargetID: TargetID, PlanHash: hash}, serr
			}
			if rerr := rl.RecordResumed(os.Getpid(), opts.Unattended); rerr != nil {
				return eusocia.Receipt{RunID: prevState.RunID, TargetID: TargetID, PlanHash: hash}, fmt.Errorf("local-shell: record resume %s: %w", prevState.RunID, rerr)
			}
			st.runLog = rl
			st.runID = prevState.RunID
			st.replayState, st.isResuming = rl.State(), true
			st.token = st.replayState.Token
			crashed := prevState.ActivePID > 0
			st.replayFailures = prevState.SemanticPlanHash == hash
			st.releasePauses = !crashed && !opts.Unattended
			if serr := st.recallSecrets(ctx); serr != nil {
				return eusocia.Receipt{RunID: st.runID, TargetID: TargetID, PlanHash: hash}, serr
			}
		} else {
			rl, cerr := jstore.StartRun(journal.RunMeta{
				RunID:            opts.RunID,
				PipelineID:       pipelineID,
				SourcePath:       sourcePath,
				SemanticPlanHash: hash,
				BindingHash:      bindingHash,
				Params:           st.baseVars,
				ActivePID:        os.Getpid(),
				Now:              st.nowTime(),
			})
			if cerr != nil {
				return eusocia.Receipt{TargetID: TargetID, PlanHash: hash}, fmt.Errorf("local-shell: create run journal: %w", cerr)
			}
			defer rl.Release()
			st.runLog = rl
			st.runID = rl.RunID()
			st.token = rl.State().Token
		}
	} else if strings.TrimSpace(opts.ResumeRunID) != "" {
		return eusocia.Receipt{RunID: opts.ResumeRunID, TargetID: TargetID, PlanHash: hash}, fmt.Errorf("local-shell: resume %s requires RunsDir or WorkDir", opts.ResumeRunID)
	}

	vars := make(map[string]eusocia.Value, len(st.baseVars))
	for k, v := range st.baseVars {
		vars[k] = v
	}
	execCtx, cancelExec := context.WithCancel(ctx)
	defer cancelExec()
	var status string
	if st.runLog != nil {
		stopWatch := make(chan struct{})
		watchDone := make(chan struct{})
		go func() {
			defer close(watchDone)
			t := time.NewTicker(25 * time.Millisecond)
			defer t.Stop()
			for {
				select {
				case <-stopWatch:
					return
				case <-t.C:
					_, _, cancelReq, _ := st.runLog.PollControl()
					if cancelReq {
						cancelExec()
						return
					}
				}
			}
		}()
		status = execRegion(execCtx, &ir.Root, st, vars)
		close(stopWatch)
		<-watchDone
	} else {
		status = execRegion(execCtx, &ir.Root, st, vars)
	}
	collectExports(ctx, &ir.Root, st)
	finish := time.Now()

	envSnap := buildEnvironment(rt, opts, lf)
	workspaceDigest, _ := workspaceDigestForRun(rt.WorkDir, opts.WorkspaceDigestMode)
	envSnap.WorkspaceDigest = workspaceDigest
	var cellImageDigest string
	if cellImg := st.firstCellImage(); cellImg != "" {
		cellImageDigest = cellImg
		envSnap.CellImageDigest = cellImg
	}
	envDigest := execution.EnvironmentDigest(execution.EnvIdentityInput{
		TargetOS:        envSnap.OS,
		TargetArch:      envSnap.Arch,
		CellImageDigest: cellImageDigest,
	})
	envSnap.EnvironmentDigest = envDigest

	configVersion := ir.Version
	if ir.Lifecycle != nil && ir.Lifecycle.Version != "" {
		configVersion = ir.Lifecycle.Version
	}
	lifecycleStatus := eusocia.LifecycleActive
	if ir.Lifecycle != nil && ir.Lifecycle.Status != "" {
		lifecycleStatus = ir.Lifecycle.Status
	}
	diag := eusocia.RunDiagnostic{
		RunID:              st.runID,
		PipelineID:         pipelineID,
		SourcePath:         sourcePath,
		SourceDigest:       ir.Metadata.SourceDigest,
		SemanticPlanHash:   hash,
		BindingHash:        bindingHash,
		WorkspaceDigest:    workspaceDigest,
		EnvironmentDigest:  envDigest,
		ConfigVersion:      configVersion,
		LifecycleStatus:    lifecycleStatus,
		Environment:        envSnap,
		StartedAt:          fmtTime(start),
		FinishedAt:         fmtTime(finish),
		TotalDurationMS:    finish.Sub(start).Milliseconds(),
		Status:             status,
		TotalCostMicrosUSD: st.totalCost(),
		Steps:              st.stepsSnapshot(),
		Tags:               telemetryTags(ir.Telemetry),
	}

	if st.interrupted() && status != statusOK && !st.runLog.State().CancelRequested {
		return eusocia.Receipt{
			RunID: st.runID, TargetID: TargetID, PlanHash: hash, Status: "interrupted",
			Outputs: st.rootResults.snapshot(), Diagnostic: &diag,
			CostMicrosUSD: diag.TotalCostMicrosUSD, CostMicros: diag.TotalCostMicrosUSD,
		}, fmt.Errorf("local-shell: run %s stopped before it finished: %w", st.runID, ErrInterrupted)
	}
	if status == statusWaiting {
		if st.runLog != nil {
			if jerr := st.runLog.RecordRunSuspended(); jerr != nil {
				return eusocia.Receipt{RunID: st.runID, TargetID: TargetID, PlanHash: hash, Status: status}, fmt.Errorf("local-shell: suspend run journal: %w", jerr)
			}
			if st.runLog.State().CancelRequested {
				status = statusCanceled
				diag.Status = status
			}
		}
	}
	if status == statusWaiting {
		wNode, wKind, wSig, wUntil := st.currentWait()
		receipt := eusocia.Receipt{
			RunID:         st.runID,
			TargetID:      TargetID,
			PlanHash:      hash,
			Succeeded:     false,
			Status:        statusWaiting,
			WaitingNodeID: wNode,
			WaitKind:      wKind,
			WaitSignal:    wSig,
			WaitUntil:     wUntil,
			Outputs:       st.rootResults.snapshot(),
			Diagnostic:    &diag,
			CostMicrosUSD: diag.TotalCostMicrosUSD,
			CostMicros:    diag.TotalCostMicrosUSD,
		}
		return receipt, nil
	}

	// A finished run cannot be resumed to repair its history, so that comes
	// first. A crash in between leads to a second entry, not to a missing one.
	historyDir := rt.HistoryDir
	if historyDir == "" && rt.WorkDir != "" {
		historyDir = filepath.Join(rt.WorkDir, ".eusocia", "history")
	}
	var recordErr error
	recorded := diag
	store, serr := history.NewStoreWithBackend(historyDir, history.BackendKind(opts.HistoryBackend))
	if serr != nil {
		recordErr = serr
	} else if rec, rerr := store.RecordRun(diag); rerr != nil {
		recordErr = rerr
	} else {
		recorded = rec
		diag = rec
		if ir.Lifecycle != nil && ir.Lifecycle.Retention != nil {
			_, _ = store.Compact(pipelineID, *ir.Lifecycle.Retention, time.Now())
		}
	}

	if st.runLog != nil && !(status == statusCanceled && st.runLog.State().Status == journal.StatusCanceled) {
		if jerr := st.runLog.RecordRunCompleted(status, diag.TotalCostMicrosUSD); jerr != nil {
			return eusocia.Receipt{RunID: st.runID, TargetID: TargetID, PlanHash: hash, Status: status}, fmt.Errorf("local-shell: complete run journal: %w", jerr)
		}
	}

	receipt := eusocia.Receipt{
		RunID:         recorded.RunID,
		TargetID:      TargetID,
		PlanHash:      hash,
		Succeeded:     status == statusOK && recordErr == nil,
		Status:        status,
		Outputs:       st.rootResults.snapshot(),
		Diagnostic:    &recorded,
		CostMicrosUSD: diag.TotalCostMicrosUSD,
		CostMicros:    diag.TotalCostMicrosUSD,
	}
	if recordErr != nil {
		return receipt, fmt.Errorf("local-shell: record run diagnostic: %w", recordErr)
	}
	switch status {
	case statusInfra:
		if ferr := st.firstInfraErr(); ferr != nil {
			return receipt, ferr
		}
		return receipt, fmt.Errorf("local-shell: execution failed with infra_error")
	case statusCanceled:
		if cerr := ctx.Err(); cerr != nil {
			return receipt, fmt.Errorf("local-shell: execution canceled: %w", cerr)
		}
		return receipt, fmt.Errorf("local-shell: execution canceled")
	}
	return receipt, nil
}

// resolvePlan extracts the IR, semantic hash and lowering parameters
// from a plan. Plans produced by this package's Lower carry all three;
// any other plan implementing IR() *eusocia.IR is also accepted.
func resolvePlan(plan eusocia.Plan) (*eusocia.IR, string, map[string]eusocia.Value) {
	if plan == nil {
		return nil, "", nil
	}
	if lp, ok := plan.(*Plan); ok {
		if lp == nil {
			return nil, "", nil
		}
		hash := lp.hash
		if hash == "" {
			hash = lp.SemanticHash()
		}
		return lp.ir, hash, lp.params
	}
	if carrier, ok := plan.(interface{ IR() *eusocia.IR }); ok {
		return carrier.IR(), plan.SemanticHash(), nil
	}
	return nil, plan.SemanticHash(), nil
}

func resolveLockfile(opts LocalOptions, workDir string) (eusocia.AdapterLockfile, error) {
	if opts.Lockfile != nil {
		return *opts.Lockfile, nil
	}
	if strings.TrimSpace(opts.LockfilePath) == "" {
		return eusocia.AdapterLockfile{}, nil
	}
	path := opts.LockfilePath
	if !filepath.IsAbs(path) && workDir != "" {
		candidate := filepath.Join(workDir, path)
		if _, err := os.Stat(candidate); err == nil {
			path = candidate
		}
	}
	lf, err := stdio.LoadLockfile(path)
	if err != nil {
		return eusocia.AdapterLockfile{}, fmt.Errorf("local-shell: load adapter lockfile %q: %w", opts.LockfilePath, err)
	}
	return lf, nil
}

func pipelineIDFor(ir *eusocia.IR, opts LocalOptions) string {
	if opts.PipelineID != "" {
		return opts.PipelineID
	}
	if ir.Metadata.Name != "" {
		return ir.Metadata.Name
	}
	if ir.Root.Label != "" {
		return ir.Root.Label
	}
	if ir.Root.ID != "" {
		return ir.Root.ID
	}
	return "pipeline"
}

func buildEnvironment(rt eusocia.Runtime, opts LocalOptions, lf eusocia.AdapterLockfile) eusocia.EnvironmentSnapshot {
	versions := make(map[string]string, len(lf.Adapters))
	for _, e := range lf.Adapters {
		key := e.Name
		if key == "" {
			key = e.Dialect
		}
		if key == "" {
			key = e.Command
		}
		val := e.SHA256
		if val == "" {
			val = e.Command
		}
		if key != "" {
			versions[key] = val
		}
	}
	env := history.CaptureEnvironment(rt.WorkDir, TargetID, versions)
	if opts.EusociaVersion != "" {
		env.EusociaVersion = opts.EusociaVersion
	}
	return env
}

func telemetryTags(tc *eusocia.TelemetryConfig) map[string]string {
	if tc == nil || len(tc.Tags) == 0 {
		return nil
	}
	out := make(map[string]string, len(tc.Tags))
	for k, v := range tc.Tags {
		out[k] = v
	}
	return out
}

func firstOriginFile(r *eusocia.Region) string {
	if r == nil {
		return ""
	}
	for _, n := range r.Nodes {
		if n.Origin.File != "" {
			return n.Origin.File
		}
	}
	for i := range r.Children {
		if f := firstOriginFile(&r.Children[i]); f != "" {
			return f
		}
	}
	return ""
}

func fmtTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func combineStatus(a, b string) string {
	if a == b {
		return a
	}
	if a == statusInfra || b == statusInfra {
		return statusInfra
	}
	if a == statusDomain || b == statusDomain {
		return statusDomain
	}
	if a == statusCanceled || b == statusCanceled {
		return statusCanceled
	}
	if a == statusWaiting || b == statusWaiting {
		return statusWaiting
	}
	if a == statusBlocked || b == statusBlocked {
		return statusBlocked
	}
	return statusOK
}

// --- execution state -------------------------------------------------------

type execState struct {
	rt       eusocia.Runtime
	opts     LocalOptions
	ir       *eusocia.IR
	lockfile eusocia.AdapterLockfile
	baseVars map[string]eusocia.Value
	slowWarn *time.Duration

	rootResults *results
	names       nameIndex
	// slots holds one entry for every step with effects that is running.
	slots chan struct{}

	mu          sync.Mutex
	steps       []eusocia.StepDiagnostic
	cost        int64
	firstErr    error
	cellImage   string
	cellCaps    *eusocia.CellCapabilities
	actionCache *cache.ActionCache
	adapterPool *stdio.SessionPool

	runLog      *journal.RunLog
	runID       string
	replayState journal.RunState
	isResuming  bool
	// replayFailures keeps recorded step failures instead of retrying them.
	replayFailures bool
	// releasePauses lets plain pauses end, because a person resumed the run.
	releasePauses bool
	// interrupted reports whether the engine is shutting down.
	interrupted func() bool
	// token names the run in the environment of its processes.
	token string
	// secrets holds the values of the secrets used so far, to mask them, and
	// secretNames their names, of which the journal has the first few.
	secrets         map[string]bool
	secretNames     []string
	secretsRecorded int

	waitNodeID string
	waitKind   string
	waitSignal string
	waitUntil  string
}

func newExecState(rt eusocia.Runtime, opts LocalOptions, lf eusocia.AdapterLockfile, ir *eusocia.IR, params map[string]eusocia.Value, remoteCache ...cache.RemoteStore) *execState {
	base := make(map[string]eusocia.Value)
	for _, p := range ir.Inputs {
		if p.Default != nil {
			base[p.Name] = *p.Default
		}
	}
	for k, v := range params {
		base[k] = v
	}
	st := &execState{
		rt:          rt,
		opts:        opts,
		ir:          ir,
		lockfile:    lf,
		baseVars:    base,
		rootResults: newResults(nil, ""),
		names:       newNameIndex(ir),
		slots:       make(chan struct{}, maxParallel(opts)),
		adapterPool: stdio.NewSessionPool(),
	}
	if !opts.NoCache {
		cacheDir := opts.CacheDir
		if cacheDir == "" && rt.WorkDir != "" {
			cacheDir = filepath.Join(rt.WorkDir, ".eusocia", "cache")
		}
		if cacheDir != "" {
			digestMode := cache.DigestMode(opts.CacheDigestMode)
			zeroCopy := opts.ZeroCopyArtifacts
			if digestMode == "" {
				digestMode = cache.DigestMode(irDigestMode(ir))
			}
			var rem cache.RemoteStore
			if len(remoteCache) > 0 {
				rem = remoteCache[0]
			}
			if ac, err := cache.NewActionCacheWithOptions(cacheDir, cache.Options{
				DigestMode:  digestMode,
				ZeroCopy:    zeroCopy,
				Remote:      rem,
				RemoteWrite: rem != nil && !opts.RemoteCacheReadOnly,
			}); err == nil {
				st.actionCache = ac
			}
		}
	}
	if ir.Telemetry != nil && ir.Telemetry.SlowStepWarn != nil {
		d := *ir.Telemetry.SlowStepWarn
		st.slowWarn = &d
	}
	return st
}

// lookupKindHandler returns the KindHandler registered for node, if any.
// Lookup order: dialect-qualified ("dialect.name"), bare name, kindName(node).
func (st *execState) lookupKindHandler(node *eusocia.Node) (NodeHandler, bool) {
	if st == nil || node == nil || len(st.opts.KindHandlers) == 0 {
		return nil, false
	}
	if node.Kind.Dialect != "" {
		if h, ok := st.opts.KindHandlers[node.Kind.Dialect+"."+node.Kind.Name]; ok {
			return h, true
		}
	}
	if h, ok := st.opts.KindHandlers[node.Kind.Name]; ok {
		return h, true
	}
	if h, ok := st.opts.KindHandlers[kindName(node)]; ok {
		return h, true
	}
	return nil, false
}

func (st *execState) noteInfra(err error) {
	if err == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.firstErr == nil {
		st.firstErr = err
	}
}

func (st *execState) firstInfraErr() error {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.firstErr
}

func (st *execState) totalCost() int64 {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.cost
}

func (st *execState) addCost(c int64) {
	if c == 0 {
		return
	}
	st.mu.Lock()
	st.cost += c
	st.mu.Unlock()
}

func (st *execState) isSlow(d time.Duration) bool {
	return st.slowWarn != nil && *st.slowWarn >= 0 && d > *st.slowWarn
}

func (st *execState) recordStep(step eusocia.StepDiagnostic) {
	st.mu.Lock()
	st.steps = append(st.steps, step)
	st.mu.Unlock()
}

func (st *execState) stepsSnapshot() []eusocia.StepDiagnostic {
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.steps) == 0 {
		return nil
	}
	out := make([]eusocia.StepDiagnostic, len(st.steps))
	copy(out, st.steps)
	return out
}

// --- region execution ------------------------------------------------------

func copyVars(vars map[string]eusocia.Value) map[string]eusocia.Value {
	out := make(map[string]eusocia.Value, len(vars))
	for k, v := range vars {
		out[k] = v
	}
	return out
}

func execRegion(ctx context.Context, r *eusocia.Region, st *execState, vars map[string]eusocia.Value) string {
	if r == nil {
		return statusOK
	}
	if r.Kind != eusocia.RegionLoop && r.Controls.Condition != nil {
		ec := evalCtx{ctx: ctx, st: st, vars: vars, nodeID: r.ID}
		if v, err := ec.eval(*r.Controls.Condition); err != nil || !truthy(v) {
			markSubtreeStatus(ctx, st, r, statusSkipped)
			return statusOK
		}
	}
	rctx := withBudget(ctx, r.ID, r.Controls.Budget)
	cancel := context.CancelFunc(func() {})
	if r.Controls.Timeout != nil && *r.Controls.Timeout > 0 {
		rctx, cancel = context.WithTimeout(rctx, *r.Controls.Timeout)
	}
	defer cancel()

	if r.Controls.Retry == nil {
		return execRegionOnce(rctx, r, st, vars)
	}
	// Attempts that ended before a crash are over: their steps must not run
	// again, not even to find out that the attempt fails.
	id := instanceID(ctx, r.ID)
	past := st.replayState.RegionTries[id]
	rctx, spent := withMeter(rctx)
	st.spend(rctx, past.CostMicros)
	backoff := r.Controls.Retry.InitialBackoff
	last := past.Base + int(r.Controls.Retry.AdditionalAttempts)
	status := statusOK
	for attempt := past.Done; attempt <= last; attempt++ {
		if attempt > past.Done {
			if err := sleepCtx(rctx, backoffDelay(backoff, attempt-past.Base)); err != nil {
				return statusCanceled
			}
			if st.runLog != nil {
				if err := st.runLog.RecordRegionAttempt(id, attempt, spent.Load()); err != nil {
					st.noteInfra(err)
					return statusInfra
				}
			}
		}
		actx := retryScope(rctx, r.ID, attempt)
		if attempt < last {
			actx = context.WithValue(actx, provisionalKey{}, true)
		}
		status = execRegionOnce(actx, r, st, vars)
		if status == statusOK || status == statusSkipped || status == statusCanceled || status == statusWaiting {
			break
		}
	}
	return status
}

// provisionalKey marks work in a region that is tried again if it fails.
type provisionalKey struct{}

func execRegionOnce(ctx context.Context, r *eusocia.Region, st *execState, vars map[string]eusocia.Value) string {
	switch r.Kind {
	case eusocia.RegionRace:
		return execRaceRegion(ctx, r, st, vars)
	case eusocia.RegionScatter, eusocia.RegionMatrix:
		if items, ok, err := expansionItems(ctx, r, st, vars); err != nil {
			st.noteInfra(err)
			markSubtreeStatus(ctx, st, r, statusInfra)
			return statusInfra
		} else if ok {
			return execExpansionRegion(ctx, r, st, vars, items)
		}
		return execNormalUnits(ctx, r, st, vars, unitLimit(r))
	case eusocia.RegionLoop:
		return execLoopRegion(ctx, r, st, vars)
	default:
		return execNormalUnits(ctx, r, st, vars, unitLimit(r))
	}
}

func expansionItems(ctx context.Context, r *eusocia.Region, st *execState, vars map[string]eusocia.Value) ([]eusocia.Value, bool, error) {
	if r.Collection == nil {
		return nil, false, nil
	}
	// Finished items are recorded by position, so a resumed run has to work
	// through the items it began with, whatever their source says now.
	id := instanceID(ctx, r.ID)
	if items, ok := st.replayState.Expansions[id]; ok {
		return items, true, nil
	}
	items, ok, err := evalCollection(ctx, r, st, vars)
	if err == nil && ok && st.runLog != nil {
		if jerr := st.runLog.RecordExpansion(id, items); jerr != nil {
			return nil, false, fmt.Errorf("local-shell: record items of region %q: %w", id, jerr)
		}
	}
	return items, ok, err
}

func evalCollection(ctx context.Context, r *eusocia.Region, st *execState, vars map[string]eusocia.Value) ([]eusocia.Value, bool, error) {
	ec := evalCtx{ctx: ctx, st: st, vars: vars, nodeID: r.ID}
	v, err := ec.eval(*r.Collection)
	if err != nil {
		return nil, false, err
	}
	switch {
	case v.Kind == eusocia.ValueList:
		return v.List, true, nil
	case v.Kind == eusocia.ValueNull || v.Kind == "":
		return nil, false, nil
	case v.Kind == eusocia.ValueMap && r.Kind == eusocia.RegionMatrix:
		return combinations(v.Map), true, nil
	default:
		return []eusocia.Value{v}, true, nil
	}
}

// combinations lists every choice of one value per axis. Axes are taken in
// name order, and the last one changes fastest.
func combinations(axes map[string]eusocia.Value) []eusocia.Value {
	out := []eusocia.Value{{Kind: eusocia.ValueMap}}
	for _, name := range slices.Sorted(maps.Keys(axes)) {
		var next []eusocia.Value
		for _, chosen := range out {
			for _, v := range axes[name].List {
				m := map[string]eusocia.Value{name: v}
				maps.Copy(m, chosen.Map)
				next = append(next, eusocia.Value{Kind: eusocia.ValueMap, Map: m})
			}
		}
		out = next
	}
	return out
}

func execExpansionRegion(ctx context.Context, r *eusocia.Region, st *execState, vars map[string]eusocia.Value, items []eusocia.Value) string {
	if r.MaxBound > 0 && len(items) > r.MaxBound {
		err := fmt.Errorf("local-shell: region %q collection has %d items, exceeding max_bound %d", r.ID, len(items), r.MaxBound)
		st.noteInfra(err)
		markSubtreeStatus(ctx, st, r, statusInfra)
		return statusInfra
	}
	// Without a limit of their own, no more items run than steps can. The rest
	// would only start work that others then have to wait for.
	limit := cap(st.slots)
	if c := r.Controls.Concurrency; c != nil && *c > 0 {
		limit = *c
	}
	overall, stopped := statusOK, ""
	var wg sync.WaitGroup
	running := make(chan struct{}, limit)
	statuses := make([]string, len(items))
	produced := make([]*results, len(items))
	for i, item := range items {
		running <- struct{}{}
		if ctrlStatus, stop := st.checkControl(ctx); stop {
			stopped = ctrlStatus
			break
		}
		ivars := copyVars(vars)
		ivars["item"] = item
		ivars["value"] = item
		ivars["axis"] = item
		ivars["index"] = intVal(int64(i))
		if r.BindVar != "" {
			ivars[r.BindVar] = item
		}
		if r.Kind == eusocia.RegionMatrix {
			maps.Copy(ivars, item.Map)
			ivars["matrix"] = item
		}
		wg.Go(func() {
			defer func() { <-running }()
			ictx, own := st.ownResults(iterationScope(ctx, r.ID, i), r.ID)
			defer st.closeCells(own)
			statuses[i] = execNormalUnits(ictx, r, st, ivars, 0)
			collectRegionExports(ictx, r, st, ivars)
			produced[i] = own
		})
	}
	wg.Wait()
	// Later steps see the results of the last item, whichever finished last.
	for i, own := range produced {
		if own != nil {
			st.results(ctx).add(own)
			overall = combineStatus(overall, statuses[i])
		}
	}
	if stopped != "" {
		return stopped
	}
	return overall
}

func execLoopRegion(ctx context.Context, r *eusocia.Region, st *execState, vars map[string]eusocia.Value) string {
	maxIter := r.MaxBound
	if maxIter <= 0 {
		maxIter = 1
	}
	lvars := copyVars(vars)
	ec := func() evalCtx { return evalCtx{ctx: ctx, st: st, vars: lvars, nodeID: barrier.End(r.ID)} }
	if r.Seed != nil {
		if v, err := (evalCtx{ctx: ctx, st: st, vars: lvars, nodeID: r.ID}).eval(*r.Seed); err == nil {
			lvars["seed"] = v
			lvars["value"] = v
			lvars["state"] = v
		}
	}
	exitExpr := r.ExitCond
	if exitExpr == nil {
		exitExpr = r.Controls.Condition
	}
	overall := statusOK
	for i := 0; i < maxIter; i++ {
		if ctrlStatus, stop := st.checkControl(ctx); stop {
			return combineStatus(overall, ctrlStatus)
		}
		s := execNormalUnits(iterationScope(ctx, r.ID, i), r, st, lvars, unitLimit(r))
		overall = combineStatus(overall, s)
		// A waiting round is not finished, so the next one cannot begin.
		if s == statusDomain || s == statusInfra || s == statusCanceled || s == statusWaiting {
			return s
		}
		if r.Yield != nil {
			if v, err := ec().eval(*r.Yield); err == nil {
				lvars["yield"] = v
				lvars["seed"] = v
				lvars["value"] = v
				lvars["state"] = v
			}
		}
		if exitExpr != nil {
			if v, err := ec().eval(*exitExpr); err == nil && truthy(v) {
				break
			}
		}
	}
	return overall
}

// unit is one schedulable item inside a region: either a direct node or
// a whole child region.
type unit struct {
	idx      int
	node     *eusocia.Node
	region   *eusocia.Region
	regionID string
	nodeIDs  []string
	preds    map[int]*predInfo
}

type predInfo struct {
	from        int
	barrier     bool
	approval    bool
	kinds       map[eusocia.EdgeKind]bool
	guards      []*eusocia.Expr
	fromNodeIDs []string
}

type predSnapshot struct {
	nodeIDs []string
	status  string
	kinds   map[eusocia.EdgeKind]bool
}

func buildUnits(r *eusocia.Region, st *execState) []*unit {
	var ownedPrefixes []string
	for i := range r.Nodes {
		if _, ok := st.lookupKindHandler(&r.Nodes[i]); ok && r.Nodes[i].ID != "" {
			ownedPrefixes = append(ownedPrefixes, r.Nodes[i].ID+".")
		}
	}
	isOwnedChild := func(id string) bool {
		for _, p := range ownedPrefixes {
			if strings.HasPrefix(id, p) {
				return true
			}
		}
		return false
	}
	var units []*unit
	for i := range r.Nodes {
		n := &r.Nodes[i]
		if isOwnedChild(n.ID) {
			continue
		}
		rid := n.RegionID
		if rid == "" {
			rid = r.ID
		}
		units = append(units, &unit{
			idx:      len(units),
			node:     n,
			regionID: rid,
			nodeIDs:  []string{n.ID},
			preds:    make(map[int]*predInfo),
		})
	}
	for i := range r.Children {
		ch := &r.Children[i]
		if isOwnedChild(ch.ID) {
			continue
		}
		units = append(units, &unit{
			idx:      len(units),
			region:   ch,
			regionID: ch.ID,
			nodeIDs:  collectNodeIDs(ch),
			preds:    make(map[int]*predInfo),
		})
	}
	return units
}

func addPred(units []*unit, to, from int, kind eusocia.EdgeKind, guard *eusocia.Expr, barrier bool) {
	if to == from || to < 0 || from < 0 || to >= len(units) || from >= len(units) {
		return
	}
	p := units[to].preds[from]
	if p == nil {
		p = &predInfo{from: from, kinds: make(map[eusocia.EdgeKind]bool), fromNodeIDs: units[from].nodeIDs}
		p.approval = units[from].node != nil && kindName(units[from].node) == "approve"
		units[to].preds[from] = p
	}
	if barrier {
		p.barrier = true
	} else {
		p.kinds[kind] = true
		if guard != nil {
			p.guards = append(p.guards, guard)
		}
	}
}

// wireUnits adds stage barriers (between sequential sibling groups) and
// explicit edge dependencies to the units of r.
func wireUnits(r *eusocia.Region, units []*unit) {
	directByID := make(map[string]int)
	anyByName := make(map[string]int)
	for _, u := range units {
		if u.node != nil && u.node.ID != "" {
			directByID[u.node.ID] = u.idx
			anyByName[u.node.ID] = u.idx
		}
		if u.region != nil {
			for _, id := range u.nodeIDs {
				if id != "" {
					anyByName[id] = u.idx
				}
			}
			walkRegionNames(u.region, func(id string) {
				if id != "" {
					if _, exists := anyByName[id]; !exists {
						anyByName[id] = u.idx
					}
				}
			})
		}
	}
	var endpointUnits func(name string) []int
	endpointUnits = func(name string) []int {
		if name == "" {
			return nil
		}
		if idx, ok := directByID[name]; ok {
			return []int{idx}
		}
		if idx, ok := anyByName[name]; ok {
			return []int{idx}
		}
		if before, _, found := strings.Cut(name, "."); found {
			return endpointUnits(before)
		}
		return nil
	}

	var previous []int
	for _, group := range barrier.Groups(r) {
		var current []int
		for _, id := range group {
			current = append(current, endpointUnits(id)...)
		}
		if len(current) == 0 {
			continue
		}
		for _, a := range previous {
			for _, b := range current {
				addPred(units, b, a, "", nil, true)
			}
		}
		previous = current
	}

	for _, e := range r.Edges {
		guard := e.Guard
		for _, from := range endpointUnits(e.From.Node) {
			for _, to := range endpointUnits(e.To.Node) {
				addPred(units, to, from, e.Kind, guard, false)
			}
		}
	}
}

// dependents returns, for each unit, the units that wait for it, or false when
// some units wait for each other.
func dependents(units []*unit) ([][]int, bool) {
	left := make([]int, len(units))
	next := make([][]int, len(units))
	var order []int
	for _, u := range units {
		if left[u.idx] = len(u.preds); left[u.idx] == 0 {
			order = append(order, u.idx)
		}
		for from := range u.preds {
			next[from] = append(next[from], u.idx)
		}
	}
	for i := 0; i < len(order); i++ {
		slices.Sort(next[order[i]])
		for _, to := range next[order[i]] {
			if left[to]--; left[to] == 0 {
				order = append(order, to)
			}
		}
	}
	return next, len(order) == len(units)
}

// unitLimit returns how many units of a region may run at once, 0 for any number.
func unitLimit(r *eusocia.Region) int {
	if c := r.Controls.Concurrency; c != nil && *c > 0 {
		return *c
	}
	return 0
}

// execNormalUnits runs the steps and child regions of a region. Each starts as
// soon as everything it depends on is done, up to limit at once.
func execNormalUnits(ctx context.Context, r *eusocia.Region, st *execState, vars map[string]eusocia.Value, limit int) string {
	units := buildUnits(r, st)
	if len(units) == 0 {
		return statusOK
	}
	wireUnits(r, units)
	next, acyclic := dependents(units)
	if !acyclic {
		err := fmt.Errorf("local-shell: region %q has a dependency cycle", r.ID)
		st.noteInfra(err)
		markSubtreeStatus(ctx, st, r, statusInfra)
		return statusInfra
	}
	type readyUnit struct {
		*unit
		since time.Time
	}
	var ready []readyUnit
	left := make([]int, len(units))
	for _, u := range units {
		if left[u.idx] = len(u.preds); left[u.idx] == 0 {
			ready = append(ready, readyUnit{u, time.Now()})
		}
	}
	type endedUnit struct {
		idx    int
		status string
	}
	ended := make(chan endedUnit)
	// A unit reads the statuses of its predecessors only, and those are final
	// before it starts.
	statuses := make([]string, len(units))
	running, stopped := 0, ""
	for {
		for len(ready) > 0 && stopped == "" && (limit == 0 || running < limit) {
			if ctrlStatus, stop := st.checkControl(ctx); stop {
				stopped = ctrlStatus
				break
			}
			u := ready[0]
			ready = ready[1:]
			running++
			go func() {
				ended <- endedUnit{u.idx, runUnit(ctx, u.unit, statuses, st, vars, time.Since(u.since).Milliseconds())}
			}()
		}
		if running == 0 {
			break
		}
		end := <-ended
		running--
		statuses[end.idx] = end.status
		for _, to := range next[end.idx] {
			if left[to]--; left[to] == 0 {
				ready = append(ready, readyUnit{units[to], time.Now()})
			}
		}
	}
	if stopped != "" {
		return stopped
	}
	overall := statusOK
	for _, s := range statuses {
		overall = combineStatus(overall, s)
	}
	// A deliberately omitted approval can leave a dependent blocked
	// without a failed command. Don't report a successful region in that case.
	if overall == statusBlocked {
		return statusDomain
	}
	return overall
}

func execRaceRegion(ctx context.Context, r *eusocia.Region, st *execState, vars map[string]eusocia.Value) string {
	units := buildUnits(r, st)
	if len(units) == 0 {
		return statusOK
	}
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	id := instanceID(ctx, r.ID)
	unitID := func(u *unit) string {
		if u.node != nil {
			return instanceID(ctx, u.node.ID)
		}
		return instanceID(ctx, u.region.ID)
	}
	winner := st.replayState.Races[id]
	if winner == "" {
		// The engine may have died between the winner's finish and the record
		// of its victory.
		first := ^uint64(0)
		for _, u := range units {
			if c := st.replayState.Completed[unitID(u)]; u.node != nil && c.Status == statusOK && c.Seq < first {
				first, winner = c.Seq, unitID(u)
			}
		}
	}
	decided := winner != ""
	type result struct {
		unit   *unit
		status string
	}
	results := make(chan result, len(units))
	for _, u := range units {
		uctx := ctx
		if !decided || unitID(u) != winner {
			uctx = rctx
		}
		go func(u *unit) {
			results <- result{unit: u, status: runUnitRaw(uctx, u, st, vars)}
		}(u)
	}
	if decided {
		// The others have lost already. They only repeat what is on record.
		cancel()
	}
	overall := statusOK
	for range units {
		res := <-results
		if res.status == statusOK && winner == "" {
			winner = unitID(res.unit)
			cancel()
			if st.runLog != nil {
				if err := st.runLog.RecordRaceWon(id, winner); err != nil {
					st.noteInfra(err)
					return statusInfra
				}
			}
		}
		if res.status == statusOK && unitID(res.unit) != winner {
			// It finished too, but too late. Later steps must see one winner.
			st.results(ctx).forget(res.unit.nodeIDs)
			res.status = statusCanceled
		}
		if unitID(res.unit) == winner {
			overall = res.status
		} else if winner == "" {
			overall = combineStatus(overall, res.status)
		}
	}
	return overall
}

func runUnitRaw(ctx context.Context, u *unit, st *execState, vars map[string]eusocia.Value) string {
	if u.node != nil {
		return runNode(ctx, u.node, u.regionID, st, vars, nil, 0)
	}
	return execRegion(ctx, u.region, st, vars)
}

func runUnit(ctx context.Context, u *unit, predStatuses []string, st *execState, vars map[string]eusocia.Value, queueMS int64) string {
	if predHasWaiting(u, predStatuses) {
		return statusWaiting
	}
	// Blocked work must be reconsidered on resume. Never journal it as a
	// completed skip, or the next attempt could replay a missing result.
	if state := dependencyFailure(u, predStatuses); state != "" {
		if u.node == nil {
			markSubtreeStatus(ctx, st, u.region, state)
		} else if state == statusDomain {
			// Direct gate failures still produce negative evidence. Never
			// evaluate a guard, cache entry or command instead of that failure.
			ec := evalCtx{ctx: ctx, st: st, vars: vars, nodeID: u.node.ID}
			result := gateResult(true, true, gateRequireNames(ec, u.node), "", nil)
			recordSimpleStep(ctx, st, u.node, u.regionID, 1, state, queueMS)
			st.results(ctx).store(u.node.ID, result.outputs, state)
			result.status = state
			if err := st.journalOutcome(ctx, nodeRef(ctx, u.node), result, 0, 0); err != nil {
				st.noteInfra(err)
				return statusInfra
			}
		} else {
			recordSimpleStep(ctx, st, u.node, u.regionID, 1, state, queueMS)
			st.results(ctx).setStatus(u.node.ID, state)
		}
		return state
	}
	if u.node != nil {
		return runNodeUnit(ctx, u, predStatuses, st, vars, queueMS)
	}
	if guardFalse(ctx, u, st, vars, "") {
		markSubtreeStatus(ctx, st, u.region, statusSkipped)
		return statusSkipped
	}
	return execRegion(ctx, u.region, st, vars)
}

func runNodeUnit(ctx context.Context, u *unit, predStatuses []string, st *execState, vars map[string]eusocia.Value, queueMS int64) string {
	node := u.node
	if guardFalse(ctx, u, st, vars, node.ID) {
		recordSimpleStep(ctx, st, node, u.regionID, 1, statusSkipped, queueMS)
		st.results(ctx).setStatus(node.ID, statusSkipped)
		return statusSkipped
	}
	preds := make([]predSnapshot, 0, len(u.preds))
	for _, from := range slices.Sorted(maps.Keys(u.preds)) {
		p := u.preds[from]
		preds = append(preds, predSnapshot{
			nodeIDs: p.fromNodeIDs,
			status:  predStatuses[p.from],
			kinds:   p.kinds,
		})
	}
	return runNode(ctx, node, u.regionID, st, vars, preds, queueMS)
}

func dependencyFailure(u *unit, predStatuses []string) string {
	var state string
	for from, p := range u.preds {
		if from < 0 || from >= len(predStatuses) {
			continue
		}
		switch predStatuses[from] {
		case statusSkipped:
			// An ordinary false condition is optional. A skipped approval
			// cannot satisfy a downstream requirement for permission.
			if p.approval {
				return statusBlocked
			}
		case statusBlocked, statusCanceled:
			return statusBlocked
		case statusDomain, statusInfra:
			if !p.barrier && len(p.kinds) == 1 && p.kinds[eusocia.EdgeConditional] {
				continue
			}
			// Keep looking for a blocked prerequisite before resolving a gate.
			if u.node != nil && kindName(u.node) == "gate" {
				state = statusDomain
				continue
			}
			return statusBlocked
		}
	}
	return state
}

func guardFalse(ctx context.Context, u *unit, st *execState, vars map[string]eusocia.Value, nodeID string) bool {
	ec := evalCtx{ctx: ctx, st: st, vars: vars, nodeID: nodeID}
	for _, p := range u.preds {
		for _, g := range p.guards {
			if g == nil {
				continue
			}
			v, err := ec.eval(*g)
			if err != nil || !truthy(v) {
				return true
			}
		}
	}
	return false
}

func recordSimpleStep(ctx context.Context, st *execState, node *eusocia.Node, regionID string, attempt int, status string, queueMS int64) {
	now := time.Now()
	st.recordStep(eusocia.StepDiagnostic{
		NodeID:     node.ID,
		InstanceID: iteratedID(ctx, node),
		Kind:       kindName(node),
		RegionID:   regionID,
		Attempt:    attempt,
		Status:     status,
		StartedAt:  fmtTime(now),
		FinishedAt: fmtTime(now),
		QueueMS:    queueMS,
	})
}

func markSubtreeStatus(ctx context.Context, st *execState, r *eusocia.Region, status string) {
	now := time.Now()
	var walk func(reg *eusocia.Region)
	walk = func(reg *eusocia.Region) {
		if reg == nil {
			return
		}
		for i := range reg.Nodes {
			n := &reg.Nodes[i]
			rid := n.RegionID
			if rid == "" {
				rid = reg.ID
			}
			st.recordStep(eusocia.StepDiagnostic{
				NodeID:     n.ID,
				InstanceID: iteratedID(ctx, n),
				Kind:       kindName(n),
				RegionID:   rid,
				Attempt:    1,
				Status:     status,
				StartedAt:  fmtTime(now),
				FinishedAt: fmtTime(now),
			})
			st.results(ctx).setStatus(n.ID, status)
		}
		for i := range reg.Children {
			walk(&reg.Children[i])
		}
	}
	walk(r)
}

func collectNodeIDs(r *eusocia.Region) []string {
	if r == nil {
		return nil
	}
	var out []string
	for _, n := range r.Nodes {
		out = append(out, n.ID)
	}
	for i := range r.Children {
		out = append(out, collectNodeIDs(&r.Children[i])...)
	}
	return out
}

func walkRegionNames(r *eusocia.Region, fn func(string)) {
	if r == nil {
		return
	}
	fn(r.ID)
	for i := range r.Children {
		walkRegionNames(&r.Children[i], fn)
	}
}

func collectExports(ctx context.Context, root *eusocia.Region, st *execState) {
	collectRegionExports(ctx, root, st, st.baseVars)
}

func collectRegionExports(ctx context.Context, r *eusocia.Region, st *execState, vars map[string]eusocia.Value) {
	if r == nil {
		return
	}
	ec := evalCtx{ctx: ctx, st: st, vars: vars, nodeID: barrier.End(r.ID)}
	for _, out := range r.Exports {
		if out.Value == nil {
			continue
		}
		v, err := ec.eval(*out.Value)
		if err != nil {
			continue
		}
		name := out.Name
		if name == "" {
			continue
		}
		st.results(ctx).setValue(name, v)
		if r.ID != "" {
			st.results(ctx).setValue(r.ID+"."+name, v)
		}
	}
	for i := range r.Children {
		collectRegionExports(ctx, &r.Children[i], st, vars)
	}
}

// maxParallel returns the number of steps with effects that may run at once.
func maxParallel(opts LocalOptions) int {
	if opts.MaxParallel > 0 {
		return opts.MaxParallel
	}
	return max(16, 2*runtime.NumCPU())
}

// takeSlot waits until another step with effects may run, and returns how long
// that took. It fails only when ctx ends first.
func (st *execState) takeSlot(ctx context.Context) (time.Duration, error) {
	start := time.Now()
	select {
	case st.slots <- struct{}{}:
	case <-ctx.Done():
		return time.Since(start), ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		st.freeSlot()
		return time.Since(start), err
	}
	return time.Since(start), nil
}

func (st *execState) freeSlot() { <-st.slots }

// --- node execution --------------------------------------------------------

func (st *execState) closeAdapterPool() {
	if st != nil && st.adapterPool != nil {
		st.adapterPool.Close()
	}
}

type nodeResult struct {
	status    string
	outputs   map[string]eusocia.Value
	cost      int64
	adapter   string
	evidence  []string
	signalSeq uint64
	cacheHit  bool
	stepError string
	err       error
	// cutOff marks a step that was not run again after a crash.
	cutOff bool
}

func infraResult(err error) nodeResult {
	return nodeResult{
		status: statusInfra,
		outputs: map[string]eusocia.Value{
			"ok":        boolVal(false),
			"exit_code": intVal(-1),
		},
		err: err,
	}
}

func runNode(ctx context.Context, node *eusocia.Node, regionID string, st *execState, vars map[string]eusocia.Value, preds []predSnapshot, queueMS int64) string {
	ref := nodeRef(ctx, node)
	if replayedStatus, hit := st.tryReplayNode(ctx, ref, node); hit {
		return replayedStatus
	}
	nodeID := node.ID
	skip := func() string {
		recordSimpleStep(ctx, st, node, regionID, 1, statusSkipped, queueMS)
		st.results(ctx).setStatus(nodeID, statusSkipped)
		if err := st.journalOutcome(ctx, ref, nodeResult{status: statusSkipped}, 0, 0); err != nil {
			st.noteInfra(err)
			return statusInfra
		}
		return statusSkipped
	}
	ec0 := evalCtx{ctx: ctx, st: st, vars: vars, nodeID: nodeID}
	if ctx.Err() != nil {
		recordSimpleStep(ctx, st, node, regionID, 1, statusCanceled, queueMS)
		st.results(ctx).setStatus(nodeID, statusCanceled)
		return statusCanceled
	}
	// when / condition gates.
	for _, attr := range []string{"when", "condition"} {
		if expr, ok := configExprOf(node, attr); ok {
			v, err := ec0.eval(expr)
			if err != nil {
				res := infraResult(fmt.Errorf("local-shell: node %q %s: %w", nodeID, attr, err))
				recordAttemptStep(ctx, st, node, regionID, 1, res, time.Now(), time.Now(), queueMS)
				st.results(ctx).store(nodeID, res.outputs, res.status)
				st.noteInfra(res.err)
				return statusInfra
			}
			if !truthy(v) {
				return skip()
			}
		}
	}
	if node.Controls.Condition != nil {
		v, err := ec0.eval(*node.Controls.Condition)
		if err != nil {
			res := infraResult(fmt.Errorf("local-shell: node %q condition: %w", nodeID, err))
			recordAttemptStep(ctx, st, node, regionID, 1, res, time.Now(), time.Now(), queueMS)
			st.results(ctx).store(nodeID, res.outputs, res.status)
			st.noteInfra(res.err)
			return statusInfra
		}
		if !truthy(v) {
			return skip()
		}
	}

	if res, done := st.interruptPolicy(ec0, ref, node); done {
		now := time.Now()
		recordAttemptStep(ctx, st, node, regionID, 1, res, now, now, queueMS)
		st.results(ctx).store(nodeID, res.outputs, res.status)
		if res.status != statusWaiting {
			if err := st.journalOutcome(ctx, ref, res, 0, 0); err != nil {
				res = infraResult(err)
			}
		}
		st.noteInfra(res.err)
		return res.status
	}

	// Node-scoped environment/secrets: resolved once, only in this
	// node's process environment (never via global state).
	_, secretsMap, envPairs, err := ec0.resolveNodeEnv(node)
	if err != nil {
		res := infraResult(fmt.Errorf("local-shell: node %q env: %w", nodeID, err))
		recordAttemptStep(ctx, st, node, regionID, 1, res, time.Now(), time.Now(), queueMS)
		st.results(ctx).store(nodeID, res.outputs, res.status)
		st.noteInfra(res.err)
		return statusInfra
	}

	timeout := nodeTimeout(ec0, node)
	addAttempts, backoff := retryPolicy(ec0, node)

	status := statusOK
	var finalRes nodeResult
	var totalNodeCost int64
	ctx = withBudget(ctx, nodeID, node.Controls.Budget)
	// What this step did and spent before the run was resumed still counts.
	past := st.pastTries(ref)
	totalNodeCost = past.CostMicros
	st.spend(ctx, totalNodeCost)
	attempt := min(past.Done, addAttempts)
	for ; attempt <= addAttempts; attempt++ {
		if attempt > past.Done {
			// Between attempts nothing is in flight. If the engine dies now, the
			// step is not an interrupted one.
			if err := st.journalAttempt(ref, status, attempt, totalNodeCost); err != nil {
				st.noteInfra(err)
				return statusInfra
			}
			if serr := sleepCtx(ctx, backoffDelay(backoff, attempt)); serr != nil {
				recordSimpleStep(ctx, st, node, regionID, attempt+1, statusCanceled, 0)
				st.results(ctx).setStatus(nodeID, statusCanceled)
				return statusCanceled
			}
		}
		var waited time.Duration
		if hasEffects(st, node) {
			var serr error
			if waited, serr = st.takeSlot(ctx); serr != nil {
				recordSimpleStep(ctx, st, node, regionID, attempt+1, statusCanceled, queueMS+waited.Milliseconds())
				st.results(ctx).setStatus(nodeID, statusCanceled)
				return statusCanceled
			}
		}
		attemptCtx := ctx
		cancel := context.CancelFunc(func() {})
		if timeout > 0 {
			attemptCtx, cancel = context.WithTimeout(ctx, timeout)
		}
		ec := evalCtx{ctx: attemptCtx, st: st, vars: vars, nodeID: nodeID}
		start := time.Now()
		var res nodeResult
		why := overBudget(ctx)
		if why != "" && hasEffects(st, node) {
			res = nodeResult{status: statusDomain, stepError: why, outputs: map[string]eusocia.Value{
				"ok": boolVal(false), "exit_code": intVal(-1), "error": strVal(why),
			}}
			attempt = addAttempts
		} else {
			res = execOnceWithCache(attemptCtx, ctx, node, ec, envPairs, secretsMap, preds)
		}
		if hasEffects(st, node) {
			st.freeSlot()
		}
		if res.stepError == "" && res.status == statusInfra && res.err != nil {
			res.stepError = res.err.Error()
		}
		st.mask(&res)
		finish := time.Now()
		q := waited.Milliseconds()
		if attempt == 0 {
			q += queueMS
		}
		recordAttemptStep(ctx, st, node, regionID, attempt+1, res, start, finish, q)
		st.spend(ctx, res.cost)
		totalNodeCost += res.cost
		st.results(ctx).store(nodeID, res.outputs, res.status)
		if res.status == statusInfra && res.err != nil {
			st.noteInfra(res.err)
		}
		cancel()
		status = res.status
		finalRes = res
		if status == statusOK || status == statusSkipped || status == statusCanceled || status == statusWaiting {
			break
		}
	}
	if err := st.journalOutcome(ctx, ref, finalRes, min(attempt, addAttempts), totalNodeCost); err != nil {
		st.noteInfra(err)
		return statusInfra
	}
	return status
}

func recordAttemptStep(ctx context.Context, st *execState, node *eusocia.Node, regionID string, attempt int, res nodeResult, start, finish time.Time, queueMS int64) {
	dur := finish.Sub(start)
	st.recordStep(eusocia.StepDiagnostic{
		NodeID:          node.ID,
		InstanceID:      iteratedID(ctx, node),
		Kind:            kindName(node),
		RegionID:        regionID,
		Attempt:         attempt,
		Status:          res.status,
		StartedAt:       fmtTime(start),
		FinishedAt:      fmtTime(finish),
		DurationMS:      dur.Milliseconds(),
		QueueMS:         queueMS,
		CostMicrosUSD:   res.cost,
		Adapter:         res.adapter,
		CacheHit:        res.cacheHit,
		SlowWarning:     st.isSlow(dur),
		Error:           res.stepError,
		EvidenceDigests: res.evidence,
	})
}

func backoffDelay(backoff time.Duration, attempt int) time.Duration {
	if backoff <= 0 || attempt <= 0 {
		return backoff
	}
	if attempt == 1 {
		return backoff
	}
	d := backoff
	for i := 1; i < attempt; i++ {
		if d >= 15*time.Second {
			return 30 * time.Second
		}
		d *= 2
	}
	return d
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func collectHandlerSubgraph(ir *eusocia.IR, nodeID string) ([]eusocia.Node, []eusocia.Region, []eusocia.Edge) {
	if ir == nil || nodeID == "" {
		return nil, nil, nil
	}
	prefix := nodeID + "."
	var childNodes []eusocia.Node
	var childRegions []eusocia.Region
	var childEdges []eusocia.Edge
	var walk func(r *eusocia.Region)
	walk = func(r *eusocia.Region) {
		if r == nil {
			return
		}
		for _, n := range r.Nodes {
			if strings.HasPrefix(n.ID, prefix) {
				childNodes = append(childNodes, n)
			}
		}
		for _, e := range r.Edges {
			if strings.HasPrefix(e.From.Node, prefix) && strings.HasPrefix(e.To.Node, prefix) {
				childEdges = append(childEdges, e)
			}
		}
		for i := range r.Children {
			ch := &r.Children[i]
			if strings.HasPrefix(ch.ID, prefix) {
				childRegions = append(childRegions, *ch)
				continue
			}
			walk(ch)
		}
	}
	walk(&ir.Root)
	return childNodes, childRegions, childEdges
}

func execKindHandler(ctx context.Context, node *eusocia.Node, handler NodeHandler, ec evalCtx, envPairs []string) nodeResult {
	var childNodes []eusocia.Node
	var childRegions []eusocia.Region
	var childEdges []eusocia.Edge
	var ir *eusocia.IR
	var runID string
	var nodeOutputs map[string]map[string]eusocia.Value
	var rt eusocia.Runtime
	if ec.st != nil {
		ir = ec.st.ir
		runID = ec.st.runID
		nodeOutputs = ec.results().all()
		rt = ec.st.rt
	}
	if ir != nil && node != nil {
		childNodes, childRegions, childEdges = collectHandlerSubgraph(ir, node.ID)
	}
	req := NodeRequest{
		Node:         node,
		IR:           ir,
		ChildNodes:   childNodes,
		ChildRegions: childRegions,
		ChildEdges:   childEdges,
		RunID:        runID,
		WorkDir:      workingDir(ec, node),
		Vars:         copyVars(ec.vars),
		NodeOutputs:  nodeOutputs,
		Env:          append([]string(nil), envPairs...),
		Runtime:      rt,

		InstanceID:     ec.ref(node).Key(),
		IdempotencyKey: ec.stepKey,
	}
	resp, err := handler(ctx, req)
	if err != nil {
		return infraResult(err)
	}
	status := strings.TrimSpace(resp.Status)
	switch status {
	case "":
		status = statusOK
	case statusOK, statusSkipped, statusCanceled, statusWaiting, statusDomain, statusInfra:
	default:
		return infraResult(fmt.Errorf("kind handler %q returned unsupported status %q", kindName(node), status))
	}
	if status == statusWaiting && ec.st != nil && node != nil {
		waitKind := resp.WaitKind
		if waitKind == "" {
			waitKind = resp.FaultKind
		}
		if waitKind == "" {
			waitKind = kindName(node)
		}
		ec.st.noteWait(ec.ref(node), waitKind, resp.WaitMessage, resp.WaitSignal, resp.WakeAt)
		if strings.TrimSpace(resp.FaultKind) != "" && ec.st.runLog != nil {
			_ = ec.st.runLog.RecordFaulted(ec.ref(node), resp.FaultKind, resp.WaitMessage, resp.FaultResources, resp.FaultDigest)
		}
	}
	var outputs map[string]eusocia.Value
	if len(resp.Outputs) > 0 {
		outputs = make(map[string]eusocia.Value, len(resp.Outputs))
		for k, v := range resp.Outputs {
			outputs[k] = v
		}
	}
	return nodeResult{
		status:   status,
		outputs:  outputs,
		cost:     resp.CostMicros,
		evidence: append([]string(nil), resp.Evidence...),
		adapter:  kindName(node),
	}
}

// hasEffects reports whether running a node can change something outside the
// engine, which is what makes an interrupted attempt worth knowing about.
func hasEffects(st *execState, node *eusocia.Node) bool {
	if _, ok := st.lookupKindHandler(node); ok {
		return true
	}
	name := kindName(node)
	if _, ok := adapterEntryFor(st, name, node.Kind.Dialect); ok {
		return true
	}
	switch name {
	case "shell", "worker", "agent", "exec", "verify":
		return true
	case "gate", "container", "cell":
		return hasNodeAttr(node, "command") || hasNodeAttr(node, "argv")
	}
	return false
}

func execOnce(attemptCtx, parentCtx context.Context, node *eusocia.Node, ec evalCtx, envPairs []string, secretsMap map[string]string, preds []predSnapshot) nodeResult {
	st := ec.st
	if hasEffects(st, node) {
		key, err := st.beginStep(ec.ref(node))
		if err != nil {
			return infraResult(err)
		}
		ec.stepKey = key
	}
	if h, ok := st.lookupKindHandler(node); ok {
		return execKindHandler(attemptCtx, node, h, ec, envPairs)
	}
	name := kindName(node)
	dialect := node.Kind.Dialect
	if entry, ok := adapterEntryFor(st, name, dialect); ok {
		return execAdapter(attemptCtx, parentCtx, node, ec, entry, envPairs, secretsMap, preds)
	}
	switch name {
	case "shell", "worker", "agent":
		return execProcessNode(attemptCtx, parentCtx, node, ec, envPairs, preds, modeShell)
	case "exec":
		return execProcessNode(attemptCtx, parentCtx, node, ec, envPairs, preds, modeExec)
	case "verify":
		return execProcessNode(attemptCtx, parentCtx, node, ec, envPairs, preds, modeVerify)
	case "gate":
		return execGate(attemptCtx, parentCtx, node, ec, envPairs, preds)
	case "join":
		return execJoin(preds, ec)
	case "route":
		return execRoute(node, ec)
	case "approve":
		return execApproveNode(node, ec)
	case "subscribe":
		return execSubscribeNode(node, ec)
	case "pause":
		return execPauseNode(node, ec)
	case "container", "cell":
		return execCellNode(attemptCtx, parentCtx, node, ec, envPairs, preds)
	default:
		if dialect != "" && dialect != "core" {
			return infraResult(fmt.Errorf("local-shell: node %q: no adapter lockfile entry for dialect %q", node.ID, dialect))
		}
		return infraResult(fmt.Errorf("local-shell: node %q: unsupported kind %q", node.ID, name))
	}
}

func adapterEntryFor(st *execState, name, dialect string) (eusocia.AdapterLockEntry, bool) {
	if strings.TrimSpace(dialect) == "" {
		return eusocia.AdapterLockEntry{}, false
	}
	entry, ok := stdio.LookupByDialect(st.lockfile, dialect)
	if !ok {
		return eusocia.AdapterLockEntry{}, false
	}
	if dialect == "core" && isNativeKind(name) {
		return eusocia.AdapterLockEntry{}, false
	}
	return entry, true
}

func isNativeKind(name string) bool {
	switch name {
	case "shell", "exec", "verify", "gate", "worker", "agent", "join", "route",
		"approve", "pause", "subscribe", "container", "cell", "pipeline", "stage", "group", "parallel",
		"matrix", "scatter", "race", "loop", "swarm":
		return true
	}
	return false
}

func adapterDisplayName(entry eusocia.AdapterLockEntry) string {
	for _, s := range []string{entry.Name, entry.Dialect, entry.Command} {
		if v := strings.TrimSpace(s); v != "" {
			return v
		}
	}
	return "unknown"
}

// --- process nodes ---------------------------------------------------------

const (
	modeShell = iota
	modeExec
	modeVerify
)

func execProcessNode(attemptCtx, parentCtx context.Context, node *eusocia.Node, ec evalCtx, envPairs []string, preds []predSnapshot, mode int) nodeResult {
	shellCmd, argv, err := commandForNode(ec, node, mode)
	if err != nil {
		return infraResult(err)
	}
	dir := workingDir(ec, node)
	stdin := stdinForNode(ec, node, preds)
	if inst := ec.results().cellFor(node.ID).CellInstance; inst != nil {
		return execProcessInCell(attemptCtx, inst, node, shellCmd, argv, dir, ec.processEnv(envPairs), stdin)
	}
	pr := runProcess(parentCtx, attemptCtx, shellCmd, argv, dir, ec.processEnv(envPairs), stdin)
	outputs := processOutputs(pr)
	res := nodeResult{status: pr.status, outputs: outputs}
	if d := processEvidence(pr); d != "" {
		res.evidence = []string{d}
	}
	if pr.status == statusInfra || pr.status == statusCanceled {
		res.err = pr.err
	}
	return res
}

func commandForNode(ec evalCtx, node *eusocia.Node, mode int) (string, []string, error) {
	cmdStr, _, _ := ec.attrString(node, "command")
	var argv []string
	if v, ok, err := ec.attr(node, "argv"); err == nil && ok {
		argv = argvFromValue(v)
	}
	switch mode {
	case modeExec:
		if len(argv) > 0 {
			return "", argv, nil
		}
		if cmdStr != "" {
			return cmdStr, nil, nil
		}
		return "", nil, fmt.Errorf("local-shell: node %q: exec requires an argv attribute", node.ID)
	case modeVerify:
		if cmdStr != "" {
			return cmdStr, nil, nil
		}
		if len(argv) > 0 {
			return "", argv, nil
		}
		return "", nil, fmt.Errorf("local-shell: node %q: verify requires a command or argv attribute", node.ID)
	default: // shell-like
		if cmdStr != "" {
			return cmdStr, nil, nil
		}
		if len(argv) > 0 {
			return "", argv, nil
		}
		return "", nil, fmt.Errorf("local-shell: node %q: requires a command or argv attribute", node.ID)
	}
}

type procResult struct {
	stdout   string
	stderr   string
	exitCode int
	status   string
	err      error
}

const defaultMaxProcessOutputBytes = 8 << 20

type boundedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func newBoundedBuffer(limit int) *boundedBuffer {
	if limit <= 0 {
		limit = defaultMaxProcessOutputBytes
	}
	return &boundedBuffer{limit: limit}
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if remaining := b.limit - b.buf.Len(); remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
			b.truncated = true
		}
		_, _ = b.buf.Write(p)
	} else if len(p) > 0 {
		b.truncated = true
	}
	return n, nil
}

func (b *boundedBuffer) String() string {
	s := b.buf.String()
	if b.truncated {
		return s + "\n...[truncated]..."
	}
	return s
}

// outputGrace is how long the output of a step may stay open after the step has
// ended, or was killed, before that counts as an error.
const outputGrace = 5 * time.Second

func runProcess(parentCtx, attemptCtx context.Context, shellCmd string, argv []string, dir string, envPairs []string, stdin string) procResult {
	var cmd *exec.Cmd
	if shellCmd != "" {
		cmd = exec.CommandContext(attemptCtx, "sh", "-c", shellCmd)
	} else {
		cmd = exec.CommandContext(attemptCtx, argv[0], argv[1:]...)
	}
	if dir != "" {
		cmd.Dir = dir
	}
	configureProcessGroup(cmd)
	cmd.Env = append(stepenv.Inherited(), envPairs...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	outBuf := newBoundedBuffer(defaultMaxProcessOutputBytes)
	errBuf := newBoundedBuffer(defaultMaxProcessOutputBytes)
	cmd.Stdout = outBuf
	cmd.Stderr = errBuf
	release, err := stepenv.TrackWorker(cmd)
	if err != nil {
		return procResult{status: statusInfra, exitCode: -1, err: fmt.Errorf("local-shell: track worker: %w", err)}
	}
	defer release()
	err = cmd.Run()
	pr := procResult{
		stdout:   strings.TrimSpace(outBuf.String()),
		stderr:   strings.TrimSpace(errBuf.String()),
		exitCode: -1,
	}
	if cmd.ProcessState != nil {
		pr.exitCode = cmd.ProcessState.ExitCode()
	}
	if attemptCtx.Err() != nil {
		if parentCtx.Err() != nil {
			pr.status = statusCanceled
			pr.err = fmt.Errorf("local-shell: canceled: %w", parentCtx.Err())
		} else {
			pr.status = statusInfra
			pr.err = fmt.Errorf("local-shell: command timed out: %w", attemptCtx.Err())
		}
		return pr
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			pr.exitCode = ee.ExitCode()
			pr.status = statusDomain
			return pr
		}
		pr.status = statusInfra
		pr.err = fmt.Errorf("local-shell: run command: %w", err)
		return pr
	}
	pr.status = statusOK
	if pr.exitCode == -1 {
		pr.exitCode = 0
	}
	return pr
}

func processOutputs(pr procResult) map[string]eusocia.Value {
	out := map[string]eusocia.Value{
		"stdout":    strVal(pr.stdout),
		"stderr":    strVal(pr.stderr),
		"exit_code": intVal(int64(pr.exitCode)),
		"ok":        boolVal(pr.status == statusOK),
		"report":    strVal(pr.stdout),
		"result":    strVal(pr.stdout),
		"evidence":  strVal(processEvidence(pr)),
	}
	return out
}

func evidenceDigest(stdout, stderr string) string {
	sum := sha256.Sum256([]byte(stdout + "\x00" + stderr))
	return hex.EncodeToString(sum[:])
}

// processEvidence digests a completed process run (including silent
// ones) so verify/gate evidence is present whenever a command ran.
func processEvidence(pr procResult) string {
	if pr.exitCode == -1 {
		return ""
	}
	return evidenceDigest(pr.stdout+"\x00"+strconv.Itoa(pr.exitCode), pr.stderr)
}

func stdinForNode(ec evalCtx, node *eusocia.Node, preds []predSnapshot) string {
	for _, b := range node.Inputs {
		if b.Port == "stdin" {
			if v, err := ec.eval(b.Value); err == nil {
				return valueToString(v)
			}
		}
	}
	for _, p := range preds {
		if p.kinds[eusocia.EdgePipe] || p.kinds[eusocia.EdgeData] {
			for _, nid := range p.nodeIDs {
				if v, ok := ec.results().port(nid, "stdout"); ok {
					if s := valueToString(v); s != "" {
						return s
					}
				}
			}
		}
	}
	return ""
}

func (ec evalCtx) workingDir(node *eusocia.Node) string {
	wd := ""
	for _, name := range []string{"working_dir", "working-dir", "workdir", "work-dir", "dir", "cwd"} {
		if s, ok, _ := ec.attrString(node, name); ok && s != "" {
			wd = s
			break
		}
	}
	if wd == "" {
		return ec.st.rt.WorkDir
	}
	if !filepath.IsAbs(wd) && ec.st.rt.WorkDir != "" {
		return filepath.Join(ec.st.rt.WorkDir, wd)
	}
	return wd
}

func workingDir(ec evalCtx, node *eusocia.Node) string {
	return ec.workingDir(node)
}

// --- gate ------------------------------------------------------------------

func execGate(attemptCtx, parentCtx context.Context, node *eusocia.Node, ec evalCtx, envPairs []string, preds []predSnapshot) nodeResult {
	fail := false
	predFailed := false
	for _, p := range preds {
		if p.status == statusDomain || p.status == statusInfra {
			predFailed = true
		}
	}
	reqNames := gateRequireNames(ec, node)
	for _, rn := range reqNames {
		if !ec.satisfied(rn) {
			fail = true
		}
	}
	if expr, ok := configExprOf(node, "evidence"); ok {
		v, err := ec.eval(expr)
		if err != nil || !truthy(v) {
			fail = true
		}
	}
	if predFailed {
		fail = true
	}

	stdout := ""
	var evidence []string
	if !fail {
		cmdStr, _, _ := ec.attrString(node, "command")
		var argv []string
		if v, ok, err := ec.attr(node, "argv"); err == nil && ok {
			argv = argvFromValue(v)
		}
		if cmdStr != "" || len(argv) > 0 {
			dir := workingDir(ec, node)
			pr := runProcess(parentCtx, attemptCtx, cmdStr, argv, dir, ec.processEnv(envPairs), "")
			stdout = pr.stdout
			if d := processEvidence(pr); d != "" {
				evidence = []string{d}
			}
			if pr.status == statusInfra {
				return nodeResult{
					status: statusInfra,
					outputs: map[string]eusocia.Value{
						"ok": boolVal(false), "stdout": strVal(pr.stdout),
						"stderr": strVal(pr.stderr), "exit_code": intVal(int64(pr.exitCode)),
						"report": strVal(pr.stdout), "evidence": strVal(""),
					},
					evidence: evidence,
					err:      pr.err,
				}
			}
			if pr.status == statusCanceled {
				return nodeResult{
					status: statusCanceled,
					outputs: map[string]eusocia.Value{
						"ok": boolVal(false), "stdout": strVal(pr.stdout),
						"stderr": strVal(pr.stderr), "exit_code": intVal(int64(pr.exitCode)),
						"report": strVal(pr.stdout), "evidence": strVal(""),
					},
					evidence: evidence,
					err:      pr.err,
				}
			}
			if pr.status != statusOK {
				fail = true
			}
		}
	}

	return gateResult(fail, predFailed, reqNames, stdout, evidence)
}

func gateResult(fail, predFailed bool, reqNames []string, stdout string, evidence []string) nodeResult {
	status := statusOK
	if fail {
		status = statusDomain
	}
	ev := stdout
	if ev == "" {
		ev = strings.Join(reqNames, ",")
	}
	outputs := map[string]eusocia.Value{
		"ok":        boolVal(!fail),
		"stdout":    strVal(stdout),
		"report":    strVal(stdout),
		"evidence":  strVal(ev),
		"exit_code": intVal(0),
	}
	if fail && (predFailed || len(reqNames) > 0) {
		outputs["exit_code"] = intVal(1)
	}
	return nodeResult{status: status, outputs: outputs, evidence: evidence}
}

func gateRequireNames(ec evalCtx, node *eusocia.Node) []string {
	for _, attr := range []string{"require", "requires", "required"} {
		expr, ok := configExprOf(node, attr)
		if !ok {
			continue
		}
		if expr.Kind == eusocia.ExprPort || expr.Kind == eusocia.ExprIdent {
			return []string{exprRefName(ec, expr)}
		}
		if elems := exprListElems(expr); elems != nil {
			names := make([]string, 0, len(elems))
			for _, el := range elems {
				names = append(names, exprRefName(ec, el))
			}
			return names
		}
		v, err := ec.eval(expr)
		if err != nil {
			continue
		}
		if v.Kind == eusocia.ValueList {
			names := make([]string, 0, len(v.List))
			for _, item := range v.List {
				names = append(names, valueToString(item))
			}
			return names
		}
		if s := valueToString(v); s != "" {
			return []string{s}
		}
		return nil
	}
	return nil
}

func exprListElems(expr eusocia.Expr) []eusocia.Expr {
	if len(expr.List) > 0 {
		return expr.List
	}
	if expr.Kind == eusocia.ExprList && len(expr.Args) > 0 {
		return expr.Args
	}
	return nil
}

func exprRefName(ec evalCtx, el eusocia.Expr) string {
	switch el.Kind {
	case eusocia.ExprPort:
		if el.Ident != "" && el.Port != "" {
			return el.Ident + "." + el.Port
		}
		if el.Port != "" {
			return el.Port
		}
		return el.Ident
	case eusocia.ExprIdent:
		return el.Ident
	}
	v, err := ec.eval(el)
	if err != nil {
		return ""
	}
	return valueToString(v)
}

// --- join / route ------------------------------------------------------------

func execJoin(preds []predSnapshot, ec evalCtx) nodeResult {
	merged := make(map[string]eusocia.Value)
	result := ""
	for _, p := range preds {
		for _, nid := range p.nodeIDs {
			ports, ok := ec.results().portsOf(nid)
			if !ok {
				continue
			}
			for k, v := range ports {
				merged[k] = v
			}
			if v, has := ports["stdout"]; has && result == "" {
				result = valueToString(v)
			}
		}
	}
	return nodeResult{
		status: statusOK,
		outputs: map[string]eusocia.Value{
			"ok":      boolVal(true),
			"result":  strVal(result),
			"stdout":  strVal(result),
			"outputs": {Kind: eusocia.ValueMap, Map: merged},
		},
	}
}

func execRoute(node *eusocia.Node, ec evalCtx) nodeResult {
	v, ok, err := ec.attr(node, "on")
	if !ok || err != nil {
		for _, b := range node.Inputs {
			if b.Port == "on" {
				v, err = ec.eval(b.Value)
				ok = err == nil
				break
			}
		}
	}
	if !ok || err != nil {
		missing := fmt.Errorf("local-shell: node %q: route requires an \"on\" predicate", node.ID)
		return nodeResult{status: statusInfra, outputs: map[string]eusocia.Value{"ok": boolVal(false)}, err: missing}
	}
	return nodeResult{
		status: statusOK,
		outputs: map[string]eusocia.Value{
			"ok":     boolVal(true),
			"result": strVal(valueToString(v)),
			"on":     v,
		},
	}
}

// --- adapter nodes -----------------------------------------------------------

var genericConfigAttrs = map[string]bool{
	"env": true, "secrets": true, "timeout": true, "timeout_ms": true,
	"retry": true, "retries": true, "retry_backoff": true, "backoff": true,
	"when": true, "condition": true, "working_dir": true, "workdir": true,
	"dir": true, "cwd": true, "cache": true, "budget": true,
	"on_interrupt": true,
}

// adapterConfig reports incomplete evaluation so cache lookup cannot turn a
// failed expression into the same key as an absent attribute.
func adapterConfig(ec evalCtx, node *eusocia.Node) (map[string]eusocia.Value, bool) {
	complete := true
	config := make(map[string]eusocia.Value)
	names := make([]string, 0, len(node.Config))
	seen := make(map[string]bool)
	for _, a := range node.Config {
		if !seen[a.Name] {
			seen[a.Name] = true
			names = append(names, a.Name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		if genericConfigAttrs[name] {
			continue
		}
		expr, _ := configExprOf(node, name)
		v, err := ec.eval(expr)
		if err == nil {
			config[name] = v
		} else {
			complete = false
		}
	}
	return config, complete
}

func execAdapter(attemptCtx, parentCtx context.Context, node *eusocia.Node, ec evalCtx, entry eusocia.AdapterLockEntry, envPairs []string, secretsMap map[string]string, preds []predSnapshot) nodeResult {
	st := ec.st
	envPairs = append(slices.Clip(envPairs), st.originVar(adapterOrigin))
	dir := workingDir(ec, node)
	kind := node.Kind.Name
	if kind == "" {
		kind = node.Kind.Dialect
	}
	config, _ := adapterConfig(ec, node)
	artifacts := make(map[string]string)
	for _, b := range node.Inputs {
		if b.Port == "env" || b.Port == "stdin" {
			continue
		}
		v, err := ec.eval(b.Value)
		if err == nil {
			if s := valueToString(v); s != "" {
				artifacts[b.Port] = s
			}
		}
	}
	if stdin := stdinForNode(ec, node, preds); stdin != "" {
		artifacts["stdin"] = stdin
		if _, has := config["stdin"]; !has {
			config["stdin"] = strVal(stdin)
		}
	}
	var timeoutMS int64
	if d := nodeTimeout(ec, node); d > 0 {
		timeoutMS = d.Milliseconds()
	}

	req := eusocia.AdapterInvokeRequest{
		NodeID:       node.ID,
		Kind:         kind,
		Config:       config,
		Artifacts:    artifacts,
		Secrets:      secretsMap,
		WorkspaceDir: dir,
		TimeoutMS:    timeoutMS,

		IdempotencyKey: ec.stepKey,
	}
	var (
		result eusocia.AdapterResult
		diag   eusocia.StepDiagnostic
		err    error
	)
	if st != nil && st.adapterPool != nil {
		result, diag, err = st.adapterPool.Run(attemptCtx, entry, dir, envPairs, req, st.opts.OnEvent, nil)
	} else {
		var ropts []stdio.RunnerOption
		if st.opts.OnEvent != nil {
			fn := st.opts.OnEvent
			ropts = append(ropts, stdio.WithOnEvent(fn))
		}
		if len(envPairs) > 0 {
			ropts = append(ropts, stdio.WithEnv(envPairs...))
		}
		runner := stdio.NewRunner(entry, ropts...)
		runner.Dir = dir
		result, diag, err = runner.Run(attemptCtx, req)
	}
	status := result.Status
	if status == "" {
		status = statusInfra
	}
	var resErr error
	if err != nil {
		resErr = err
		if parentCtx.Err() != nil {
			status = statusCanceled
			resErr = fmt.Errorf("local-shell: adapter canceled: %w", parentCtx.Err())
		} else {
			status = statusInfra
		}
	}
	stepErr := strings.TrimSpace(result.Error)
	if stepErr == "" && resErr != nil {
		stepErr = resErr.Error()
	}
	outputs := make(map[string]eusocia.Value, len(result.Outputs)+3)
	for k, v := range result.Outputs {
		outputs[k] = v
	}
	if _, ok := outputs["ok"]; !ok {
		outputs["ok"] = boolVal(status == statusOK)
	}
	if _, ok := outputs["stdout"]; !ok {
		if v, has := result.Outputs["result"]; has {
			outputs["stdout"] = v
		}
	}
	if stepErr != "" {
		if _, ok := outputs["error"]; !ok {
			outputs["error"] = strVal(stepErr)
		}
	}
	adapter := diag.Adapter
	if adapter == "" {
		adapter = adapterDisplayName(entry)
	}
	return nodeResult{
		status:    status,
		outputs:   outputs,
		cost:      result.CostMicrosUSD,
		adapter:   adapter,
		evidence:  diag.EvidenceDigests,
		stepError: stepErr,
		err:       resErr,
	}
}

// --- timeout / retry configuration ------------------------------------------

func nodeTimeout(ec evalCtx, node *eusocia.Node) time.Duration {
	if node.Controls.Timeout != nil && *node.Controls.Timeout > 0 {
		return *node.Controls.Timeout
	}
	if v, ok, err := ec.attr(node, "timeout"); err == nil && ok {
		if d := durationFromValue(v); d > 0 {
			return d
		}
	}
	if v, ok, err := ec.attr(node, "timeout_ms"); err == nil && ok {
		if n := intFromValue(v); n > 0 {
			return time.Duration(n) * time.Millisecond
		}
	}
	return 0
}

func retryPolicy(ec evalCtx, node *eusocia.Node) (int, time.Duration) {
	additional := 0
	var backoff time.Duration
	if node.Controls.Retry != nil {
		additional = int(node.Controls.Retry.AdditionalAttempts)
		backoff = node.Controls.Retry.InitialBackoff
	}
	if additional == 0 {
		for _, name := range []string{"retry", "retries"} {
			if v, ok, err := ec.attr(node, name); err == nil && ok {
				if n := intFromValue(v); n > 0 {
					additional = int(n)
				}
				break
			}
		}
	}
	if backoff == 0 {
		for _, name := range []string{"retry_backoff", "backoff"} {
			if v, ok, err := ec.attr(node, name); err == nil && ok {
				if d := durationFromValue(v); d > 0 {
					backoff = d
				}
				break
			}
		}
	}
	if additional < 0 || !effects.For(node).Retry {
		additional = 0
	}
	if backoff < 0 {
		backoff = 0
	}
	return additional, backoff
}

func durationFromValue(v eusocia.Value) time.Duration {
	switch v.Kind {
	case eusocia.ValueDuration:
		return v.Duration
	case eusocia.ValueInt:
		return time.Duration(v.Int)
	case eusocia.ValueString, eusocia.ValueDecimal:
		if d, err := time.ParseDuration(valueToString(v)); err == nil {
			return d
		}
	}
	return 0
}

func intFromValue(v eusocia.Value) int64 {
	switch v.Kind {
	case eusocia.ValueInt:
		return v.Int
	case eusocia.ValueBytes:
		return v.Bytes
	case eusocia.ValueString, eusocia.ValueDecimal:
		if n, err := strconv.ParseInt(strings.TrimSpace(valueToString(v)), 10, 64); err == nil {
			return n
		}
	}
	return 0
}

// --- node environment / secrets ----------------------------------------------

func (ec evalCtx) resolveNodeEnv(node *eusocia.Node) (map[string]string, map[string]string, []string, error) {
	envMap := make(map[string]string)
	secrets := make(map[string]string)
	apply := func(expr eusocia.Expr) error {
		v, err := ec.eval(expr)
		if err != nil {
			return err
		}
		if v.Kind == eusocia.ValueList {
			for _, item := range v.List {
				if item.Kind == eusocia.ValueMap {
					for k, mv := range item.Map {
						envMap[k] = valueToString(mv)
					}
					continue
				}
				if k, val, found := strings.Cut(valueToString(item), "="); found {
					envMap[k] = val
				}
			}
			return nil
		}
		if v.Kind != eusocia.ValueMap {
			return nil
		}
		keys := make([]string, 0, len(v.Map))
		for k := range v.Map {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			s := valueToString(v.Map[k])
			envMap[k] = s
			for _, sn := range secretNamesForKey(expr, k) {
				secrets[k] = s
				if sn != "" {
					secrets[sn] = s
				}
			}
		}
		return nil
	}
	for _, name := range []string{"env", "secrets"} {
		if expr, ok := configExprOf(node, name); ok {
			if err := apply(expr); err != nil {
				return nil, nil, nil, err
			}
		}
	}
	for _, b := range node.Inputs {
		if b.Port == "env" {
			if err := apply(b.Value); err != nil {
				return nil, nil, nil, err
			}
		}
	}
	keys := make([]string, 0, len(envMap))
	for k := range envMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	pairs := make([]string, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, k+"="+envMap[k])
	}
	return envMap, secrets, pairs, nil
}

func secretNamesForKey(expr eusocia.Expr, key string) []string {
	if sub, ok := expr.Record[key]; ok {
		return exprSecretNames(sub)
	}
	return exprSecretNames(expr)
}

func exprSecretNames(e eusocia.Expr) []string {
	var out []string
	if e.Kind == eusocia.ExprLiteral && e.Literal != nil && e.Literal.Kind == eusocia.ValueSecretRef {
		out = append(out, e.Literal.SecretRef)
	}
	if e.Kind == eusocia.ExprCall && e.Callee == "secret" && len(e.Args) > 0 {
		if n := argName(e.Args[0]); n != "" {
			out = append(out, n)
		}
	}
	if e.Left != nil {
		out = append(out, exprSecretNames(*e.Left)...)
	}
	if e.Right != nil {
		out = append(out, exprSecretNames(*e.Right)...)
	}
	for _, a := range e.Args {
		out = append(out, exprSecretNames(a)...)
	}
	for _, el := range e.List {
		out = append(out, exprSecretNames(el)...)
	}
	for _, v := range e.Record {
		out = append(out, exprSecretNames(v)...)
	}
	return out
}

func argName(e eusocia.Expr) string {
	if e.Ident != "" {
		return e.Ident
	}
	if e.Kind == eusocia.ExprLiteral && e.Literal != nil {
		return valueToString(*e.Literal)
	}
	return ""
}

// --- expression evaluation ----------------------------------------------------

type evalCtx struct {
	ctx    context.Context
	st     *execState
	vars   map[string]eusocia.Value
	nodeID string
	// stepKey is the idempotency key of the step being run.
	stepKey string
}

// processEnv adds what the engine tells every process it starts.
func (ec evalCtx) processEnv(envPairs []string) []string {
	if ec.stepKey == "" {
		return envPairs
	}
	return append(slices.Clip(envPairs), idempotencyEnv+"="+ec.stepKey, ec.st.originVar(ec.stepKey))
}

func (ec evalCtx) resolveSecret(name string) (string, error) {
	if ec.st == nil || ec.st.rt.Secrets == nil {
		return "", fmt.Errorf("local-shell: secret %q requested but no secret provider is configured", name)
	}
	ctx := ec.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	value, err := ec.st.rt.Secrets(ctx, name)
	if err == nil {
		ec.st.rememberSecret(name, value)
	}
	return value, err
}

func (ec evalCtx) resolveEnv(name string) string {
	if ec.st != nil && ec.st.rt.Env != nil {
		return ec.st.rt.Env(name)
	}
	return os.Getenv(name)
}

func (ec evalCtx) resolveLiteral(v eusocia.Value) (eusocia.Value, error) {
	switch v.Kind {
	case eusocia.ValueString:
		v.String = ec.interpolateKnownVars(v.String)
		return v, nil
	case eusocia.ValueCommand:
		v.Command = ec.interpolateKnownVars(v.Command)
		return v, nil
	case eusocia.ValueSecretRef:
		s, err := ec.resolveSecret(v.SecretRef)
		if err != nil {
			return eusocia.Value{}, err
		}
		return strVal(s), nil
	case eusocia.ValueEnvRef:
		return strVal(ec.resolveEnv(v.EnvRef)), nil
	case eusocia.ValueList:
		out := make([]eusocia.Value, len(v.List))
		for i, item := range v.List {
			r, err := ec.resolveLiteral(item)
			if err != nil {
				return eusocia.Value{}, err
			}
			out[i] = r
		}
		v.List = out
		return v, nil
	case eusocia.ValueMap:
		out := make(map[string]eusocia.Value, len(v.Map))
		for k, item := range v.Map {
			r, err := ec.resolveLiteral(item)
			if err != nil {
				return eusocia.Value{}, err
			}
			out[k] = r
		}
		v.Map = out
		return v, nil
	default:
		return v, nil
	}
}

func (ec evalCtx) eval(expr eusocia.Expr) (eusocia.Value, error) {
	switch {
	case expr.Kind == eusocia.ExprLiteral || (expr.Kind == "" && expr.Literal != nil):
		if expr.Literal == nil {
			return nullVal(), nil
		}
		return ec.resolveLiteral(*expr.Literal)
	case expr.Kind == eusocia.ExprIdent:
		return ec.lookupIdent(expr.Ident), nil
	case expr.Kind == eusocia.ExprPort:
		return ec.resolvePort(expr.Ident, expr.Port), nil
	case expr.Kind == eusocia.ExprCall:
		return ec.evalCall(expr)
	case expr.Kind == "unary" || expr.Kind == "binary" || expr.Op != "":
		return ec.evalBinary(expr)
	case expr.Kind == eusocia.ExprList:
		return ec.evalList(expr)
	case expr.Kind == eusocia.ExprRecord:
		return ec.evalRecord(expr)
	default:
		// Infer from populated fields.
		if expr.Callee != "" {
			return ec.evalCall(expr)
		}
		if expr.Ident != "" && expr.Port != "" {
			return ec.resolvePort(expr.Ident, expr.Port), nil
		}
		if expr.Ident != "" {
			return ec.lookupIdent(expr.Ident), nil
		}
		if expr.Port != "" {
			return ec.resolvePort("", expr.Port), nil
		}
		if len(expr.List) > 0 {
			return ec.evalList(expr)
		}
		if len(expr.Record) > 0 {
			return ec.evalRecord(expr)
		}
		if len(expr.Args) > 0 {
			return ec.evalList(expr)
		}
		return nullVal(), nil
	}
}

func (ec evalCtx) evalList(expr eusocia.Expr) (eusocia.Value, error) {
	elems := expr.List
	if len(elems) == 0 {
		elems = expr.Args
	}
	out := make([]eusocia.Value, 0, len(elems))
	for _, el := range elems {
		v, err := ec.eval(el)
		if err != nil {
			return eusocia.Value{}, err
		}
		out = append(out, v)
	}
	return eusocia.Value{Kind: eusocia.ValueList, List: out}, nil
}

func (ec evalCtx) evalRecord(expr eusocia.Expr) (eusocia.Value, error) {
	out := make(map[string]eusocia.Value, len(expr.Record))
	for k, sub := range expr.Record {
		v, err := ec.eval(sub)
		if err != nil {
			return eusocia.Value{}, err
		}
		out[k] = v
	}
	return eusocia.Value{Kind: eusocia.ValueMap, Map: out}, nil
}

func (ec evalCtx) evalCall(expr eusocia.Expr) (eusocia.Value, error) {
	callee := strings.ToLower(strings.TrimSpace(expr.Callee))
	switch callee {
	case "secret":
		name := ""
		if len(expr.Args) > 0 {
			name = argName(expr.Args[0])
			if name == "" {
				v, err := ec.eval(expr.Args[0])
				if err != nil {
					return eusocia.Value{}, err
				}
				name = valueToString(v)
			}
		}
		s, err := ec.resolveSecret(name)
		if err != nil {
			return eusocia.Value{}, err
		}
		return strVal(s), nil
	case "env":
		name := ""
		if len(expr.Args) > 0 {
			name = argName(expr.Args[0])
			if name == "" {
				v, err := ec.eval(expr.Args[0])
				if err != nil {
					return eusocia.Value{}, err
				}
				name = valueToString(v)
			}
		}
		return strVal(ec.resolveEnv(name)), nil
	case "not":
		if len(expr.Args) > 0 {
			v, err := ec.eval(expr.Args[0])
			if err != nil {
				return eusocia.Value{}, err
			}
			return boolVal(!truthy(v)), nil
		}
		return boolVal(true), nil
	case "string", "str":
		if len(expr.Args) > 0 {
			v, err := ec.eval(expr.Args[0])
			if err != nil {
				return eusocia.Value{}, err
			}
			return strVal(valueToString(v)), nil
		}
		return strVal(""), nil
	case "batches", "group_by":
		if len(expr.Args) != 2 || len(expr.NamedArgs) != 0 {
			return eusocia.Value{}, fmt.Errorf("%s expects two positional arguments", callee)
		}
		input, err := ec.eval(expr.Args[0])
		if err != nil {
			return eusocia.Value{}, err
		}
		if input.Kind != eusocia.ValueList {
			return eusocia.Value{}, fmt.Errorf("%s expects a list", callee)
		}
		arg, err := ec.eval(expr.Args[1])
		if err != nil {
			return eusocia.Value{}, err
		}
		var parts []eusocia.Value
		if callee == "batches" {
			if arg.Kind != eusocia.ValueInt {
				return eusocia.Value{}, fmt.Errorf("batches expects an integer size")
			}
			parts, err = dataset.Batches(input.List, arg.Int)
		} else {
			if arg.Kind != eusocia.ValueString {
				return eusocia.Value{}, fmt.Errorf("group_by expects a column name")
			}
			parts, err = dataset.GroupBy(input.List, arg.String)
		}
		return eusocia.Value{Kind: eusocia.ValueList, List: parts}, err
	case "manifest":
		workDir := ""
		if ec.st != nil {
			workDir = ec.st.rt.WorkDir
		}
		relPath, err := ec.evalStringArg(expr, "path", 0)
		if err != nil {
			return eusocia.Value{}, err
		}
		delim := rune(0)
		if dStr, derr := ec.evalNamedStringArg(expr, "delimiter"); derr == nil && len(dStr) > 0 {
			delim = rune(dStr[0])
		}
		var reqCols []string
		if reqExpr, has := expr.NamedArgs["required"]; has {
			if rv, rerr := ec.eval(reqExpr); rerr == nil && rv.Kind == eusocia.ValueList {
				for _, el := range rv.List {
					if s := strings.TrimSpace(valueToString(el)); s != "" {
						reqCols = append(reqCols, s)
					}
				}
			}
		}
		rows, err := dataset.LoadManifest(workDir, relPath, delim, reqCols)
		if err != nil {
			return eusocia.Value{}, err
		}
		return eusocia.Value{Kind: eusocia.ValueList, List: rows}, nil
	case "file_pairs":
		workDir := ""
		if ec.st != nil {
			workDir = ec.st.rt.WorkDir
		}
		pattern, err := ec.evalStringArg(expr, "pattern", 0)
		if err != nil {
			return eusocia.Value{}, err
		}
		rows, err := dataset.LoadFilePairs(workDir, pattern)
		if err != nil {
			return eusocia.Value{}, err
		}
		return eusocia.Value{Kind: eusocia.ValueList, List: rows}, nil
	case "glob":
		workDir := ""
		if ec.st != nil {
			workDir = ec.st.rt.WorkDir
		}
		pattern, err := ec.evalStringArg(expr, "pattern", 0)
		if err != nil {
			return eusocia.Value{}, err
		}
		rows, err := dataset.LoadGlob(workDir, pattern)
		if err != nil {
			return eusocia.Value{}, err
		}
		return eusocia.Value{Kind: eusocia.ValueList, List: rows}, nil
	default:
		if len(expr.Args) == 1 {
			return ec.eval(expr.Args[0])
		}
		if len(expr.Args) > 1 {
			return ec.evalList(expr)
		}
		return nullVal(), nil
	}
}

func (ec evalCtx) evalBinary(expr eusocia.Expr) (eusocia.Value, error) {
	op := strings.ToLower(strings.TrimSpace(expr.Op))
	leftExpr := expr.Left
	rightExpr := expr.Right
	if leftExpr == nil && len(expr.Args) > 0 {
		leftExpr = &expr.Args[0]
	}
	if rightExpr == nil && len(expr.Args) > 1 {
		rightExpr = &expr.Args[1]
	}
	var left, right eusocia.Value
	var err error
	if leftExpr != nil {
		left, err = ec.eval(*leftExpr)
		if err != nil {
			return eusocia.Value{}, err
		}
	}
	if rightExpr != nil {
		right, err = ec.eval(*rightExpr)
		if err != nil {
			return eusocia.Value{}, err
		}
	}
	switch op {
	case "!", "not":
		return boolVal(!truthy(left)), nil
	case "and", "&&":
		return boolVal(truthy(left) && truthy(right)), nil
	case "or", "||":
		return boolVal(truthy(left) || truthy(right)), nil
	case "==", "eq", "=":
		return boolVal(valuesEqual(left, right)), nil
	case "!=", "ne", "neq":
		return boolVal(!valuesEqual(left, right)), nil
	case "<", "lt":
		return boolVal(compareValues(left, right) < 0), nil
	case "<=", "le":
		return boolVal(compareValues(left, right) <= 0), nil
	case ">", "gt":
		return boolVal(compareValues(left, right) > 0), nil
	case ">=", "ge":
		return boolVal(compareValues(left, right) >= 0), nil
	case "+":
		if li, lok := intValOK(left); lok {
			if ri, rok := intValOK(right); rok {
				return intVal(li + ri), nil
			}
		}
		return strVal(valueToString(left) + valueToString(right)), nil
	case "-":
		if rightExpr == nil {
			if li, lok := intValOK(left); lok {
				return intVal(-li), nil
			}
			return nullVal(), nil
		}
		if li, lok := intValOK(left); lok {
			if ri, rok := intValOK(right); rok {
				return intVal(li - ri), nil
			}
		}
		return nullVal(), nil
	case "*":
		if li, lok := intValOK(left); lok {
			if ri, rok := intValOK(right); rok {
				return intVal(li * ri), nil
			}
		}
		return nullVal(), nil
	case "/", "%":
		if li, lok := intValOK(left); lok {
			if ri, rok := intValOK(right); rok && ri != 0 {
				if op == "/" {
					return intVal(li / ri), nil
				}
				return intVal(li % ri), nil
			}
		}
		return nullVal(), nil
	default:
		if expr.Kind == "unary" && leftExpr != nil {
			return left, nil
		}
		if rightExpr != nil {
			return right, nil
		}
		return left, nil
	}
}

func intValOK(v eusocia.Value) (int64, bool) {
	switch v.Kind {
	case eusocia.ValueInt:
		return v.Int, true
	case eusocia.ValueBytes:
		return v.Bytes, true
	case eusocia.ValueDecimal, eusocia.ValueString:
		n, err := strconv.ParseInt(strings.TrimSpace(valueToString(v)), 10, 64)
		return n, err == nil
	}
	return 0, false
}

func compareValues(a, b eusocia.Value) int {
	if ai, aok := intValOK(a); aok {
		if bi, bok := intValOK(b); bok {
			switch {
			case ai < bi:
				return -1
			case ai > bi:
				return 1
			default:
				return 0
			}
		}
	}
	return strings.Compare(valueToString(a), valueToString(b))
}

func valuesEqual(a, b eusocia.Value) bool {
	if a.Kind == eusocia.ValueBool && b.Kind == eusocia.ValueBool {
		return a.Bool == b.Bool
	}
	return valueToString(a) == valueToString(b)
}

func (ec evalCtx) evalStringArg(expr eusocia.Expr, name string, pos int) (string, error) {
	if ex, ok := expr.NamedArgs[name]; ok {
		v, err := ec.eval(ex)
		if err != nil {
			return "", err
		}
		return valueToString(v), nil
	}
	if pos >= 0 && pos < len(expr.Args) {
		v, err := ec.eval(expr.Args[pos])
		if err != nil {
			return "", err
		}
		return valueToString(v), nil
	}
	return "", fmt.Errorf("local-shell: call %q missing argument %q", expr.Callee, name)
}

func (ec evalCtx) evalNamedStringArg(expr eusocia.Expr, name string) (string, error) {
	if ex, ok := expr.NamedArgs[name]; ok {
		v, err := ec.eval(ex)
		if err != nil {
			return "", err
		}
		return valueToString(v), nil
	}
	return "", fmt.Errorf("missing %q", name)
}

func irDigestMode(ir *eusocia.IR) string {
	if ir == nil {
		return ""
	}
	var find func(r *eusocia.Region) string
	find = func(r *eusocia.Region) string {
		for _, a := range r.Config {
			if a.Name == "digest_mode" && a.Value.Literal != nil && a.Value.Literal.String != "" {
				return a.Value.Literal.String
			}
		}
		for _, n := range r.Nodes {
			for _, a := range n.Config {
				if a.Name == "digest_mode" && a.Value.Literal != nil && a.Value.Literal.String != "" {
					return a.Value.Literal.String
				}
			}
		}
		for i := range r.Children {
			if m := find(&r.Children[i]); m != "" {
				return m
			}
		}
		return ""
	}
	return find(&ir.Root)
}

func walkNestedMap(v eusocia.Value, path string) (eusocia.Value, bool) {
	if path == "" {
		return v, true
	}
	cur := v
	for _, seg := range strings.Split(path, ".") {
		if cur.Kind != eusocia.ValueMap {
			return eusocia.Value{}, false
		}
		next, ok := cur.Map[seg]
		if !ok {
			return eusocia.Value{}, false
		}
		cur = next
	}
	return cur, true
}

func (ec evalCtx) lookupIdent(name string) eusocia.Value {
	if ec.vars != nil {
		if v, ok := ec.vars[name]; ok {
			return v
		}
		if base, rest, hasDot := strings.Cut(name, "."); hasDot {
			if bval, ok := ec.vars[base]; ok {
				if fv, exists := walkNestedMap(bval, rest); exists {
					return fv
				}
			}
		}
	}
	if ec.st != nil {
		if v, ok := ec.st.baseVars[name]; ok {
			return v
		}
		if ports, ok := ec.results().portsOf(name); ok {
			if v, has := ports["result"]; has {
				return v
			}
			if v, has := ports["stdout"]; has {
				return v
			}
			return eusocia.Value{Kind: eusocia.ValueMap, Map: ports}
		}
		if v, ok := ec.results().value(name); ok {
			return v
		}
	}
	return nullVal()
}

func (ec evalCtx) interpolateKnownVars(s string) string {
	if !strings.Contains(s, "${") || (len(ec.vars) == 0 && ec.st == nil) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		idx := strings.Index(s[i:], "${")
		if idx < 0 {
			b.WriteString(s[i:])
			break
		}
		b.WriteString(s[i : i+idx])
		start := i + idx + 2
		end := strings.IndexByte(s[start:], '}')
		if end < 0 {
			b.WriteString(s[i+idx:])
			break
		}
		key := strings.TrimSpace(s[start : start+end])
		if val, ok := ec.lookupVarOnly(key); ok {
			b.WriteString(valueToString(val))
		} else if ident, port, hasDot := strings.Cut(key, "."); hasDot {
			pv := ec.resolvePort(ident, port)
			if pv.Kind != eusocia.ValueNull && pv.Kind != "" {
				b.WriteString(valueToString(pv))
			} else {
				b.WriteString(s[i+idx : start+end+1])
			}
		} else {
			b.WriteString(s[i+idx : start+end+1])
		}
		i = start + end + 1
	}
	return b.String()
}

func (ec evalCtx) lookupVarOnly(key string) (eusocia.Value, bool) {
	if key == "" || ec.vars == nil {
		return eusocia.Value{}, false
	}
	if v, ok := ec.vars[key]; ok {
		return v, true
	}
	if base, rest, hasDot := strings.Cut(key, "."); hasDot {
		if bval, ok := ec.vars[base]; ok {
			if fv, exists := walkNestedMap(bval, rest); exists {
				return fv, true
			}
		}
	}
	return eusocia.Value{}, false
}

func (ec evalCtx) resolvePort(ident, port string) eusocia.Value {
	firstPort, rest, hasRest := strings.Cut(port, ".")
	if ident != "" && firstPort != "" && ec.st != nil {
		if v, ok := ec.results().port(ident, firstPort); ok {
			if !hasRest {
				return v
			}
			if nested, ok := walkNestedMap(v, rest); ok {
				return nested
			}
		}
		if v, ok := ec.results().value(ident + "." + firstPort); ok {
			if !hasRest {
				return v
			}
			if nested, ok := walkNestedMap(v, rest); ok {
				return nested
			}
		}
		if v, ok := ec.results().value(ident + "." + port); ok {
			return v
		}
		// Handle multi-segment ExprPort where the compiler split on the last dot
		// (e.g. Ident="consume.json", Port="answer" or Ident="consume.json.nested", Port="label").
		if strings.Contains(ident, ".") {
			full := ident + "." + port
			parts := strings.Split(full, ".")
			for split := len(parts) - 2; split >= 1; split-- {
				nodeRef := strings.Join(parts[:split], ".")
				portName := parts[split]
				nestedPath := strings.Join(parts[split+1:], ".")
				if v, ok := ec.results().port(nodeRef, portName); ok {
					if nested, ok := walkNestedMap(v, nestedPath); ok {
						return nested
					}
				}
				if v, ok := ec.findPort(nodeRef, portName); ok {
					if nested, ok := walkNestedMap(v, nestedPath); ok {
						return nested
					}
				}
			}
		}
		base := ec.lookupIdent(ident)
		if nested, ok := walkNestedMap(base, port); ok {
			return nested
		}
		if v, ok := ec.findPort(ident, firstPort); ok {
			if !hasRest {
				return v
			}
			if nested, ok := walkNestedMap(v, rest); ok {
				return nested
			}
		}
	}
	if ident == "" && strings.Contains(port, ".") {
		nodeID, p, _ := strings.Cut(port, ".")
		return ec.resolvePort(nodeID, p)
	}
	if port == "" {
		return ec.lookupIdent(ident)
	}
	if ident == "" && ec.st != nil {
		if ec.nodeID != "" {
			if v, ok := ec.results().port(ec.nodeID, firstPort); ok {
				if !hasRest {
					return v
				}
				if nested, ok := walkNestedMap(v, rest); ok {
					return nested
				}
			}
		}
		if v, ok := ec.results().value(firstPort); ok {
			if !hasRest {
				return v
			}
			if nested, ok := walkNestedMap(v, rest); ok {
				return nested
			}
		}
		if v, ok := ec.results().anyPort(firstPort); ok {
			if !hasRest {
				return v
			}
			if nested, ok := walkNestedMap(v, rest); ok {
				return nested
			}
		}
	}
	return nullVal()
}

func (ec evalCtx) attr(node *eusocia.Node, name string) (eusocia.Value, bool, error) {
	expr, ok := configExprOf(node, name)
	if !ok {
		return eusocia.Value{}, false, nil
	}
	v, err := ec.eval(expr)
	return v, true, err
}

func (ec evalCtx) attrString(node *eusocia.Node, name string) (string, bool, error) {
	v, ok, err := ec.attr(node, name)
	if !ok || err != nil {
		return "", ok, err
	}
	return valueToString(v), true, nil
}

func configExprOf(node *eusocia.Node, name string) (eusocia.Expr, bool) {
	var found eusocia.Expr
	ok := false
	for _, a := range node.Config {
		if a.Name == name {
			found = a.Value
			ok = true
		}
	}
	return found, ok
}

// --- value helpers -------------------------------------------------------------

func nullVal() eusocia.Value { return eusocia.Value{Kind: eusocia.ValueNull} }

func strVal(s string) eusocia.Value { return eusocia.Value{Kind: eusocia.ValueString, String: s} }

func boolVal(b bool) eusocia.Value { return eusocia.Value{Kind: eusocia.ValueBool, Bool: b} }

func intVal(n int64) eusocia.Value { return eusocia.Value{Kind: eusocia.ValueInt, Int: n} }

func kindName(n *eusocia.Node) string {
	if n == nil {
		return "unknown"
	}
	if n.Kind.Name != "" {
		return n.Kind.Name
	}
	if n.Kind.Dialect != "" {
		return n.Kind.Dialect
	}
	return "unknown"
}

func truthy(v eusocia.Value) bool {
	switch v.Kind {
	case eusocia.ValueBool:
		return v.Bool
	case eusocia.ValueInt:
		return v.Int != 0
	case eusocia.ValueBytes:
		return v.Bytes != 0
	case eusocia.ValueDecimal:
		return v.Decimal != "" && v.Decimal != "0"
	case eusocia.ValueString:
		return v.String != "" && !strings.EqualFold(v.String, "false")
	case eusocia.ValuePath:
		return v.Path != ""
	case eusocia.ValueCommand:
		return v.Command != ""
	case eusocia.ValueDuration:
		return v.Duration != 0
	case eusocia.ValueMoney:
		return v.Money.Micros != 0
	case eusocia.ValueList:
		return len(v.List) > 0
	case eusocia.ValueMap:
		return len(v.Map) > 0
	case eusocia.ValueSecretRef:
		return v.SecretRef != ""
	case eusocia.ValueEnvRef:
		return v.EnvRef != ""
	case eusocia.ValueArtifactRef:
		return v.ArtifactRef != ""
	default:
		return false
	}
}

func valueToString(v eusocia.Value) string {
	switch v.Kind {
	case eusocia.ValueString:
		return v.String
	case eusocia.ValuePath:
		return v.Path
	case eusocia.ValueCommand:
		return v.Command
	case eusocia.ValueBool:
		if v.Bool {
			return "true"
		}
		return "false"
	case eusocia.ValueInt:
		return strconv.FormatInt(v.Int, 10)
	case eusocia.ValueBytes:
		return strconv.FormatInt(v.Bytes, 10)
	case eusocia.ValueDecimal:
		return v.Decimal
	case eusocia.ValueDuration:
		return v.Duration.String()
	case eusocia.ValueMoney:
		return v.Money.String()
	case eusocia.ValueSecretRef:
		return v.SecretRef
	case eusocia.ValueEnvRef:
		return v.EnvRef
	case eusocia.ValueArtifactRef:
		return v.ArtifactRef
	case eusocia.ValueList:
		parts := make([]string, 0, len(v.List))
		for _, item := range v.List {
			parts = append(parts, valueToString(item))
		}
		return strings.Join(parts, ",")
	default:
		if v.String != "" {
			return v.String
		}
		if v.Path != "" {
			return v.Path
		}
		if v.Command != "" {
			return v.Command
		}
		return ""
	}
}

func argvFromValue(v eusocia.Value) []string {
	if v.Kind == eusocia.ValueList {
		out := make([]string, 0, len(v.List))
		for _, item := range v.List {
			out = append(out, valueToString(item))
		}
		return out
	}
	if s := valueToString(v); s != "" {
		return []string{s}
	}
	return nil
}
