package main

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestReserveReplayAndFeedbackRounds(t *testing.T) {
	dir := t.TempDir()
	g := ordinaryTestGoal("target-a")

	if err := reserve(dir, g); err != nil {
		t.Fatalf("first reservation: %v", err)
	}
	if err := reserve(ledgerTestDir(t, filepath.Dir(dir), "other-pass"), g); err == nil {
		t.Fatal("bypassed ordinary cooldown")
	}
	if err := reserve(dir, g); err == nil {
		t.Fatal("duplicate reservation succeeded without feedback")
	}

	if err := os.WriteFile(filepath.Join(dir, "feedback"), []byte(`{"valid":true}`), 0600); err != nil {
		t.Fatalf("write feedback: %v", err)
	}
	if err := reserve(dir, g); err != nil {
		t.Fatalf("reservation after feedback: %v", err)
	}
	if err := reserve(dir, g); err == nil {
		t.Fatal("third reservation succeeded")
	}

	changedTarget := ordinaryTestGoal("target-b")
	if err := reserve(dir, changedTarget); err == nil {
		t.Fatal("reservation changed target on retry")
	}

	l, err := loadLedger(dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got := l.Requests; got != 4 {
		t.Fatalf("total charged = %d, want 4", got)
	}
}

func TestConcurrentReserveReconAdmitsOnlyOnePass(t *testing.T) {
	parent := t.TempDir()
	g := ledgerTestGoal("target-a", "evidence-a")

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, pass := range []string{"pass-a", "pass-b"} {
		ledgerTestDir(t, parent, pass)
		wg.Add(1)
		go func(pass string) {
			defer wg.Done()
			errs <- reserveRecon(filepath.Join(parent, pass), g)
		}(pass)
	}
	wg.Wait()
	close(errs)

	admitted := 0
	for err := range errs {
		if err == nil {
			admitted++
		}
	}
	if admitted != 1 {
		t.Fatalf("admitted %d concurrent recon reservations, want exactly one", admitted)
	}
}

func TestReservePlannerRequiresReconReceipt(t *testing.T) {
	dir := t.TempDir()
	g := ledgerTestGoal("target-a", "evidence-a")

	if err := reserveRecon(dir, g); err != nil {
		t.Fatalf("reserve recon: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "recon.json")); err == nil {
		t.Fatal("test setup unexpectedly created recon receipt")
	}
	if err := reservePlanner(dir, g); err == nil {
		t.Fatal("planner reservation succeeded without recon receipt")
	}
}

func ordinaryTestGoal(target string) goal {
	return goal{Signal: signal{Target: target, Kind: "go-test"}, SourceHash: "hash"}
}
