package journal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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
	if _, err := f.WriteString(`{"seq":99,"kind":"node_completed","node_id":` + "\n"); err != nil {
		t.Fatalf("write torn tail: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close torn tail file: %v", err)
	}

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

func TestStoreTornTailTruncationDoesNotGlueNextAppend(t *testing.T) {
	cases := []struct {
		name string
		torn string
	}{
		{name: "unterminated", torn: `{"seq":99,"kind":"node_completed","node_id":`},
		{name: "newline-terminated", torn: `{"seq":99,"kind":"node_completed","node_id":` + "\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runsDir := filepath.Join(t.TempDir(), "runs")
			st, err := NewStore(runsDir)
			if err != nil {
				t.Fatal(err)
			}
			rl, err := st.CreateRun(RunMeta{RunID: "run-torn-1", PipelineID: "deploy"})
			if err != nil {
				t.Fatalf("CreateRun: %v", err)
			}
			outputs := map[string]eusocia.Value{
				"stdout": {Kind: eusocia.ValueString, String: "built"},
			}
			if err := rl.RecordNodeCompleted("build", "ok", outputs, eusocia.StepDiagnostic{NodeID: "build", Kind: "shell", Status: "ok"}, 100); err != nil {
				t.Fatalf("RecordNodeCompleted build: %v", err)
			}
			jpath := filepath.Join(runsDir, "run-torn-1", "journal.jsonl")
			infoBefore, err := os.Stat(jpath)
			if err != nil {
				t.Fatal(err)
			}
			f, err := os.OpenFile(jpath, os.O_WRONLY|os.O_APPEND, 0o644)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString(tc.torn); err != nil {
				t.Fatalf("write torn tail: %v", err)
			}
			if err := f.Close(); err != nil {
				t.Fatalf("close torn tail file: %v", err)
			}

			rl2, state, err := st.OpenRun("run-torn-1")
			if err != nil {
				t.Fatalf("OpenRun after torn tail: %v", err)
			}
			if state.TotalCostMicros != 100 {
				t.Fatalf("TotalCostMicros after torn tail = %d, want 100", state.TotalCostMicros)
			}
			infoAfter, err := os.Stat(jpath)
			if err != nil {
				t.Fatal(err)
			}
			if infoAfter.Size() != infoBefore.Size() {
				t.Fatalf("OpenRun journal size = %d, want truncated to %d", infoAfter.Size(), infoBefore.Size())
			}
			raw, err := os.ReadFile(jpath)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), `"seq":99`) {
				t.Fatalf("torn tail still present after OpenRun: %q", string(raw))
			}
			if !strings.HasSuffix(string(raw), "\n") {
				t.Fatalf("truncated journal does not end with newline: %q", string(raw))
			}

			// The next append via the returned handle must land on its own
			// clean line, not glue onto the torn bytes.
			if err := rl2.RecordNodeCompleted("test", "ok", outputs, eusocia.StepDiagnostic{NodeID: "test", Kind: "shell", Status: "ok"}, 50); err != nil {
				t.Fatalf("RecordNodeCompleted after truncation: %v", err)
			}
			events, err := st.ReadEvents("run-torn-1")
			if err != nil {
				t.Fatalf("ReadEvents: %v", err)
			}
			if len(events) != 3 {
				t.Fatalf("ReadEvents len = %d, want 3 (events=%+v)", len(events), events)
			}
			wantKinds := []EventKind{EventRunStarted, EventNodeCompleted, EventNodeCompleted}
			for i, want := range wantKinds {
				if events[i].Kind != want {
					t.Fatalf("events[%d].Kind = %q, want %q (events=%+v)", i, events[i].Kind, want, events)
				}
				if wantSeq := uint64(i + 1); events[i].Seq != wantSeq {
					t.Fatalf("events[%d].Seq = %d, want %d", i, events[i].Seq, wantSeq)
				}
			}
			if events[2].NodeID != "test" {
				t.Fatalf("events[2].NodeID = %q, want test", events[2].NodeID)
			}
			reloaded, err := st.LoadState("run-torn-1")
			if err != nil {
				t.Fatalf("LoadState after clean append: %v", err)
			}
			if reloaded.TotalCostMicros != 150 {
				t.Fatalf("reloaded TotalCostMicros = %d, want 150", reloaded.TotalCostMicros)
			}
			if _, ok := reloaded.Completed["build"]; !ok {
				t.Fatalf("reloaded state lost build: %+v", reloaded.Completed)
			}
			if _, ok := reloaded.Completed["test"]; !ok {
				t.Fatalf("reloaded state lost test completion: %+v", reloaded.Completed)
			}
		})
	}
}

func TestStoreMidFileCorruptLineFailsOpenRun(t *testing.T) {
	runsDir := filepath.Join(t.TempDir(), "runs")
	st, err := NewStore(runsDir)
	if err != nil {
		t.Fatal(err)
	}
	rl, err := st.CreateRun(RunMeta{RunID: "run-corrupt-1", PipelineID: "deploy"})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	outputs := map[string]eusocia.Value{
		"ok": {Kind: eusocia.ValueBool, Bool: true},
	}
	if err := rl.RecordNodeCompleted("build", "ok", outputs, eusocia.StepDiagnostic{NodeID: "build", Kind: "shell", Status: "ok"}, 10); err != nil {
		t.Fatalf("RecordNodeCompleted: %v", err)
	}

	jpath := filepath.Join(runsDir, "run-corrupt-1", "journal.jsonl")
	appendRaw := func(s string) {
		t.Helper()
		f, err := os.OpenFile(jpath, os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(s); err != nil {
			t.Fatalf("append raw journal bytes: %v", err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("close raw journal file: %v", err)
		}
	}
	// Corrupt line followed by a valid line: corruption is non-final.
	appendRaw("{\"seq\":97,\"kind\":\"node_completed\",\"node_id\":\n")
	appendRaw("{\"seq\":98,\"kind\":\"run_paused\",\"at\":\"2026-12-14T01:00:00Z\",\"reason\":\"after corrupt\"}\n")

	if _, _, err := st.OpenRun("run-corrupt-1"); err == nil {
		t.Fatal("OpenRun with mid-file corrupt line: want error, got nil")
	} else if !strings.Contains(err.Error(), "corrupt") {
		t.Fatalf("OpenRun error = %v, want corrupt-line error", err)
	}
	if _, err := st.LoadState("run-corrupt-1"); err == nil {
		t.Fatal("LoadState with mid-file corrupt line: want error, got nil")
	}
}

func TestRunLogPollControlUsesIncrementalTailSync(t *testing.T) {
	runsDir := filepath.Join(t.TempDir(), "runs")
	st, err := NewStore(runsDir)
	if err != nil {
		t.Fatal(err)
	}
	rl, err := st.CreateRun(RunMeta{RunID: "run-incremental-1", PipelineID: "deploy", ActivePID: 1111})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	outputs := map[string]eusocia.Value{
		"ok": {Kind: eusocia.ValueBool, Bool: true},
	}
	if err := rl.RecordNodeCompleted("build", "ok", outputs, eusocia.StepDiagnostic{NodeID: "build", Kind: "shell", Status: "ok"}, 10); err != nil {
		t.Fatalf("RecordNodeCompleted build: %v", err)
	}

	eventsBefore, err := st.ReadEvents("run-incremental-1")
	if err != nil {
		t.Fatalf("ReadEvents before prefix corruption: %v", err)
	}
	nextSeq := uint64(len(eventsBefore) + 1)

	// Corrupt the first journal line in place (same byte length). A full
	// replay would lose run_started and the build completion; incremental
	// tail sync from rl.lastSize must preserve the already-synced state.
	jpath := filepath.Join(runsDir, "run-incremental-1", "journal.jsonl")
	raw, err := os.ReadFile(jpath)
	if err != nil {
		t.Fatal(err)
	}
	firstNL := strings.Index(string(raw), "\n")
	if firstNL < 0 {
		t.Fatalf("journal has no newline: %q", string(raw))
	}
	corrupted := append([]byte(nil), raw...)
	for i := 0; i < firstNL; i++ {
		corrupted[i] = 'x'
	}
	if err := os.WriteFile(jpath, corrupted, 0o644); err != nil {
		t.Fatalf("corrupt journal prefix: %v", err)
	}

	// External writer appends only a new pause event at the tail.
	pauseLine, err := json.Marshal(Event{
		Seq:    nextSeq,
		Kind:   EventRunPaused,
		At:     time.Now().UTC().Format(time.RFC3339Nano),
		Reason: "incremental hold",
	})
	if err != nil {
		t.Fatalf("marshal pause event: %v", err)
	}
	f, err := os.OpenFile(jpath, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(append(pauseLine, '\n')); err != nil {
		t.Fatalf("append external pause event: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close external pause file: %v", err)
	}

	pauseRequested, pauseReason, cancelRequested, cancelReason := rl.PollControl()
	if !pauseRequested || pauseReason != "incremental hold" || cancelRequested || cancelReason != "" {
		t.Fatalf("PollControl after incremental tail append = (%v, %q, %v, %q)", pauseRequested, pauseReason, cancelRequested, cancelReason)
	}
	state := rl.State()
	if state.RunID != "run-incremental-1" {
		t.Fatalf("state RunID = %q, want run-incremental-1 (prefix re-read?)", state.RunID)
	}
	if _, ok := state.Completed["build"]; !ok {
		t.Fatalf("state lost build completion after incremental sync: %+v", state.Completed)
	}
	if state.TotalCostMicros != 10 {
		t.Fatalf("state TotalCostMicros = %d, want 10", state.TotalCostMicros)
	}

	// A repeated poll re-reads no new bytes and must not re-apply the tail.
	pauseRequested, pauseReason, cancelRequested, cancelReason = rl.PollControl()
	if !pauseRequested || pauseReason != "incremental hold" || cancelRequested || cancelReason != "" {
		t.Fatalf("second PollControl = (%v, %q, %v, %q), want pause preserved", pauseRequested, pauseReason, cancelRequested, cancelReason)
	}
	if got := rl.State().TotalCostMicros; got != 10 {
		t.Fatalf("TotalCostMicros after second poll = %d, want 10", got)
	}
}

func TestRunLogPollControlShrinkFallbackReplaysJournal(t *testing.T) {
	runsDir := filepath.Join(t.TempDir(), "runs")
	st, err := NewStore(runsDir)
	if err != nil {
		t.Fatal(err)
	}
	rl, err := st.CreateRun(RunMeta{RunID: "run-shrink-1", PipelineID: "deploy", ActivePID: 2222})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	outputs := map[string]eusocia.Value{
		"ok": {Kind: eusocia.ValueBool, Bool: true},
	}
	if err := rl.RecordNodeCompleted("build", "ok", outputs, eusocia.StepDiagnostic{NodeID: "build", Kind: "shell", Status: "ok"}, 10); err != nil {
		t.Fatalf("RecordNodeCompleted build: %v", err)
	}
	if _, err := st.RecordPause("run-shrink-1", "hold before shrink"); err != nil {
		t.Fatalf("RecordPause: %v", err)
	}
	if pauseRequested, _, _, _ := rl.PollControl(); !pauseRequested {
		t.Fatal("PollControl before shrink: pause not observed")
	}

	// Externally shrink the journal to only the run_started line, as a
	// torn-tail truncation by another handle would shrink the file.
	jpath := filepath.Join(runsDir, "run-shrink-1", "journal.jsonl")
	raw, err := os.ReadFile(jpath)
	if err != nil {
		t.Fatal(err)
	}
	firstNL := strings.Index(string(raw), "\n")
	if firstNL < 0 {
		t.Fatalf("journal has no newline: %q", string(raw))
	}
	if err := os.Truncate(jpath, int64(firstNL+1)); err != nil {
		t.Fatalf("truncate journal: %v", err)
	}

	pauseRequested, pauseReason, cancelRequested, cancelReason := rl.PollControl()
	if pauseRequested || pauseReason != "" || cancelRequested || cancelReason != "" {
		t.Fatalf("PollControl after shrink fallback = (%v, %q, %v, %q), want cleared", pauseRequested, pauseReason, cancelRequested, cancelReason)
	}
	state := rl.State()
	if state.RunID != "run-shrink-1" || state.Status != StatusRunning {
		t.Fatalf("state after shrink fallback = %+v, want running run-shrink-1", state)
	}
	if len(state.Completed) != 0 {
		t.Fatalf("state after shrink fallback still has completions: %+v", state.Completed)
	}
}

func TestStoreCreateRunRejectsExistingJournalAfterCancel(t *testing.T) {
	runsDir := filepath.Join(t.TempDir(), "runs")
	st, err := NewStore(runsDir)
	if err != nil {
		t.Fatal(err)
	}
	rl, err := st.CreateRun(RunMeta{RunID: "run-dup-reject-1", PipelineID: "deploy", ActivePID: 1234})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	outputs := map[string]eusocia.Value{
		"ok": {Kind: eusocia.ValueBool, Bool: true},
	}
	if err := rl.RecordNodeCompleted("build", "ok", outputs, eusocia.StepDiagnostic{NodeID: "build", Kind: "shell", Status: "ok"}, 10); err != nil {
		t.Fatalf("RecordNodeCompleted: %v", err)
	}

	if _, err := st.CreateRun(RunMeta{RunID: "run-dup-reject-1", PipelineID: "other"}); err == nil {
		t.Fatal("duplicate CreateRun while running: want error, got nil")
	} else if !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("duplicate CreateRun error = %v, want already-exists error", err)
	}

	if _, err := st.RecordCancel("run-dup-reject-1", "stop now"); err != nil {
		t.Fatalf("RecordCancel: %v", err)
	}
	if _, err := st.CreateRun(RunMeta{RunID: "run-dup-reject-1", PipelineID: "deploy"}); err == nil {
		t.Fatal("duplicate CreateRun after cancel: want error, got nil (would resurrect canceled run)")
	} else if !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("duplicate CreateRun after cancel error = %v, want already-exists error", err)
	}

	state, err := st.LoadState("run-dup-reject-1")
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if state.Status != StatusCanceled || state.CancelReason != "stop now" || !state.CancelRequested {
		t.Fatalf("state after rejected duplicate CreateRun = %+v, want canceled run preserved", state)
	}
	if _, ok := state.Completed["build"]; !ok {
		t.Fatalf("state lost build completion: %+v", state.Completed)
	}
	events, err := st.ReadEvents("run-dup-reject-1")
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	starts, cancels := 0, 0
	for _, ev := range events {
		switch ev.Kind {
		case EventRunStarted:
			starts++
		case EventRunCanceled:
			cancels++
		}
	}
	if starts != 1 || cancels != 1 {
		t.Fatalf("run_started=%d run_canceled=%d, want 1 each (events=%+v)", starts, cancels, events)
	}
}

func TestStoreRepeatedNodeCompletionReplacesCost(t *testing.T) {
	runsDir := filepath.Join(t.TempDir(), "runs")
	st, err := NewStore(runsDir)
	if err != nil {
		t.Fatal(err)
	}
	rl, err := st.CreateRun(RunMeta{RunID: "run-cost-1", PipelineID: "deploy"})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	outV1 := map[string]eusocia.Value{
		"stdout": {Kind: eusocia.ValueString, String: "v1"},
	}
	outV2 := map[string]eusocia.Value{
		"stdout": {Kind: eusocia.ValueString, String: "v2"},
	}
	record := func(nodeID, out string, cost int64) {
		t.Helper()
		outputs := outV1
		if out == "v2" {
			outputs = outV2
		}
		if err := rl.RecordNodeCompleted(nodeID, "ok", outputs, eusocia.StepDiagnostic{NodeID: nodeID, Kind: "shell", Status: "ok"}, cost); err != nil {
			t.Fatalf("RecordNodeCompleted %s: %v", nodeID, err)
		}
	}

	record("build", "v1", 100)
	if got := rl.State().TotalCostMicros; got != 100 {
		t.Fatalf("TotalCostMicros after first build = %d, want 100", got)
	}

	record("build", "v2", 250)
	state := rl.State()
	if state.TotalCostMicros != 250 {
		t.Fatalf("TotalCostMicros after repeated build = %d, want 250 (replaced, not double-counted)", state.TotalCostMicros)
	}
	if comp := state.Completed["build"]; comp.CostMicros != 250 || comp.Outputs["stdout"].String != "v2" {
		t.Fatalf("build completion after repeat = %+v, want cost 250 with v2 output", comp)
	}

	record("test", "v1", 50)
	if got := rl.State().TotalCostMicros; got != 300 {
		t.Fatalf("TotalCostMicros after test = %d, want 300", got)
	}

	record("build", "v2", 250)
	if got := rl.State().TotalCostMicros; got != 300 {
		t.Fatalf("TotalCostMicros after identical repeat = %d, want 300", got)
	}

	reloaded, err := st.LoadState("run-cost-1")
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if reloaded.TotalCostMicros != 300 {
		t.Fatalf("reloaded TotalCostMicros = %d, want 300", reloaded.TotalCostMicros)
	}
	if comp := reloaded.Completed["build"]; comp.CostMicros != 250 || comp.Outputs["stdout"].String != "v2" {
		t.Fatalf("reloaded build completion = %+v, want cost 250 with v2 output", comp)
	}
	if comp, ok := reloaded.Completed["test"]; !ok || comp.CostMicros != 50 {
		t.Fatalf("reloaded test completion = %+v (ok=%v), want cost 50", comp, ok)
	}
}
