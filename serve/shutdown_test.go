package serve

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/odvcencio/eusocia/journal"
	"github.com/odvcencio/eusocia/runui"
	"github.com/odvcencio/eusocia/target/local"
)

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Restarting the daemon must not lose the runs it was working on.
func TestRunsSurviveADaemonRestart(t *testing.T) {
	dir := t.TempDir()
	src := `pipeline "p" {
  exec "work" { argv = ["sh", "-c", "touch started; until test -f release; do sleep 0.01; done; echo done >> done.log"] }
}`
	if err := os.WriteFile(filepath.Join(dir, "w.eus"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := Options{Dir: dir, HistoryBackend: "json", AutoRecoverCrashed: true}
	exists := func(name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }

	ctx, stop := context.WithCancelCause(t.Context())
	defer stop(nil)
	first, err := New(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	l, err := first.center.Launch(runui.DispatchRequest{Mode: "workspace", Environment: "w.eus"})
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the step to start", func() bool { return exists("started") })
	stop(local.ErrInterrupted)
	first.center.Wait()
	st, err := first.store.LoadState(l.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Status != journal.StatusRunning || first.store.RunActive(st, nil) {
		t.Fatalf("after shutdown the run is %s, want a run that can be resumed", st.Status)
	}

	second, err := New(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if n, err := second.RecoverOnce(t.Context()); n != 1 || err != nil {
		t.Fatalf("recovered %d runs, %v: want 1", n, err)
	}
	second.center.Wait()
	st, err = second.store.LoadState(l.RunID)
	if err != nil || st.Status != journal.StatusOK {
		t.Fatalf("status after restart = %s, %v: want ok", st.Status, err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "done.log")); string(data) != "done\n" {
		t.Fatalf("done.log = %q, want the step to finish once", data)
	}
}
