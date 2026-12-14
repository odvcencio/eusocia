package history

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	eusocia "github.com/odvcencio/eusocia"
)

// SunsetOptions controls a Sunset operation. ArchiveMode defaults to
// eusocia.ArchiveHash when empty. Now defaults to time.Now() when zero.
type SunsetOptions struct {
	PipelineID  string
	SourcePath  string
	Reason      string
	ReplacedBy  string
	ArchiveMode eusocia.ArchiveSourceMode
	PruneSource bool
	Now         time.Time
}

// SunsetReport describes one Sunset operation.
//
// RunsFolded is the number of detailed runs folded into the tombstone
// by this operation (runs already compacted into hot rollups are
// included in Record.TotalRuns via those rollups). BytesReclaimed is
// the total size of the detailed run and hot rollup files deleted,
// plus the source file size when it was pruned; the sunset tombstone
// itself is retained history and is not subtracted.
type SunsetReport struct {
	Record         eusocia.SunsetRecord
	RunsFolded     int
	BytesReclaimed int64
	SourcePruned   bool
}

// rollupSamples holds exact samples for one rollup inside a sunset
// file, parallel to SunsetRecord.Rollups by index.
type rollupSamples struct {
	SemanticPlanHash string             `json:"semantic_plan_hash"`
	EnvFingerprint   string             `json:"env_fingerprint"`
	ConfigVersion    string             `json:"config_version,omitempty"`
	TotalSamples     []int64            `json:"total_samples,omitempty"`
	StepSamples      map[string][]int64 `json:"step_samples,omitempty"`
}

// sunsetFile is the on-disk tombstone format: a SunsetRecord plus exact
// samples per rollup (ignored by readers unmarshalling straight into
// eusocia.SunsetRecord), so queries after sunset remain exact.
type sunsetFile struct {
	eusocia.SunsetRecord
	RollupSamples []rollupSamples `json:"rollup_samples,omitempty"`
}

// Sunset retires a pipeline configuration while preserving 100% of its
// run history in queryable form.
//
// It reads SourcePath when present (recording its SHA-256 as
// "sha256:<hex>" and archiving per ArchiveMode), folds every detailed
// run plus every existing hot rollup for PipelineID into the
// tombstone's Rollups, deletes all per-run and hot rollup files for the
// pipeline, writes sunset/<safe_pipeline>-<short_digest>.json, and —
// when PruneSource is set — removes the old source file.
func (s *Store) Sunset(opts SunsetOptions) (SunsetReport, error) {
	if s == nil {
		return SunsetReport{}, fmt.Errorf("history: nil store")
	}
	if strings.TrimSpace(opts.PipelineID) == "" {
		return SunsetReport{}, fmt.Errorf("history: Sunset requires a pipeline_id")
	}
	mode := opts.ArchiveMode
	if mode == "" {
		mode = eusocia.ArchiveHash
	}
	switch mode {
	case eusocia.ArchiveHash, eusocia.ArchiveCompressed, eusocia.ArchiveFull:
	default:
		return SunsetReport{}, fmt.Errorf("history: unknown archive mode %q", string(mode))
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	sunsetAt := formatTime(now)

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.effectiveBackend() == BackendCorkscrew {
		return s.corkSunsetLocked(opts, mode, sunsetAt)
	}

	// Read the source first: pruning must never happen before the
	// archive copy is secured in the tombstone below.
	var sourceContent []byte
	sourceRead := false
	var sourceSize int64
	if opts.SourcePath != "" {
		data, err := os.ReadFile(opts.SourcePath)
		if err == nil {
			sourceContent = data
			sourceRead = true
			sourceSize = int64(len(data))
		} else if !os.IsNotExist(err) {
			return SunsetReport{}, fmt.Errorf("history: read source %s: %w", opts.SourcePath, err)
		}
		// A missing source file is not fatal: sunset proceeds from
		// recorded history (digest falls back to the latest run).
	}

	runs, err := s.loadRunsLocked(opts.PipelineID)
	if err != nil {
		return SunsetReport{}, err
	}
	buckets, err := s.loadBucketsLocked(opts.PipelineID)
	if err != nil {
		return SunsetReport{}, err
	}

	var bytesReclaimed int64
	for _, e := range runs {
		bytesReclaimed += e.size
	}
	// Existing hot rollup files (all of them are deleted below).
	hotRollups, err := s.loadRollupsLocked(opts.PipelineID)
	if err != nil {
		return SunsetReport{}, err
	}
	for _, e := range hotRollups {
		bytesReclaimed += e.size
	}

	for _, e := range runs {
		key := bucketKeyForRun(e.diag)
		acc := buckets[key]
		if acc == nil {
			acc = newBucketAccumulator(opts.PipelineID, e.diag, key)
			buckets[key] = acc
		}
		acc.foldRun(e.diag, e.path)
	}

	keys := sortedBucketKeys(buckets)
	rollups := make([]eusocia.RollupSummary, 0, len(keys))
	samples := make([]rollupSamples, 0, len(keys))
	totalRuns := 0
	for _, k := range keys {
		acc := buckets[k]
		acc.finalize(k)
		summary := cloneRollupSummary(acc.summary)
		rollups = append(rollups, summary)
		totalRuns += summary.RunCount
		rs := rollupSamples{
			SemanticPlanHash: k.planHash,
			EnvFingerprint:   k.envFingerprint,
			ConfigVersion:    summary.ConfigVersion,
			TotalSamples:     acc.total.exactSamples(),
		}
		if len(acc.steps) > 0 {
			stepSamples := map[string][]int64{}
			for kind, st := range acc.steps {
				if vs := st.duration.exactSamples(); len(vs) > 0 {
					stepSamples[kind] = vs
				}
			}
			if len(stepSamples) > 0 {
				rs.StepSamples = stepSamples
			}
		}
		samples = append(samples, rs)
	}

	// Derive plan hash / config version / digest fallback from the
	// newest recorded run, then rollups, then the index.
	planHash, configVersion, runDigest := latestRunMeta(runs)
	if planHash == "" && len(rollups) > 0 {
		planHash = rollups[len(rollups)-1].SemanticPlanHash
	}
	if configVersion == "" && len(rollups) > 0 {
		configVersion = rollups[len(rollups)-1].ConfigVersion
	}
	idx, err := s.loadIndexLocked()
	if err != nil {
		return SunsetReport{}, err
	}
	safe := safeSegment(opts.PipelineID, "unknown")
	if pip, ok := idx.Pipelines[safe]; ok && pip != nil {
		if planHash == "" {
			planHash = pip.SemanticPlanHash
		}
	}

	sourceDigest := ""
	if sourceRead {
		sum := sha256.Sum256(sourceContent)
		sourceDigest = "sha256:" + hex.EncodeToString(sum[:])
	} else if runDigest != "" {
		sourceDigest = runDigest
	}

	record := eusocia.SunsetRecord{
		PipelineID:    opts.PipelineID,
		SourcePath:    opts.SourcePath,
		ConfigVersion: configVersion,
		SourceDigest:  sourceDigest,
		SunsetAt:      sunsetAt,
		Reason:        opts.Reason,
		ReplacedBy:    opts.ReplacedBy,
		ArchiveMode:   mode,
		TotalRuns:     totalRuns,
		Rollups:       rollups,
	}
	if sourceRead {
		switch mode {
		case eusocia.ArchiveCompressed:
			encoded, err := gzipBase64(sourceContent)
			if err != nil {
				return SunsetReport{}, fmt.Errorf("history: archive source: %w", err)
			}
			record.SourceGzipBase64 = encoded
		case eusocia.ArchiveFull:
			record.SourceText = string(sourceContent)
		case eusocia.ArchiveHash:
			// Digest only.
		}
	}
	if planHash != "" {
		record.SemanticPlanHash = planHash
	}

	// Tombstone filename: source digest short form when available,
	// otherwise a digest of the sunset event itself.
	digestBasis := strings.TrimPrefix(sourceDigest, "sha256:")
	if digestBasis == "" {
		digestBasis = sha256Hex(fmt.Sprintf("%s|%s|%d|%s", opts.PipelineID, sunsetAt, totalRuns, opts.Reason))
	}
	shortDigest := shortHashSegment(digestBasis, 12, "sunset")
	sunsetPath := filepath.Join(s.sunsetDir(), safe+"-"+shortDigest+".json")

	file := sunsetFile{SunsetRecord: record, RollupSamples: samples}
	if err := os.MkdirAll(s.sunsetDir(), 0o755); err != nil {
		return SunsetReport{}, fmt.Errorf("history: create sunset dir: %w", err)
	}
	if err := writeJSONAtomic(sunsetPath, file); err != nil {
		return SunsetReport{}, fmt.Errorf("history: write sunset %s: %w", sunsetPath, err)
	}

	// The tombstone is durable; now delete the hot tier.
	for _, e := range runs {
		if err := os.Remove(e.path); err != nil && !os.IsNotExist(err) {
			return SunsetReport{}, fmt.Errorf("history: delete run %s: %w", e.path, err)
		}
	}
	for _, e := range hotRollups {
		if err := os.Remove(e.path); err != nil && !os.IsNotExist(err) {
			return SunsetReport{}, fmt.Errorf("history: delete rollup %s: %w", e.path, err)
		}
	}

	// Update the index sunset digest.
	pip := idx.Pipelines[safe]
	if pip == nil {
		pip = &pipelineIndex{}
		idx.Pipelines[safe] = pip
	}
	if sourceDigest != "" {
		pip.SunsetDigest = sourceDigest
		idx.SunsetDigest = sourceDigest
	} else {
		pip.SunsetDigest = "sha256:" + digestBasis
		idx.SunsetDigest = pip.SunsetDigest
	}
	if record.SemanticPlanHash != "" {
		pip.SemanticPlanHash = record.SemanticPlanHash
		idx.SemanticPlanHash = record.SemanticPlanHash
	}
	if err := s.saveIndexLocked(idx); err != nil {
		return SunsetReport{}, err
	}

	report := SunsetReport{
		Record:         record,
		RunsFolded:     len(runs),
		BytesReclaimed: bytesReclaimed,
	}
	if opts.PruneSource && opts.SourcePath != "" && sourceRead {
		if err := os.Remove(opts.SourcePath); err != nil {
			if os.IsNotExist(err) {
				report.SourcePruned = false
			} else {
				return report, fmt.Errorf("history: prune source %s: %w", opts.SourcePath, err)
			}
		} else {
			report.SourcePruned = true
			report.BytesReclaimed += sourceSize
		}
	}
	return report, nil
}

func latestRunMeta(runs []runEntry) (planHash, configVersion, sourceDigest string) {
	// runs are sorted ascending by run number; scan newest first.
	for i := len(runs) - 1; i >= 0; i-- {
		d := runs[i].diag
		if planHash == "" {
			planHash = d.SemanticPlanHash
		}
		if configVersion == "" {
			configVersion = d.ConfigVersion
		}
		if sourceDigest == "" {
			sourceDigest = d.SourceDigest
		}
		if planHash != "" && configVersion != "" && sourceDigest != "" {
			break
		}
	}
	return planHash, configVersion, sourceDigest
}

func gzipBase64(content []byte) (string, error) {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(content); err != nil {
		return "", err
	}
	if err := gw.Close(); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}
