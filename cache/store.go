// Package cache implements Eusocia's local content-addressed step action
// cache and blob store.
package cache

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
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

// DigestMode selects how artifacts are fingerprinted into the CAS.
type DigestMode string

const (
	// DigestSHA256 streams full file content through SHA-256 (default).
	DigestSHA256 DigestMode = "sha256"
	// DigestFastStat computes an O(1) fingerprint from file size, mtime_ns, and
	// 64 KiB head+tail samples for multi-hundred-GB artifacts.
	DigestFastStat DigestMode = "stat"
	// DigestMerkle hashes 4 MiB chunks into a Merkle tree root digest.
	DigestMerkle DigestMode = "merkle"
)

const (
	merkleChunkBytes       = 4 << 20
	fastStatSampleBytes    = 64 << 10
	autoZeroCopySizeThresh = 16 << 20
)

// Options configures ActionCache behavior.
type Options struct {
	DigestMode  DigestMode
	ZeroCopy    bool
	Remote      RemoteStore
	RemoteWrite bool
}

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
	rootDir     string
	digestMode  DigestMode
	zeroCopy    bool
	remote      RemoteStore
	remoteWrite bool
}

// NewActionCache opens (creating if needed) a step cache rooted at rootDir.
func NewActionCache(rootDir string) (*ActionCache, error) {
	return NewActionCacheWithOptions(rootDir, Options{})
}

// NewActionCacheWithOptions opens a step cache rooted at rootDir using opts.
func NewActionCacheWithOptions(rootDir string, opts Options) (*ActionCache, error) {
	if strings.TrimSpace(rootDir) == "" {
		rootDir = DefaultRootDir
	}
	mode := normalizeDigestMode(opts.DigestMode)
	c := &ActionCache{
		rootDir:     rootDir,
		digestMode:  mode,
		zeroCopy:    opts.ZeroCopy,
		remote:      opts.Remote,
		remoteWrite: opts.RemoteWrite,
	}
	for _, dir := range []string{c.rootDir, c.actionsDir(), c.blobsRoot()} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("cache: create %s: %w", dir, err)
		}
	}
	return c, nil
}

func normalizeDigestMode(mode DigestMode) DigestMode {
	switch DigestMode(strings.ToLower(strings.TrimSpace(string(mode)))) {
	case DigestFastStat:
		return DigestFastStat
	case DigestMerkle:
		return DigestMerkle
	default:
		return DigestSHA256
	}
}

func (c *ActionCache) actionsDir() string { return filepath.Join(c.rootDir, "actions") }
func (c *ActionCache) blobsRoot() string  { return filepath.Join(c.rootDir, "blobs") }
func (c *ActionCache) blobsDir() string {
	return filepath.Join(c.blobsRoot(), string(c.effectiveMode()))
}

func (c *ActionCache) effectiveMode() DigestMode {
	if c == nil || c.digestMode == "" {
		return DigestSHA256
	}
	return c.digestMode
}

func (c *ActionCache) actionPath(key string) string {
	clean := strings.TrimPrefix(key, "sha256:")
	clean = strings.ReplaceAll(clean, "/", "_")
	clean = strings.ReplaceAll(clean, "..", "_")
	return filepath.Join(c.actionsDir(), clean+".json")
}

func splitDigest(digest string) (scheme, hexPart string, ok bool) {
	s, h, found := strings.Cut(digest, ":")
	if !found || len(h) != 64 {
		return "", "", false
	}
	switch DigestMode(s) {
	case DigestSHA256, DigestFastStat, DigestMerkle:
	default:
		return "", "", false
	}
	for _, r := range h {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return "", "", false
		}
	}
	return s, h, true
}

// isValidDigest reports whether digest matches ^(sha256|stat|merkle):[0-9a-f]{64}$.
func isValidDigest(digest string) bool {
	_, _, ok := splitDigest(digest)
	return ok
}

// blobPathChecked validates digest before constructing any path from it,
// so a traversal digest such as "sha256:../../etc/passwd" can never escape
// the blob store. It returns an error for any malformed digest.
func (c *ActionCache) blobPathChecked(digest string) (string, error) {
	scheme, hexPart, ok := splitDigest(digest)
	if !ok {
		return "", fmt.Errorf("cache: invalid digest %q", digest)
	}
	prefix := hexPart[:2]
	return filepath.Join(c.blobsRoot(), scheme, prefix, hexPart), nil
}

// blobPath returns the blob path for a valid digest, or "" for an invalid
// one.
func (c *ActionCache) blobPath(digest string) string {
	p, err := c.blobPathChecked(digest)
	if err != nil {
		return ""
	}
	return p
}

// Get fetches a cached result and verifies any referenced artifact blobs exist cleanly.
// When a RemoteStore is configured, local misses hydrate verified artifacts from remote.
func (c *ActionCache) Get(key string) (CachedResult, bool, error) {
	if res, ok, err := c.getLocalOnly(key); ok || err != nil {
		return res, ok, err
	}
	if c == nil || c.remote == nil || strings.TrimSpace(key) == "" {
		return CachedResult{}, false, nil
	}
	return c.fetchFromRemote(key)
}

func (c *ActionCache) getLocalOnly(key string) (CachedResult, bool, error) {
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

func (c *ActionCache) fetchFromRemote(key string) (CachedResult, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultRemoteTimeout)
	defer cancel()
	res, ok, err := c.remote.GetAction(ctx, key)
	if err != nil || !ok || res.Key != key {
		return CachedResult{}, false, nil
	}
	for _, art := range res.Artifacts {
		if c.verifyBlob(art.Digest) {
			continue
		}
		blobPath, perr := c.blobPathChecked(art.Digest)
		if perr != nil {
			return CachedResult{}, false, nil
		}
		rc, gerr := c.remote.GetBlob(ctx, art.Digest)
		if gerr != nil {
			return CachedResult{}, false, nil
		}
		serr := storeVerifiedBlobReader(blobPath, art.Digest, rc, defaultMaxRemoteBlobBytes)
		_ = rc.Close()
		if serr != nil {
			return CachedResult{}, false, nil
		}
	}
	data, err := json.MarshalIndent(res, "", "  ")
	if err == nil {
		_ = writeAtomic(c.actionPath(key), data, 0o644)
	}
	return res, true, nil
}

func (c *ActionCache) verifyBlob(digest string) bool {
	scheme, _, ok := splitDigest(digest)
	if !ok {
		return false
	}
	p, err := c.blobPathChecked(digest)
	if err != nil {
		return false
	}
	computed, _, err := digestFileWithMode(p, DigestMode(scheme))
	if err != nil {
		return false
	}
	return computed == digest
}

func digestFileWithMode(path string, mode DigestMode) (string, os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", nil, err
	}
	switch normalizeDigestMode(mode) {
	case DigestFastStat:
		d, err := fastStatDigest(f, fi)
		return d, fi, err
	case DigestMerkle:
		d, err := merkleDigest(f)
		return d, fi, err
	default:
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return "", nil, err
		}
		return "sha256:" + hex.EncodeToString(h.Sum(nil)), fi, nil
	}
}

func fastStatDigest(f *os.File, fi os.FileInfo) (string, error) {
	h := sha256.New()
	var hdr [16]byte
	binary.LittleEndian.PutUint64(hdr[0:8], uint64(fi.Size()))
	binary.LittleEndian.PutUint64(hdr[8:16], uint64(fi.ModTime().UnixNano()))
	_, _ = h.Write(hdr[:])

	buf := make([]byte, fastStatSampleBytes)
	headN, err := io.ReadFull(f, buf)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return "", err
	}
	if headN > 0 {
		_, _ = h.Write(buf[:headN])
	}
	if fi.Size() > int64(fastStatSampleBytes) {
		if _, err := f.Seek(-int64(fastStatSampleBytes), io.SeekEnd); err == nil {
			tailN, rerr := io.ReadFull(f, buf)
			if rerr != nil && rerr != io.EOF && rerr != io.ErrUnexpectedEOF {
				return "", rerr
			}
			if tailN > 0 {
				_, _ = h.Write(buf[:tailN])
			}
		}
	}
	return "stat:" + hex.EncodeToString(h.Sum(nil)), nil
}

func merkleDigest(f *os.File) (string, error) {
	buf := make([]byte, merkleChunkBytes)
	var leaves [][32]byte
	for {
		n, err := io.ReadFull(f, buf)
		if n > 0 {
			leaves = append(leaves, sha256.Sum256(buf[:n]))
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	if len(leaves) == 0 {
		empty := sha256.Sum256(nil)
		return "merkle:" + hex.EncodeToString(empty[:]), nil
	}
	for len(leaves) > 1 {
		next := make([][32]byte, 0, (len(leaves)+1)/2)
		for i := 0; i < len(leaves); i += 2 {
			if i+1 < len(leaves) {
				pair := sha256.New()
				_, _ = pair.Write(leaves[i][:])
				_, _ = pair.Write(leaves[i+1][:])
				var node [32]byte
				copy(node[:], pair.Sum(nil))
				next = append(next, node)
			} else {
				next = append(next, leaves[i])
			}
		}
		leaves = next
	}
	return "merkle:" + hex.EncodeToString(leaves[0][:]), nil
}

func pathWithinDir(base, target string) bool {
	if target == base {
		return true
	}
	return strings.HasPrefix(target, base+string(os.PathSeparator))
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
	if err := writeAtomic(c.actionPath(key), data, 0o644); err != nil {
		return err
	}
	c.pushToRemoteBestEffort(res)
	return nil
}

func (c *ActionCache) pushToRemoteBestEffort(res CachedResult) {
	if c == nil || c.remote == nil || !c.remoteWrite {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), defaultRemoteTimeout)
	defer cancel()
	for _, art := range res.Artifacts {
		has, err := c.remote.HasBlob(ctx, art.Digest)
		if err == nil && has {
			continue
		}
		blobPath, perr := c.blobPathChecked(art.Digest)
		if perr != nil {
			return
		}
		fi, serr := os.Stat(blobPath)
		if serr != nil {
			return
		}
		f, oerr := os.Open(blobPath)
		if oerr != nil {
			return
		}
		perr = c.remote.PutBlob(ctx, art.Digest, f, fi.Size())
		_ = f.Close()
		if perr != nil {
			return
		}
	}
	_ = c.remote.PutAction(ctx, res)
}

// Restore materializes any cached artifact files safely inside workDir, using
// zero-copy hardlinks when enabled (or >= 16 MiB) and streaming copies otherwise.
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
		mode := os.FileMode(art.Mode)
		if mode == 0 {
			mode = 0o644
		}
		if err := materializeFile(blobPath, target, mode, c.zeroCopy); err != nil {
			return fmt.Errorf("cache: restore %s: %w", art.RelPath, err)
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
			if _, hexPart, ok := splitDigest(a.Digest); ok {
				liveBlobs[hexPart] = true
			}
		}
	}

	walkErr := filepath.WalkDir(c.blobsRoot(), func(p string, d os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) && p == c.blobsRoot() {
				return nil
			}
			return err
		}
		if d.IsDir() {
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
	if walkErr != nil {
		return rep, fmt.Errorf("cache: gc walk blobs: %w", walkErr)
	}
	return rep, nil
}

func (c *ActionCache) putBlobFile(path string) (string, error) {
	digest, fi, err := digestFileWithMode(path, c.effectiveMode())
	if err != nil {
		return "", fmt.Errorf("cache: digest output %q: %w", path, err)
	}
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
	if err := materializeFile(path, dst, 0o644, c.zeroCopy || fi.Size() >= autoZeroCopySizeThresh); err != nil {
		return "", err
	}
	return digest, nil
}

func materializeFile(srcPath, dstPath string, mode os.FileMode, preferZeroCopy bool) error {
	srcInfo, err := os.Stat(srcPath)
	if err != nil {
		return fmt.Errorf("cache: stat %q: %w", srcPath, err)
	}
	dir := filepath.Dir(dstPath)
	if preferZeroCopy || srcInfo.Size() >= autoZeroCopySizeThresh {
		tmpProbe, cerr := os.CreateTemp(dir, ".tmp-link-*")
		if cerr == nil {
			tmpPath := tmpProbe.Name()
			_ = tmpProbe.Close()
			_ = os.Remove(tmpPath)
			if lerr := os.Link(srcPath, tmpPath); lerr == nil {
				if rerr := os.Rename(tmpPath, dstPath); rerr == nil {
					return nil
				}
				_ = os.Remove(tmpPath)
			}
		}
	}

	in, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("cache: open %q: %w", srcPath, err)
	}
	defer in.Close()

	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("cache: create temp: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("cache: copy temp: %w", err)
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
	_ = os.Chtimes(tmpName, srcInfo.ModTime(), srcInfo.ModTime())
	if err := os.Rename(tmpName, dstPath); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("cache: rename %s: %w", dstPath, err)
	}
	return nil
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
