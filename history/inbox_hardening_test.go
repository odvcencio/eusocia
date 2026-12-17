package history

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInboxEnqueueRejectsTraversalOpID(t *testing.T) {
	store, err := NewStoreWithBackend(t.TempDir(), BackendJSON)
	if err != nil {
		t.Fatalf("NewStoreWithBackend: %v", err)
	}
	for _, bad := range []string{
		"../escape",
		`..\escape`,
		"a/b",
		".hidden",
		"..",
		"bad\x00id",
		"bad id",
	} {
		if _, err := store.enqueueInboxOp(inboxOp{OpID: bad, Kind: opRecordRun}); err == nil {
			t.Errorf("enqueueInboxOp(%q) expected validation error", bad)
		}
	}

	path, err := store.enqueueInboxOp(inboxOp{OpID: "op_123-abc.json", Kind: opRecordRun})
	if err != nil {
		t.Fatalf("valid enqueueInboxOp failed: %v", err)
	}
	if filepath.Dir(path) != store.inboxDir() {
		t.Fatalf("unexpected inbox path %q", path)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected inbox file to exist: %v", err)
	}
}
