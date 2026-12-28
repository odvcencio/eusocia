package journal

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOnlyOneExecutorCanHoldARun(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	owner, err := store.StartRun(RunMeta{RunID: "r", ActivePID: os.Getpid()})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.ClaimRun("r"); !errors.Is(err, ErrRunActive) {
		t.Fatalf("claim of a held run: %v, want ErrRunActive", err)
	}
	if _, err := store.StartRun(RunMeta{RunID: "r"}); !errors.Is(err, ErrRunActive) {
		t.Fatalf("start of a held run: %v, want ErrRunActive", err)
	}
	st, err := store.LoadState("r")
	if err != nil {
		t.Fatal(err)
	}
	if !store.RunActive(st, nil) {
		t.Fatal("held run reported as idle")
	}
	owner.Release()
	if store.RunActive(st, nil) {
		t.Fatal("released run reported as active, although its PID is alive")
	}
	next, _, err := store.ClaimRun("r")
	if err != nil {
		t.Fatalf("claim after release: %v", err)
	}
	next.Release()
	if _, _, err := store.ClaimRun("typo"); err == nil {
		t.Fatal("claimed a run that does not exist")
	}
	if _, err := os.Stat(filepath.Join(store.Root(), "typo")); !os.IsNotExist(err) {
		t.Fatalf("claiming a missing run created a directory: %v", err)
	}
}

// Status checks run all the time. They must not make a claim fail.
func TestProbesDoNotBlockAClaim(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rl, err := store.StartRun(RunMeta{RunID: "r"})
	if err != nil {
		t.Fatal(err)
	}
	rl.Release()
	st, err := store.LoadState("r")
	if err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				store.RunActive(st, nil)
			}
		}
	}()
	for i := range 50 {
		rl, _, err := store.ClaimRun("r")
		if err != nil {
			t.Errorf("claim %d: %v", i, err)
			break
		}
		rl.Release()
	}
	close(stop)
	<-done
}

// A run left by an older eusocia has no claim, so its PID has to do.
func TestClaimRespectsALivePIDFromAnOlderVersion(t *testing.T) {
	store, _, path := newTestRun(t, "r")
	sleeper := exec.Command("sleep", "30")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sleeper.Process.Kill(); _ = sleeper.Wait() }()
	old, _, err := store.OpenRun("r")
	if err != nil {
		t.Fatal(err)
	}
	if err := old.RecordRunResumedWithPID(sleeper.Process.Pid); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(path); strings.Contains(string(raw), "owner_lock") {
		t.Fatalf("an unclaimed run recorded a claim: %s", raw)
	}
	if _, _, err := store.ClaimRun("r"); !errors.Is(err, ErrRunActive) {
		t.Fatalf("claim while the old process lives: %v, want ErrRunActive", err)
	}
	_ = sleeper.Process.Kill()
	_ = sleeper.Wait()
	rl, _, err := store.ClaimRun("r")
	if err != nil {
		t.Fatalf("claim after the old process died: %v", err)
	}
	rl.Release()
}

// The most recent wait is not always the one that ends first.
func TestScanRecoverableConsidersEveryWait(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	store, rl, _ := newTestRun(t, "r")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	scan := func() []RecoveryCandidate {
		t.Helper()
		cands, err := store.ScanRecoverable(now, nil)
		must(err)
		return cands
	}
	must(rl.RecordNodeWaiting("timer", "pause", "", "", now.Add(-time.Minute).Format(time.RFC3339)))
	must(rl.RecordNodeWaiting("gate", "approve", "ship?", "", ""))
	if got := scan(); len(got) != 1 || got[0].Reason != ReasonTimerDue || got[0].WaitingNodeID != "timer" {
		t.Fatalf("candidates = %+v, want the due timer", got)
	}
	// The next attempt no longer reaches the timer, so it must not bring the
	// run back again and again.
	must(rl.RecordRunResumed())
	must(rl.RecordNodeWaiting("gate", "approve", "ship?", "", ""))
	if got := scan(); len(got) != 0 {
		t.Fatalf("a wait from an earlier attempt is still a candidate: %+v", got)
	}
}

func TestApprovalWithoutANodeMovesToTheNextWait(t *testing.T) {
	store, rl, _ := newTestRun(t, "r")
	wait := func(i string) {
		t.Helper()
		ref := NodeRef{NodeID: "root.p.for_row.ok", InstanceID: "root.p.for_row[" + i + "].ok"}
		if err := rl.RecordWaiting(ref, "approve", "", "", ""); err != nil {
			t.Fatal(err)
		}
	}
	wait("0")
	wait("1")
	if _, err := store.RecordApproval("r", "ok", true, "", ""); err == nil || !strings.Contains(err.Error(), "root.p.for_row[0].ok") {
		t.Fatalf("ambiguous approval: %v, want an error that lists the choices", err)
	}
	for _, want := range []string{"root.p.for_row[1].ok", "root.p.for_row[0].ok"} {
		st, err := store.RecordApproval("r", "", true, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := st.Approvals[want]; !ok {
			t.Fatalf("approvals = %v, want %s decided", st.Approvals, want)
		}
	}
}

func TestCompletionsOfTheSameNodeAreKeptPerInstance(t *testing.T) {
	store, rl, _ := newTestRun(t, "r")
	for _, i := range []string{"0", "1"} {
		ref := NodeRef{NodeID: "loop.body", InstanceID: "loop[" + i + "].body"}
		if err := rl.RecordStarted(ref, "key-"+i); err != nil {
			t.Fatal(err)
		}
		if i == "0" {
			if err := rl.RecordCompletion(ref, Completion{Status: StatusOK, CostMicros: 5}); err != nil {
				t.Fatal(err)
			}
		}
	}
	st, err := store.LoadState("r")
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := st.Completed["loop[0].body"]; !ok || c.NodeID != "loop.body" || len(st.Completed) != 1 {
		t.Fatalf("completed = %+v", st.Completed)
	}
	if s, ok := st.Started["loop[1].body"]; !ok || s.IdempotencyKey != "key-1" || len(st.Started) != 1 {
		t.Fatalf("in flight = %+v, want only the second round", st.Started)
	}
}
