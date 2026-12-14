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

func (c *ActionCache) blobPath(digest string) string {
	hexPart := strings.TrimPrefix(digest, "sha256:")
	prefix := "00"
	if len(hexPart) >= 2 {
		prefix = hexPart[:2]
	}
	return filepath.Join(c.blobsDir(), prefix, hexPart)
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
	for _, art := range res.Artifacts {
		if !c.verifyBlob(art.Digest) {
			return CachedResult{}, false, nil
		}
	}
	return res, true, nil
}

func (c *ActionCache) verifyBlob(digest string) bool {
	p := c.blobPath(digest)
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
func (c *ActionCache) Put(key string, res CachedResult, workDir string, outputPaths []string) error {
	if c == nil || strings.TrimSpace(key) == "" {
		return fmt.Errorf("cache: key is required")
	}
	res.Key = key
	if res.CreatedAt.IsZero() {
		res.CreatedAt = time.Now().UTC()
	}
	res.Artifacts = nil
	for _, p := range outputPaths {
		rel := filepath.Clean(p)
		abs := rel
		if !filepath.IsAbs(abs) && workDir != "" {
			abs = filepath.Join(workDir, rel)
		}
		fi, err := os.Stat(abs)
		if err != nil || fi.IsDir() {
			continue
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
	for _, art := range res.Artifacts {
		target := filepath.Join(baseAbs, filepath.FromSlash(art.RelPath))
		if target != baseAbs && !strings.HasPrefix(target, baseAbs+string(os.PathSeparator)) {
			return fmt.Errorf("cache: output path %q escapes workspace", art.RelPath)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return fmt.Errorf("cache: mkdir output: %w", err)
		}
		raw, err := os.ReadFile(c.blobPath(art.Digest))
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
	dst := c.blobPath(digest)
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
