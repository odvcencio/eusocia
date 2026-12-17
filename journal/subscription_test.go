package journal

import (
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
