// Package execution defines immutable, domain-separated identities and
// receipts connecting Eusocia plans, environments, workspaces, caches, and
// history records.
package execution

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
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
	"node_modules": true,
	".cache":       true,
}

// WorkspaceDigest hashes the regular files and symlinks inside workDir cleanly
// in sorted path order, excluding transient control/cache directories.
func WorkspaceDigest(workDir string) (string, error) {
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

	h := sha256.New()
	_, _ = io.WriteString(h, "eusocia.workspace/v1\n")

	type entry struct {
		rel  string
		path string
		mode fs.FileMode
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
		entries = append(entries, entry{rel: rel, path: p, mode: fi.Mode()})
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("execution: workspace digest %q: %w", clean, err)
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })
	for _, e := range entries {
		fmt.Fprintf(h, "%s\x00%o\x00", e.rel, e.mode&fs.ModePerm)
		switch {
		case e.mode&os.ModeSymlink != 0:
			target, lerr := os.Readlink(e.path)
			if lerr != nil {
				return "", fmt.Errorf("execution: readlink %q: %w", e.path, lerr)
			}
			_, _ = io.WriteString(h, "L:"+target+"\n")
		case e.mode.IsRegular():
			f, oerr := os.Open(e.path)
			if oerr != nil {
				return "", fmt.Errorf("execution: open %q: %w", e.path, oerr)
			}
			fh := sha256.New()
			if _, cerr := io.Copy(fh, f); cerr != nil {
				_ = f.Close()
				return "", fmt.Errorf("execution: read %q: %w", e.path, cerr)
			}
			_ = f.Close()
			_, _ = io.WriteString(h, "F:"+hex.EncodeToString(fh.Sum(nil))+"\n")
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

// StepKeyInput captures the normalized inputs defining one cacheable node computation.
type StepKeyInput struct {
	NodeSemantics     any               `json:"node_semantics"`
	Command           string            `json:"command,omitempty"`
	Argv              []string          `json:"argv,omitempty"`
	WorkingDir        string            `json:"working_dir,omitempty"`
	Params            map[string]string `json:"params,omitempty"`
	Env               map[string]string `json:"env,omitempty"`
	InputTreeDigest   string            `json:"input_tree_digest,omitempty"`
	DepOutputDigests  map[string]string `json:"dep_output_digests,omitempty"`
	EnvironmentDigest string            `json:"environment_digest,omitempty"`
	AdapterDigest     string            `json:"adapter_digest,omitempty"`
	CacheKeys         []string          `json:"cache_keys,omitempty"`
	SchemaVersion     string            `json:"schema_version,omitempty"`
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
