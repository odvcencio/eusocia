package journal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/odvcencio/eusocia"
)

func subscriptionTestStore(t *testing.T) (*Store, *RunLog) {
	t.Helper()

	store, err := NewStore(t.TempDir() + "/runs")
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	run, err := store.CreateRun(RunMeta{
		RunID: "source",
		Now:   time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	return store, run
}

func TestSubscriptionReadyRequiresExactNodeCompletion(t *testing.T) {
	store, run := subscriptionTestStore(t)

	ready, err := SubscriptionReady(store, run.RunID(), "root.build.prepare")
	if err != nil {
		t.Fatalf("SubscriptionReady before completion: %v", err)
	}
	if ready {
		t.Fatal("SubscriptionReady before completion = true, want false")
	}

	if err := run.RecordNodeCompleted("root.build.other", "ok", nil, eusocia.StepDiagnostic{}, 0); err != nil {
		t.Fatalf("RecordNodeCompleted for other node: %v", err)
	}
	ready, err = SubscriptionReady(store, run.RunID(), "root.build.prepare")
	if err != nil {
		t.Fatalf("SubscriptionReady after other node completion: %v", err)
	}
	if ready {
		t.Fatal("SubscriptionReady for a different node = true, want false")
	}

	if err := run.RecordNodeCompleted("root.build.prepare", "ok", nil, eusocia.StepDiagnostic{}, 0); err != nil {
		t.Fatalf("RecordNodeCompleted for subscribed node: %v", err)
	}
	ready, err = SubscriptionReady(store, run.RunID(), "root.build.prepare")
	if err != nil {
		t.Fatalf("SubscriptionReady after subscribed node completion: %v", err)
	}
	if !ready {
		t.Fatal("SubscriptionReady for completed node = false, want true while source run is active")
	}

	ready, err = SubscriptionReady(store, run.RunID(), "")
	if err != nil {
		t.Fatalf("SubscriptionReady for whole run before completion: %v", err)
	}
	if ready {
		t.Fatal("SubscriptionReady for active source run = true, want false")
	}

	restartedStore, err := NewStore(store.Root())
	if err != nil {
		t.Fatalf("NewStore after restart: %v", err)
	}
	ready, err = SubscriptionReady(restartedStore, run.RunID(), "root.build.prepare")
	if err != nil {
		t.Fatalf("SubscriptionReady after restart: %v", err)
	}
	if !ready {
		t.Fatal("SubscriptionReady after restart = false, want true")
	}

	if err := run.RecordRunCompleted("ok", 0); err != nil {
		t.Fatalf("RecordRunCompleted: %v", err)
	}
	ready, err = SubscriptionReady(store, run.RunID(), "")
	if err != nil {
		t.Fatalf("SubscriptionReady after whole-run completion: %v", err)
	}
	if !ready {
		t.Fatal("SubscriptionReady for completed source run = false, want true")
	}
}

func TestSubscriptionReadyRejectsFailedAndSkippedNodes(t *testing.T) {
	tests := []struct {
		name   string
		status string
	}{
		{name: "failed", status: "failed"},
		{name: "skipped", status: "skipped"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, run := subscriptionTestStore(t)
			if err := run.RecordNodeCompleted("root.build.prepare", tt.status, nil, eusocia.StepDiagnostic{}, 0); err != nil {
				t.Fatalf("RecordNodeCompleted: %v", err)
			}

			ready, err := SubscriptionReady(store, run.RunID(), "root.build.prepare")
			if err == nil {
				t.Fatalf("SubscriptionReady error = nil, want hard error (ready=%v)", ready)
			}
		})
	}
}

func TestSubscriptionReadyRejectsMissingAndInvalidSources(t *testing.T) {
	store, _ := subscriptionTestStore(t)

	tests := []struct {
		name   string
		runID  string
		nodeID string
	}{
		{name: "missing source", runID: "missing", nodeID: "root.build.prepare"},
		{name: "empty source ID", runID: "", nodeID: "root.build.prepare"},
		{name: "unsafe source ID", runID: "../source", nodeID: "root.build.prepare"},
		{name: "unsafe node ID", runID: "source", nodeID: "../prepare"},
		{name: "path separator in node ID", runID: "source", nodeID: "root/build/prepare"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ready, err := SubscriptionReady(store, tt.runID, tt.nodeID)
			if err == nil {
				t.Fatalf("SubscriptionReady error = nil, want hard error (ready=%v)", ready)
			}
		})
	}
}

// A step in a loop completes many times. Subscribers wait for all of them,
// which is only known once the run ends.
func TestSubscriptionToARepeatedStepWaitsForTheWholeRun(t *testing.T) {
	const node = "root.p.for_row.work"
	store, run := subscriptionTestStore(t)
	for _, item := range []string{"[0]", "[1]"} {
		ref := NodeRef{NodeID: node, InstanceID: "root.p.for_row" + item + ".work"}
		if err := run.RecordCompletion(ref, Completion{Status: StatusOK}); err != nil {
			t.Fatal(err)
		}
		if ready, err := SubscriptionReady(store, run.RunID(), node); ready || err != nil {
			t.Fatalf("after item %s: ready=%v err=%v, want to keep waiting", item, ready, err)
		}
	}
	if err := run.RecordRunCompleted(StatusOK, 0); err != nil {
		t.Fatal(err)
	}
	if ready, err := SubscriptionReady(store, run.RunID(), node); !ready || err != nil {
		t.Fatalf("after the run: ready=%v err=%v, want ready", ready, err)
	}
}

// The outcome of a step is the outcome of its latest try.
func TestSubscriptionFollowsStageRetries(t *testing.T) {
	const node = "root.p.s.build"
	store, run := subscriptionTestStore(t)
	check := func(when string, want bool) {
		t.Helper()
		if ready, err := SubscriptionReady(store, run.RunID(), node); ready != want || err != nil {
			t.Fatalf("%s: ready=%v err=%v, want ready=%v", when, ready, err, want)
		}
	}
	first := Completion{Status: StatusDomainFailed, Provisional: true}
	if err := run.RecordCompletion(NodeRef{NodeID: node}, first); err != nil {
		t.Fatal(err)
	}
	check("failed, but the stage can try again", false)
	if err := run.RecordRegionAttempt("root.p.s", 1, 0); err != nil {
		t.Fatal(err)
	}
	check("the stage is trying again", false)
	second := NodeRef{NodeID: node, InstanceID: "root.p.s~2.build"}
	if err := run.RecordCompletion(second, Completion{Status: StatusOK}); err != nil {
		t.Fatal(err)
	}
	check("the second try worked", true)
	if err := run.RecordRunCompleted(StatusOK, 0); err != nil {
		t.Fatal(err)
	}
	check("the run is over", true)
}

// The snapshot is written after the journal, so a crash can leave it behind.
func TestSubscriptionTrustsTheJournalOverTheSnapshot(t *testing.T) {
	store, run := subscriptionTestStore(t)
	snapshot := filepath.Join(store.Root(), run.RunID(), "state.json")
	stale, err := os.ReadFile(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := run.RecordRunCompleted(StatusOK, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(snapshot, stale, 0o644); err != nil {
		t.Fatal(err)
	}
	if ready, err := SubscriptionReady(store, run.RunID(), ""); !ready || err != nil {
		t.Fatalf("ready=%v err=%v, want ready", ready, err)
	}
	// Whoever claims the run next repairs the snapshot for its other readers.
	rl, _, err := store.ClaimRun(run.RunID())
	if err != nil {
		t.Fatal(err)
	}
	rl.Release()
	repaired, err := os.ReadFile(snapshot)
	if err != nil || !strings.Contains(string(repaired), `"status": "ok"`) {
		t.Fatalf("snapshot after a claim: %v\n%s", err, repaired)
	}
}
