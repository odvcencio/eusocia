package journal

import (
	"fmt"
	"sync"
	"testing"
)

func TestRunLog_ConcurrentTwoHandlesPreserveAllEvents(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	log1, err := store.CreateRun(RunMeta{
		PipelineID:       "flock-test",
		SemanticPlanHash: "sha256:abc",
	})
	if err != nil {
		t.Fatal(err)
	}
	log2, _, err := store.OpenRun(log1.RunID())
	if err != nil {
		t.Fatal(err)
	}

	const perHandle = 20
	var wg sync.WaitGroup
	errs := make(chan error, 2*perHandle)
	for _, pair := range []struct {
		prefix string
		log    *RunLog
	}{
		{"h1", log1},
		{"h2", log2},
	} {
		wg.Add(1)
		go func(prefix string, l *RunLog) {
			defer wg.Done()
			for i := range perHandle {
				if err := l.RecordNodeWaiting(fmt.Sprintf("%s_%d", prefix, i), "pause", "wait", "", ""); err != nil {
					errs <- err
				}
			}
		}(pair.prefix, pair.log)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent append failed: %v", err)
	}

	state, err := store.LoadState(log1.RunID())
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Waits) != 2*perHandle {
		t.Fatalf("got %d waiting nodes, want %d (concurrent handle lost/truncated events)", len(state.Waits), 2*perHandle)
	}
}
