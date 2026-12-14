package journal

import (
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
