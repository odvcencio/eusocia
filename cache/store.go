// Package cache implements Eusocia's local content-addressed step action
// cache and blob store.
package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	eusocia "github.com/odvcencio/eusocia"
)

// DefaultRootDir is the default step cache directory under a workspace.
const DefaultRootDir = ".eusocia/cache"

// OutputArtifact records one cached file output by workspace-relative path and blob digest.
type OutputArtifact struct {
	RelPath string `json:"rel_path"`
	Digest  string `json:"digest"`
	Mode    uint32 `json:"mode"`
}

// CachedResult stores the serialized outcome of one cacheable step execution.
type CachedResult struct {
	Key            string                   `json:"key"`
	ProducingRunID string                   `json:"producing_run_id,omitempty"`
	NodeID         string                   `json:"node_id,omitempty"`
	InputTree      string                   `json:"input_tree,omitempty"`
	Environment    string                   `json:"environment,omitempty"`
	Outputs        map[string]eusocia.Value `json:"outputs,omitempty"`
	Artifacts      []OutputArtifact         `json:"artifacts,omitempty"`
	CreatedAt      time.Time                `json:"created_at"`
}

// GCReport summarizes expired entries removed by ActionCache.GC.
type GCReport struct {
	ActionsRemoved int   `json:"actions_removed"`
	BlobsRemoved   int   `json:"blobs_removed"`
	BytesReclaimed int64 `json:"bytes_reclaimed"`
}

// ActionCache is a local content-addressed step action cache.
type ActionCache struct {
	rootDir string
}

// NewActionCache opens (creating if needed) a step cache rooted at rootDir.
func NewActionCache(rootDir string) (*ActionCache, error) {
	if strings.TrimSpace(rootDir) == "" {
		rootDir = DefaultRootDir
	}
	c := &ActionCache{rootDir: rootDir}
	for _, dir := range []string{c.rootDir, c.actionsDir(), c.blobsDir()} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("cache: create %s: %w", dir, err)
		}
	}
	return c, nil
}

func (c *ActionCache) actionsDir() string { return filepath.Join(c.rootDir, "actions") }
func (c *ActionCache) blobsDir() string   { return filepath.Join(c.rootDir, "blobs", "sha256") }

func (c *ActionCache) actionPath(key string) string {
	clean := strings.TrimPrefix(key, "sha256:")
	clean = strings.ReplaceAll(clean, "/", "_")
	clean = strings.ReplaceAll(clean, "..", "_")
	return filepath.Join(c.actionsDir(), clean+".json")
}

// isValidDigest reports whether digest matches ^sha256:[0-9a-f]{64}$.
func isValidDigest(digest string) bool {
	const prefix = "sha256:"
	if len(digest) != len(prefix)+64 || !strings.HasPrefix(digest, prefix) {
		return false
	}
	for _, r := range digest[len(prefix):] {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

// blobPathChecked validates digest before constructing any path from it,
// so a traversal digest such as "sha256:../../etc/passwd" can never escape
// the blob store. It returns an error for any malformed digest.
func (c *ActionCache) blobPathChecked(digest string) (string, error) {
	if !isValidDigest(digest) {
		return "", fmt.Errorf("cache: invalid digest %q", digest)
	}
	hexPart := strings.TrimPrefix(digest, "sha256:")
	prefix := hexPart[:2]
	return filepath.Join(c.blobsDir(), prefix, hexPart), nil
}

// blobPath returns the blob path for a valid digest, or "" for an invalid
// one (the invalid-path signal; callers that can fail should prefer
// blobPathChecked).
func (c *ActionCache) blobPath(digest string) string {
	p, err := c.blobPathChecked(digest)
	if err != nil {
		return ""
	}
	return p
}

// Get fetches a cached result and verifies any referenced artifact blobs exist cleanly.
func (c *ActionCache) Get(key string) (CachedResult, bool, error) {
	if c == nil || strings.TrimSpace(key) == "" {
		return CachedResult{}, false, nil
	}
	data, err := os.ReadFile(c.actionPath(key))
	if err != nil {
		if os.IsNotExist(err) {
			return CachedResult{}, false, nil
		}
		return CachedResult{}, false, fmt.Errorf("cache: read action %q: %w", key, err)
	}
	var res CachedResult
	if err := json.Unmarshal(data, &res); err != nil {
		return CachedResult{}, false, fmt.Errorf("cache: decode action %q: %w", key, err)
	}
	if res.Key != key {
		return CachedResult{}, false, nil
	}
	for _, art := range res.Artifacts {
		if !c.verifyBlob(art.Digest) {
			return CachedResult{}, false, nil
		}
	}
	return res, true, nil
}

func (c *ActionCache) verifyBlob(digest string) bool {
	p, err := c.blobPathChecked(digest)
	if err != nil {
		return false
	}
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false
	}
	return "sha256:"+hex.EncodeToString(h.Sum(nil)) == digest
}

// Put stores res atomically after ingesting declared outputPaths from workDir into CAS.
func pathWithinDir(base, target string) bool {
	if target == base {
		return true
	}
	return strings.HasPrefix(target, base+string(os.PathSeparator))
}

func (c *ActionCache) Put(key string, res CachedResult, workDir string, outputPaths []string) error {
	if c == nil || strings.TrimSpace(key) == "" {
		return fmt.Errorf("cache: key is required")
	}
	res.Key = key
	if res.CreatedAt.IsZero() {
		res.CreatedAt = time.Now().UTC()
	}

	var workAbs, resolvedWork string
	if workDir != "" {
		a, err := filepath.Abs(workDir)
		if err != nil {
			return fmt.Errorf("cache: abs workDir: %w", err)
		}
		workAbs = a
		resolvedWork = a
		if r, err := filepath.EvalSymlinks(workAbs); err == nil {
			resolvedWork = r
		}
	}

	res.Artifacts = nil
	for _, p := range outputPaths {
		if strings.TrimSpace(p) == "" {
			return fmt.Errorf("cache: declared output path is required")
		}
		clean := filepath.Clean(p)
		var abs, rel string
		if filepath.IsAbs(clean) {
			abs = clean
			if workAbs != "" {
				if !pathWithinDir(workAbs, abs) {
					return fmt.Errorf("cache: output path %q escapes workspace", p)
				}
				r, err := filepath.Rel(workAbs, abs)
				if err != nil {
					return fmt.Errorf("cache: output path %q escapes workspace: %w", p, err)
				}
				rel = r
			} else {
				rel = clean
			}
		} else {
			rel = clean
			if workAbs != "" {
				abs = filepath.Join(workAbs, clean)
				if !pathWithinDir(workAbs, abs) {
					return fmt.Errorf("cache: output path %q escapes workspace", p)
				}
			} else {
				abs = clean
			}
		}
		if rel == "." || rel == "" {
			return fmt.Errorf("cache: declared output %q is not a file", p)
		}
		fi, err := os.Stat(abs)
		if err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("cache: declared output %q is missing: %w", p, err)
			}
			return fmt.Errorf("cache: stat declared output %q: %w", p, err)
		}
		if fi.IsDir() {
			return fmt.Errorf("cache: declared output %q is a directory", p)
		}
		if workAbs != "" {
			resolved, err := filepath.EvalSymlinks(abs)
			if err != nil {
				return fmt.Errorf("cache: resolve declared output %q: %w", p, err)
			}
			if !pathWithinDir(resolvedWork, resolved) {
				return fmt.Errorf("cache: output path %q escapes workspace", p)
			}
		}
		digest, err := c.putBlobFile(abs)
		if err != nil {
			return err
		}
		res.Artifacts = append(res.Artifacts, OutputArtifact{
			RelPath: filepath.ToSlash(rel),
			Digest:  digest,
			Mode:    uint32(fi.Mode().Perm()),
		})
	}
	data, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return fmt.Errorf("cache: marshal action %q: %w", key, err)
	}
	return writeAtomic(c.actionPath(key), data, 0o644)
}

// Restore materializes any cached artifact files safely inside workDir.
func (c *ActionCache) Restore(res CachedResult, workDir string) error {
	if c == nil {
		return fmt.Errorf("cache: nil cache")
	}
	baseAbs, err := filepath.Abs(workDir)
	if err != nil {
		return fmt.Errorf("cache: abs workDir: %w", err)
	}
	if err := os.MkdirAll(baseAbs, 0o755); err != nil {
		return fmt.Errorf("cache: mkdir workDir: %w", err)
	}
	resolvedBase, err := filepath.EvalSymlinks(baseAbs)
	if err != nil {
		return fmt.Errorf("cache: resolve workDir: %w", err)
	}
	for _, art := range res.Artifacts {
		if strings.TrimSpace(art.RelPath) == "" {
			return fmt.Errorf("cache: output path is required")
		}
		blobPath, err := c.blobPathChecked(art.Digest)
		if err != nil {
			return err
		}
		relPath := filepath.FromSlash(art.RelPath)
		if filepath.IsAbs(relPath) {
			return fmt.Errorf("cache: output path %q escapes workspace", art.RelPath)
		}
		target := filepath.Join(baseAbs, relPath)
		if target == baseAbs || !pathWithinDir(baseAbs, target) {
			return fmt.Errorf("cache: output path %q escapes workspace", art.RelPath)
		}
		parent := filepath.Dir(target)
		// Refuse a symlinked ancestor that resolves outside workDir
		// before creating anything through it: find the deepest
		// existing ancestor of the parent directory and resolve it.
		ancestor := parent
		for {
			if _, err := os.Lstat(ancestor); err == nil {
				break
			}
			up := filepath.Dir(ancestor)
			if up == ancestor {
				break
			}
			ancestor = up
		}
		resolvedAncestor, err := filepath.EvalSymlinks(ancestor)
		if err != nil {
			return fmt.Errorf("cache: resolve output parent for %q: %w", art.RelPath, err)
		}
		if !pathWithinDir(resolvedBase, resolvedAncestor) {
			return fmt.Errorf("cache: output path %q escapes workspace", art.RelPath)
		}
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return fmt.Errorf("cache: mkdir output: %w", err)
		}
		resolvedParent, err := filepath.EvalSymlinks(parent)
		if err != nil {
			return fmt.Errorf("cache: resolve output parent for %q: %w", art.RelPath, err)
		}
		if !pathWithinDir(resolvedBase, resolvedParent) {
			return fmt.Errorf("cache: output path %q escapes workspace", art.RelPath)
		}
		if fi, err := os.Lstat(target); err == nil {
			if fi.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("cache: output path %q is a symlink", art.RelPath)
			}
			if fi.IsDir() {
				return fmt.Errorf("cache: output path %q is a directory", art.RelPath)
			}
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("cache: stat output %q: %w", art.RelPath, err)
		}
		raw, err := os.ReadFile(blobPath)
		if err != nil {
			return fmt.Errorf("cache: read blob %s: %w", art.Digest, err)
		}
		mode := os.FileMode(art.Mode)
		if mode == 0 {
			mode = 0o644
		}
		if err := writeAtomic(target, raw, mode); err != nil {
			return err
		}
	}
	return nil
}

// GC removes action cache entries older than maxAge (or all entries if maxAge <= 0)
// along with unreferenced blobs.
func (c *ActionCache) GC(maxAge time.Duration) (GCReport, error) {
	if c == nil {
		return GCReport{}, fmt.Errorf("cache: nil cache")
	}
	var rep GCReport
	cutoff := time.Now().UTC().Add(-maxAge)
	if maxAge <= 0 {
		cutoff = time.Now().UTC().Add(time.Hour)
	}
	liveBlobs := make(map[string]bool)

	entries, err := os.ReadDir(c.actionsDir())
	if err != nil && !os.IsNotExist(err) {
		return rep, fmt.Errorf("cache: list actions: %w", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		p := filepath.Join(c.actionsDir(), e.Name())
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			continue
		}
		var res CachedResult
		if err := json.Unmarshal(data, &res); err != nil || res.CreatedAt.Before(cutoff) {
			if info, serr := os.Stat(p); serr == nil {
				rep.BytesReclaimed += info.Size()
			}
			_ = os.Remove(p)
			rep.ActionsRemoved++
			continue
		}
		for _, a := range res.Artifacts {
			liveBlobs[strings.TrimPrefix(a.Digest, "sha256:")] = true
		}
	}

	_ = filepath.WalkDir(c.blobsDir(), func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		if !liveBlobs[d.Name()] {
			if info, serr := d.Info(); serr == nil {
				rep.BytesReclaimed += info.Size()
			}
			if os.Remove(p) == nil {
				rep.BlobsRemoved++
			}
		}
		return nil
	})
	return rep, nil
}

func (c *ActionCache) putBlobFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("cache: open output %q: %w", path, err)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return "", fmt.Errorf("cache: read output %q: %w", path, err)
	}
	sum := sha256.Sum256(data)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	dst, err := c.blobPathChecked(digest)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(dst); err == nil {
		return digest, nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", fmt.Errorf("cache: create blob dir: %w", err)
	}
	if err := writeAtomic(dst, data, 0o644); err != nil {
		return "", err
	}
	return digest, nil
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("cache: create temp: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("cache: write temp: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("cache: sync temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("cache: close temp: %w", err)
	}
	_ = os.Chmod(tmpName, mode)
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("cache: rename %s: %w", path, err)
	}
	return nil
}
