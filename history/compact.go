package history

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	eusocia "github.com/odvcencio/eusocia"
)

// CompactReport describes one Compact operation. BytesBefore/BytesAfter
// are the exact .json byte totals under runs/<pipeline> plus
// rollups/<pipeline> before and after compaction, and BytesReclaimed is
// BytesBefore-BytesAfter.
type CompactReport struct {
	PipelineID     string
	RunsCompacted  int
	RollupsUpdated int
	BytesBefore    int64
	BytesAfter     int64
	BytesReclaimed int64
}

// Compact folds older detailed runs for pipelineID into RollupSummary
// buckets keyed by (SemanticPlanHash, Environment.Fingerprint) and
// deletes the folded detailed files.
//
// The hot tier keeps the union of: the newest policy.KeepDetailedRuns
// runs (when > 0, by RunNumber) and runs started within
// policy.KeepDetailedFor of now (when > 0). When both are unset every
// detailed run is folded. A zero now means time.Now().
//
// Rollup buckets store exact duration samples on disk (see rollupFile)
// so repeated compactions merge min/mean/p50/p95/p99/max exactly.
// Percentiles use the nearest-rank method over sorted samples. Buckets
// loaded from hand-written RollupSummary files without samples merge
// min/max/sum/mean exactly (from counts and sums) and quantiles by
// count-weighted merging.
func (s *Store) Compact(pipelineID string, policy eusocia.RetentionPolicy, now time.Time) (CompactReport, error) {
	if s == nil {
		return CompactReport{}, fmt.Errorf("history: nil store")
	}
	if strings.TrimSpace(pipelineID) == "" {
		return CompactReport{}, fmt.Errorf("history: Compact requires a pipeline_id")
	}
	if now.IsZero() {
		now = time.Now()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.effectiveBackend() == BackendCorkscrew {
		return s.corkCompactLocked(pipelineID, policy, now)
	}

	report := CompactReport{PipelineID: pipelineID}
	before, err := s.dirBytesLocked(pipelineID)
	if err != nil {
		return CompactReport{}, err
	}
	report.BytesBefore = before

	runs, err := s.loadRunsLocked(pipelineID)
	if err != nil {
		return CompactReport{}, err
	}
	keep := keepSet(runs, policy, now)

	var toCompact []runEntry
	for i, e := range runs {
		if !keep[i] {
			toCompact = append(toCompact, e)
		}
	}
	if len(toCompact) == 0 {
		report.BytesAfter = before
		return report, nil
	}

	buckets, err := s.loadBucketsLocked(pipelineID)
	if err != nil {
		return CompactReport{}, err
	}
	touched := map[bucketKey]*bucketAccumulator{}
	for _, e := range toCompact {
		key := bucketKeyForRun(e.diag)
		acc := buckets[key]
		if acc == nil {
			acc = newBucketAccumulator(pipelineID, e.diag, key)
			buckets[key] = acc
		}
		acc.foldRun(e.diag, e.path)
		touched[key] = acc
	}

	// Write rollups first; only then delete detailed files, so a write
	// failure leaves the detailed history intact.
	if err := s.writeTouchedBucketsLocked(pipelineID, buckets, touched); err != nil {
		return CompactReport{}, err
	}
	for _, e := range toCompact {
		if err := os.Remove(e.path); err != nil && !os.IsNotExist(err) {
			return CompactReport{}, fmt.Errorf("history: delete compacted run %s: %w", e.path, err)
		}
	}

	report.RunsCompacted = len(toCompact)
	report.RollupsUpdated = len(touched)
	after, err := s.dirBytesLocked(pipelineID)
	if err != nil {
		return CompactReport{}, err
	}
	report.BytesAfter = after
	report.BytesReclaimed = report.BytesBefore - report.BytesAfter
	return report, nil
}

// keepSet returns, per run index, whether the run stays detailed.
func keepSet(runs []runEntry, policy eusocia.RetentionPolicy, now time.Time) []bool {
	keep := make([]bool, len(runs))
	if policy.KeepDetailedRuns > 0 && len(runs) > 0 {
		idx := make([]int, len(runs))
		for i := range runs {
			idx[i] = i
		}
		// Newest first: highest RunNumber, then latest start, then path.
		sort.SliceStable(idx, func(a, b int) bool {
			ra, rb := runs[idx[a]].diag, runs[idx[b]].diag
			if ra.RunNumber != rb.RunNumber {
				return ra.RunNumber > rb.RunNumber
			}
			ta, aok := parseTimeString(runStartString(ra))
			tb, bok := parseTimeString(runStartString(rb))
			if aok && bok && !ta.Equal(tb) {
				return ta.After(tb)
			}
			return runs[idx[a]].path > runs[idx[b]].path
		})
		n := policy.KeepDetailedRuns
		if n > len(idx) {
			n = len(idx)
		}
		for _, i := range idx[:n] {
			keep[i] = true
		}
	}
	if policy.KeepDetailedFor > 0 {
		cutoff := now.Add(-policy.KeepDetailedFor)
		for i, e := range runs {
			if t, ok := parseTimeString(runStartString(e.diag)); ok && !t.Before(cutoff) {
				keep[i] = true
			}
		}
	}
	return keep
}

// --- duration statistics --------------------------------------------------

// statsFromSamples computes exact DurationStats (nearest-rank quantiles).
func statsFromSamples(samples []int64) eusocia.DurationStats {
	if len(samples) == 0 {
		return eusocia.DurationStats{}
	}
	sorted := make([]int64, len(samples))
	copy(sorted, samples)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	var sum int64
	for _, v := range sorted {
		sum += v
	}
	return eusocia.DurationStats{
		MinMS:  sorted[0],
		MeanMS: float64(sum) / float64(len(sorted)),
		P50MS:  quantileSorted(sorted, 0.50),
		P95MS:  quantileSorted(sorted, 0.95),
		P99MS:  quantileSorted(sorted, 0.99),
		MaxMS:  sorted[len(sorted)-1],
		SumMS:  sum,
	}
}

func quantileSorted(sorted []int64, p float64) int64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	rank := int(math.Ceil(p * float64(n)))
	if rank < 1 {
		rank = 1
	}
	if rank > n {
		rank = n
	}
	return sorted[rank-1]
}

// mergeDurationStats merges two summaries with known sample counts.
// Min/max/sum/mean are exact; quantiles are count-weighted (exact when
// callers instead merge via samples, which the store does whenever
// samples are available).
func mergeDurationStats(a eusocia.DurationStats, countA int, b eusocia.DurationStats, countB int) eusocia.DurationStats {
	if countA <= 0 {
		if countB <= 0 {
			return eusocia.DurationStats{}
		}
		return b
	}
	if countB <= 0 {
		return a
	}
	total := int64(countA + countB)
	weighted := func(x int64, cx int, y int64, cy int) int64 {
		num := x*int64(cx) + y*int64(cy)
		// Round to nearest for non-negative durations; plain integer
		// division otherwise keeps behaviour deterministic.
		if num >= 0 {
			return (num + total/2) / total
		}
		return num / total
	}
	sum := a.SumMS + b.SumMS
	out := eusocia.DurationStats{
		MinMS:  a.MinMS,
		MeanMS: float64(sum) / float64(total),
		P50MS:  weighted(a.P50MS, countA, b.P50MS, countB),
		P95MS:  weighted(a.P95MS, countA, b.P95MS, countB),
		P99MS:  weighted(a.P99MS, countA, b.P99MS, countB),
		MaxMS:  a.MaxMS,
		SumMS:  sum,
	}
	if b.MinMS < out.MinMS {
		out.MinMS = b.MinMS
	}
	if b.MaxMS > out.MaxMS {
		out.MaxMS = b.MaxMS
	}
	return out
}

// durationAccumulator holds exact samples when available and/or a
// fallback summary (for buckets loaded without samples).
type durationAccumulator struct {
	samples       []int64
	fallback      eusocia.DurationStats
	fallbackCount int
	hasFallback   bool
}

func (d *durationAccumulator) addSample(v int64) {
	d.samples = append(d.samples, v)
}

func (d *durationAccumulator) addSamples(vs []int64) {
	d.samples = append(d.samples, vs...)
}

func (d *durationAccumulator) addStats(stats eusocia.DurationStats, count int) {
	if count <= 0 {
		return
	}
	if !d.hasFallback {
		d.fallback = stats
		d.fallbackCount = count
		d.hasFallback = true
		return
	}
	d.fallback = mergeDurationStats(d.fallback, d.fallbackCount, stats, count)
	d.fallbackCount += count
}

func (d *durationAccumulator) result() eusocia.DurationStats {
	if !d.hasFallback {
		return statsFromSamples(d.samples)
	}
	if len(d.samples) == 0 {
		return d.fallback
	}
	return mergeDurationStats(statsFromSamples(d.samples), len(d.samples), d.fallback, d.fallbackCount)
}

func (d *durationAccumulator) exactSamples() []int64 {
	if d.hasFallback || len(d.samples) == 0 {
		return nil
	}
	out := make([]int64, len(d.samples))
	copy(out, d.samples)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (d *durationAccumulator) count() int {
	return len(d.samples) + d.fallbackCount
}

// --- bucket accumulation ----------------------------------------------------

type bucketKey struct {
	planHash       string
	envFingerprint string
}

func bucketKeyForRun(diag eusocia.RunDiagnostic) bucketKey {
	return bucketKey{
		planHash:       diag.SemanticPlanHash,
		envFingerprint: effectiveFingerprint(diag.Environment),
	}
}

func bucketKeyForRollup(summary eusocia.RollupSummary) bucketKey {
	return bucketKey{
		planHash:       summary.SemanticPlanHash,
		envFingerprint: rollupFingerprint(summary),
	}
}

type stepAccumulator struct {
	rollup   eusocia.StepRollup
	duration durationAccumulator
}

type bucketAccumulator struct {
	summary     eusocia.RollupSummary
	total       durationAccumulator
	steps       map[string]*stepAccumulator
	sourcePaths []string
	prevDigest  string
	newRunIDs   []string
	touched     bool
}

func newBucketAccumulator(pipelineID string, first eusocia.RunDiagnostic, key bucketKey) *bucketAccumulator {
	pid := first.PipelineID
	if pid == "" {
		pid = pipelineID
	}
	start := runStartString(first)
	return &bucketAccumulator{
		summary: eusocia.RollupSummary{
			PipelineID:       pid,
			SemanticPlanHash: key.planHash,
			ConfigVersion:    first.ConfigVersion,
			EnvFingerprint:   key.envFingerprint,
			Environment:      cloneEnvironment(first.Environment),
			FirstRunAt:       start,
			LastRunAt:        start,
		},
		steps: map[string]*stepAccumulator{},
	}
}

func (acc *bucketAccumulator) stepFor(kind string) *stepAccumulator {
	if acc.steps == nil {
		acc.steps = map[string]*stepAccumulator{}
	}
	s, ok := acc.steps[kind]
	if !ok {
		s = &stepAccumulator{rollup: eusocia.StepRollup{Kind: kind}}
		acc.steps[kind] = s
	}
	return s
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

// finalize computes duration stats and, for touched buckets, the updated
// FoldedRunIDsDigest: SHA-256 over the previous digest (when any) and
// the sorted newly folded run IDs (just the IDs for a first fold).
func (acc *bucketAccumulator) finalize(key bucketKey) {
	acc.summary.EnvFingerprint = key.envFingerprint
	acc.summary.TotalDuration = acc.total.result()
	if len(acc.steps) == 0 {
		acc.summary.Steps = nil
	} else {
		steps := make(map[string]eusocia.StepRollup, len(acc.steps))
		for kind, s := range acc.steps {
			r := s.rollup
			r.Kind = kind
			r.Duration = s.duration.result()
			steps[kind] = r
		}
		acc.summary.Steps = steps
	}
	if acc.touched {
		ids := make([]string, len(acc.newRunIDs))
		copy(ids, acc.newRunIDs)
		sort.Strings(ids)
		joined := strings.Join(ids, "\n")
		if acc.prevDigest == "" {
			acc.summary.FoldedRunIDsDigest = sha256Hex(joined)
		} else {
			acc.summary.FoldedRunIDsDigest = sha256Hex(acc.prevDigest + "\n" + joined)
		}
	}
}

func (acc *bucketAccumulator) toRollupFile() rollupFile {
	f := rollupFile{RollupSummary: cloneRollupSummary(acc.summary)}
	f.TotalSamples = acc.total.exactSamples()
	if len(acc.steps) > 0 {
		samples := map[string][]int64{}
		for kind, s := range acc.steps {
			if vs := s.duration.exactSamples(); len(vs) > 0 {
				samples[kind] = vs
			}
		}
		if len(samples) > 0 {
			f.StepSamples = samples
		}
	}
	return f
}

func (s *Store) loadBucketsLocked(pipelineID string) (map[bucketKey]*bucketAccumulator, error) {
	entries, err := s.loadRollupsLocked(pipelineID)
	if err != nil {
		return nil, err
	}
	buckets := map[bucketKey]*bucketAccumulator{}
	for _, e := range entries {
		key := bucketKeyForRollup(e.summary)
		acc := buckets[key]
		if acc == nil {
			acc = &bucketAccumulator{
				summary: eusocia.RollupSummary{
					PipelineID:       e.summary.PipelineID,
					SemanticPlanHash: key.planHash,
					ConfigVersion:    e.summary.ConfigVersion,
					EnvFingerprint:   key.envFingerprint,
					Environment:      cloneEnvironment(e.summary.Environment),
					FirstRunAt:       e.summary.FirstRunAt,
					LastRunAt:        e.summary.LastRunAt,
				},
				steps: map[string]*stepAccumulator{},
			}
			buckets[key] = acc
		}
		acc.foldExisting(e)
	}
	return buckets, nil
}

func (s *Store) rollupPathFor(pipelineID string, key bucketKey) string {
	name := planShort(key.planHash) + "-" + safeSegment(key.envFingerprint, "noenv") + ".json"
	return filepath.Join(s.rollupsDirFor(pipelineID), name)
}

// writeTouchedBucketsLocked writes every touched bucket and removes any
// superseded source files for those buckets.
func (s *Store) writeTouchedBucketsLocked(pipelineID string, buckets map[bucketKey]*bucketAccumulator, touched map[bucketKey]*bucketAccumulator) error {
	if err := os.MkdirAll(s.rollupsDirFor(pipelineID), 0o755); err != nil {
		return fmt.Errorf("history: create rollups dir: %w", err)
	}
	// Deterministic write order.
	keys := make([]bucketKey, 0, len(touched))
	for k := range touched {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].planHash != keys[j].planHash {
			return keys[i].planHash < keys[j].planHash
		}
		return keys[i].envFingerprint < keys[j].envFingerprint
	})

	// Detect filename collisions between distinct buckets (same
	// plan short + env fingerprint). Disambiguate with a digest suffix.
	paths := map[bucketKey]string{}
	byPath := map[string][]bucketKey{}
	for _, k := range keys {
		p := s.rollupPathFor(pipelineID, k)
		paths[k] = p
		byPath[p] = append(byPath[p], k)
	}
	// Also treat an untouched existing file at a target path as a
	// collision when it belongs to a different bucket.
	for k, p := range paths {
		for otherKey, acc := range buckets {
			if otherKey == k {
				continue
			}
			if touched[otherKey] != nil {
				continue
			}
			for _, src := range acc.sourcePaths {
				if src == p {
					byPath[p] = append(byPath[p], k, otherKey)
				}
			}
		}
	}
	for _, group := range byPath {
		if len(group) < 2 {
			continue
		}
		seen := map[bucketKey]bool{}
		for _, k := range group {
			if seen[k] {
				continue
			}
			seen[k] = true
			if touched[k] == nil {
				continue
			}
			suffix := shortHashSegment(sha256Hex(k.planHash+"|"+k.envFingerprint), 8, "bucket")
			p := paths[k]
			paths[k] = strings.TrimSuffix(p, ".json") + "-" + suffix + ".json"
		}
	}

	for _, k := range keys {
		acc := touched[k]
		acc.finalize(k)
		path := paths[k]
		if err := writeJSONAtomic(path, acc.toRollupFile()); err != nil {
			return fmt.Errorf("history: write rollup %s: %w", path, err)
		}
		for _, src := range acc.sourcePaths {
			if src != path {
				if err := os.Remove(src); err != nil && !os.IsNotExist(err) {
					return fmt.Errorf("history: delete superseded rollup %s: %w", src, err)
				}
			}
		}
	}
	return nil
}

func sortedBucketKeys(buckets map[bucketKey]*bucketAccumulator) []bucketKey {
	keys := make([]bucketKey, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].planHash != keys[j].planHash {
			return keys[i].planHash < keys[j].planHash
		}
		if keys[i].envFingerprint != keys[j].envFingerprint {
			return keys[i].envFingerprint < keys[j].envFingerprint
		}
		return false
	})
	return keys
}
