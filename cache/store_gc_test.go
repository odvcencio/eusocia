package cache

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestActionCache_GCPropagatesWalkError(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod 0000 permission test requires non-root POSIX")
	}
	dir := t.TempDir()
	ac, err := NewActionCache(dir)
	if err != nil {
		t.Fatalf("NewActionCache: %v", err)
	}

	unreadable := filepath.Join(ac.blobsRoot(), "locked")
	if err := os.MkdirAll(unreadable, 0o755); err != nil {
		t.Fatalf("mkdir locked: %v", err)
	}
	if err := os.Chmod(unreadable, 0o000); err != nil {
		t.Fatalf("chmod 0000: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o755) })

	if _, err := ac.GC(time.Hour); err == nil {
		t.Fatalf("expected GC to fail when blob walk hits unreadable directory")
	}
}
