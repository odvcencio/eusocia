package journal

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestRegisterSubscriptionIsIdempotentAndPrivate(t *testing.T) {
	repo, store, target, source, sourceNode := setupSubscriptionTest(t)

	if err := RegisterSubscription(store, target, source, sourceNode, ""); err != nil {
		t.Fatalf("first registration: %v", err)
	}
	if err := RegisterSubscription(store, target, source, sourceNode, ""); err != nil {
		t.Fatalf("second registration: %v", err)
	}

	nameHash := sha256.Sum256([]byte(target.RunID + "\x00" + target.WaitingNodeID))
	linkDir := filepath.Join(repo, ".eusocia", "maintenance", "watch", "links")
	linkPath := filepath.Join(linkDir, hex.EncodeToString(nameHash[:])+".json")

	entries, err := os.ReadDir(linkDir)
	if err != nil {
		t.Fatalf("read subscription links: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(linkPath) {
		t.Fatalf("expected one deterministic link %q, got %v", filepath.Base(linkPath), entries)
	}
	info, err := os.Stat(linkPath)
	if err != nil {
		t.Fatalf("stat subscription link: %v", err)
	}
	if got := info.Mode().Perm(); got != 0600 {
		t.Fatalf("subscription link permissions = %#o, want 0600", got)
	}
}

func TestRegisterSubscriptionMismatchedDigestBlocksPublication(t *testing.T) {
	repo, store, target, source, sourceNode := setupSubscriptionTest(t)
	if err := RegisterSubscription(store, target, source, sourceNode, "mismatched-digest"); err == nil {
		t.Fatal("expected mismatched digest to fail registration")
	}

	linkDir := filepath.Join(repo, ".eusocia", "maintenance", "watch", "links")
	if _, err := os.Stat(linkDir); !os.IsNotExist(err) {
		t.Fatalf("subscription links directory exists after rejected registration, stat error = %v", err)
	}
}

func TestRegisterSubscriptionCustomRepositoryHasNoSideEffects(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)

	customRoot := filepath.Join(root, "custom-runs")
	if err := os.MkdirAll(customRoot, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(customRoot)
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	before, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}

	target := RunState{
		RunID:         "target-run",
		SourcePath:    "custom://workflow",
		Status:        StatusWaiting,
		WaitKind:      "subscribe",
		WaitSignal:    SubscriptionKey("source-run", "build"),
		WaitingNodeID: "wait-node",
	}
	if err := RegisterSubscription(store, target, "source-run", "build", ""); err != nil {
		t.Fatalf("register custom repository subscription: %v", err)
	}

	after, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("custom repository registration changed directory entries: before %v, after %v", before, after)
	}
	for i := range before {
		if before[i].Name() != after[i].Name() {
			t.Fatalf("custom repository registration changed directory entries: before %v, after %v", before, after)
		}
	}
}

func setupSubscriptionTest(t *testing.T) (string, *Store, RunState, string, string) {
	t.Helper()

	repo := t.TempDir()
	t.Chdir(repo)

	runsDir := filepath.Join(repo, ".eusocia", "runs")
	if err := os.MkdirAll(runsDir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(runsDir)
	if err != nil {
		t.Fatalf("create store: %v", err)
	}

	source := "source-run"
	sourceNode := "build"
	targetID := "target-run"
	for _, runID := range []string{source, targetID} {
		if err := os.MkdirAll(filepath.Join(runsDir, runID), 0700); err != nil {
			t.Fatal(err)
		}
	}

	recipePath := filepath.Join(repo, "workflow.eus")
	if err := os.WriteFile(recipePath, []byte("pipeline: test\n"), 0600); err != nil {
		t.Fatal(err)
	}

	target := RunState{
		RunID:         targetID,
		SourcePath:    recipePath,
		Status:        StatusWaiting,
		WaitKind:      "subscribe",
		WaitSignal:    SubscriptionKey(source, sourceNode),
		WaitingNodeID: "wait-node",
	}
	return repo, store, target, source, sourceNode
}
