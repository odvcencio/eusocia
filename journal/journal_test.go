package journal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
)

func TestStoreWALCrashRecoveryAndReplay(t *testing.T) {
	runsDir := filepath.Join(t.TempDir(), "runs")
	st, err := NewStore(runsDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	t0 := time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)
	rl, err := st.CreateRun(RunMeta{
		RunID:            "run-crash-1",
		PipelineID:       "deploy",
		SemanticPlanHash: "sha256:plan1",
		BindingHash:      "sha256:bind1",
		Now:              t0,
	})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	outputs := map[string]eusocia.Value{
		"ok":     {Kind: eusocia.ValueBool, Bool: true},
		"stdout": {Kind: eusocia.ValueString, String: "built"},
	}
	if err := rl.RecordNodeCompleted("build", "ok", outputs, eusocia.StepDiagnostic{
		NodeID:     "build",
		Kind:       "shell",
		Status:     "ok",
		DurationMS: 12,
	}, 420); err != nil {
		t.Fatalf("RecordNodeCompleted: %v", err)
	}

	// Simulate an incomplete torn trailing WAL line + stale state.json from a hard crash.
	jpath := filepath.Join(runsDir, "run-crash-1", "journal.jsonl")
	f, err := os.OpenFile(jpath, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"seq":99,"kind":"node_completed","node_id":` + "\n")
	_ = f.Close()

	_, state, err := st.OpenRun("run-crash-1")
	if err != nil {
		t.Fatalf("OpenRun after torn crash: %v", err)
	}
	if state.Status != StatusRunning || state.RunID != "run-crash-1" {
		t.Fatalf("state = %+v", state)
	}
	comp, ok := state.Completed["build"]
	if !ok || comp.Status != "ok" || comp.Outputs["stdout"].String != "built" {
		t.Fatalf("completed build missing or corrupt: %+v", comp)
	}
	if state.TotalCostMicros != 420 {
		t.Fatalf("TotalCostMicros = %d, want 420", state.TotalCostMicros)
	}
}

func TestStoreApprovalSignalAndListFilter(t *testing.T) {
	runsDir := filepath.Join(t.TempDir(), "runs")
	st, err := NewStore(runsDir)
	if err != nil {
		t.Fatal(err)
	}

	rl, err := st.CreateRun(RunMeta{
		RunID:      "run-wait-1",
		PipelineID: "release",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := rl.RecordNodeWaiting("gate1", "approve", "Ship v1?", "", ""); err != nil {
		t.Fatal(err)
	}

	waiting, err := st.ListRuns(ListFilter{Status: StatusWaiting})
	if err != nil {
		t.Fatal(err)
	}
	if len(waiting) != 1 || waiting[0].RunID != "run-wait-1" || waiting[0].WaitingNodeID != "gate1" {
		t.Fatalf("waiting runs = %+v", waiting)
	}

	approvedState, err := st.RecordApproval("run-wait-1", "", true, "lgtm", "alice")
	if err != nil {
		t.Fatalf("RecordApproval: %v", err)
	}
	if !approvedState.Approvals["gate1"].Approved || approvedState.Approvals["gate1"].DecidedBy != "alice" {
		t.Fatalf("approval state = %+v", approvedState.Approvals["gate1"])
	}

	sigState, err := st.RecordSignal("run-wait-1", "prod_ready", `{"ok":true}`)
	if err != nil {
		t.Fatalf("RecordSignal: %v", err)
	}
	if sigState.Signals["prod_ready"].Payload != `{"ok":true}` {
		t.Fatalf("signal state = %+v", sigState.Signals["prod_ready"])
	}
}

func TestStorePauseResumeAndActivePID(t *testing.T) {
	runsDir := filepath.Join(t.TempDir(), "runs")
	st, err := NewStore(runsDir)
	if err != nil {
		t.Fatal(err)
	}

	rl, err := st.CreateRun(RunMeta{
		RunID:      "run-pause-1",
		PipelineID: "deploy",
		ActivePID:  4242,
	})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	if got := rl.State().ActivePID; got != 4242 {
		t.Fatalf("ActivePID after CreateRun = %d, want 4242", got)
	}

	paused, err := st.RecordPause("run-pause-1", "operator hold")
	if err != nil {
		t.Fatalf("RecordPause: %v", err)
	}
	if !paused.PauseRequested || paused.PauseReason != "operator hold" {
		t.Fatalf("paused state = %+v", paused)
	}
	if paused.ActivePID != 4242 {
		t.Fatalf("ActivePID after pause = %d, want 4242", paused.ActivePID)
	}

	rl2, _, err := st.OpenRun("run-pause-1")
	if err != nil {
		t.Fatalf("OpenRun: %v", err)
	}
	if err := rl2.RecordRunResumedWithPID(7777); err != nil {
		t.Fatalf("RecordRunResumedWithPID: %v", err)
	}
	resumed := rl2.State()
	if resumed.PauseRequested || resumed.PauseReason != "" {
		t.Fatalf("pause not cleared after resume: %+v", resumed)
	}
	if resumed.ActivePID != 7777 {
		t.Fatalf("ActivePID after resume = %d, want 7777", resumed.ActivePID)
	}

	if err := rl2.RecordNodeWaiting("gate", "pause", "parked", "", ""); err != nil {
		t.Fatalf("RecordNodeWaiting: %v", err)
	}
	if got := rl2.State().ActivePID; got != 0 {
		t.Fatalf("ActivePID after waiting = %d, want 0", got)
	}

	if err := rl2.RecordRunResumedWithPID(8888); err != nil {
		t.Fatalf("RecordRunResumedWithPID(8888): %v", err)
	}
	if err := rl2.RecordRunCompleted(StatusOK, 0); err != nil {
		t.Fatalf("RecordRunCompleted: %v", err)
	}
	final := rl2.State()
	if final.ActivePID != 0 || final.Status != StatusOK {
		t.Fatalf("final state after completion = %+v", final)
	}

	// RecordRunResumed without a PID records ActivePID 0.
	rl3, err := st.CreateRun(RunMeta{RunID: "run-pause-2", PipelineID: "deploy", ActivePID: 999})
	if err != nil {
		t.Fatalf("CreateRun run-pause-2: %v", err)
	}
	if _, err := st.RecordPause("run-pause-2", "hold"); err != nil {
		t.Fatalf("RecordPause run-pause-2: %v", err)
	}
	if err := rl3.RecordRunResumed(); err != nil {
		t.Fatalf("RecordRunResumed: %v", err)
	}
	resumedDefault := rl3.State()
	if resumedDefault.PauseRequested || resumedDefault.ActivePID != 0 {
		t.Fatalf("RecordRunResumed state = %+v, want pause cleared and ActivePID 0", resumedDefault)
	}
}

func TestStoreCancelIdempotentAndTerminalRejection(t *testing.T) {
	runsDir := filepath.Join(t.TempDir(), "runs")
	st, err := NewStore(runsDir)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := st.CreateRun(RunMeta{RunID: "run-cancel-1", PipelineID: "deploy", ActivePID: 1234}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	canceled, err := st.RecordCancel("run-cancel-1", "stop now")
	if err != nil {
		t.Fatalf("RecordCancel: %v", err)
	}
	if !canceled.CancelRequested || canceled.CancelReason != "stop now" {
		t.Fatalf("canceled state = %+v", canceled)
	}
	if canceled.Status != StatusCanceled || canceled.FinishedAt == "" || canceled.ActivePID != 0 {
		t.Fatalf("canceled state = %+v, want status canceled, finished set, ActivePID 0", canceled)
	}

	again, err := st.RecordCancel("run-cancel-1", "different reason")
	if err != nil {
		t.Fatalf("RecordCancel idempotent: %v", err)
	}
	if again.CancelReason != "stop now" || again.Status != StatusCanceled || !again.CancelRequested {
		t.Fatalf("idempotent cancel state = %+v", again)
	}
	events, err := st.ReadEvents("run-cancel-1")
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	cancelEvents := 0
	for _, ev := range events {
		if ev.Kind == EventRunCanceled {
			cancelEvents++
		}
	}
	if cancelEvents != 1 {
		t.Fatalf("run_canceled events = %d, want exactly 1 (events=%+v)", cancelEvents, events)
	}

	if _, err := st.RecordPause("run-cancel-1", "too late"); err == nil {
		t.Fatal("RecordPause on canceled run: want error, got nil")
	}

	done, err := st.CreateRun(RunMeta{RunID: "run-done-1", PipelineID: "deploy", ActivePID: 55})
	if err != nil {
		t.Fatalf("CreateRun run-done-1: %v", err)
	}
	if err := done.RecordRunCompleted(StatusOK, 100); err != nil {
		t.Fatalf("RecordRunCompleted: %v", err)
	}
	if _, err := st.RecordCancel("run-done-1", "too late"); err == nil {
		t.Fatal("RecordCancel on completed run: want error, got nil")
	}
	if _, err := st.RecordPause("run-done-1", "too late"); err == nil {
		t.Fatal("RecordPause on completed run: want error, got nil")
	}
	doneState, err := st.LoadState("run-done-1")
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if doneState.Status != StatusOK {
		t.Fatalf("completed run status = %q, want %q", doneState.Status, StatusOK)
	}
}

func TestRunLogPollControlObservesExternalPauseAndCancel(t *testing.T) {
	runsDir := filepath.Join(t.TempDir(), "runs")
	st, err := NewStore(runsDir)
	if err != nil {
		t.Fatal(err)
	}

	rl, err := st.CreateRun(RunMeta{RunID: "run-poll-1", PipelineID: "deploy", ActivePID: 1111})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	outputs := map[string]eusocia.Value{
		"ok": {Kind: eusocia.ValueBool, Bool: true},
	}
	if err := rl.RecordNodeCompleted("build", "ok", outputs, eusocia.StepDiagnostic{NodeID: "build", Kind: "shell", Status: "ok", DurationMS: 5}, 10); err != nil {
		t.Fatalf("RecordNodeCompleted build: %v", err)
	}

	// External pause via a separate RunLog (as another process would).
	if _, err := st.RecordPause("run-poll-1", "hold please"); err != nil {
		t.Fatalf("RecordPause: %v", err)
	}
	pauseRequested, pauseReason, cancelRequested, cancelReason := rl.PollControl()
	if !pauseRequested || pauseReason != "hold please" || cancelRequested || cancelReason != "" {
		t.Fatalf("PollControl after external pause = (%v, %q, %v, %q)", pauseRequested, pauseReason, cancelRequested, cancelReason)
	}
	if !rl.State().PauseRequested {
		t.Fatalf("state after PollControl = %+v, want PauseRequested", rl.State())
	}

	// A local append after the external pause must not lose the pause or
	// the in-flight completed nodes when it rewrites state.json.
	if err := rl.RecordNodeCompleted("test", "ok", outputs, eusocia.StepDiagnostic{NodeID: "test", Kind: "shell", Status: "ok", DurationMS: 7}, 20); err != nil {
		t.Fatalf("RecordNodeCompleted test: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(runsDir, "run-poll-1", "state.json"))
	if err != nil {
		t.Fatalf("read state.json: %v", err)
	}
	var disk RunState
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("unmarshal state.json: %v", err)
	}
	if !disk.PauseRequested || disk.PauseReason != "hold please" {
		t.Fatalf("state.json lost pause after local append: %+v", disk)
	}
	if _, ok := disk.Completed["build"]; !ok {
		t.Fatalf("state.json lost build completion: %+v", disk.Completed)
	}
	if _, ok := disk.Completed["test"]; !ok {
		t.Fatalf("state.json missing test completion: %+v", disk.Completed)
	}
	if disk.ActivePID != 1111 {
		t.Fatalf("state.json ActivePID = %d, want 1111", disk.ActivePID)
	}

	if _, err := st.RecordCancel("run-poll-1", "abort now"); err != nil {
		t.Fatalf("RecordCancel: %v", err)
	}
	pauseRequested, pauseReason, cancelRequested, cancelReason = rl.PollControl()
	if !cancelRequested || cancelReason != "abort now" {
		t.Fatalf("PollControl after external cancel = (%v, %q, %v, %q)", pauseRequested, pauseReason, cancelRequested, cancelReason)
	}
	canceledState := rl.State()
	if canceledState.Status != StatusCanceled || canceledState.ActivePID != 0 {
		t.Fatalf("state after external cancel = %+v", canceledState)
	}
	if _, ok := canceledState.Completed["build"]; !ok {
		t.Fatalf("state lost build completion after cancel sync: %+v", canceledState.Completed)
	}
	if _, ok := canceledState.Completed["test"]; !ok {
		t.Fatalf("state lost test completion after cancel sync: %+v", canceledState.Completed)
	}

	events, err := st.ReadEvents("run-poll-1")
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	for i := 1; i < len(events); i++ {
		if events[i].Seq <= events[i-1].Seq {
			t.Fatalf("event seqs not strictly increasing at %d: %+v", i, events)
		}
	}
}

func TestStoreReadEvents(t *testing.T) {
	runsDir := filepath.Join(t.TempDir(), "runs")
	st, err := NewStore(runsDir)
	if err != nil {
		t.Fatal(err)
	}

	rl, err := st.CreateRun(RunMeta{RunID: "run-events-1", PipelineID: "deploy", ActivePID: 2222})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	outputs := map[string]eusocia.Value{
		"ok": {Kind: eusocia.ValueBool, Bool: true},
	}
	if err := rl.RecordNodeCompleted("build", "ok", outputs, eusocia.StepDiagnostic{NodeID: "build", Kind: "shell", Status: "ok", DurationMS: 3}, 5); err != nil {
		t.Fatalf("RecordNodeCompleted: %v", err)
	}
	if _, err := st.RecordPause("run-events-1", "why pause"); err != nil {
		t.Fatalf("RecordPause: %v", err)
	}
	rl2, _, err := st.OpenRun("run-events-1")
	if err != nil {
		t.Fatalf("OpenRun: %v", err)
	}
	if err := rl2.RecordRunResumedWithPID(3333); err != nil {
		t.Fatalf("RecordRunResumedWithPID: %v", err)
	}

	// A torn trailing line must be ignored just like in replay.
	jpath := filepath.Join(runsDir, "run-events-1", "journal.jsonl")
	f, err := os.OpenFile(jpath, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"seq":99,"kind":"node_completed","node_id":`); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	events, err := st.ReadEvents("run-events-1")
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	wantKinds := []EventKind{EventRunStarted, EventNodeCompleted, EventRunPaused, EventRunResumed}
	if len(events) != len(wantKinds) {
		t.Fatalf("ReadEvents len = %d, want %d (events=%+v)", len(events), len(wantKinds), events)
	}
	for i, want := range wantKinds {
		if events[i].Kind != want {
			t.Fatalf("events[%d].Kind = %q, want %q (events=%+v)", i, events[i].Kind, want, events)
		}
		if wantSeq := uint64(i + 1); events[i].Seq != wantSeq {
			t.Fatalf("events[%d].Seq = %d, want %d", i, events[i].Seq, wantSeq)
		}
	}
	if events[0].ActivePID != 2222 {
		t.Fatalf("started event ActivePID = %d, want 2222", events[0].ActivePID)
	}
	if events[2].Reason != "why pause" {
		t.Fatalf("paused event Reason = %q, want %q", events[2].Reason, "why pause")
	}
	if events[3].ActivePID != 3333 {
		t.Fatalf("resumed event ActivePID = %d, want 3333", events[3].ActivePID)
	}

	if _, err := st.ReadEvents("run-missing-1"); err == nil {
		t.Fatal("ReadEvents on missing run: want error, got nil")
	}
}
