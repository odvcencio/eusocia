package serve

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/odvcencio/eusocia/journal"
	"github.com/odvcencio/eusocia/runui"
)

// The daemon brings a run back when a timer is due. That must not count as a
// person ending a plain pause, or approving anything, in the same run.
func TestRecoveryAdvancesTimersButNotPlainPauses(t *testing.T) {
	s, dir := setupServeFixture(t, nil)
	src := `pipeline "mixed" {
  pause "nap" { delay = 20ms }
  exec "after_nap" { after nap argv = ["touch", "napped"] }
  pause "hold" { message = "a person decides" }
  exec "after_hold" { after hold argv = ["touch", "released"] }
}`
	if err := os.WriteFile(filepath.Join(dir, "mixed.eus"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.center.Rescan(); err != nil {
		t.Fatal(err)
	}
	l, err := s.center.Launch(runui.DispatchRequest{Mode: "workspace", Environment: "mixed.eus"})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(8 * time.Second)
	for {
		if _, err := s.RecoverOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, "napped")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the due timer never brought the run back")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for range 10 {
		if _, err := s.RecoverOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(dir, "released")); err == nil {
		t.Fatal("recovery ended a pause that was waiting for a person")
	}
	st, err := s.store.LoadState(l.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Status != journal.StatusWaiting || st.ResumeCount != 1 {
		t.Fatalf("status %s after %d resumes, want waiting after 1", st.Status, st.ResumeCount)
	}
}
