// Package execution defines immutable, domain-separated identities and
// receipts connecting Eusocia plans, environments, workspaces, caches, and
// history records.
package execution

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	eusocia "github.com/odvcencio/eusocia"
)

const (
	// WorkspaceDigestAuto uses fast git HEAD+dirty tracking when inside a git
	// worktree and avoids scanning non-git directories at run-end.
	WorkspaceDigestAuto = "auto"
	// WorkspaceDigestNone skips workspace fingerprinting completely.
	WorkspaceDigestNone = "none"
	// WorkspaceDigestGit hashes git HEAD plus dirty/untracked metadata only.
	WorkspaceDigestGit = "git"
	// WorkspaceDigestStat walks non-excluded paths hashing stat metadata only.
	WorkspaceDigestStat = "stat"
	// WorkspaceDigestFull performs a full content hash over all non-excluded files.
	WorkspaceDigestFull = "full"

	maxDirtyContentHashBytes = 64 * 1024
)

// BindingHash returns a deterministic SHA-256 digest of typed parameter bindings.
func BindingHash(params map[string]eusocia.Value) string {
	type pair struct {
		K string        `json:"k"`
		V eusocia.Value `json:"v"`
	}
	pairs := make([]pair, 0, len(params))
	for k, v := range params {
		pairs = append(pairs, pair{K: k, V: v})
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i].K < pairs[j].K })
	return canonicalSHA256("eusocia.binding/v1", pairs)
}

var defaultWorkspaceExcludes = map[string]bool{
	".git":         true,
	".eusocia":     true,
	".tiller":      true,
	".buckley":     true,
	"node_modules": true,
	".cache":       true,
	"target":       true,
	"dist":         true,
	"build":        true,
	"vendor":       true,
	".venv":        true,
	"venv":         true,
	"__pycache__":  true,
	".next":        true,
	".turbo":       true,
}

func resolveWorkspaceDir(workDir string) (string, error) {
	clean := filepath.Clean(strings.TrimSpace(workDir))
	if clean == "" || clean == "." {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("execution: workspace digest: getwd: %w", err)
		}
		clean = wd
	}
	info, err := os.Stat(clean)
	if err != nil {
		return "", fmt.Errorf("execution: workspace digest: stat %q: %w", clean, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("execution: workspace digest: %q is not a directory", clean)
	}
	return clean, nil
}

// WorkspaceDigest hashes the regular files and symlinks inside workDir cleanly
// in sorted path order, excluding transient control/cache directories.
func WorkspaceDigest(workDir string) (string, error) {
	return WorkspaceDigestBounded(workDir, -1)
}

// WorkspaceDigestBounded hashes workDir while excluding transient directories,
// hashing file contents up to maxContentBytes (< 0 means unlimited, 0 means
// stat-only metadata without opening regular files).
func WorkspaceDigestBounded(workDir string, maxContentBytes int64) (string, error) {
	clean, err := resolveWorkspaceDir(workDir)
	if err != nil {
		return "", err
	}

	h := sha256.New()
	if maxContentBytes == 0 {
		_, _ = io.WriteString(h, "eusocia.workspace.stat/v1\n")
	} else {
		_, _ = io.WriteString(h, "eusocia.workspace/v1\n")
	}

	type entry struct {
		rel  string
		path string
		info fs.FileInfo
	}
	var entries []entry
	err = filepath.WalkDir(clean, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == clean {
			return nil
		}
		rel, rerr := filepath.Rel(clean, p)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		name := d.Name()
		if d.IsDir() {
			if defaultWorkspaceExcludes[name] {
				return filepath.SkipDir
			}
			return nil
		}
		fi, serr := os.Lstat(p)
		if serr != nil {
			return serr
		}
		entries = append(entries, entry{rel: rel, path: p, info: fi})
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("execution: workspace digest %q: %w", clean, err)
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })
	for _, e := range entries {
		if err := hashEntry(h, e.rel, e.path, e.info, maxContentBytes); err != nil {
			return "", err
		}
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

func hashEntry(h io.Writer, rel, path string, info fs.FileInfo, maxContentBytes int64) error {
	mode := info.Mode()
	fmt.Fprintf(h, "%s\x00%o\x00", rel, mode&fs.ModePerm)
	switch {
	case mode&os.ModeSymlink != 0:
		target, lerr := os.Readlink(path)
		if lerr != nil {
			return fmt.Errorf("execution: readlink %q: %w", path, lerr)
		}
		_, _ = io.WriteString(h, "L:"+target+"\n")
	case mode.IsRegular():
		if maxContentBytes == 0 || (maxContentBytes > 0 && info.Size() > maxContentBytes) {
			fmt.Fprintf(h, "S:%d:%d\n", info.Size(), info.ModTime().UnixNano())
			return nil
		}
		f, oerr := os.Open(path)
		if oerr != nil {
			return fmt.Errorf("execution: open %q: %w", path, oerr)
		}
		fh := sha256.New()
		if _, cerr := io.Copy(fh, f); cerr != nil {
			_ = f.Close()
			return fmt.Errorf("execution: read %q: %w", path, cerr)
		}
		_ = f.Close()
		_, _ = io.WriteString(h, "F:"+hex.EncodeToString(fh.Sum(nil))+"\n")
	}
	return nil
}

// WorkspaceDigestWithMode fingerprints workDir according to mode:
//   - "none"/"off": returns "", nil with zero I/O
//   - "git"/"auto": uses git HEAD + dirty/untracked status without opening clean files ("" on non-git dirs)
//   - "stat": walks non-excluded paths hashing stat metadata only (zero file reads)
//   - "full": hashes all non-excluded file contents
func WorkspaceDigestWithMode(workDir, mode string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case WorkspaceDigestNone, "off":
		return "", nil
	case WorkspaceDigestFull:
		return WorkspaceDigest(workDir)
	case WorkspaceDigestStat:
		return WorkspaceDigestBounded(workDir, 0)
	case "", WorkspaceDigestAuto, WorkspaceDigestGit:
		clean, err := resolveWorkspaceDir(workDir)
		if err != nil {
			return "", err
		}
		return gitWorkspaceDigest(clean)
	default:
		return "", fmt.Errorf("execution: unsupported workspace digest mode %q", mode)
	}
}

func gitWorkspaceDigest(clean string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	checkCmd := exec.CommandContext(ctx, "git", "-C", clean, "rev-parse", "--is-inside-work-tree")
	out, err := checkCmd.Output()
	if err != nil || strings.TrimSpace(string(out)) != "true" {
		return "", nil
	}
	// Resolve the worktree prefix so status -z paths map cleanly relative to toplevel.
	topCmd := exec.CommandContext(ctx, "git", "-C", clean, "rev-parse", "--show-toplevel")
	topOut, err := topCmd.Output()
	if err != nil {
		return "", nil
	}
	topDir := filepath.Clean(strings.TrimSpace(string(topOut)))

	head := "UNBORN"
	if headOut, herr := exec.CommandContext(ctx, "git", "-C", clean, "rev-parse", "HEAD").Output(); herr == nil {
		if trimmed := strings.TrimSpace(string(headOut)); trimmed != "" {
			head = trimmed
		}
	}

	statusOut, err := exec.CommandContext(ctx, "git", "-C", clean, "status", "--porcelain=v1", "-z", "--untracked-files=normal").Output()
	if err != nil {
		return "", fmt.Errorf("execution: git status %q: %w", clean, err)
	}

	type dirtyEntry struct {
		status string
		rel    string
	}
	var dirty []dirtyEntry
	tokens := bytes.Split(statusOut, []byte{0})
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if len(tok) < 4 {
			continue
		}
		xy := string(tok[:2])
		rel := filepath.ToSlash(string(tok[3:]))
		dirty = append(dirty, dirtyEntry{status: xy, rel: rel})
		if xy[0] == 'R' || xy[0] == 'C' {
			i++ // skip rename/copy source path
		}
	}
	sort.Slice(dirty, func(i, j int) bool {
		if dirty[i].rel != dirty[j].rel {
			return dirty[i].rel < dirty[j].rel
		}
		return dirty[i].status < dirty[j].status
	})

	h := sha256.New()
	_, _ = io.WriteString(h, "eusocia.workspace.git/v1\n")
	_, _ = io.WriteString(h, "HEAD:"+head+"\n")
	for _, item := range dirty {
		_, _ = fmt.Fprintf(h, "%s\x00%s\x00", item.status, item.rel)
		full := filepath.Join(topDir, filepath.FromSlash(item.rel))
		info, lerr := os.Lstat(full)
		if lerr != nil {
			_, _ = io.WriteString(h, "GONE\n")
			continue
		}
		if info.IsDir() {
			_, _ = fmt.Fprintf(h, "DIR:%o\n", info.Mode()&fs.ModePerm)
			continue
		}
		if err := hashEntry(h, item.rel, full, info, maxDirtyContentHashBytes); err != nil {
			return "", err
		}
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// ScopedPathsDigest hashes only the caller-declared input paths relative to
// workDir without walking unrelated repository files.
func ScopedPathsDigest(workDir string, relPaths []string, digestMode string) (string, error) {
	if len(relPaths) == 0 {
		return "", nil
	}
	clean, err := resolveWorkspaceDir(workDir)
	if err != nil {
		return "", err
	}
	mode := strings.ToLower(strings.TrimSpace(digestMode))
	var maxBytes int64 = 1 << 20
	switch mode {
	case WorkspaceDigestStat:
		maxBytes = 0
	case "sha256", "full":
		maxBytes = -1
	}

	seen := make(map[string]bool, len(relPaths))
	var ordered []string
	for _, raw := range relPaths {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		norm := filepath.ToSlash(filepath.Clean(trimmed))
		if seen[norm] {
			continue
		}
		seen[norm] = true
		ordered = append(ordered, norm)
	}
	sort.Strings(ordered)

	resolvedRoot := clean
	if evalRoot, rerr := filepath.EvalSymlinks(clean); rerr == nil {
		resolvedRoot = filepath.Clean(evalRoot)
	}
	h := sha256.New()
	_, _ = io.WriteString(h, "eusocia.scoped/v1\n")
	for _, rel := range ordered {
		if filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, "../") {
			return "", fmt.Errorf("execution: scoped path %q escapes workspace root", rel)
		}
		full := filepath.Join(clean, filepath.FromSlash(rel))
		info, lerr := os.Lstat(full)
		if lerr != nil {
			_, _ = fmt.Fprintf(h, "%s\x00MISSING\n", rel)
			continue
		}
		if evalPath, perr := filepath.EvalSymlinks(full); perr == nil {
			relToRoot, rrerr := filepath.Rel(resolvedRoot, evalPath)
			if rrerr != nil || relToRoot == ".." || strings.HasPrefix(relToRoot, ".."+string(filepath.Separator)) {
				return "", fmt.Errorf("execution: scoped path %q resolves outside workspace root", rel)
			}
		}
		if !info.IsDir() {
			if err := hashEntry(h, rel, full, info, maxBytes); err != nil {
				return "", err
			}
			continue
		}
		err := filepath.WalkDir(full, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() && defaultWorkspaceExcludes[d.Name()] {
				return filepath.SkipDir
			}
			if d.IsDir() {
				return nil
			}
			subRel, rerr := filepath.Rel(clean, p)
			if rerr != nil {
				subRel = p
			}
			fi, serr := os.Lstat(p)
			if serr != nil {
				return serr
			}
			return hashEntry(h, filepath.ToSlash(subRel), p, fi, maxBytes)
		})
		if err != nil {
			return "", fmt.Errorf("execution: scoped digest %q: %w", rel, err)
		}
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// EnvIdentityInput describes reusable aspects of an execution environment
// (excluding transient host identity or git commit).
type EnvIdentityInput struct {
	TargetOS         string            `json:"target_os"`
	TargetArch       string            `json:"target_arch"`
	ToolchainDigests []string          `json:"toolchain_digests,omitempty"`
	AdapterDigests   []string          `json:"adapter_digests,omitempty"`
	CellImageDigest  string            `json:"cell_image_digest,omitempty"`
	RuntimeABI       string            `json:"runtime_abi,omitempty"`
	PolicyDigest     string            `json:"policy_digest,omitempty"`
	RelevantEnv      map[string]string `json:"relevant_env,omitempty"`
}

// EnvironmentDigest hashes reusable environment properties independently of
// machine hostname or current VCS commit.
func EnvironmentDigest(in EnvIdentityInput) string {
	norm := EnvIdentityInput{
		TargetOS:         in.TargetOS,
		TargetArch:       in.TargetArch,
		ToolchainDigests: append([]string(nil), in.ToolchainDigests...),
		AdapterDigests:   append([]string(nil), in.AdapterDigests...),
		CellImageDigest:  in.CellImageDigest,
		RuntimeABI:       in.RuntimeABI,
		PolicyDigest:     in.PolicyDigest,
		RelevantEnv:      cloneStringMap(in.RelevantEnv),
	}
	sort.Strings(norm.ToolchainDigests)
	sort.Strings(norm.AdapterDigests)
	return canonicalSHA256("eusocia.environment/v1", norm)
}

// AdapterDigest identifies a pinned invocation without storing command arguments
// in cache metadata. Argument order and empty arguments are significant.
func AdapterDigest(entry eusocia.AdapterLockEntry, resolvedCommand, schemaDigest string) string {
	return canonicalSHA256("eusocia.adapter-action/v1", struct {
		ABI, Command, Schema string
		Entry                eusocia.AdapterLockEntry
	}{eusocia.AdapterVersion, resolvedCommand, schemaDigest, entry})
}

// StepKeyInput captures the normalized inputs defining one cacheable node computation.
type StepKeyInput struct {
	NodeSemantics     any                      `json:"node_semantics"`
	Command           string                   `json:"command,omitempty"`
	Argv              []string                 `json:"argv,omitempty"`
	WorkingDir        string                   `json:"working_dir,omitempty"`
	Params            map[string]string        `json:"params,omitempty"`
	Env               map[string]string        `json:"env,omitempty"`
	InputTreeDigest   string                   `json:"input_tree_digest,omitempty"`
	DepOutputDigests  map[string]string        `json:"dep_output_digests,omitempty"`
	EnvironmentDigest string                   `json:"environment_digest,omitempty"`
	AdapterDigest     string                   `json:"adapter_digest,omitempty"`
	AdapterSHA256     string                   `json:"adapter_sha256,omitempty"`
	AdapterConfig     map[string]eusocia.Value `json:"adapter_config,omitempty"`
	CacheKeys         []string                 `json:"cache_keys,omitempty"`
	SchemaVersion     string                   `json:"schema_version,omitempty"`
}

// StepKey returns the domain-separated SHA-256 cache key for a computation.
func StepKey(in StepKeyInput) string {
	if in.SchemaVersion == "" {
		in.SchemaVersion = "1"
	}
	return canonicalSHA256("eusocia.action/v1", in)
}

func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func canonicalSHA256(domain string, v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		data = []byte(fmt.Sprintf("%+v", v))
	}
	h := sha256.New()
	_, _ = io.WriteString(h, domain)
	h.Write([]byte{0})
	h.Write(data)
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}
