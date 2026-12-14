package history

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	eusocia "github.com/odvcencio/eusocia"
)

// BackendKind selects the persistence engine used by Store.
type BackendKind string

const (
	// BackendCorkscrew uses embedded m31labs.dev/corkscrewdb with atomic inbox
	// batching, HLC point-in-time history, and hybrid BM25F + EOS-Omni search.
	BackendCorkscrew BackendKind = "corkscrew"
	// BackendJSON uses flat atomic JSON files under runs/, rollups/, and sunset/.
	BackendJSON BackendKind = "json"
)

// NewStoreWithBackend opens a history store at rootDir using the requested
// backend (empty defaults to BackendCorkscrew).
func NewStoreWithBackend(rootDir string, backend BackendKind) (*Store, error) {
	if backend == "" {
		backend = BackendCorkscrew
	}
	switch backend {
	case BackendCorkscrew, BackendJSON:
		return newBaseStore(rootDir, backend)
	default:
		return nil, fmt.Errorf("history: unknown backend %q (want corkscrew or json)", backend)
	}
}

// NewJSONStore opens a Store backed by the legacy flat-JSON layout.
func NewJSONStore(rootDir string) (*Store, error) {
	return NewStoreWithBackend(rootDir, BackendJSON)
}

func (s *Store) effectiveBackend() BackendKind {
	if s == nil || s.backend == "" || s.backend == BackendCorkscrew {
		return BackendCorkscrew
	}
	return s.backend
}

// Backend reports the configured storage backend of s.
func (s *Store) Backend() BackendKind {
	if s == nil {
		return BackendCorkscrew
	}
	return s.effectiveBackend()
}

// Close releases any in-process resources held by the store and flushes any
// pending inbox batches when using CorkscrewDB.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	if s.effectiveBackend() == BackendCorkscrew {
		_, err := s.Flush()
		return err
	}
	return nil
}

// Flush drains all pending durable inbox operations into CorkscrewDB. It is a
// no-op on the JSON backend.
func (s *Store) Flush() (int, error) {
	if s == nil {
		return 0, fmt.Errorf("history: nil store")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.effectiveBackend() != BackendCorkscrew {
		return 0, nil
	}
	return s.corkFlushLocked()
}

// SearchQuery configures hybrid lexical/semantic search across history records.
type SearchQuery struct {
	Query          string
	PipelineID     string
	EnvFingerprint string
	Kind           string
	Limit          int
}

// SearchHit is one ranked match returned by Store.Search.
type SearchHit struct {
	ID             string            `json:"id"`
	Kind           string            `json:"kind"`
	PipelineID     string            `json:"pipeline_id,omitempty"`
	RunID          string            `json:"run_id,omitempty"`
	EnvFingerprint string            `json:"env_fingerprint,omitempty"`
	PlanHash       string            `json:"semantic_plan_hash,omitempty"`
	Status         string            `json:"status,omitempty"`
	Score          float32           `json:"score"`
	Summary        string            `json:"summary"`
	Metadata       map[string]string `json:"metadata,omitempty"`
}

// CompareOptions configures cohort regression comparison across two plan hashes,
// config versions, or environment fingerprints.
type CompareOptions struct {
	PipelineID string
	FromPlan   string
	ToPlan     string
	FromEnv    string
	ToEnv      string
}

// CohortStats summarizes one cohort of runs in CompareReport.
type CohortStats struct {
	Label       string  `json:"label"`
	Runs        int     `json:"runs"`
	Success     int     `json:"success"`
	Failed      int     `json:"failed"`
	SuccessRate float64 `json:"success_rate"`
	P50MS       int64   `json:"p50_ms"`
	P95MS       int64   `json:"p95_ms"`
}

// StepDelta summarizes per-step median latency and pass-rate changes between
// two cohorts.
type StepDelta struct {
	StepKey         string  `json:"step_key"`
	FromCount       int     `json:"from_count"`
	ToCount         int     `json:"to_count"`
	FromP50MS       int64   `json:"from_p50_ms"`
	ToP50MS         int64   `json:"to_p50_ms"`
	LatencyDeltaPct float64 `json:"latency_delta_pct"`
	FromPassRate    float64 `json:"from_pass_rate"`
	ToPassRate      float64 `json:"to_pass_rate"`
	PassRateDeltaPP float64 `json:"pass_rate_delta_pp"`
}

// CompareReport contrasts two historical cohorts.
type CompareReport struct {
	PipelineID      string      `json:"pipeline_id"`
	Dimension       string      `json:"dimension"`
	From            CohortStats `json:"from"`
	To              CohortStats `json:"to"`
	SuccessDeltaPP  float64     `json:"success_delta_pp"`
	P50DeltaPct     float64     `json:"p50_delta_pct"`
	P95DeltaPct     float64     `json:"p95_delta_pct"`
	StepDeltas      []StepDelta `json:"step_deltas,omitempty"`
	SmallSampleWarn bool        `json:"small_sample_warn,omitempty"`
}

// ResolutionRecord captures an operator or agent verified fix paired with a
// failure pattern.
type ResolutionRecord struct {
	ID               string   `json:"id"`
	PipelineID       string   `json:"pipeline_id"`
	FailureSignature string   `json:"failure_signature,omitempty"`
	Diagnostic       string   `json:"diagnostic"`
	FixCommit        string   `json:"fix_commit,omitempty"`
	ChangedDecls     []string `json:"changed_decls,omitempty"`
	SuccessfulRunID  string   `json:"successful_run_id,omitempty"`
	EnvFingerprint   string   `json:"env_fingerprint,omitempty"`
	Explanation      string   `json:"explanation"`
	CreatedAt        string   `json:"created_at"`
}

// QueryAt returns a historical QueryResult as of commit time (CorkscrewDB HLC)
// or event start time <= at (JSON backend fallback).
func (s *Store) QueryAt(filter QueryFilter, at time.Time) (QueryResult, error) {
	if s == nil {
		return QueryResult{}, fmt.Errorf("history: nil store")
	}
	if at.IsZero() {
		return s.Query(filter)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.effectiveBackend() == BackendCorkscrew {
		ts := at.UTC()
		return s.corkQueryLocked(filter, &ts)
	}

	runs, err := s.loadRunsLocked(filter.PipelineID)
	if err != nil {
		return QueryResult{}, err
	}
	var filtered []runEntry
	for _, r := range runs {
		if t, ok := parseTimeString(runStartString(r.diag)); ok && !t.After(at) {
			filtered = append(filtered, r)
		}
	}
	return buildQueryResult(filter, filtered, nil, nil), nil
}

// Search executes hybrid lexical + semantic retrieval across recorded failures,
// resolutions, sunsets, and runs.
func (s *Store) Search(q SearchQuery) ([]SearchHit, error) {
	if s == nil {
		return nil, fmt.Errorf("history: nil store")
	}
	if q.Limit <= 0 {
		q.Limit = 10
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.effectiveBackend() == BackendCorkscrew {
		return s.corkSearchLocked(q)
	}

	runs, err := s.loadRunsLocked(q.PipelineID)
	if err != nil {
		return nil, err
	}
	needle := strings.ToLower(strings.TrimSpace(q.Query))
	var hits []SearchHit
	for _, e := range runs {
		if q.EnvFingerprint != "" && effectiveFingerprint(e.diag.Environment) != q.EnvFingerprint {
			continue
		}
		summary := buildRunSearchSummary(e.diag)
		if needle != "" && !strings.Contains(strings.ToLower(summary+" "+e.diag.PipelineID+" "+e.diag.RunID+" "+e.diag.Status), needle) {
			continue
		}
		hits = append(hits, SearchHit{
			ID:             "run/" + e.diag.RunID,
			Kind:           "run",
			PipelineID:     e.diag.PipelineID,
			RunID:          e.diag.RunID,
			EnvFingerprint: effectiveFingerprint(e.diag.Environment),
			PlanHash:       e.diag.SemanticPlanHash,
			Status:         e.diag.Status,
			Score:          1,
			Summary:        summary,
		})
		if len(hits) >= q.Limit {
			break
		}
	}
	return hits, nil
}

// Compare contrasts two historical cohorts selected by plan/config version OR
// environment fingerprint over one consistent snapshot of history.
func (s *Store) Compare(opts CompareOptions) (CompareReport, error) {
	if s == nil {
		return CompareReport{}, fmt.Errorf("history: nil store")
	}
	byPlan := opts.FromPlan != "" || opts.ToPlan != ""
	byEnv := opts.FromEnv != "" || opts.ToEnv != ""
	if !byPlan && !byEnv {
		return CompareReport{}, fmt.Errorf("history: compare requires --from-plan/--to-plan or --from-env/--to-env")
	}
	if byPlan && byEnv {
		return CompareReport{}, fmt.Errorf("history: compare either plans or environments, not both at once")
	}
	if byPlan && (opts.FromPlan == "" || opts.ToPlan == "") {
		return CompareReport{}, fmt.Errorf("history: compare requires both FromPlan and ToPlan")
	}
	if byEnv && (opts.FromEnv == "" || opts.ToEnv == "") {
		return CompareReport{}, fmt.Errorf("history: compare requires both FromEnv and ToEnv")
	}

	res, err := s.Query(QueryFilter{PipelineID: opts.PipelineID})
	if err != nil {
		return CompareReport{}, err
	}

	var fromRuns, toRuns []eusocia.RunDiagnostic
	var dim, fromLabel, toLabel string
	if byPlan {
		dim = "plan"
		fromLabel = opts.FromPlan
		toLabel = opts.ToPlan
		for _, r := range res.DetailedRuns {
			if opts.FromEnv != "" && effectiveFingerprint(r.Environment) != opts.FromEnv {
				continue
			}
			if r.SemanticPlanHash == opts.FromPlan || r.ConfigVersion == opts.FromPlan {
				fromRuns = append(fromRuns, r)
			} else if r.SemanticPlanHash == opts.ToPlan || r.ConfigVersion == opts.ToPlan {
				toRuns = append(toRuns, r)
			}
		}
	} else {
		dim = "environment"
		fromLabel = opts.FromEnv
		toLabel = opts.ToEnv
		for _, r := range res.DetailedRuns {
			if opts.FromPlan != "" && r.SemanticPlanHash != opts.FromPlan && r.ConfigVersion != opts.FromPlan {
				continue
			}
			fp := effectiveFingerprint(r.Environment)
			if fp == opts.FromEnv {
				fromRuns = append(fromRuns, r)
			} else if fp == opts.ToEnv {
				toRuns = append(toRuns, r)
			}
		}
	}

	fromCohort := buildCohortStats(fromLabel, fromRuns)
	toCohort := buildCohortStats(toLabel, toRuns)
	rep := CompareReport{
		PipelineID:      opts.PipelineID,
		Dimension:       dim,
		From:            fromCohort,
		To:              toCohort,
		SuccessDeltaPP:  (toCohort.SuccessRate - fromCohort.SuccessRate) * 100.0,
		P50DeltaPct:     pctDelta(fromCohort.P50MS, toCohort.P50MS),
		P95DeltaPct:     pctDelta(fromCohort.P95MS, toCohort.P95MS),
		StepDeltas:      computeStepDeltas(fromRuns, toRuns),
		SmallSampleWarn: fromCohort.Runs < 5 || toCohort.Runs < 5,
	}
	return rep, nil
}

func buildCohortStats(label string, runs []eusocia.RunDiagnostic) CohortStats {
	cs := CohortStats{Label: label, Runs: len(runs)}
	samples := make([]int64, 0, len(runs))
	for _, r := range runs {
		samples = append(samples, r.TotalDurationMS)
		switch classifyRunStatus(r.Status) {
		case statusSuccess:
			cs.Success++
		case statusDomainFail, statusInfraFail:
			cs.Failed++
		}
	}
	if cs.Runs > 0 {
		cs.SuccessRate = float64(cs.Success) / float64(cs.Runs)
	}
	ds := statsFromSamples(samples)
	cs.P50MS = ds.P50MS
	cs.P95MS = ds.P95MS
	return cs
}

func computeStepDeltas(fromRuns, toRuns []eusocia.RunDiagnostic) []StepDelta {
	type agg struct {
		samples []int64
		count   int
		pass    int
	}
	collect := func(runs []eusocia.RunDiagnostic) map[string]*agg {
		m := map[string]*agg{}
		for _, r := range runs {
			for _, st := range r.Steps {
				key := st.NodeID
				if key == "" {
					key = st.Kind
				}
				a := m[key]
				if a == nil {
					a = &agg{}
					m[key] = a
				}
				a.count++
				if classifyStepStatus(st.Status) == stepPass {
					a.pass++
				}
				a.samples = append(a.samples, st.DurationMS)
			}
		}
		return m
	}
	mFrom := collect(fromRuns)
	mTo := collect(toRuns)
	seen := map[string]bool{}
	var keys []string
	for k := range mFrom {
		seen[k] = true
		keys = append(keys, k)
	}
	for k := range mTo {
		if !seen[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	out := make([]StepDelta, 0, len(keys))
	for _, k := range keys {
		af := mFrom[k]
		at := mTo[k]
		sd := StepDelta{StepKey: k}
		if af != nil {
			sd.FromCount = af.count
			if af.count > 0 {
				sd.FromPassRate = float64(af.pass) / float64(af.count)
			}
			sd.FromP50MS = statsFromSamples(af.samples).P50MS
		}
		if at != nil {
			sd.ToCount = at.count
			if at.count > 0 {
				sd.ToPassRate = float64(at.pass) / float64(at.count)
			}
			sd.ToP50MS = statsFromSamples(at.samples).P50MS
		}
		sd.LatencyDeltaPct = pctDelta(sd.FromP50MS, sd.ToP50MS)
		sd.PassRateDeltaPP = (sd.ToPassRate - sd.FromPassRate) * 100.0
		out = append(out, sd)
	}
	return out
}

func pctDelta(before, after int64) float64 {
	if before <= 0 {
		if after <= 0 {
			return 0
		}
		return 100
	}
	return math.Round((float64(after-before)/float64(before))*1000.0) / 10.0
}

// RecordResolution persists a verified fix resolution paired with a failure diagnostic.
func (s *Store) RecordResolution(rec ResolutionRecord) (ResolutionRecord, error) {
	if s == nil {
		return ResolutionRecord{}, fmt.Errorf("history: nil store")
	}
	if strings.TrimSpace(rec.PipelineID) == "" || strings.TrimSpace(rec.Diagnostic) == "" {
		return ResolutionRecord{}, fmt.Errorf("history: RecordResolution requires pipeline_id and diagnostic")
	}
	if rec.ID == "" {
		rec.ID = "res-" + sha256Hex(rec.PipelineID + "|" + rec.Diagnostic + "|" + rec.FixCommit + "|" + time.Now().UTC().Format(time.RFC3339Nano))[:16]
	}
	if rec.CreatedAt == "" {
		rec.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.effectiveBackend() == BackendCorkscrew {
		return s.corkRecordResolutionLocked(rec)
	}
	return rec, nil
}

// RecallResolutions retrieves prior verified resolutions matching query.
func (s *Store) RecallResolutions(pipelineID, query string, limit int) ([]ResolutionRecord, error) {
	if s == nil {
		return nil, fmt.Errorf("history: nil store")
	}
	if limit <= 0 {
		limit = 5
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.effectiveBackend() == BackendCorkscrew {
		return s.corkRecallResolutionsLocked(pipelineID, query, limit)
	}
	return nil, nil
}
