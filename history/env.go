// Package history provides native run diagnostics storage: environment
// fingerprinting, monotonic per-pipeline run records, space-saving rollup
// compaction, and queryable config sunsetting.
//
// The store is pure Go (no CGO) and stores JSON under a root directory
// (default ".eusocia/history"). Environment snapshots deliberately never
// record hostnames, usernames, or environment secret values; they record
// only an environment class fingerprint.
package history

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	eusocia "github.com/odvcencio/eusocia"
)

// eusociaVersion is reported in environment snapshots captured by this
// package until the module gains a release-version variable.
const eusociaVersion = "0.1.0"

// CaptureEnvironment builds a sanitized EnvironmentSnapshot for workDir
// running target. AdapterVersions is cloned. Git information is captured
// best-effort: when workDir is not inside a git checkout (or git is not
// available) the git fields are left empty/false and no error is reported.
//
// The Fingerprint is the first 16 hex characters of SHA-256 over
// (Target, HostClass, OS, Arch, CPUCount, AdapterVersions sorted by key).
// It intentionally excludes hostname, username, git state and any
// environment values, so it identifies an environment class only.
func CaptureEnvironment(workDir, target string, adapterVersions map[string]string) eusocia.EnvironmentSnapshot {
	env := eusocia.EnvironmentSnapshot{
		Target:          target,
		HostClass:       hostClass(),
		OS:              runtime.GOOS,
		Arch:            runtime.GOARCH,
		CPUCount:        runtime.NumCPU(),
		EusociaVersion:  eusociaVersion,
		AdapterVersions: cloneStringMap(adapterVersions),
	}
	commit, branch, dirty := gitInfo(workDir)
	env.GitCommit = commit
	env.GitBranch = branch
	env.GitDirty = dirty
	env.Fingerprint = fingerprintFor(env)
	return env
}

// hostClass classifies the host as "ci", "container", or "local".
func hostClass() string {
	if strings.EqualFold(os.Getenv("CI"), "true") || strings.EqualFold(os.Getenv("GITHUB_ACTIONS"), "true") {
		return "ci"
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return "container"
	}
	return "local"
}

// fingerprintFor computes the deterministic 16-character hex fingerprint
// from the fingerprint components of env. env.Fingerprint itself, git
// fields and EusociaVersion are excluded, per the specification.
func fingerprintFor(env eusocia.EnvironmentSnapshot) string {
	return fingerprintParts(env.Target, env.HostClass, env.OS, env.Arch, env.CPUCount, env.AdapterVersions)
}

func fingerprintParts(target, hostClass, osName, arch string, cpuCount int, adapterVersions map[string]string) string {
	h := sha256.New()
	fmt.Fprintf(h, "target=%s\nhost_class=%s\nos=%s\narch=%s\ncpu_count=%d\n", target, hostClass, osName, arch, cpuCount)
	keys := sortedMapKeys(adapterVersions)
	for _, k := range keys {
		fmt.Fprintf(h, "adapter=%s=%s\n", k, adapterVersions[k])
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:8])
}

// effectiveFingerprint returns env.Fingerprint when set, otherwise the
// fingerprint computed from its components.
func effectiveFingerprint(env eusocia.EnvironmentSnapshot) string {
	if env.Fingerprint != "" {
		return env.Fingerprint
	}
	return fingerprintFor(env)
}

func cloneStringMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneEnvironment(env eusocia.EnvironmentSnapshot) eusocia.EnvironmentSnapshot {
	env.AdapterVersions = cloneStringMap(env.AdapterVersions)
	return env
}

func sortedMapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// gitInfo inspects workDir with short-timeout git commands. Every failure
// (not a repository, git missing, timeout, ...) is reported as empty
// values so CaptureEnvironment never fails because of git.
func gitInfo(workDir string) (commit, branch string, dirty bool) {
	dir := workDir
	if dir == "" {
		dir = "."
	} else {
		info, err := os.Stat(dir)
		if err != nil {
			return "", "", false
		}
		if !info.IsDir() {
			dir = filepath.Dir(dir)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	commitOut, err := runGit(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return "", "", false
	}
	commit = strings.TrimSpace(commitOut)
	if out, err := runGit(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
		branch = strings.TrimSpace(out)
	}
	if out, err := runGit(ctx, dir, "status", "--porcelain"); err == nil {
		dirty = strings.TrimSpace(out) != ""
	}
	return commit, branch, dirty
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}
