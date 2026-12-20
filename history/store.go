package history

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	eusocia "github.com/odvcencio/eusocia"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// DefaultRootDir is used when NewStore receives an empty root directory.
const DefaultRootDir = ".eusocia/history"

// Store is a goroutine-safe JSON history store rooted at a directory.
//
// Layout under the root:
//
//	index.json                                    pipeline metadata
//	runs/<safe_pipeline>/<00000001>-<run_id>.json
//	rollups/<safe_pipeline>/<plan_short>-<env_fp>.json
//	sunset/<safe_pipeline>-<short_digest>.json
type Store struct {
	mu      sync.Mutex
	rootDir string
	backend BackendKind
}

// NewStore opens (creating if needed) the history store at rootDir using the
// default embedded CorkscrewDB backend. An empty rootDir defaults to ".eusocia/history".
func NewStore(rootDir string) (*Store, error) {
	return NewStoreWithBackend(rootDir, BackendCorkscrew)
}

func newBaseStore(rootDir string, backend BackendKind) (*Store, error) {
	if strings.TrimSpace(rootDir) == "" {
		rootDir = DefaultRootDir
	}
	s := &Store{rootDir: rootDir, backend: backend}
	for _, dir := range []string{s.rootDir, s.runsRoot(), s.rollupsRoot(), s.sunsetDir()} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("history: create %s: %w", dir, err)
		}
	}
	return s, nil
}

// RootDir returns the store root directory.
func (s *Store) RootDir() string {
	if s == nil {
		return ""
	}
	return s.rootDir
}

// indexFile is the persisted index.json.
//
// Top-level fields describe the most recently recorded pipeline (so a
// single-pipeline store reads naturally), while Pipelines keeps the
// authoritative per-pipeline next run number, latest semantic plan hash
// and sunset digest. RunNumber is monotonic per pipeline (see
// eusocia.RunDiagnostic).
type indexFile struct {
	NextRunNumber    uint64                    `json:"next_run_number"`
	SemanticPlanHash string                    `json:"semantic_plan_hash"`
	SunsetDigest     string                    `json:"sunset_digest"`
	Pipelines        map[string]*pipelineIndex `json:"pipelines,omitempty"`
}

type pipelineIndex struct {
	NextRunNumber    uint64 `json:"next_run_number"`
	SemanticPlanHash string `json:"semantic_plan_hash"`
	SunsetDigest     string `json:"sunset_digest"`
}

// QueryFilter selects runs for Query.
//
// PipelineID "" matches all pipelines. EnvFingerprint "" matches all
// environments. Sunset history is included by default: a plain
// QueryFilter{PipelineID: "x"} finds both live and sunset history. Set
// ExcludeSunset to true to exclude sunset tombstones. IncludeSunset is
// accepted as an explicit spelling of the default; because the zero
// value must include sunsets, exclusion is expressed with
// ExcludeSunset (IncludeSunset:false alone cannot be distinguished from
// the zero value).
type QueryFilter struct {
	PipelineID     string
	EnvFingerprint string
	IncludeSunset  bool
	ExcludeSunset  bool
}

// QueryResult aggregates detailed runs, compacted rollups and (unless
// excluded) sunset tombstones.
type QueryResult struct {
	TotalRuns          int
	SuccessCount       int
	DomainFailCount    int
	InfraFailCount     int
	CanceledCount      int
	TotalCostMicrosUSD int64
	TotalDuration      eusocia.DurationStats
	StepRollups        map[string]eusocia.StepRollup
	Environments       []eusocia.EnvironmentSnapshot
	DetailedRuns       []eusocia.RunDiagnostic
	Rollups            []eusocia.RollupSummary
	Sunsets            []eusocia.SunsetRecord
}

// RecordRun assigns the next monotonic per-pipeline RunNumber (starting
// at 1), generates a RunID when empty, fills in the environment
// fingerprint when empty, writes the detailed run JSON atomically and
// updates index.json. It returns the stored diagnostic.
func validateAndNormalizeRunDiagnostic(diag *eusocia.RunDiagnostic) error {
	if diag.TotalCostMicrosUSD < 0 {
		return fmt.Errorf("history: negative total_cost_micros_usd %d", diag.TotalCostMicrosUSD)
	}
	if diag.TotalDurationMS < 0 {
		return fmt.Errorf("history: negative total_duration_ms %d", diag.TotalDurationMS)
	}
	var stepCostSum int64
	for _, st := range diag.Steps {
		if st.CostMicrosUSD < 0 {
			return fmt.Errorf("history: negative step cost_micros_usd %d on step %q", st.CostMicrosUSD, st.NodeID)
		}
		if st.DurationMS < 0 {
			return fmt.Errorf("history: negative step duration_ms %d on step %q", st.DurationMS, st.NodeID)
		}
		stepCostSum += st.CostMicrosUSD
	}
	if diag.TotalCostMicrosUSD == 0 && stepCostSum > 0 {
		diag.TotalCostMicrosUSD = stepCostSum
	}
	return nil
}

func (s *Store) RecordRun(diag eusocia.RunDiagnostic) (eusocia.RunDiagnostic, error) {
	if s == nil {
		return eusocia.RunDiagnostic{}, fmt.Errorf("history: nil store")
	}
	if strings.TrimSpace(diag.PipelineID) == "" {
		return eusocia.RunDiagnostic{}, fmt.Errorf("history: RecordRun requires a pipeline_id")
	}
	if err := validateAndNormalizeRunDiagnostic(&diag); err != nil {
		return eusocia.RunDiagnostic{}, err
	}

	if err := validateAndNormalizeRunDiagnostic(&diag); err != nil {
		return eusocia.RunDiagnostic{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.effectiveBackend() == BackendCorkscrew {
		return s.corkRecordRunLocked(diag)
	}

	idx, err := s.loadIndexLocked()
	if err != nil {
		return eusocia.RunDiagnostic{}, err
	}
	next, err := s.nextRunNumberLocked(diag.PipelineID, idx)
	if err != nil {
		return eusocia.RunDiagnostic{}, err
	}

	diag.RunNumber = next
	if strings.TrimSpace(diag.RunID) == "" {
		diag.RunID = generateRunID(next)
	}
	diag.Environment = cloneEnvironment(diag.Environment)
	if diag.Environment.Fingerprint == "" {
		diag.Environment.Fingerprint = fingerprintFor(diag.Environment)
	}
	if diag.Tags != nil {
		diag.Tags = cloneStringMap(diag.Tags)
	}
	if diag.Steps != nil {
		steps := make([]eusocia.StepDiagnostic, len(diag.Steps))
		copy(steps, diag.Steps)
		diag.Steps = steps
	}

	dir := s.runsDirFor(diag.PipelineID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return eusocia.RunDiagnostic{}, fmt.Errorf("history: create runs dir: %w", err)
	}
	path := filepath.Join(dir, fmt.Sprintf("%08d-%s.json", next, safeSegment(diag.RunID, "run")))
	if err := writeJSONAtomic(path, diag); err != nil {
		return eusocia.RunDiagnostic{}, fmt.Errorf("history: write run %s: %w", path, err)
	}

	// Update the index after the run file is safely written. If this
	// fails, the next RecordRun still derives a fresh number from the
	// maximum run file on disk, so numbers are never reused.
	safe := safeSegment(diag.PipelineID, "unknown")
	pip := idx.Pipelines[safe]
	if pip == nil {
		pip = &pipelineIndex{}
		idx.Pipelines[safe] = pip
	}
	pip.NextRunNumber = next + 1
	if diag.SemanticPlanHash != "" {
		pip.SemanticPlanHash = diag.SemanticPlanHash
	}
	idx.NextRunNumber = pip.NextRunNumber
	if diag.SemanticPlanHash != "" {
		idx.SemanticPlanHash = diag.SemanticPlanHash
	} else {
		idx.SemanticPlanHash = pip.SemanticPlanHash
	}
	if err := s.saveIndexLocked(idx); err != nil {
		return eusocia.RunDiagnostic{}, err
	}
	return diag, nil
}

// Query aggregates history matching filter across detailed runs, hot
// rollups and sunset tombstones (included by default; see QueryFilter).
// Duration statistics are recomputed exactly from stored samples where
// available and merged from prior bucket statistics otherwise.
func (s *Store) Query(filter QueryFilter) (QueryResult, error) {
	if s == nil {
		return QueryResult{}, fmt.Errorf("history: nil store")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.effectiveBackend() == BackendCorkscrew {
		return s.corkQueryLocked(filter, nil)
	}

	runs, err := s.loadRunsLocked(filter.PipelineID)
	if err != nil {
		return QueryResult{}, err
	}
	rollups, err := s.loadRollupsLocked(filter.PipelineID)
	if err != nil {
		return QueryResult{}, err
	}
	var sunsets []sunsetEntry
	if !filter.ExcludeSunset {
		sunsets, err = s.loadSunsetsLocked(filter.PipelineID)
		if err != nil {
			return QueryResult{}, err
		}
	}
	return buildQueryResult(filter, runs, rollups, sunsets), nil
}

func buildQueryResult(filter QueryFilter, runs []runEntry, rollups []rollupEntry, sunsets []sunsetEntry) QueryResult {
	result := QueryResult{
		StepRollups:  map[string]eusocia.StepRollup{},
		Environments: []eusocia.EnvironmentSnapshot{},
		DetailedRuns: []eusocia.RunDiagnostic{},
		Rollups:      []eusocia.RollupSummary{},
		Sunsets:      []eusocia.SunsetRecord{},
	}
	qa := newQueryAccumulator()

	for _, e := range runs {
		diag := e.diag
		fp := effectiveFingerprint(diag.Environment)
		if filter.EnvFingerprint != "" && fp != filter.EnvFingerprint {
			continue
		}
		diag.Environment.Fingerprint = fp
		qa.addRun(diag)
		result.DetailedRuns = append(result.DetailedRuns, diag)
	}

	for _, e := range rollups {
		summary := e.summary
		fp := rollupFingerprint(summary)
		if filter.EnvFingerprint != "" && fp != filter.EnvFingerprint {
			continue
		}
		summary.EnvFingerprint = fp
		qa.addRollup(summary, e.totalSamples, e.stepSamples)
		result.Rollups = append(result.Rollups, cloneRollupSummary(summary))
	}

	if !filter.ExcludeSunset {
		for _, e := range sunsets {
			rec := e.record
			filtered := make([]eusocia.RollupSummary, 0, len(rec.Rollups))
			filteredTotal := 0
			matchedAny := false
			for i, summary := range rec.Rollups {
				fp := rollupFingerprint(summary)
				if filter.EnvFingerprint != "" && fp != filter.EnvFingerprint {
					continue
				}
				matchedAny = true
				summary.EnvFingerprint = fp
				var totalSamples []int64
				var stepSamples map[string][]int64
				if i < len(e.samples) {
					totalSamples = e.samples[i].TotalSamples
					stepSamples = e.samples[i].StepSamples
				}
				qa.addRollup(summary, totalSamples, stepSamples)
				filtered = append(filtered, cloneRollupSummary(summary))
				filteredTotal += summary.RunCount
				result.Rollups = append(result.Rollups, cloneRollupSummary(summary))
			}
			if len(rec.Rollups) == 0 && rec.TotalRuns > 0 {
				// A hand-written tombstone without rollups still
				// contributes its run count when unfiltered.
				if filter.EnvFingerprint == "" {
					qa.totalRuns += rec.TotalRuns
					filteredTotal = rec.TotalRuns
					matchedAny = true
				}
			}
			if filter.EnvFingerprint != "" && !matchedAny {
				continue
			}
			recCopy := rec
			recCopy.Rollups = filtered
			recCopy.TotalRuns = filteredTotal
			result.Sunsets = append(result.Sunsets, recCopy)
		}
	}

	sort.SliceStable(result.Rollups, func(i, j int) bool {
		a, b := result.Rollups[i], result.Rollups[j]
		if a.SemanticPlanHash != b.SemanticPlanHash {
			return a.SemanticPlanHash < b.SemanticPlanHash
		}
		if a.EnvFingerprint != b.EnvFingerprint {
			return a.EnvFingerprint < b.EnvFingerprint
		}
		if a.ConfigVersion != b.ConfigVersion {
			return a.ConfigVersion < b.ConfigVersion
		}
		return a.FirstRunAt < b.FirstRunAt
	})
	sort.SliceStable(result.Sunsets, func(i, j int) bool {
		if result.Sunsets[i].SunsetAt != result.Sunsets[j].SunsetAt {
			return result.Sunsets[i].SunsetAt < result.Sunsets[j].SunsetAt
		}
		return result.Sunsets[i].PipelineID < result.Sunsets[j].PipelineID
	})

	result.TotalRuns = qa.totalRuns
	result.SuccessCount = qa.success
	result.DomainFailCount = qa.domainFail
	result.InfraFailCount = qa.infraFail
	result.CanceledCount = qa.canceled
	result.TotalCostMicrosUSD = qa.totalCost
	result.TotalDuration = qa.totalDuration.result()
	result.StepRollups = qa.stepRollups()
	result.Environments = qa.envs
	return result
}

// --- query accumulator -------------------------------------------------

type queryAccumulator struct {
	totalRuns     int
	success       int
	domainFail    int
	infraFail     int
	canceled      int
	totalCost     int64
	totalDuration durationAccumulator
	steps         map[string]*stepAccumulator
	envs          []eusocia.EnvironmentSnapshot
	seenEnv       map[string]bool
}

func newQueryAccumulator() *queryAccumulator {
	return &queryAccumulator{
		steps:   map[string]*stepAccumulator{},
		envs:    []eusocia.EnvironmentSnapshot{},
		seenEnv: map[string]bool{},
	}
}

func (qa *queryAccumulator) stepFor(kind string) *stepAccumulator {
	acc, ok := qa.steps[kind]
	if !ok {
		acc = &stepAccumulator{rollup: eusocia.StepRollup{Kind: kind}}
		qa.steps[kind] = acc
	}
	return acc
}

func (qa *queryAccumulator) addRun(diag eusocia.RunDiagnostic) {
	qa.totalRuns++
	switch classifyRunStatus(diag.Status) {
	case statusSuccess:
		qa.success++
	case statusDomainFail:
		qa.domainFail++
	case statusInfraFail:
		qa.infraFail++
	case statusCanceled:
		qa.canceled++
	}
	qa.totalCost += diag.TotalCostMicrosUSD
	qa.totalDuration.addSample(diag.TotalDurationMS)
	qa.addEnvironment(diag.Environment)
	for _, step := range diag.Steps {
		kind := stepKindKey(step)
		acc := qa.stepFor(kind)
		acc.rollup.Count++
		switch classifyStepStatus(step.Status) {
		case stepPass:
			acc.rollup.PassCount++
		case stepFail:
			acc.rollup.FailCount++
		}
		acc.rollup.CostMicrosUSD += step.CostMicrosUSD
		acc.duration.addSample(step.DurationMS)
	}
}

func (qa *queryAccumulator) addRollup(summary eusocia.RollupSummary, totalSamples []int64, stepSamples map[string][]int64) {
	qa.totalRuns += summary.RunCount
	qa.success += summary.SuccessCount
	qa.domainFail += summary.DomainFailCount
	qa.infraFail += summary.InfraFailCount
	qa.canceled += summary.CanceledCount
	qa.totalCost += summary.TotalCostMicrosUSD
	addSamplesOrStats(&qa.totalDuration, totalSamples, summary.TotalDuration, summary.RunCount)

	env := summary.Environment
	if isEmptyEnvironment(env) {
		env = eusocia.EnvironmentSnapshot{Fingerprint: rollupFingerprint(summary)}
	}
	qa.addEnvironment(env)

	for _, kind := range sortedStepKeys(summary.Steps) {
		sr := summary.Steps[kind]
		key := kind
		if key == "" {
			key = sr.Kind
		}
		if key == "" {
			key = "unknown"
		}
		acc := qa.stepFor(key)
		acc.rollup.Count += sr.Count
		acc.rollup.PassCount += sr.PassCount
		acc.rollup.FailCount += sr.FailCount
		acc.rollup.CostMicrosUSD += sr.CostMicrosUSD
		samples := stepSamples[kind]
		if len(samples) == 0 && sr.Kind != "" && sr.Kind != kind {
			samples = stepSamples[sr.Kind]
		}
		addSamplesOrStats(&acc.duration, samples, sr.Duration, sr.Count)
	}
}

func (qa *queryAccumulator) stepRollups() map[string]eusocia.StepRollup {
	out := make(map[string]eusocia.StepRollup, len(qa.steps))
	for kind, acc := range qa.steps {
		r := acc.rollup
		r.Kind = kind
		r.Duration = acc.duration.result()
		out[kind] = r
	}
	return out
}

func addSamplesOrStats(acc *durationAccumulator, samples []int64, stats eusocia.DurationStats, count int) {
	if count > 0 && len(samples) == count {
		acc.addSamples(samples)
		return
	}
	if count > 0 {
		acc.addStats(stats, count)
		return
	}
	if len(samples) > 0 {
		acc.addSamples(samples)
	}
}

func stepKindKey(step eusocia.StepDiagnostic) string {
	if step.Kind != "" {
		return step.Kind
	}
	if step.NodeID != "" {
		return step.NodeID
	}
	return "unknown"
}

func sortedStepKeys(m map[string]eusocia.StepRollup) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func isEmptyEnvironment(env eusocia.EnvironmentSnapshot) bool {
	return env.Target == "" && env.HostClass == "" && env.OS == "" && env.Arch == "" &&
		env.CPUCount == 0 && env.GitCommit == "" && env.GitBranch == "" && !env.GitDirty &&
		env.EusociaVersion == "" && len(env.AdapterVersions) == 0
}

func rollupFingerprint(summary eusocia.RollupSummary) string {
	if summary.EnvFingerprint != "" {
		return summary.EnvFingerprint
	}
	return effectiveFingerprint(summary.Environment)
}

func cloneRollupSummary(summary eusocia.RollupSummary) eusocia.RollupSummary {
	summary.Environment = cloneEnvironment(summary.Environment)
	if summary.Steps != nil {
		steps := make(map[string]eusocia.StepRollup, len(summary.Steps))
		for k, v := range summary.Steps {
			steps[k] = v
		}
		summary.Steps = steps
	}
	return summary
}

// --- status classification ----------------------------------------------

type runStatusCategory int

const (
	statusOther runStatusCategory = iota
	statusSuccess
	statusDomainFail
	statusInfraFail
	statusCanceled
)

func classifyRunStatus(status string) runStatusCategory {
	s := strings.ToLower(strings.TrimSpace(status))
	if s == "" {
		return statusOther
	}
	if strings.Contains(s, "cancel") {
		return statusCanceled
	}
	if strings.Contains(s, "infra") {
		return statusInfraFail
	}
	switch s {
	case "ok", "success", "succeeded", "successful", "pass", "passed", "completed", "complete", "done":
		return statusSuccess
	}
	if strings.Contains(s, "domain") {
		return statusDomainFail
	}
	switch s {
	case "failed", "fail", "failure", "error", "errored":
		return statusDomainFail
	}
	return statusOther
}

type stepStatusCategory int

const (
	stepOther stepStatusCategory = iota
	stepPass
	stepFail
)

func classifyStepStatus(status string) stepStatusCategory {
	s := strings.ToLower(strings.TrimSpace(status))
	if s == "" {
		return stepOther
	}
	switch s {
	case "ok", "success", "succeeded", "successful", "pass", "passed", "completed", "complete", "done":
		return stepPass
	}
	if strings.Contains(s, "cancel") {
		return stepOther
	}
	switch s {
	case "skipped", "skip", "pending", "running", "queued":
		return stepOther
	}
	return stepFail
}

// --- paths, safe segments, atomic IO ------------------------------------

func (s *Store) runsRoot() string    { return filepath.Join(s.rootDir, "runs") }
func (s *Store) rollupsRoot() string { return filepath.Join(s.rootDir, "rollups") }
func (s *Store) sunsetDir() string   { return filepath.Join(s.rootDir, "sunset") }
func (s *Store) indexPath() string   { return filepath.Join(s.rootDir, "index.json") }
func (s *Store) runsDirFor(pipelineID string) string {
	return filepath.Join(s.runsRoot(), safeSegment(pipelineID, "unknown"))
}
func (s *Store) rollupsDirFor(pipelineID string) string {
	return filepath.Join(s.rollupsRoot(), safeSegment(pipelineID, "unknown"))
}

// safeSegment renders s as a single safe path component.
func safeSegment(s, fallback string) string {
	s = strings.TrimSpace(s)
	original := s
	if s == "" {
		return fallback
	}
	if s != "." && s != ".." && len(s) <= 100 && isSafeSegment(s) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), ".-_")
	sum := sha256.Sum256([]byte(original))
	suffix := "-" + hex.EncodeToString(sum[:4])
	if out == "" {
		out = fallback
	}
	if len(out) > 100-len(suffix) {
		out = strings.Trim(out[:100-len(suffix)], ".-_")
	}
	return out + suffix
}

func isSafeSegment(s string) bool {
	for _, r := range s {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

func shortHashSegment(s string, maxLen int, fallback string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "sha256:")
	s = strings.TrimPrefix(s, "sha512:")
	out := safeSegment(s, fallback)
	if len(out) > maxLen {
		out = strings.Trim(out[:maxLen], ".-_")
		if out == "" {
			return fallback
		}
	}
	return out
}

func planShort(planHash string) string {
	return shortHashSegment(planHash, 16, "noplan")
}

func generateRunID(runNumber uint64) string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return fmt.Sprintf("run-%08d-%s", runNumber, hex.EncodeToString(b[:]))
	}
	return fmt.Sprintf("run-%08d-%d", runNumber, time.Now().UnixNano())
}

func writeJSONAtomic(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	return nil
}

func readJSONFile(path string, out any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("history: decode %s: %w", path, err)
	}
	return nil
}

// --- index ---------------------------------------------------------------

func (s *Store) loadIndexLocked() (indexFile, error) {
	idx := indexFile{Pipelines: map[string]*pipelineIndex{}}
	data, err := os.ReadFile(s.indexPath())
	if err != nil {
		if os.IsNotExist(err) {
			return idx, nil
		}
		return idx, fmt.Errorf("history: read index: %w", err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return idx, nil
	}
	if err := json.Unmarshal(data, &idx); err != nil {
		return idx, fmt.Errorf("history: decode index: %w", err)
	}
	if idx.Pipelines == nil {
		idx.Pipelines = map[string]*pipelineIndex{}
	}
	return idx, nil
}

func (s *Store) saveIndexLocked(idx indexFile) error {
	if idx.Pipelines == nil {
		idx.Pipelines = map[string]*pipelineIndex{}
	}
	if err := writeJSONAtomic(s.indexPath(), idx); err != nil {
		return fmt.Errorf("history: write index: %w", err)
	}
	return nil
}

func (s *Store) nextRunNumberLocked(pipelineID string, idx indexFile) (uint64, error) {
	next := uint64(1)
	safe := safeSegment(pipelineID, "unknown")
	if len(idx.Pipelines) == 0 && idx.NextRunNumber > 0 {
		// Legacy/single-pipeline index without the per-pipeline map.
		next = idx.NextRunNumber
	}
	if pip, ok := idx.Pipelines[safe]; ok && pip != nil && pip.NextRunNumber > 0 {
		next = pip.NextRunNumber
	}
	runs, err := s.loadRunsLocked(pipelineID)
	if err != nil {
		return 0, err
	}
	var max uint64
	for _, e := range runs {
		if e.diag.RunNumber > max {
			max = e.diag.RunNumber
		}
	}
	if max > 0 && max+1 > next {
		next = max + 1
	}
	if next == 0 {
		next = 1
	}
	return next, nil
}

// --- loading ---------------------------------------------------------------

type runEntry struct {
	diag eusocia.RunDiagnostic
	path string
	size int64
}

type rollupEntry struct {
	summary      eusocia.RollupSummary
	totalSamples []int64
	stepSamples  map[string][]int64
	path         string
	size         int64
}

type sunsetEntry struct {
	record  eusocia.SunsetRecord
	samples []rollupSamples
	path    string
	size    int64
}

// rollupFile is the on-disk rollup format: a RollupSummary plus exact
// duration samples. The samples let later compactions and queries merge
// buckets with exact quantiles instead of approximating from prior
// quantiles alone. Extra fields are ignored by readers that unmarshal
// straight into eusocia.RollupSummary.
type rollupFile struct {
	eusocia.RollupSummary
	TotalSamples []int64            `json:"total_samples,omitempty"`
	StepSamples  map[string][]int64 `json:"step_samples,omitempty"`
}

func (s *Store) pipelineDirsLocked(root, pipelineID string) ([]string, error) {
	if pipelineID != "" {
		return []string{filepath.Join(root, safeSegment(pipelineID, "unknown"))}, nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("history: read %s: %w", root, err)
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, filepath.Join(root, e.Name()))
		}
	}
	sort.Strings(dirs)
	return dirs, nil
}

func (s *Store) loadRunsLocked(pipelineID string) ([]runEntry, error) {
	dirs, err := s.pipelineDirsLocked(s.runsRoot(), pipelineID)
	if err != nil {
		return nil, err
	}
	var out []runEntry
	for _, dir := range dirs {
		files, err := jsonFilesInDir(dir)
		if err != nil {
			return nil, err
		}
		for _, path := range files {
			var diag eusocia.RunDiagnostic
			if err := readJSONFile(path, &diag); err != nil {
				return nil, err
			}
			info, err := os.Stat(path)
			if err != nil {
				return nil, fmt.Errorf("history: stat %s: %w", path, err)
			}
			out = append(out, runEntry{diag: diag, path: path, size: info.Size()})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].diag.RunNumber != out[j].diag.RunNumber {
			return out[i].diag.RunNumber < out[j].diag.RunNumber
		}
		if out[i].diag.RunID != out[j].diag.RunID {
			return out[i].diag.RunID < out[j].diag.RunID
		}
		return out[i].path < out[j].path
	})
	return out, nil
}

func (s *Store) loadRollupsLocked(pipelineID string) ([]rollupEntry, error) {
	dirs, err := s.pipelineDirsLocked(s.rollupsRoot(), pipelineID)
	if err != nil {
		return nil, err
	}
	var out []rollupEntry
	for _, dir := range dirs {
		files, err := jsonFilesInDir(dir)
		if err != nil {
			return nil, err
		}
		for _, path := range files {
			var f rollupFile
			if err := readJSONFile(path, &f); err != nil {
				return nil, err
			}
			info, err := os.Stat(path)
			if err != nil {
				return nil, fmt.Errorf("history: stat %s: %w", path, err)
			}
			out = append(out, rollupEntry{
				summary:      f.RollupSummary,
				totalSamples: f.TotalSamples,
				stepSamples:  f.StepSamples,
				path:         path,
				size:         info.Size(),
			})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].summary, out[j].summary
		if a.SemanticPlanHash != b.SemanticPlanHash {
			return a.SemanticPlanHash < b.SemanticPlanHash
		}
		af, bf := rollupFingerprint(a), rollupFingerprint(b)
		if af != bf {
			return af < bf
		}
		if a.ConfigVersion != b.ConfigVersion {
			return a.ConfigVersion < b.ConfigVersion
		}
		return out[i].path < out[j].path
	})
	return out, nil
}

func (s *Store) loadSunsetsLocked(pipelineID string) ([]sunsetEntry, error) {
	files, err := jsonFilesInDir(s.sunsetDir())
	if err != nil {
		return nil, err
	}
	var out []sunsetEntry
	for _, path := range files {
		var f sunsetFile
		if err := readJSONFile(path, &f); err != nil {
			return nil, err
		}
		if pipelineID != "" && f.SunsetRecord.PipelineID != pipelineID {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			return nil, fmt.Errorf("history: stat %s: %w", path, err)
		}
		out = append(out, sunsetEntry{record: f.SunsetRecord, samples: f.RollupSamples, path: path, size: info.Size()})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].record.SunsetAt != out[j].record.SunsetAt {
			return out[i].record.SunsetAt < out[j].record.SunsetAt
		}
		return out[i].path < out[j].path
	})
	return out, nil
}

func jsonFilesInDir(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("history: read dir %s: %w", dir, err)
	}
	var files []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		files = append(files, filepath.Join(dir, name))
	}
	sort.Strings(files)
	return files, nil
}

// dirBytesLocked sums .json file sizes under runs/<pipeline> and
// rollups/<pipeline>.
func (s *Store) dirBytesLocked(pipelineID string) (int64, error) {
	var total int64
	for _, dir := range []string{s.runsDirFor(pipelineID), s.rollupsDirFor(pipelineID)} {
		files, err := jsonFilesInDir(dir)
		if err != nil {
			return 0, err
		}
		for _, path := range files {
			info, err := os.Stat(path)
			if err != nil {
				return 0, fmt.Errorf("history: stat %s: %w", path, err)
			}
			total += info.Size()
		}
	}
	return total, nil
}

// --- misc helpers shared by compact/sunset --------------------------------

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func parseTimeString(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func earlierTimeString(current, candidate string) string {
	if current == "" {
		return candidate
	}
	if candidate == "" {
		return current
	}
	ct, cok := parseTimeString(current)
	bt, bok := parseTimeString(candidate)
	if cok && bok {
		if bt.Before(ct) {
			return candidate
		}
		return current
	}
	if candidate < current {
		return candidate
	}
	return current
}

func laterTimeString(current, candidate string) string {
	if current == "" {
		return candidate
	}
	if candidate == "" {
		return current
	}
	ct, cok := parseTimeString(current)
	bt, bok := parseTimeString(candidate)
	if cok && bok {
		if bt.After(ct) {
			return candidate
		}
		return current
	}
	if candidate > current {
		return candidate
	}
	return current
}

func runStartString(diag eusocia.RunDiagnostic) string {
	if diag.StartedAt != "" {
		return diag.StartedAt
	}
	return diag.FinishedAt
}
