package journal

import (
	"testing"
	"time"
)

func TestScanRecoverable(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	baseNow := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

	// 1. Crashed running job (PID 4242 dead).
	rlCrash, err := store.CreateRun(RunMeta{
		RunID:      "run_crash",
		PipelineID: "p1",
		ActivePID:  4242,
		Now:        baseNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = rlCrash

	// 2. Live running job (PID 9999 alive) -> must NOT be flagged.
	if _, err := store.CreateRun(RunMeta{
		RunID:      "run_alive",
		PipelineID: "p1",
		ActivePID:  9999,
		Now:        baseNow,
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Due timer wait.
	rlTimer, err := store.CreateRun(RunMeta{
		RunID:      "run_timer_due",
		PipelineID: "p2",
		Now:        baseNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := rlTimer.RecordNodeWaiting("sleep1", "timer", "wait 5m", "", baseNow.Add(5*time.Minute).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}

	// 4. Future timer wait -> not due yet.
	rlFuture, err := store.CreateRun(RunMeta{
		RunID:      "run_timer_future",
		PipelineID: "p2",
		Now:        baseNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := rlFuture.RecordNodeWaiting("sleep2", "timer", "wait 2h", "", baseNow.Add(2*time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}

	// 5. Approval decided & signal arrived.
	rlApprove, err := store.CreateRun(RunMeta{RunID: "run_approve", PipelineID: "p3", Now: baseNow})
	if err != nil {
		t.Fatal(err)
	}
	if err := rlApprove.RecordNodeWaiting("gate1", "approve", "ship?", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecordApproval("run_approve", "gate1", true, "lgtm", "alice"); err != nil {
		t.Fatal(err)
	}

	rlSignal, err := store.CreateRun(RunMeta{RunID: "run_signal", PipelineID: "p4", Now: baseNow})
	if err != nil {
		t.Fatal(err)
	}
	if err := rlSignal.RecordNodeWaiting("wait_sig", "signal", "await hook", "deploy_ready", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecordSignal("run_signal", "deploy_ready", "ok"); err != nil {
		t.Fatal(err)
	}

	cands, err := store.ScanRecoverable(baseNow.Add(10*time.Minute), func(pid int) bool {
		return pid == 9999
	})
	if err != nil {
		t.Fatalf("ScanRecoverable: %v", err)
	}

	got := make(map[string]RecoveryReason, len(cands))
	for _, c := range cands {
		got[c.RunID] = c.Reason
	}
	want := map[string]RecoveryReason{
		"run_approve":   ReasonApprovalDecide,
		"run_crash":     ReasonCrashedPID,
		"run_signal":    ReasonSignalReceived,
		"run_timer_due": ReasonTimerDue,
	}
	if len(got) != len(want) {
		t.Fatalf("got candidates %+v, want %+v", got, want)
	}
	for id, r := range want {
		if got[id] != r {
			t.Fatalf("candidate %s reason = %q, want %q", id, got[id], r)
		}
	}
}
