package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/journal"
	"github.com/odvcencio/eusocia/target/local"
)

func resolveRunsDirFlag(pf parsedFlags) string {
	if r := strings.TrimSpace(pf.get("runs-dir")); r != "" {
		return r
	}
	workDir := strings.TrimSpace(pf.get("dir"))
	if workDir == "" {
		workDir = "."
	}
	return filepath.Join(workDir, ".eusocia", "runs")
}

func cmdRuns(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{
		{name: "dir", hasValue: true},
		{name: "runs-dir", aliases: []string{"runs_dir"}, hasValue: true},
		{name: "status", hasValue: true},
		{name: "pipeline", hasValue: true},
		{name: "format", hasValue: true},
	})
	if err != nil {
		return usageError(stderr, "runs", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	if len(pf.positionals) != 0 {
		return usageError(stderr, "runs", fmt.Errorf("unexpected argument %q", pf.positionals[0]))
	}
	format, err := validateFormat("runs", pf.get("format"), "text", "text", "json")
	if err != nil {
		return usageError(stderr, "runs", err)
	}

	store, err := journal.NewStore(resolveRunsDirFlag(pf))
	if err != nil {
		return failError(stderr, "runs", err)
	}
	runs, err := store.ListRuns(journal.ListFilter{
		Status:     pf.get("status"),
		PipelineID: pf.get("pipeline"),
	})
	if err != nil {
		return failError(stderr, "runs", err)
	}
	if format == "json" {
		if runs == nil {
			runs = []journal.RunState{}
		}
		data, merr := json.MarshalIndent(runs, "", "  ")
		if merr != nil {
			return failError(stderr, "runs", merr)
		}
		ensureNewline(stdout, data)
		return exitOK
	}
	if len(runs) == 0 {
		fmt.Fprintln(stdout, "(no runs)")
		return exitOK
	}
	for _, r := range runs {
		extra := ""
		if r.Status == journal.StatusWaiting {
			extra = fmt.Sprintf("\twaiting=%s(%s)", r.WaitingNodeID, r.WaitKind)
			if r.WaitSignal != "" {
				extra += "\tsignal=" + r.WaitSignal
			}
			if r.WaitUntil != "" {
				extra += "\tuntil=" + r.WaitUntil
			}
		}
		fmt.Fprintf(stdout, "%s\tpipeline=%s\tstatus=%s\tresumes=%d%s\n",
			r.RunID, r.PipelineID, r.Status, r.ResumeCount, extra)
	}
	return exitOK
}

func cmdApprove(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{
		{name: "dir", hasValue: true},
		{name: "runs-dir", aliases: []string{"runs_dir"}, hasValue: true},
		{name: "node", hasValue: true},
		{name: "decision", hasValue: true},
		{name: "reason", hasValue: true},
		{name: "by", hasValue: true},
		{name: "format", hasValue: true},
	})
	if err != nil {
		return usageError(stderr, "approve", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	if len(pf.positionals) != 1 {
		return usageError(stderr, "approve", fmt.Errorf("expected <run-id>"))
	}
	format, err := validateFormat("approve", pf.get("format"), "text", "text", "json")
	if err != nil {
		return usageError(stderr, "approve", err)
	}

	decision := strings.ToLower(strings.TrimSpace(pf.get("decision")))
	approved := true
	switch decision {
	case "", "approve", "yes", "true":
		approved = true
	case "reject", "deny", "no", "false":
		approved = false
	default:
		return usageError(stderr, "approve", fmt.Errorf("invalid --decision %q: want approve or reject", decision))
	}

	store, err := journal.NewStore(resolveRunsDirFlag(pf))
	if err != nil {
		return failError(stderr, "approve", err)
	}
	state, err := store.RecordApproval(pf.positionals[0], pf.get("node"), approved, pf.get("reason"), pf.get("by"))
	if err != nil {
		return failError(stderr, "approve", err)
	}
	if format == "json" {
		data, merr := json.MarshalIndent(state, "", "  ")
		if merr != nil {
			return failError(stderr, "approve", merr)
		}
		ensureNewline(stdout, data)
		return exitOK
	}
	var latest journal.ApprovalRecord
	for _, rec := range state.Approvals {
		if rec.Seq > latest.Seq {
			latest = rec
		}
	}
	fmt.Fprintf(stdout, "RunID: %s\nApproved: %t\nNode: %s\n", state.RunID, approved, latest.NodeID)
	if _, waiting := state.Waits[latest.NodeID]; !waiting {
		fmt.Fprintf(stderr, "Note: no step called %q is waiting yet. The decision is recorded and applies if one is reached.\n", latest.NodeID)
	}
	return exitOK
}

func cmdSignal(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{
		{name: "dir", hasValue: true},
		{name: "runs-dir", aliases: []string{"runs_dir"}, hasValue: true},
		{name: "payload", hasValue: true},
		{name: "format", hasValue: true},
	})
	if err != nil {
		return usageError(stderr, "signal", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	if len(pf.positionals) != 2 {
		return usageError(stderr, "signal", fmt.Errorf("expected <run-id> <signal-name>"))
	}
	format, err := validateFormat("signal", pf.get("format"), "text", "text", "json")
	if err != nil {
		return usageError(stderr, "signal", err)
	}
	store, err := journal.NewStore(resolveRunsDirFlag(pf))
	if err != nil {
		return failError(stderr, "signal", err)
	}
	state, err := store.RecordSignal(pf.positionals[0], pf.positionals[1], pf.get("payload"))
	if err != nil {
		return failError(stderr, "signal", err)
	}
	if format == "json" {
		data, merr := json.MarshalIndent(state, "", "  ")
		if merr != nil {
			return failError(stderr, "signal", merr)
		}
		ensureNewline(stdout, data)
		return exitOK
	}
	fmt.Fprintf(stdout, "RunID: %s\nSignal: %s\n", state.RunID, pf.positionals[1])
	return exitOK
}

type pauseJSONOutput struct {
	RunID          string `json:"run_id"`
	Status         string `json:"status"`
	PauseRequested bool   `json:"pause_requested"`
	Reason         string `json:"reason"`
	PauseReason    string `json:"pause_reason"`
}

func cmdPause(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{
		{name: "dir", hasValue: true},
		{name: "runs-dir", aliases: []string{"runs_dir"}, hasValue: true},
		{name: "reason", hasValue: true},
		{name: "format", hasValue: true},
	})
	if err != nil {
		return usageError(stderr, "pause", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	if len(pf.positionals) != 1 {
		return usageError(stderr, "pause", fmt.Errorf("expected <run-id>"))
	}
	format, err := validateFormat("pause", pf.get("format"), "text", "text", "json")
	if err != nil {
		return usageError(stderr, "pause", err)
	}
	store, err := journal.NewStore(resolveRunsDirFlag(pf))
	if err != nil {
		return failError(stderr, "pause", err)
	}
	runID := pf.positionals[0]
	state, err := store.RecordPause(runID, pf.get("reason"))
	if err != nil {
		return failError(stderr, "pause", err)
	}
	reason := state.PauseReason
	if reason == "" {
		reason = pf.get("reason")
	}
	if format == "json" {
		out := pauseJSONOutput{RunID: state.RunID, Status: string(state.Status), PauseRequested: state.PauseRequested, Reason: reason, PauseReason: reason}
		data, merr := json.MarshalIndent(out, "", "  ")
		if merr != nil {
			return failError(stderr, "pause", merr)
		}
		ensureNewline(stdout, data)
		return exitOK
	}
	fmt.Fprintf(stdout, "RunID: %s\nStatus: %s\nPauseRequested: %t\nReason: %s\n", state.RunID, state.Status, state.PauseRequested, reason)
	return exitOK
}

type stopJSONOutput struct {
	RunID           string `json:"run_id"`
	Status          string `json:"status"`
	CancelRequested bool   `json:"cancel_requested"`
	Reason          string `json:"reason"`
	CancelReason    string `json:"cancel_reason"`
	Signaled        bool   `json:"signaled"`
	SignalSent      bool   `json:"signal_sent"`
}

func cmdStop(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{
		{name: "dir", hasValue: true},
		{name: "runs-dir", aliases: []string{"runs_dir"}, hasValue: true},
		{name: "reason", hasValue: true},
		{name: "format", hasValue: true},
	})
	if err != nil {
		return usageError(stderr, "stop", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	if len(pf.positionals) != 1 {
		return usageError(stderr, "stop", fmt.Errorf("expected <run-id>"))
	}
	format, err := validateFormat("stop", pf.get("format"), "text", "text", "json")
	if err != nil {
		return usageError(stderr, "stop", err)
	}
	store, err := journal.NewStore(resolveRunsDirFlag(pf))
	if err != nil {
		return failError(stderr, "stop", err)
	}
	runID := pf.positionals[0]
	prev, _ := store.LoadState(runID)
	state, err := store.RecordCancel(runID, pf.get("reason"))
	if err != nil {
		return failError(stderr, "stop", err)
	}
	// A running engine watches the journal and stops its own steps. Without an
	// engine, steps that outlived it have to be stopped from here.
	signaled := store.RunActive(prev, journal.ProcessAlive)
	if !signaled {
		if err := local.StopLeftovers(context.Background(), prev); err != nil {
			return failError(stderr, "stop", err)
		}
	}
	reason := state.CancelReason
	if reason == "" {
		reason = pf.get("reason")
	}
	if format == "json" {
		out := stopJSONOutput{RunID: state.RunID, Status: string(state.Status), CancelRequested: state.CancelRequested, Reason: reason, CancelReason: reason, Signaled: signaled, SignalSent: signaled}
		data, merr := json.MarshalIndent(out, "", "  ")
		if merr != nil {
			return failError(stderr, "stop", merr)
		}
		ensureNewline(stdout, data)
		return exitOK
	}
	fmt.Fprintf(stdout, "RunID: %s\nStatus: %s\nCancelRequested: %t\nReason: %s\nSignaled: %t\n", state.RunID, state.Status, state.CancelRequested, reason, signaled)
	return exitOK
}

type statusJSONOutput struct {
	RunID           string `json:"run_id"`
	Pipeline        string `json:"pipeline"`
	PipelineID      string `json:"pipeline_id"`
	Status          string `json:"status"`
	SourcePath      string `json:"source_path"`
	ActivePID       int    `json:"active_pid"`
	Resumes         int    `json:"resumes"`
	ResumeCount     int    `json:"resume_count"`
	PauseRequested  bool   `json:"pause_requested"`
	PauseReason     string `json:"pause_reason"`
	CancelRequested bool   `json:"cancel_requested"`
	CancelReason    string `json:"cancel_reason"`
	WaitingNodeID   string `json:"waiting_node_id"`
	WaitKind        string `json:"wait_kind"`
	WaitMessage     string `json:"wait_message"`
	WaitSignal      string `json:"wait_signal"`
	WaitUntil       string `json:"wait_until"`
	StartedAt       any    `json:"started_at,omitempty"`
	UpdatedAt       any    `json:"updated_at,omitempty"`
	FinishedAt      any    `json:"finished_at,omitempty"`
	Completed       any    `json:"completed"`
	CompletedNodes  any    `json:"completed_nodes"`
	Params          any    `json:"params,omitempty"`
	TotalCostMicros int64  `json:"total_cost_micros"`
	Waits           int    `json:"waits"`
	Approvals       int    `json:"approvals"`
	Signals         int    `json:"signals"`
	Events          any    `json:"events,omitempty"`

	Waiting  []statusWait `json:"waiting"`
	InFlight []string     `json:"in_flight"`
}

type statusWait struct {
	Node    string `json:"node"`
	Kind    string `json:"kind"`
	Message string `json:"message,omitempty"`
	Signal  string `json:"signal,omitempty"`
	Until   string `json:"until,omitempty"`
}

// openWork lists what a run is waiting for and which steps have started but not
// finished. After a crash those are the steps that were cut off.
func openWork(st journal.RunState) (waits []statusWait, inFlight []string) {
	waits, inFlight = []statusWait{}, []string{}
	waiting := map[string]bool{}
	if st.Status == journal.StatusWaiting || st.Status == journal.StatusRunning {
		for _, w := range st.CurrentWaits() {
			key := w.Ref().Key()
			if _, decided := st.Decision(w.Ref()); decided {
				continue
			}
			if _, done := st.Completed[key]; done {
				continue
			}
			waiting[key] = true
			waits = append(waits, statusWait{Node: key, Kind: w.Kind, Message: w.Message, Signal: w.Signal, Until: w.WakeAt})
		}
		for key := range st.Started {
			if !waiting[key] {
				inFlight = append(inFlight, key)
			}
		}
	}
	slices.Sort(inFlight)
	return waits, inFlight
}

func cmdStatus(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{
		{name: "dir", hasValue: true},
		{name: "runs-dir", aliases: []string{"runs_dir"}, hasValue: true},
		{name: "events"},
		{name: "follow"},
		{name: "format", hasValue: true},
	})
	if err != nil {
		return usageError(stderr, "status", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	if len(pf.positionals) != 1 {
		return usageError(stderr, "status", fmt.Errorf("expected <run-id>"))
	}
	format, err := validateFormat("status", pf.get("format"), "text", "text", "json", "osc")
	if err != nil {
		return usageError(stderr, "status", err)
	}
	store, err := journal.NewStore(resolveRunsDirFlag(pf))
	if err != nil {
		return failError(stderr, "status", err)
	}
	runID := pf.positionals[0]
	if pf.boolean("follow") || format == "osc" {
		if pf.boolean("events") {
			return usageError(stderr, "status", fmt.Errorf("--events requires a single text or JSON snapshot"))
		}
		ctx, stop := engineContext()
		defer stop()
		if err := watchStatus(ctx, store, runID, format, pf.boolean("follow"), stdout, stderr); err != nil {
			return failError(stderr, "status", err)
		}
		return exitOK
	}
	st, err := store.LoadState(runID)
	if err != nil {
		return failError(stderr, "status", err)
	}
	var events any
	if pf.boolean("events") {
		ev, err := store.ReadEvents(runID)
		if err != nil {
			return failError(stderr, "status", err)
		}
		events = ev
	}
	waits, inFlight := openWork(st)
	if format == "json" {
		out := statusJSONOutput{
			Waiting: waits, InFlight: inFlight,
			RunID: st.RunID, Pipeline: st.PipelineID, PipelineID: st.PipelineID, Status: string(st.Status), SourcePath: st.SourcePath, ActivePID: st.ActivePID, Resumes: st.ResumeCount, ResumeCount: st.ResumeCount, PauseRequested: st.PauseRequested, PauseReason: st.PauseReason, CancelRequested: st.CancelRequested, CancelReason: st.CancelReason, WaitingNodeID: st.WaitingNodeID, WaitKind: st.WaitKind, WaitMessage: st.WaitMessage, WaitSignal: st.WaitSignal, WaitUntil: string(st.WaitUntil), StartedAt: st.StartedAt, UpdatedAt: st.UpdatedAt, FinishedAt: st.FinishedAt, Completed: st.Completed, CompletedNodes: st.Completed, Params: st.Params, TotalCostMicros: int64(st.TotalCostMicros), Waits: len(st.Waits), Approvals: len(st.Approvals), Signals: len(st.Signals), Events: events,
		}
		data, merr := json.MarshalIndent(out, "", "  ")
		if merr != nil {
			return failError(stderr, "status", merr)
		}
		ensureNewline(stdout, data)
		return exitOK
	}
	fmt.Fprintf(stdout, "RunID: %s\nPipeline: %s\nStatus: %s\nSourcePath: %s\nActivePID: %d\nResumes: %d\nPauseRequested: %t\nPauseReason: %s\nCancelRequested: %t\nCancelReason: %s\nWaitingNodeID: %s\nWaitKind: %s\nWaitMessage: %s\nWaitSignal: %s\nWaitUntil: %s\nCompleted: %v\n", st.RunID, st.PipelineID, st.Status, st.SourcePath, st.ActivePID, st.ResumeCount, st.PauseRequested, st.PauseReason, st.CancelRequested, st.CancelReason, st.WaitingNodeID, st.WaitKind, st.WaitMessage, st.WaitSignal, st.WaitUntil, st.Completed)
	for _, w := range waits {
		fmt.Fprintf(stdout, "Waiting: %s (%s): %s\n", w.Node, w.Kind, cmp.Or(w.Message, w.Signal, w.Until))
	}
	for _, key := range inFlight {
		fmt.Fprintf(stdout, "InFlight: %s\n", key)
	}
	if events != nil {
		fmt.Fprintf(stdout, "Events: %v\n", events)
	}
	return exitOK
}

func cmdResume(args []string, stdout, stderr io.Writer) int {
	specs := append(append([]flagSpec{}, commonCompileFlags...),
		flagSpec{name: "dir", hasValue: true},
		flagSpec{name: "runs-dir", aliases: []string{"runs_dir"}, hasValue: true},
		flagSpec{name: "history-dir", aliases: []string{"history_dir"}, hasValue: true},
		flagSpec{name: "backend", hasValue: true},
		flagSpec{name: "cache-dir", aliases: []string{"cache_dir"}, hasValue: true},
		flagSpec{name: "remote-cache", aliases: []string{"remote_cache"}, hasValue: true},
		flagSpec{name: "remote-cache-readonly", aliases: []string{"remote_cache_readonly"}},
		flagSpec{name: "no-cache", aliases: []string{"no_cache"}},
		flagSpec{name: "refresh-cache", aliases: []string{"refresh_cache"}},
		flagSpec{name: "lockfile", hasValue: true},
		flagSpec{name: "pipeline", hasValue: true},
		maxParallelSpec,
	)
	pf, err := parseFlags(args, specs)
	if err != nil {
		return usageError(stderr, "resume", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	format, err := validateFormat("resume", pf.get("format"), "text", "text", "json")
	if err != nil {
		return usageError(stderr, "resume", err)
	}
	maxParallel, err := maxParallelFlag(pf)
	if err != nil {
		return usageError(stderr, "resume", err)
	}
	if len(pf.positionals) != 1 && len(pf.positionals) != 2 {
		return usageError(stderr, "resume", fmt.Errorf("expected <run-id> [file.eus]"))
	}
	runID := pf.positionals[0]
	fileOverride := ""
	if len(pf.positionals) == 2 {
		fileOverride = pf.positionals[1]
	}

	copts, err := compileOptions(pf, local.TargetID)
	if err != nil {
		return usageError(stderr, "resume", err)
	}
	workDir := pf.get("dir")
	if workDir == "" {
		workDir = "."
	}
	lockPath, discoveredSchemas := discoverAdapters(workDir, fileOverride, pf.get("lockfile"), copts.AdapterSchemas)
	copts.AdapterSchemas = discoveredSchemas
	remoteURL, remoteToken, remoteRO := remoteCacheFromFlags(pf)
	ctx, stop := engineContext()
	defer stop()
	finish := startTerminalStatus(stderr)
	receipt, diags, exitCode, execErr := resumeStoredRun(ctx, resumeRunRequest{
		RunID:               runID,
		FileOverride:        fileOverride,
		WorkDir:             workDir,
		RunsDir:             resolveRunsDirFlag(pf),
		HistoryDir:          pf.get("history-dir"),
		HistoryBackend:      pf.get("backend"),
		CacheDir:            pf.get("cache-dir"),
		RemoteCacheURL:      remoteURL,
		RemoteCacheToken:    remoteToken,
		RemoteCacheReadOnly: remoteRO,
		NoCache:             pf.boolean("no-cache"),
		RefreshCache:        pf.boolean("refresh-cache"),
		LockfilePath:        lockPath,
		PipelineID:          pf.get("pipeline"),
		MaxParallel:         maxParallel,
		CompileOpts:         copts,
	})
	finish(receipt, execErr)
	if len(diags) > 0 && exitCode == exitError {
		printDiagnostics(stderr, diags)
		return exitError
	}
	return renderRunReceipt("resume", receipt, execErr, format, stdout, stderr)
}

type resumeRunRequest struct {
	MaxParallel         int
	Unattended          bool
	RunID               string
	FileOverride        string
	WorkDir             string
	RunsDir             string
	HistoryDir          string
	HistoryBackend      string
	CacheDir            string
	RemoteCacheURL      string
	RemoteCacheToken    string
	RemoteCacheReadOnly bool
	NoCache             bool
	RefreshCache        bool
	LockfilePath        string
	PipelineID          string
	CompileOpts         compile.Options
}

func resumeStoredRun(ctx context.Context, req resumeRunRequest) (eusocia.Receipt, []eusocia.Diagnostic, int, error) {
	store, err := journal.NewStore(req.RunsDir)
	if err != nil {
		return eusocia.Receipt{RunID: req.RunID}, nil, exitError, err
	}
	st, loadErr := store.LoadState(req.RunID)
	file := strings.TrimSpace(req.FileOverride)
	if file == "" {
		if loadErr != nil {
			return eusocia.Receipt{RunID: req.RunID}, nil, exitError, loadErr
		}
		file = strings.TrimSpace(st.SourcePath)
		if file == "" {
			return eusocia.Receipt{RunID: req.RunID}, nil, exitError, fmt.Errorf("run %s has no source path; provide <file.eus>", req.RunID)
		}
		if !filepath.IsAbs(file) {
			candidate := filepath.Join(req.WorkDir, file)
			if _, statErr := os.Stat(candidate); statErr == nil {
				file = candidate
			}
		}
	}

	copts := req.CompileOpts
	if len(st.Params) > 0 || len(copts.Params) > 0 {
		merged := make(map[string]eusocia.Value, len(st.Params)+len(copts.Params))
		for k, v := range st.Params {
			merged[k] = v
		}
		for k, v := range copts.Params {
			merged[k] = v
		}
		copts.Params = merged
	}

	ir, diags, err := compile.File(file, copts)
	if err != nil {
		return eusocia.Receipt{RunID: req.RunID}, nil, exitError, err
	}
	if eusocia.HasErrors(diags) {
		return eusocia.Receipt{RunID: req.RunID}, diags, exitError, nil
	}
	if ir == nil {
		return eusocia.Receipt{RunID: req.RunID}, diags, exitError, fmt.Errorf("%s: compilation produced no IR", file)
	}

	plan, lowerDiags := local.NewTarget().Lower(ir, eusocia.LowerOptions{Params: runtimeBindings(ir, copts.Params)})
	if eusocia.HasErrors(lowerDiags) {
		return eusocia.Receipt{RunID: req.RunID}, lowerDiags, exitError, nil
	}

	exec := local.NewExecutor(local.LocalOptions{
		PipelineID:          req.PipelineID,
		SourcePath:          file,
		LockfilePath:        req.LockfilePath,
		AllowSunset:         copts.AllowSunset,
		NoCache:             req.NoCache,
		RefreshCache:        req.RefreshCache,
		CacheDir:            req.CacheDir,
		RemoteCacheURL:      req.RemoteCacheURL,
		RemoteCacheToken:    req.RemoteCacheToken,
		RemoteCacheReadOnly: req.RemoteCacheReadOnly,
		HistoryBackend:      req.HistoryBackend,
		RunsDir:             req.RunsDir,
		Unattended:          req.Unattended,
		MaxParallel:         req.MaxParallel,
	})
	receipt, execErr := exec.Resume(ctx, req.RunID, plan, eusocia.Runtime{
		WorkDir:    req.WorkDir,
		HistoryDir: req.HistoryDir,
		RunsDir:    req.RunsDir,
		Env:        os.Getenv,
		Secrets:    local.EnvSecrets,
	})
	return receipt, nil, exitOK, execErr
}

func renderRunReceipt(command string, receipt eusocia.Receipt, execErr error, format string, stdout, stderr io.Writer) int {
	if format == "json" && receipt.RunID != "" {
		data, merr := json.MarshalIndent(receipt, "", "  ")
		if merr != nil {
			return failError(stderr, command, merr)
		}
		ensureNewline(stdout, data)
		if execErr != nil {
			fmt.Fprintf(stderr, "eusocia %s: %v\n", command, execErr)
			explainInterruption(stderr, receipt.RunID, execErr)
			return exitError
		}
		if receipt.Status == journal.StatusWaiting {
			return exitOK
		}
		if !receipt.Succeeded {
			return exitError
		}
		return exitOK
	}
	if execErr != nil {
		code := failError(stderr, command, execErr)
		explainInterruption(stderr, receipt.RunID, execErr)
		return code
	}

	if format == "json" {
		data, merr := json.MarshalIndent(receipt, "", "  ")
		if merr != nil {
			return failError(stderr, command, merr)
		}
		ensureNewline(stdout, data)
	} else {
		fmt.Fprintf(stdout, "RunID: %s\n", receipt.RunID)
		fmt.Fprintf(stdout, "Target: %s\n", receipt.TargetID)
		fmt.Fprintf(stdout, "Succeeded: %t\n", receipt.Succeeded)
		if receipt.Status == journal.StatusWaiting {
			fmt.Fprintf(stdout, "Status: %s\n", receipt.Status)
			if receipt.WaitingNodeID != "" {
				fmt.Fprintf(stdout, "WaitingNode: %s\n", receipt.WaitingNodeID)
			}
			if receipt.WaitKind != "" {
				fmt.Fprintf(stdout, "WaitKind: %s\n", receipt.WaitKind)
			}
			if receipt.WaitSignal != "" {
				fmt.Fprintf(stdout, "WaitSignal: %s\n", receipt.WaitSignal)
			}
			if receipt.WaitUntil != "" {
				fmt.Fprintf(stdout, "WaitUntil: %s\n", receipt.WaitUntil)
			}
		} else if receipt.Diagnostic != nil {
			fmt.Fprintf(stdout, "Pipeline: %s\n", receipt.Diagnostic.PipelineID)
			fmt.Fprintf(stdout, "Status: %s\n", receipt.Diagnostic.Status)
			fmt.Fprintf(stdout, "Duration: %dms\n", receipt.Diagnostic.TotalDurationMS)
			for _, st := range receipt.Diagnostic.Steps {
				if st.InstanceID != "" {
					st.NodeID = st.InstanceID
				}
				if st.Error != "" {
					fmt.Fprintf(stdout, "  step %s (%s): status=%s duration=%dms error=%s\n",
						st.NodeID, st.Kind, st.Status, st.DurationMS, st.Error)
				} else {
					fmt.Fprintf(stdout, "  step %s (%s): status=%s duration=%dms\n",
						st.NodeID, st.Kind, st.Status, st.DurationMS)
				}
			}
		}
	}
	if receipt.Status == journal.StatusWaiting {
		return exitOK
	}
	if !receipt.Succeeded {
		return exitError
	}
	return exitOK
}
