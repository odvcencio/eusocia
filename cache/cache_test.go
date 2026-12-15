package cache

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
)

func TestActionCachePutGetRestoreAndGC(t *testing.T) {
	workDir := t.TempDir()
	cacheDir := filepath.Join(workDir, ".eusocia", "cache")
	c, err := NewActionCache(cacheDir)
	if err != nil {
		t.Fatalf("NewActionCache: %v", err)
	}

	outFile := filepath.Join(workDir, "dist", "app.bin")
	if err := os.MkdirAll(filepath.Dir(outFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outFile, []byte("binary-payload"), 0o755); err != nil {
		t.Fatal(err)
	}

	res := CachedResult{
		NodeID:  "root.build",
		Outputs: map[string]eusocia.Value{"ok": {Kind: eusocia.ValueBool, Bool: true}},
	}
	if err := c.Put("sha256:abc123", res, workDir, []string{"dist/app.bin"}); err != nil {
		t.Fatalf("Put: %v", err)
	}

	got, ok, err := c.Get("sha256:abc123")
	if err != nil || !ok {
		t.Fatalf("Get = (%+v, %v, %v), want hit", got, ok, err)
	}

	// Remove artifact and restore into workspace.
	if err := os.Remove(outFile); err != nil {
		t.Fatal(err)
	}
	if err := c.Restore(got, workDir); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	restored, err := os.ReadFile(outFile)
	if err != nil || string(restored) != "binary-payload" {
		t.Fatalf("restored = %q, %v; want binary-payload", string(restored), err)
	}

	// Corrupt blob causes cache miss cleanly.
	if err := os.WriteFile(c.blobPath(got.Artifacts[0].Digest), []byte("corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := c.Get("sha256:abc123"); ok {
		t.Fatal("expected corrupted blob to miss cache")
	}

	// Put expired entry and run GC.
	old := CachedResult{NodeID: "root.old", CreatedAt: time.Now().UTC().Add(-48 * time.Hour)}
	if err := c.Put("sha256:oldkey", old, workDir, []string{"dist/app.bin"}); err != nil {
		t.Fatal(err)
	}
	rep, err := c.GC(24 * time.Hour)
	if err != nil {
		t.Fatalf("GC: %v", err)
	}
	if rep.ActionsRemoved < 1 {
		t.Errorf("GC ActionsRemoved = %d, want >= 1", rep.ActionsRemoved)
	}
}

func TestActionCache_SecurityAndValidation(t *testing.T) {
	workDir := t.TempDir()
	cacheDir := filepath.Join(workDir, ".eusocia", "cache")
	c, err := NewActionCache(cacheDir)
	if err != nil {
		t.Fatalf("NewActionCache: %v", err)
	}
	if p := c.blobPath("sha256:../../etc/passwd"); p != "" {
		t.Fatalf("blobPath(traversal) = %q, want empty", p)
	}
	if err := c.Put("sha256:missing", CachedResult{NodeID: "root.a"}, workDir, []string{"does-not-exist.txt"}); err == nil {
		t.Fatal("expected Put on missing declared output to error")
	}
	outside := t.TempDir()
	symParent := filepath.Join(workDir, "escape")
	if err := os.Symlink(outside, symParent); err != nil {
		t.Fatal(err)
	}
	outFile := filepath.Join(workDir, "ok.txt")
	if err := os.WriteFile(outFile, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := c.Put("sha256:good", CachedResult{NodeID: "root.a"}, workDir, []string{"ok.txt"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, ok, err := c.Get("sha256:good")
	if err != nil || !ok {
		t.Fatalf("Get: (%v, %v)", ok, err)
	}
	got.Artifacts[0].RelPath = "escape/pwn.txt"
	if err := c.Restore(got, workDir); err == nil {
		t.Fatal("expected Restore through symlink parent to fail")
	}
}

func TestActionCache_FastStatMerkleAndZeroCopy(t *testing.T) {
	for _, mode := range []DigestMode{DigestFastStat, DigestMerkle} {
		t.Run(string(mode), func(t *testing.T) {
			workDir := t.TempDir()
			cacheDir := filepath.Join(workDir, ".eusocia", "cache")
			c, err := NewActionCacheWithOptions(cacheDir, Options{DigestMode: mode, ZeroCopy: true})
			if err != nil {
				t.Fatalf("NewActionCacheWithOptions: %v", err)
			}
			payload := make([]byte, 128<<10)
			for i := range payload {
				payload[i] = byte(i % 251)
			}
			outPath := filepath.Join(workDir, "shard.parquet")
			if err := os.WriteFile(outPath, payload, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := c.Put("sha256:k_"+string(mode), CachedResult{NodeID: "root.train"}, workDir, []string{"shard.parquet"}); err != nil {
				t.Fatalf("Put: %v", err)
			}
			got, ok, err := c.Get("sha256:k_" + string(mode))
			if err != nil || !ok || len(got.Artifacts) != 1 {
				t.Fatalf("Get: ok=%v err=%v artifacts=%+v", ok, err, got.Artifacts)
			}
			if !strings.HasPrefix(got.Artifacts[0].Digest, string(mode)+":") {
				t.Fatalf("expected %s: digest, got %q", mode, got.Artifacts[0].Digest)
			}

			restoreDir := t.TempDir()
			if err := c.Restore(got, restoreDir); err != nil {
				t.Fatalf("Restore: %v", err)
			}
			restored, err := os.ReadFile(filepath.Join(restoreDir, "shard.parquet"))
			if err != nil || len(restored) != len(payload) || restored[0] != payload[0] {
				t.Fatalf("restored mismatch: len=%d err=%v", len(restored), err)
			}
		})
	}
}
