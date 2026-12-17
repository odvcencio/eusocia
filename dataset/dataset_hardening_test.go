package dataset

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSymlinkEscapesAreExcluded(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "x_R1.fq"), []byte("x"), 0600); err != nil { t.Fatal(err) }
	if err := os.WriteFile(filepath.Join(outside, "x_R2.fq"), []byte("x"), 0600); err != nil { t.Fatal(err) }
	if err := os.Mkdir(filepath.Join(root, "reads"), 0700); err != nil { t.Fatal(err) }
	if err := os.Symlink(outside, filepath.Join(root, "reads", "link")); err != nil { t.Skipf("symlinks unavailable: %v", err) }
	got, err := LoadGlob(root, "reads/*")
	if err != nil || len(got) != 0 { t.Fatalf("LoadGlob = %v, %v", got, err) }
	got, err = LoadFilePairs(root, "reads/link/*_R{1,2}.fq")
	if err != nil || len(got) != 0 { t.Fatalf("LoadFilePairs = %v, %v", got, err) }
}

func TestResolveSafePathRejectsDanglingSymlink(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink(filepath.Join(root, "missing"), filepath.Join(root, "dangling")); err != nil { t.Skipf("symlinks unavailable: %v", err) }
	if _, _, err := resolveSafePath(root, "dangling"); err == nil { t.Fatal("expected dangling symlink rejection") }
}

func TestManifestByteAndRowLimits(t *testing.T) {
	oldBytes, oldRows := maxManifestBytes, maxManifestRows
	maxManifestBytes, maxManifestRows = 8, 1
	defer func() { maxManifestBytes, maxManifestRows = oldBytes, oldRows }()
	root := t.TempDir()
	path := filepath.Join(root, "m.tsv")
	if err := os.WriteFile(path, []byte("id\na\nb\n"), 0600); err != nil { t.Fatal(err) }
	if _, err := LoadManifest(root, "m.tsv", 0, nil); err == nil || !strings.Contains(err.Error(), "rows") { t.Fatalf("row limit error = %v", err) }
	if err := os.WriteFile(path, []byte("id\n123456789\n"), 0600); err != nil { t.Fatal(err) }
	if _, err := LoadManifest(root, "m.tsv", 0, nil); err == nil { t.Fatal("expected byte limit error") }
}
