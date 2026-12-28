package journal

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// claimedRun starts a run whose disk syncs take a while and are counted.
func claimedRun(t *testing.T, each time.Duration) (store *Store, rl *RunLog, path string, syncs *atomic.Int64, durable *atomic.Int64) {
	t.Helper()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rl, err = store.StartRun(RunMeta{RunID: "r", PipelineID: "p"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rl.Release)
	path = filepath.Join(store.Root(), "r", "journal.jsonl")
	syncs, durable = new(atomic.Int64), new(atomic.Int64)
	rl.commit.fsync = func() error {
		// Only what was written before the sync began is sure to be covered.
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		time.Sleep(each)
		syncs.Add(1)
		durable.Store(info.Size())
		return nil
	}
	return store, rl, path, syncs, durable
}

func endOfLine(t *testing.T, path, text string) int64 {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	at := strings.Index(string(data), text)
	if at < 0 {
		t.Fatalf("%q is not in the journal", text)
	}
	return int64(at + strings.Index(string(data)[at:], "\n") + 1)
}

func TestStartsThatHappenTogetherShareADiskSync(t *testing.T) {
	const steps = 60
	_, rl, path, syncs, durable := claimedRun(t, 20*time.Millisecond)
	var wg sync.WaitGroup
	begin := time.Now()
	for i := range steps {
		wg.Go(func() {
			id := fmt.Sprintf("n%03d", i)
			if err := rl.RecordStarted(NodeRef{NodeID: id}, "key-"+id); err != nil {
				t.Error(err)
			}
			// The step runs now, so its start must have reached the disk.
			if end := endOfLine(t, path, `"key-`+id); durable.Load() < end {
				t.Errorf("%s was allowed to run with its start at byte %d and only %d bytes on disk", id, end, durable.Load())
			}
		})
	}
	wg.Wait()
	if took := time.Since(begin); syncs.Load() > steps/4 || took > time.Second {
		t.Errorf("%d starts took %d disk syncs and %s", steps, syncs.Load(), took)
	}
}

// Losing a completion in a power failure only means that a step looks cut off,
// so no step waits for its completion to reach the disk. It still gets there.
func TestCompletionsReachTheDiskSoonAndBeforeTheNextStart(t *testing.T) {
	_, rl, path, syncs, durable := claimedRun(t, 100*time.Millisecond)
	begin := time.Now()
	completeNode(t, rl, "a")
	if took := time.Since(begin); took > 50*time.Millisecond {
		t.Errorf("recording a completion took %s", took)
	}
	end := endOfLine(t, path, `"node_id":"a"`)
	for deadline := time.Now().Add(2 * time.Second); durable.Load() < end; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the completion never reached the disk")
		}
	}
	completeNode(t, rl, "b")
	if err := rl.RecordStarted(NodeRef{NodeID: "c"}, "key-c"); err != nil {
		t.Fatal(err)
	}
	if durable.Load() < endOfLine(t, path, `"node_id":"b"`) {
		t.Error("c started before the completion it may depend on was on disk")
	}
	before := syncs.Load()
	time.Sleep(200 * time.Millisecond)
	if n := syncs.Load() - before; n > 1 {
		t.Errorf("%d disk syncs while nothing was written", n)
	}
}

// After a failed sync the kernel may drop the data and report success next time.
func TestNoStepStartsAfterADiskSyncFailed(t *testing.T) {
	_, rl, _, _, _ := claimedRun(t, 0)
	good := rl.commit.fsync
	broken := errors.New("disk on fire")
	rl.commit.fsync = func() error { return broken }
	if err := rl.RecordStarted(NodeRef{NodeID: "a"}, "k"); !errors.Is(err, broken) {
		t.Fatalf("start with a failing disk: %v", err)
	}
	rl.commit.fsync = good
	if err := rl.RecordStarted(NodeRef{NodeID: "b"}, "k"); !errors.Is(err, broken) {
		t.Fatalf("a later start: %v, want the first failure again", err)
	}
	if err := rl.RecordCompletion(NodeRef{NodeID: "b"}, Completion{Status: StatusOK}); !errors.Is(err, broken) {
		t.Fatalf("a later completion: %v, want the first failure again", err)
	}
}

func (l *RunLog) rewrites() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.snapshots
}

func readSnapshot(t *testing.T, store *Store) RunState {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(store.Root(), "r", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var st RunState
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestSnapshotFollowsTheJournalWithoutARewritePerEvent(t *testing.T) {
	store, rl, _, _, _ := claimedRun(t, 0)
	rewrites := rl.rewrites()
	const steps = 300
	for i := range steps {
		completeNode(t, rl, fmt.Sprint("n", i))
	}
	if n := rl.rewrites() - rewrites; n > steps/10 {
		t.Errorf("%d completions rewrote state.json %d times", steps, n)
	}
	// Nothing else happens, and the snapshot catches up anyway.
	for deadline := time.Now().Add(3 * time.Second); len(readSnapshot(t, store).Completed) != steps; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("state.json stopped at %d of %d steps", len(readSnapshot(t, store).Completed), steps)
		}
	}
	// Whoever is told that the run stopped must be able to read why.
	completeNode(t, rl, "last")
	if err := rl.RecordRunSuspended(); err != nil {
		t.Fatal(err)
	}
	if st := readSnapshot(t, store); st.Status != StatusWaiting || len(st.Completed) != steps+1 {
		t.Errorf("right after the suspension state.json says %s with %d steps", st.Status, len(st.Completed))
	}
	completeNode(t, rl, "after")
	rl.Release()
	if n := len(readSnapshot(t, store).Completed); n != steps+2 {
		t.Errorf("after Release state.json has %d of %d steps", n, steps+2)
	}
}

// Another process can write to the journal, and to state.json, at any time.
func TestSnapshotNeverLosesADecisionFromOutside(t *testing.T) {
	store, rl, _, _, _ := claimedRun(t, 0)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				_ = rl.RecordCompletion(NodeRef{NodeID: fmt.Sprint("n", i)}, Completion{Status: StatusOK})
				time.Sleep(time.Millisecond)
			}
		}
	}()
	for i := range 40 {
		id := fmt.Sprint("gate", i)
		if _, err := store.RecordApproval("r", id, true, "", ""); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
		if _, ok := readSnapshot(t, store).Approvals[id]; !ok {
			t.Errorf("state.json lost the approval of %s", id)
		}
	}
	close(stop)
	<-done
	st, err := store.LoadState("r")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[uint64]bool{}
	events, err := store.ReadEvents("r")
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range events {
		if seen[ev.Seq] {
			t.Fatalf("two events have number %d", ev.Seq)
		}
		seen[ev.Seq] = true
	}
	if len(st.Approvals) != 40 {
		t.Fatalf("%d approvals in the journal, want 40", len(st.Approvals))
	}
}
