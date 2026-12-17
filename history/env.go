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
	eusocia "github.com/odvcencio/eusocia"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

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
		EusociaVersion:  eusocia.Version,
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

// foldExisting merges a previously stored rollup into the accumulator.
// When acc is freshly created from existing, this seeds its counts and
// samples/statistics.
func (acc *bucketAccumulator) foldExisting(entry rollupEntry) {
	s := entry.summary
	if acc.summary.PipelineID == "" {
		acc.summary.PipelineID = s.PipelineID
	}
	if acc.summary.SemanticPlanHash == "" {
		acc.summary.SemanticPlanHash = s.SemanticPlanHash
	}
	if acc.summary.ConfigVersion == "" {
		acc.summary.ConfigVersion = s.ConfigVersion
	}
	if isEmptyEnvironment(acc.summary.Environment) {
		acc.summary.Environment = cloneEnvironment(s.Environment)
	}
	acc.summary.RunCount += s.RunCount
	acc.summary.SuccessCount += s.SuccessCount
	acc.summary.DomainFailCount += s.DomainFailCount
	acc.summary.InfraFailCount += s.InfraFailCount
	acc.summary.CanceledCount += s.CanceledCount
	acc.summary.TotalCostMicrosUSD += s.TotalCostMicrosUSD
	acc.summary.FirstRunAt = earlierTimeString(acc.summary.FirstRunAt, s.FirstRunAt)
	acc.summary.LastRunAt = laterTimeString(acc.summary.LastRunAt, s.LastRunAt)
	addSamplesOrStats(&acc.total, entry.totalSamples, s.TotalDuration, s.RunCount)
	for _, kind := range sortedStepKeys(s.Steps) {
		sr := s.Steps[kind]
		key := kind
		if key == "" {
			key = sr.Kind
		}
		if key == "" {
			key = "unknown"
		}
		a := acc.stepFor(key)
		a.rollup.Count += sr.Count
		a.rollup.PassCount += sr.PassCount
		a.rollup.FailCount += sr.FailCount
		a.rollup.CostMicrosUSD += sr.CostMicrosUSD
		samples := entry.stepSamples[kind]
		if len(samples) == 0 && sr.Kind != "" && sr.Kind != kind {
			samples = entry.stepSamples[sr.Kind]
		}
		addSamplesOrStats(&a.duration, samples, sr.Duration, sr.Count)
	}
	if acc.prevDigest == "" {
		acc.prevDigest = s.FoldedRunIDsDigest
	} else if s.FoldedRunIDsDigest != "" && s.FoldedRunIDsDigest != acc.prevDigest {
		acc.prevDigest = sha256Hex(acc.prevDigest + "\n" + s.FoldedRunIDsDigest)
	}
	if entry.path != "" {
		acc.sourcePaths = append(acc.sourcePaths, entry.path)
	}
}

func (acc *bucketAccumulator) foldRun(diag eusocia.RunDiagnostic, sourcePath string) {
	if acc.summary.PipelineID == "" {
		acc.summary.PipelineID = diag.PipelineID
	}
	if acc.summary.SemanticPlanHash == "" {
		acc.summary.SemanticPlanHash = diag.SemanticPlanHash
	}
	if acc.summary.ConfigVersion == "" {
		acc.summary.ConfigVersion = diag.ConfigVersion
	}
	if isEmptyEnvironment(acc.summary.Environment) && !isEmptyEnvironment(diag.Environment) {
		acc.summary.Environment = cloneEnvironment(diag.Environment)
	}
	acc.summary.RunCount++
	switch classifyRunStatus(diag.Status) {
	case statusSuccess:
		acc.summary.SuccessCount++
	case statusDomainFail:
		acc.summary.DomainFailCount++
	case statusInfraFail:
		acc.summary.InfraFailCount++
	case statusCanceled:
		acc.summary.CanceledCount++
	}
	acc.summary.TotalCostMicrosUSD += diag.TotalCostMicrosUSD
	start := runStartString(diag)
	acc.summary.FirstRunAt = earlierTimeString(acc.summary.FirstRunAt, start)
	acc.summary.LastRunAt = laterTimeString(acc.summary.LastRunAt, start)
	acc.total.addSample(diag.TotalDurationMS)
	for _, step := range diag.Steps {
		kind := stepKindKey(step)
		s := acc.stepFor(kind)
		s.rollup.Count++
		switch classifyStepStatus(step.Status) {
		case stepPass:
			s.rollup.PassCount++
		case stepFail:
			s.rollup.FailCount++
		}
		s.rollup.CostMicrosUSD += step.CostMicrosUSD
		s.duration.addSample(step.DurationMS)
	}
	id := diag.RunID
	if id == "" {
		id = fmt.Sprintf("run-%08d", diag.RunNumber)
		if sourcePath != "" {
			base := filepath.Base(sourcePath)
			base = strings.TrimSuffix(base, ".json")
			if base != "" {
				id = base
			}
		}
	}
	acc.newRunIDs = append(acc.newRunIDs, id)
	acc.touched = true
}

func (qa *queryAccumulator) addEnvironment(env eusocia.EnvironmentSnapshot) {
	fp := effectiveFingerprint(env)
	if qa.seenEnv[fp] {
		return
	}
	qa.seenEnv[fp] = true
	env = cloneEnvironment(env)
	env.Fingerprint = fp
	qa.envs = append(qa.envs, env)
}
