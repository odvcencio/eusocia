package local_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/odvcencio/eusocia/journal"
)

func waitForDone(t *testing.T, r *crashRig, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for len(r.done()) < n {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d steps, have %v", n, r.done())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

const chargeOnce = `pipeline "p" {
  exec "charge" { argv = ["sh", "-c", "echo charged >> done.log; until test -f release; do sleep 0.01; done"] }
}`

func TestResumeRefusesARunThatIsStillExecuting(t *testing.T) {
	r := newCrashRig(t, chargeOnce)
	type result struct {
		status string
		err    error
	}
	first := make(chan result, 1)
	go func() {
		rec, err := r.run()
		first <- result{rec.Status, err}
	}()
	waitForDone(t, r, 1)
	time.AfterFunc(300*time.Millisecond, func() { _ = os.WriteFile(filepath.Join(r.ws, "release"), nil, 0o644) })
	if _, err := r.resume(); err == nil {
		t.Error("resume of a run that is still executing succeeded")
	}
	if got := <-first; got.status != "ok" || got.err != nil {
		t.Errorf("original run: %s, %v", got.status, got.err)
	}
	wantDone(t, r.done(), "charged")
}

// A due timer in one branch must not make a run look idle while another
// branch is still executing in the same process.
func TestScanRecoverableSkipsWaitingRunsThatAreStillExecuting(t *testing.T) {
	r := newCrashRig(t, `pipeline "p" {
  pause "cool" { delay = 1ms }
  exec "charge" { argv = ["sh", "-c", "echo charged >> done.log; until test -f release; do sleep 0.01; done"] }
}`)
	first := make(chan string, 1)
	go func() {
		rec, _ := r.run()
		first <- rec.Status
	}()
	waitForDone(t, r, 1)
	// The timer expires while "charge" is still running.
	time.Sleep(50 * time.Millisecond)
	cands, err := r.store().ScanRecoverable(time.Now().Add(time.Hour), journal.ProcessAlive)
	if err != nil {
		t.Error(err)
	}
	if len(cands) != 0 {
		t.Errorf("a run that is still executing was offered for recovery: %+v", cands)
	}
	r.write("release", "")
	if got := <-first; got != "waiting" && got != "ok" {
		t.Errorf("original run ended %q", got)
	}
	cands, err = r.store().ScanRecoverable(time.Now().Add(time.Hour), journal.ProcessAlive)
	if err != nil {
		t.Fatal(err)
	}
	st, err := r.store().LoadState("r")
	if err != nil {
		t.Fatal(err)
	}
	if st.Status == journal.StatusWaiting && len(cands) != 1 {
		t.Fatalf("suspended run with a due timer: %d candidates, want 1", len(cands))
	}
}
