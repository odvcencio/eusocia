package history

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"m31labs.dev/corkscrewdb"
)

const (
	corkRecordsColl = "records"
	corkSearchColl  = "search"
	maxCorkScan     = 100000
	corkLockTimeout = 8 * time.Second
)

var ErrScanTruncated = errors.New("history: corkscrew scan truncated at maxCorkScan")

var recordsDummyVec = []float32{1, 0}

type nonClosingProvider struct {
	inner corkscrewdb.EmbeddingProvider
}

func (p nonClosingProvider) Encode(text string) ([]float32, error) { return p.inner.Encode(text) }
func (p nonClosingProvider) EncodeBatch(texts []string) ([][]float32, error) {
	return p.inner.EncodeBatch(texts)
}
func (p nonClosingProvider) Dim() int     { return p.inner.Dim() }
func (p nonClosingProvider) Close() error { return nil }
func (p nonClosingProvider) ProviderID() string {
	if ip, ok := p.inner.(interface{ ProviderID() string }); ok {
		return ip.ProviderID()
	}
	return "default"
}

func (p nonClosingProvider) Deterministic() bool {
	if dp, ok := p.inner.(interface{ Deterministic() bool }); ok {
		return dp.Deterministic()
	}
	return false
}

var (
	sharedProviderOnce sync.Once
	sharedProviderInst corkscrewdb.EmbeddingProvider
	sharedProviderErr  error
)

func sharedOmniProvider() (corkscrewdb.EmbeddingProvider, error) {
	sharedProviderOnce.Do(func() {
		p, err := corkscrewdb.OpenDefaultOmniProvider()
		if err != nil {
			sharedProviderErr = fmt.Errorf("history: open default omni provider: %w", err)
			return
		}
		sharedProviderInst = nonClosingProvider{inner: p}
	})
	return sharedProviderInst, sharedProviderErr
}

func (s *Store) corkDir() string { return filepath.Join(s.rootDir, "corkscrew") }

func (s *Store) corkExists() bool {
	_, err := os.Stat(filepath.Join(s.corkDir(), "manifest.json"))
	return err == nil
}

func (s *Store) openCorkRW() (*corkscrewdb.DB, error) {
	prov, err := sharedOmniProvider()
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(corkLockTimeout)
	for attempt := 0; ; attempt++ {
		db, err := corkscrewdb.Open(s.corkDir(),
			corkscrewdb.WithProvider(prov),
			corkscrewdb.WithWALSyncMode(corkscrewdb.WALSyncOnRotate),
		)
		if err == nil {
			return db, nil
		}
		if !errors.Is(err, corkscrewdb.ErrDatabaseLocked) || time.Now().After(deadline) {
			return nil, fmt.Errorf("history: open corkscrewdb rw: %w", err)
		}
		wait := time.Duration(3+attempt%12+rand.Intn(8)) * time.Millisecond
		time.Sleep(wait)
	}
}

func (s *Store) openCorkRO() (*corkscrewdb.DB, error) {
	prov, err := sharedOmniProvider()
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(corkLockTimeout)
	for attempt := 0; ; attempt++ {
		db, err := corkscrewdb.OpenReadOnly(s.corkDir(), corkscrewdb.WithProvider(prov))
		if err == nil {
			return db, nil
		}
		if !errors.Is(err, corkscrewdb.ErrDatabaseLocked) || time.Now().After(deadline) {
			return nil, fmt.Errorf("history: open corkscrewdb ro: %w", err)
		}
		wait := time.Duration(3+attempt%12+rand.Intn(8)) * time.Millisecond
		time.Sleep(wait)
	}
}

func ensureCorkCollectionsRW(db *corkscrewdb.DB) (*corkscrewdb.Collection, *corkscrewdb.Collection, error) {
	rec := db.Collection(corkRecordsColl, corkscrewdb.WithoutRawStore())
	if err := rec.Err(); err != nil {
		return nil, nil, fmt.Errorf("history: records collection: %w", err)
	}
	srch := db.Collection(corkSearchColl, corkscrewdb.WithAutoBM25(), corkscrewdb.WithEosOmniDefaults())
	if err := srch.Err(); err != nil {
		return nil, nil, fmt.Errorf("history: search collection: %w", err)
	}
	return rec, srch, nil
}

func openCorkCollectionsRO(db *corkscrewdb.DB) (*corkscrewdb.Collection, *corkscrewdb.Collection, error) {
	rec := db.Collection(corkRecordsColl)
	if err := rec.Err(); err != nil {
		return nil, nil, fmt.Errorf("history: records collection (ro): %w", err)
	}
	srch := db.Collection(corkSearchColl)
	if err := srch.Err(); err != nil {
		return nil, nil, fmt.Errorf("history: search collection (ro): %w", err)
	}
	return rec, srch, nil
}

func (s *Store) hasLegacyFilesLocked() bool {
	for _, root := range []string{s.runsRoot(), s.rollupsRoot(), s.sunsetDir()} {
		found := false
		_ = filepath.WalkDir(root, func(_ string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(d.Name(), ".json") {
				found = true
				return filepath.SkipAll
			}
			return nil
		})
		if found {
			return true
		}
	}
	return false
}

func (s *Store) migrateLegacyJSONIfNeededLocked(db *corkscrewdb.DB, rec, srch *corkscrewdb.Collection) error {
	hist, err := rec.History("meta/migrated")
	if err == nil && len(hist) > 0 && !hist[len(hist)-1].Tombstone {
		return nil
	}
	if !s.hasLegacyFilesLocked() {
		return nil
	}

	idx, err := s.loadIndexLocked()
	if err != nil {
		return err
	}
	runs, err := s.loadRunsLocked("")
	if err != nil {
		return err
	}
	rollups, err := s.loadRollupsLocked("")
	if err != nil {
		return err
	}
	sunsets, err := s.loadSunsetsLocked("")
	if err != nil {
		return err
	}

	// Ensure index NextRunNumber captures legacy files accurately.
	for _, r := range runs {
		safe := safeSegment(r.diag.PipelineID, "unknown")
		pip := idx.Pipelines[safe]
		if pip == nil {
			pip = &pipelineIndex{}
			idx.Pipelines[safe] = pip
		}
		if r.diag.RunNumber+1 > pip.NextRunNumber {
			pip.NextRunNumber = r.diag.RunNumber + 1
		}
		if err := putCorkRun(rec, srch, nil, "", r.diag); err != nil {
			return err
		}
	}
	for _, ro := range rollups {
		key := bucketKeyForRollup(ro.summary)
		rf := rollupFile{RollupSummary: ro.summary, TotalSamples: ro.totalSamples}
		if len(ro.stepSamples) > 0 {
			rf.StepSamples = ro.stepSamples
		}
		if err := putCorkRollup(rec, key, rf); err != nil {
			return err
		}
	}
	for _, su := range sunsets {
		sf := sunsetFile{SunsetRecord: su.record, RollupSamples: su.samples}
		if err := putCorkSunset(rec, srch, nil, sf); err != nil {
			return err
		}
	}
	if err := putCorkIndex(rec, idx); err != nil {
		return err
	}
	return rec.Put("meta/migrated", corkscrewdb.Entry{
		Text:     `{"migrated":true}`,
		Vector:   recordsDummyVec,
		Metadata: map[string]string{"kind": "meta"},
	})
}

func loadCorkIndex(rec *corkscrewdb.Collection) (indexFile, error) {
	idx := indexFile{Pipelines: map[string]*pipelineIndex{}}
	vers, err := rec.History("meta/index")
	if err != nil || len(vers) == 0 {
		return idx, nil
	}
	last := vers[len(vers)-1]
	if last.Tombstone || last.Text == "" {
		return idx, nil
	}
	if err := json.Unmarshal([]byte(last.Text), &idx); err != nil {
		return idx, fmt.Errorf("history: decode corkscrew index: %w", err)
	}
	if idx.Pipelines == nil {
		idx.Pipelines = map[string]*pipelineIndex{}
	}
	return idx, nil
}

func putCorkIndex(rec *corkscrewdb.Collection, idx indexFile) error {
	if idx.Pipelines == nil {
		idx.Pipelines = map[string]*pipelineIndex{}
	}
	data, err := json.Marshal(idx)
	if err != nil {
		return err
	}
	return rec.Put("meta/index", corkscrewdb.Entry{
		Text:     string(data),
		Vector:   recordsDummyVec,
		Metadata: map[string]string{"kind": "meta"},
	})
}

func corkRunDocID(diag eusocia.RunDiagnostic) string {
	return "run/" + safeSegment(diag.PipelineID, "unknown") + "/" + safeSegment(diag.RunID, "run")
}

func corkRollupDocID(pipelineID string, key bucketKey) string {
	return "rollup/" + safeSegment(pipelineID, "unknown") + "/" + sha256Hex(key.planHash + "|" + key.envFingerprint)[:24]
}

func corkSunsetDocID(pipelineID, digest string) string {
	return "sunset/" + safeSegment(pipelineID, "unknown") + "/" + shortHashSegment(strings.TrimPrefix(digest, "sha256:"), 16, "sunset")
}

func putCorkRun(rec, srch *corkscrewdb.Collection, precomputedVec []float32, opID string, diag eusocia.RunDiagnostic) error {
	data, err := json.Marshal(diag)
	if err != nil {
		return err
	}
	fp := effectiveFingerprint(diag.Environment)
	meta := map[string]string{
		"kind":           "run",
		"pipeline":       diag.PipelineID,
		"run_id":         diag.RunID,
		"plan_hash":      diag.SemanticPlanHash,
		"config_version": diag.ConfigVersion,
		"env_fp":         fp,
		"status":         diag.Status,
	}
	if opID != "" {
		meta["op_id"] = opID
	}
	if err := rec.Put(corkRunDocID(diag), corkscrewdb.Entry{
		Text:     string(data),
		Vector:   recordsDummyVec,
		Metadata: meta,
	}); err != nil {
		return err
	}

	if shouldIndexSearchForRun(diag) {
		summary := buildRunSearchSummary(diag)
		vec := precomputedVec
		if len(vec) == 0 && srch != nil {
			if prov, perr := sharedOmniProvider(); perr == nil {
				vec, _ = prov.Encode(summary)
			}
		}
		if len(vec) > 0 && srch != nil {
			smeta := cloneStringMap(meta)
			if smeta == nil {
				smeta = map[string]string{}
			}
			_ = srch.Put(corkRunDocID(diag), corkscrewdb.Entry{
				Text:     summary,
				Vector:   vec,
				Metadata: smeta,
			})
		}
	}
	return nil
}

func shouldIndexSearchForRun(diag eusocia.RunDiagnostic) bool {
	if classifyRunStatus(diag.Status) != statusSuccess {
		return true
	}
	if len(diag.Tags) > 0 {
		return true
	}
	for _, st := range diag.Steps {
		if classifyStepStatus(st.Status) != stepPass {
			return true
		}
	}
	return false
}

func buildRunSearchSummary(diag eusocia.RunDiagnostic) string {
	var parts []string
	parts = append(parts, fmt.Sprintf("pipeline=%s status=%s env=%s", diag.PipelineID, diag.Status, effectiveFingerprint(diag.Environment)))
	if diag.ConfigVersion != "" {
		parts = append(parts, "version="+diag.ConfigVersion)
	}
	if diag.SemanticPlanHash != "" {
		parts = append(parts, "plan="+diag.SemanticPlanHash)
	}
	for _, st := range diag.Steps {
		if classifyStepStatus(st.Status) != stepPass {
			parts = append(parts, fmt.Sprintf("failed_step=%s(%s:%s)", st.NodeID, st.Kind, st.Status))
		}
	}
	for k, v := range diag.Tags {
		parts = append(parts, k+"="+v)
	}
	return strings.Join(parts, " ")
}

func putCorkRollup(rec *corkscrewdb.Collection, key bucketKey, rf rollupFile) error {
	data, err := json.Marshal(rf)
	if err != nil {
		return err
	}
	return rec.Put(corkRollupDocID(rf.PipelineID, key), corkscrewdb.Entry{
		Text:   string(data),
		Vector: recordsDummyVec,
		Metadata: map[string]string{
			"kind":      "rollup",
			"pipeline":  rf.PipelineID,
			"plan_hash": key.planHash,
			"env_fp":    key.envFingerprint,
		},
	})
}

func putCorkSunset(rec, srch *corkscrewdb.Collection, precomputedVec []float32, sf sunsetFile) error {
	data, err := json.Marshal(sf)
	if err != nil {
		return err
	}
	id := corkSunsetDocID(sf.PipelineID, sf.SourceDigest)
	meta := map[string]string{
		"kind":      "sunset",
		"pipeline":  sf.PipelineID,
		"plan_hash": sf.SemanticPlanHash,
	}
	if err := rec.Put(id, corkscrewdb.Entry{
		Text:     string(data),
		Vector:   recordsDummyVec,
		Metadata: meta,
	}); err != nil {
		return err
	}
	summary := fmt.Sprintf("sunset pipeline=%s reason=%s replaced_by=%s", sf.PipelineID, sf.Reason, sf.ReplacedBy)
	vec := precomputedVec
	if len(vec) == 0 && srch != nil {
		if prov, perr := sharedOmniProvider(); perr == nil {
			vec, _ = prov.Encode(summary)
		}
	}
	if len(vec) > 0 && srch != nil {
		_ = srch.Put(id, corkscrewdb.Entry{
			Text:     summary,
			Vector:   vec,
			Metadata: meta,
		})
	}
	return nil
}

func (s *Store) corkRecordRunLocked(diag eusocia.RunDiagnostic) (eusocia.RunDiagnostic, error) {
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

	// Precompute embedding OUTSIDE the CorkscrewDB exclusive lock when indexing search text.
	var searchText string
	var searchVec []float32
	if shouldIndexSearchForRun(diag) {
		searchText = buildRunSearchSummary(diag)
		if prov, perr := sharedOmniProvider(); perr == nil {
			searchVec, _ = prov.Encode(searchText)
		}
	}

	// Stage durable inbox entry atomically BEFORE taking exclusive DB flock.
	opID := newInboxOpID()
	if _, err := s.enqueueInboxOp(inboxOp{
		OpID:       opID,
		Kind:       opRecordRun,
		Run:        &diag,
		SearchText: searchText,
		SearchVec:  searchVec,
	}); err != nil {
		return eusocia.RunDiagnostic{}, err
	}

	// Drain inbox inside short-lived exclusive CorkscrewDB session and return committed RunDiagnostic.
	committed, err := s.drainInboxForRunLocked(opID, &diag)
	if err != nil {
		return eusocia.RunDiagnostic{}, err
	}
	return committed, nil
}

func (s *Store) drainInboxForRunLocked(myOpID string, targetRun *eusocia.RunDiagnostic) (eusocia.RunDiagnostic, error) {
	paths, err := s.listInboxFiles()
	if err != nil {
		return eusocia.RunDiagnostic{}, err
	}
	db, err := s.openCorkRW()
	if err != nil {
		return eusocia.RunDiagnostic{}, err
	}
	closed := false
	defer func() {
		if !closed {
			_ = db.Close()
		}
	}()

	rec, srch, err := ensureCorkCollectionsRW(db)
	if err != nil {
		return eusocia.RunDiagnostic{}, err
	}
	if err := s.migrateLegacyJSONIfNeededLocked(db, rec, srch); err != nil {
		return eusocia.RunDiagnostic{}, err
	}
	idx, err := loadCorkIndex(rec)
	if err != nil {
		return eusocia.RunDiagnostic{}, err
	}

	var committedRun eusocia.RunDiagnostic
	var committedMatch bool
	var donePaths []string

	for _, p := range paths {
		raw, rerr := os.ReadFile(p)
		if rerr != nil {
			if os.IsNotExist(rerr) {
				continue
			}
			return eusocia.RunDiagnostic{}, rerr
		}
		var op inboxOp
		if uerr := json.Unmarshal(raw, &op); uerr != nil {
			// Corrupt inbox file: skip removal or quarantine, continue draining valid entries.
			continue
		}
		switch op.Kind {
		case opRecordRun:
			if op.Run == nil {
				donePaths = append(donePaths, p)
				continue
			}
			d := *op.Run
			safe := safeSegment(d.PipelineID, "unknown")
			pip := idx.Pipelines[safe]
			if pip == nil {
				pip = &pipelineIndex{}
				idx.Pipelines[safe] = pip
			}
			if pip.NextRunNumber == 0 {
				pip.NextRunNumber = 1
			}
			next := pip.NextRunNumber
			d.RunNumber = next
			if strings.TrimSpace(d.RunID) == "" {
				d.RunID = generateRunID(next)
			}
			if err := putCorkRun(rec, srch, op.SearchVec, op.OpID, d); err != nil {
				return eusocia.RunDiagnostic{}, err
			}
			pip.NextRunNumber = next + 1
			if d.SemanticPlanHash != "" {
				pip.SemanticPlanHash = d.SemanticPlanHash
				idx.SemanticPlanHash = d.SemanticPlanHash
			} else {
				idx.SemanticPlanHash = pip.SemanticPlanHash
			}
			idx.NextRunNumber = pip.NextRunNumber
			if (myOpID != "" && op.OpID == myOpID) ||
				(myOpID == "" && targetRun != nil && op.Run.PipelineID == targetRun.PipelineID &&
					(op.Run.RunID == "" || op.Run.RunID == targetRun.RunID) &&
					op.Run.StartedAt == targetRun.StartedAt) {
				committedRun = d
				committedMatch = true
			}
		case opResolution:
			if op.Resolution != nil {
				if err := putCorkResolution(rec, srch, op.SearchVec, *op.Resolution); err != nil {
					return eusocia.RunDiagnostic{}, err
				}
			}
		}
		donePaths = append(donePaths, p)
	}

	if err := putCorkIndex(rec, idx); err != nil {
		return eusocia.RunDiagnostic{}, err
	}
	if !committedMatch && myOpID != "" {
		if hits, herr := rec.SearchVector(recordsDummyVec, 1,
			corkscrewdb.Filter("kind", "run"),
			corkscrewdb.Filter("op_id", myOpID),
		); herr == nil && len(hits) > 0 {
			var found eusocia.RunDiagnostic
			if uerr := json.Unmarshal([]byte(hits[0].Text), &found); uerr == nil {
				committedRun = found
				committedMatch = true
			}
		}
	}
	closed = true
	if err := db.Close(); err != nil {
		return eusocia.RunDiagnostic{}, fmt.Errorf("history: close corkscrewdb: %w", err)
	}
	for _, p := range donePaths {
		_ = os.Remove(p)
	}
	if !committedMatch && targetRun != nil {
		return *targetRun, nil
	}
	return committedRun, nil
}

func (s *Store) corkFlushLocked() (int, error) {
	paths, err := s.listInboxFiles()
	if err != nil {
		return 0, err
	}
	if len(paths) == 0 && (s.corkExists() || !s.hasLegacyFilesLocked()) {
		return 0, nil
	}
	if _, err := s.drainInboxForRunLocked("", nil); err != nil {
		return 0, err
	}
	return len(paths), nil
}

func checkCorkScanLimit(count int) error {
	if count >= maxCorkScan {
		return fmt.Errorf("%w: returned %d records", ErrScanTruncated, count)
	}
	return nil
}

func searchCorkRecords(rec *corkscrewdb.Collection, at *time.Time, filters ...corkscrewdb.FilterOption) ([]corkscrewdb.SearchResult, error) {
	var hits []corkscrewdb.SearchResult
	var err error
	if at != nil {
		hits, err = rec.AtTime(*at).SearchVector(recordsDummyVec, maxCorkScan, filters...)
	} else {
		hits, err = rec.SearchVector(recordsDummyVec, maxCorkScan, filters...)
	}
	if err != nil {
		return nil, err
	}
	if err := checkCorkScanLimit(len(hits)); err != nil {
		return nil, err
	}
	return hits, nil
}

func (s *Store) loadCorkRuns(rec *corkscrewdb.Collection, pipelineID string, at *time.Time) ([]runEntry, error) {
	filters := []corkscrewdb.FilterOption{corkscrewdb.Filter("kind", "run")}
	if pipelineID != "" {
		filters = append(filters, corkscrewdb.Filter("pipeline", pipelineID))
	}
	hits, err := searchCorkRecords(rec, at, filters...)
	if err != nil {
		return nil, err
	}
	runs := make([]runEntry, 0, len(hits))
	for _, h := range hits {
		var diag eusocia.RunDiagnostic
		if err := json.Unmarshal([]byte(h.Text), &diag); err != nil {
			continue
		}
		runs = append(runs, runEntry{
			path: corkRunDocID(diag),
			size: int64(len(h.Text)),
			diag: diag,
		})
	}
	sort.Slice(runs, func(i, j int) bool {
		if runs[i].diag.PipelineID != runs[j].diag.PipelineID {
			return runs[i].diag.PipelineID < runs[j].diag.PipelineID
		}
		if runs[i].diag.RunNumber != runs[j].diag.RunNumber {
			return runs[i].diag.RunNumber < runs[j].diag.RunNumber
		}
		return runs[i].diag.RunID < runs[j].diag.RunID
	})
	return runs, nil
}

func (s *Store) loadCorkRollups(rec *corkscrewdb.Collection, pipelineID string, at *time.Time) ([]rollupEntry, error) {
	filters := []corkscrewdb.FilterOption{corkscrewdb.Filter("kind", "rollup")}
	if pipelineID != "" {
		filters = append(filters, corkscrewdb.Filter("pipeline", pipelineID))
	}
	hits, err := searchCorkRecords(rec, at, filters...)
	if err != nil {
		return nil, err
	}
	rollups := make([]rollupEntry, 0, len(hits))
	for _, h := range hits {
		var rf rollupFile
		if err := json.Unmarshal([]byte(h.Text), &rf); err != nil {
			continue
		}
		rollups = append(rollups, rollupEntry{
			path:         h.ID,
			size:         int64(len(h.Text)),
			summary:      rf.RollupSummary,
			totalSamples: rf.TotalSamples,
			stepSamples:  rf.StepSamples,
		})
	}
	return rollups, nil
}

func (s *Store) loadCorkSunsets(rec *corkscrewdb.Collection, pipelineID string, at *time.Time) ([]sunsetEntry, error) {
	filters := []corkscrewdb.FilterOption{corkscrewdb.Filter("kind", "sunset")}
	if pipelineID != "" {
		filters = append(filters, corkscrewdb.Filter("pipeline", pipelineID))
	}
	hits, err := searchCorkRecords(rec, at, filters...)
	if err != nil {
		return nil, err
	}
	sunsets := make([]sunsetEntry, 0, len(hits))
	for _, h := range hits {
		var sf sunsetFile
		if err := json.Unmarshal([]byte(h.Text), &sf); err != nil {
			continue
		}
		sunsets = append(sunsets, sunsetEntry{
			path:    h.ID,
			record:  sf.SunsetRecord,
			samples: sf.RollupSamples,
		})
	}
	return sunsets, nil
}

func (s *Store) corkQueryLocked(filter QueryFilter, at *time.Time) (QueryResult, error) {
	if _, err := s.corkFlushLocked(); err != nil {
		return QueryResult{}, err
	}
	if !s.corkExists() {
		return buildQueryResult(filter, nil, nil, nil), nil
	}
	db, err := s.openCorkRO()
	if err != nil {
		return QueryResult{}, err
	}
	defer db.Close()

	rec, _, err := openCorkCollectionsRO(db)
	if err != nil {
		return QueryResult{}, err
	}
	runs, err := s.loadCorkRuns(rec, filter.PipelineID, at)
	if err != nil {
		return QueryResult{}, err
	}
	rollups, err := s.loadCorkRollups(rec, filter.PipelineID, at)
	if err != nil {
		return QueryResult{}, err
	}
	var sunsets []sunsetEntry
	if !filter.ExcludeSunset {
		sunsets, err = s.loadCorkSunsets(rec, filter.PipelineID, at)
		if err != nil {
			return QueryResult{}, err
		}
	}
	return buildQueryResult(filter, runs, rollups, sunsets), nil
}

func (s *Store) corkCompactLocked(pipelineID string, policy eusocia.RetentionPolicy, now time.Time) (CompactReport, error) {
	if _, err := s.corkFlushLocked(); err != nil {
		return CompactReport{}, err
	}
	report := CompactReport{PipelineID: pipelineID}
	if !s.corkExists() {
		return report, nil
	}

	db, err := s.openCorkRW()
	if err != nil {
		return CompactReport{}, err
	}
	defer db.Close()

	rec, srch, err := ensureCorkCollectionsRW(db)
	if err != nil {
		return CompactReport{}, err
	}
	runs, err := s.loadCorkRuns(rec, pipelineID, nil)
	if err != nil {
		return CompactReport{}, err
	}
	rollups, err := s.loadCorkRollups(rec, pipelineID, nil)
	if err != nil {
		return CompactReport{}, err
	}

	var beforeBytes int64
	for _, r := range runs {
		beforeBytes += r.size
	}
	for _, ro := range rollups {
		beforeBytes += ro.size
	}
	report.BytesBefore = beforeBytes

	keep := keepSet(runs, policy, now)
	var toCompact []runEntry
	var remainBytes int64
	for i, e := range runs {
		if !keep[i] {
			toCompact = append(toCompact, e)
		} else {
			remainBytes += e.size
		}
	}
	if len(toCompact) == 0 {
		report.BytesAfter = beforeBytes
		return report, nil
	}

	buckets := map[bucketKey]*bucketAccumulator{}
	for _, e := range rollups {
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

	var rollupBytesAfter int64
	for k, acc := range buckets {
		if touched[k] != nil {
			acc.finalize(k)
			rf := acc.toRollupFile()
			raw, _ := json.Marshal(rf)
			rollupBytesAfter += int64(len(raw))
			if err := putCorkRollup(rec, k, rf); err != nil {
				return CompactReport{}, err
			}
		} else {
			rf := acc.toRollupFile()
			raw, _ := json.Marshal(rf)
			rollupBytesAfter += int64(len(raw))
		}
	}

	for _, e := range toCompact {
		docID := corkRunDocID(e.diag)
		if err := rec.Delete(docID); err != nil {
			return CompactReport{}, fmt.Errorf("history: delete compacted run %s: %w", docID, err)
		}
		if srch != nil {
			if vers, _ := srch.History(docID); len(vers) > 0 {
				if err := srch.Delete(docID); err != nil {
					return CompactReport{}, fmt.Errorf("history: delete compacted search entry %s: %w", docID, err)
				}
			}
		}
	}

	report.RunsCompacted = len(toCompact)
	report.RollupsUpdated = len(touched)
	report.BytesAfter = remainBytes + rollupBytesAfter
	report.BytesReclaimed = report.BytesBefore - report.BytesAfter
	return report, nil
}

func (s *Store) corkSunsetLocked(opts SunsetOptions, mode eusocia.ArchiveSourceMode, sunsetAt string) (SunsetReport, error) {
	if _, err := s.corkFlushLocked(); err != nil {
		return SunsetReport{}, err
	}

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
	}

	summarySeed := fmt.Sprintf("sunset pipeline=%s reason=%s replaced_by=%s", opts.PipelineID, opts.Reason, opts.ReplacedBy)
	var preVec []float32
	if prov, perr := sharedOmniProvider(); perr == nil {
		preVec, _ = prov.Encode(summarySeed)
	}

	db, err := s.openCorkRW()
	if err != nil {
		return SunsetReport{}, err
	}
	defer db.Close()

	rec, srch, err := ensureCorkCollectionsRW(db)
	if err != nil {
		return SunsetReport{}, err
	}
	if err := s.migrateLegacyJSONIfNeededLocked(db, rec, srch); err != nil {
		return SunsetReport{}, err
	}

	runs, err := s.loadCorkRuns(rec, opts.PipelineID, nil)
	if err != nil {
		return SunsetReport{}, err
	}
	hotRollups, err := s.loadCorkRollups(rec, opts.PipelineID, nil)
	if err != nil {
		return SunsetReport{}, err
	}

	var bytesReclaimed int64
	buckets := map[bucketKey]*bucketAccumulator{}
	for _, e := range hotRollups {
		bytesReclaimed += e.size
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
	for _, e := range runs {
		bytesReclaimed += e.size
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

	idx, err := loadCorkIndex(rec)
	if err != nil {
		return SunsetReport{}, err
	}
	safe := safeSegment(opts.PipelineID, "unknown")
	planHash, configVersion, runDigest := latestRunMeta(runs)
	if planHash == "" && len(rollups) > 0 {
		planHash = rollups[len(rollups)-1].SemanticPlanHash
	}
	if configVersion == "" && len(rollups) > 0 {
		configVersion = rollups[len(rollups)-1].ConfigVersion
	}
	if planHash == "" {
		if pip := idx.Pipelines[safe]; pip != nil && pip.SemanticPlanHash != "" {
			planHash = pip.SemanticPlanHash
		} else {
			planHash = idx.SemanticPlanHash
		}
	}

	var sourceDigest string
	if sourceRead {
		sourceDigest = "sha256:" + sha256Hex(string(sourceContent))
	} else {
		sourceDigest = runDigest
	}

	record := eusocia.SunsetRecord{
		PipelineID:    opts.PipelineID,
		SourcePath:    opts.SourcePath,
		SourceDigest:  sourceDigest,
		ConfigVersion: configVersion,
		Reason:        opts.Reason,
		ReplacedBy:    opts.ReplacedBy,
		SunsetAt:      sunsetAt,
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
		}
	}
	if planHash != "" {
		record.SemanticPlanHash = planHash
	}

	sf := sunsetFile{SunsetRecord: record, RollupSamples: samples}
	if err := putCorkSunset(rec, srch, preVec, sf); err != nil {
		return SunsetReport{}, err
	}
	for _, e := range runs {
		docID := corkRunDocID(e.diag)
		if err := rec.Delete(docID); err != nil {
			return SunsetReport{}, fmt.Errorf("history: delete sunset run %s: %w", docID, err)
		}
		if srch != nil {
			if vers, _ := srch.History(docID); len(vers) > 0 {
				if err := srch.Delete(docID); err != nil {
					return SunsetReport{}, fmt.Errorf("history: delete sunset search entry %s: %w", docID, err)
				}
			}
		}
	}
	for _, e := range hotRollups {
		if err := rec.Delete(e.path); err != nil {
			return SunsetReport{}, fmt.Errorf("history: delete sunset rollup %s: %w", e.path, err)
		}
	}

	pip := idx.Pipelines[safe]
	if pip == nil {
		pip = &pipelineIndex{}
		idx.Pipelines[safe] = pip
	}
	if sourceDigest != "" {
		pip.SunsetDigest = sourceDigest
		idx.SunsetDigest = sourceDigest
	}
	if record.SemanticPlanHash != "" {
		pip.SemanticPlanHash = record.SemanticPlanHash
		idx.SemanticPlanHash = record.SemanticPlanHash
	}
	if err := putCorkIndex(rec, idx); err != nil {
		return SunsetReport{}, err
	}

	sourcePruned := false
	if opts.PruneSource && sourceRead && opts.SourcePath != "" {
		if err := os.Remove(opts.SourcePath); err != nil && !os.IsNotExist(err) {
			return SunsetReport{}, fmt.Errorf("history: prune source %s: %w", opts.SourcePath, err)
		}
		sourcePruned = true
		bytesReclaimed += sourceSize
	}
	return SunsetReport{
		Record:         record,
		RunsFolded:     len(runs),
		BytesReclaimed: bytesReclaimed,
		SourcePruned:   sourcePruned,
	}, nil
}

func (s *Store) corkSearchLocked(q SearchQuery) ([]SearchHit, error) {
	if _, err := s.corkFlushLocked(); err != nil {
		return nil, err
	}
	if !s.corkExists() {
		return nil, nil
	}
	db, err := s.openCorkRO()
	if err != nil {
		return nil, err
	}
	defer db.Close()

	rec, srch, err := openCorkCollectionsRO(db)
	if err != nil {
		return nil, err
	}

	var filters []corkscrewdb.FilterOption
	if q.PipelineID != "" {
		filters = append(filters, corkscrewdb.Filter("pipeline", q.PipelineID))
	}
	if q.EnvFingerprint != "" {
		filters = append(filters, corkscrewdb.Filter("env_fp", q.EnvFingerprint))
	}
	if q.Kind != "" {
		filters = append(filters, corkscrewdb.Filter("kind", q.Kind))
	}

	var hits []SearchHit
	seen := map[string]bool{}
	if strings.TrimSpace(q.Query) != "" {
		sRes, serr := srch.SearchMulti(corkscrewdb.MultiQuery{
			Text:    q.Query,
			Filters: filters,
		}, q.Limit)
		if serr == nil {
			for _, h := range sRes {
				seen[h.ID] = true
				hits = append(hits, SearchHit{
					ID:             h.ID,
					Kind:           h.Metadata["kind"],
					PipelineID:     h.Metadata["pipeline"],
					RunID:          h.Metadata["run_id"],
					EnvFingerprint: h.Metadata["env_fp"],
					PlanHash:       h.Metadata["plan_hash"],
					Status:         h.Metadata["status"],
					Score:          h.Score,
					Summary:        h.Text,
					Metadata:       cloneStringMap(h.Metadata),
				})
			}
		}
	}

	// Supplement with structured run matches when search hits < limit (e.g., passing runs).
	if len(hits) < q.Limit && (q.Kind == "" || q.Kind == "run") {
		runs, rerr := s.loadCorkRuns(rec, q.PipelineID, nil)
		if rerr == nil {
			needle := strings.ToLower(strings.TrimSpace(q.Query))
			for i := len(runs) - 1; i >= 0 && len(hits) < q.Limit; i-- {
				d := runs[i].diag
				id := corkRunDocID(d)
				if seen[id] {
					continue
				}
				fp := effectiveFingerprint(d.Environment)
				if q.EnvFingerprint != "" && fp != q.EnvFingerprint {
					continue
				}
				summary := buildRunSearchSummary(d)
				if needle != "" && !strings.Contains(strings.ToLower(summary+" "+d.RunID), needle) {
					continue
				}
				hits = append(hits, SearchHit{
					ID:             id,
					Kind:           "run",
					PipelineID:     d.PipelineID,
					RunID:          d.RunID,
					EnvFingerprint: fp,
					PlanHash:       d.SemanticPlanHash,
					Status:         d.Status,
					Score:          0.5,
					Summary:        summary,
				})
			}
		}
	}
	return hits, nil
}

func resolutionSummary(rec ResolutionRecord) string {
	return fmt.Sprintf("resolution pipeline=%s diag=%s fix=%s decls=%s note=%s",
		rec.PipelineID, rec.Diagnostic, rec.FixCommit, strings.Join(rec.ChangedDecls, ","), rec.Explanation)
}

func putCorkResolution(rec, srch *corkscrewdb.Collection, preVec []float32, r ResolutionRecord) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	id := "resolution/" + safeSegment(r.ID, "res")
	meta := map[string]string{
		"kind":      "resolution",
		"pipeline":  r.PipelineID,
		"env_fp":    r.EnvFingerprint,
		"signature": r.FailureSignature,
		"run_id":    r.SuccessfulRunID,
	}
	if err := rec.Put(id, corkscrewdb.Entry{
		Text:     string(data),
		Vector:   recordsDummyVec,
		Metadata: meta,
	}); err != nil {
		return err
	}
	summary := resolutionSummary(r)
	vec := preVec
	if len(vec) == 0 && srch != nil {
		if prov, perr := sharedOmniProvider(); perr == nil {
			vec, _ = prov.Encode(summary)
		}
	}
	if len(vec) > 0 && srch != nil {
		_ = srch.Put(id, corkscrewdb.Entry{
			Text:     summary,
			Vector:   vec,
			Metadata: meta,
		})
	}
	return nil
}

func (s *Store) corkRecordResolutionLocked(rec ResolutionRecord) (ResolutionRecord, error) {
	summary := resolutionSummary(rec)
	var preVec []float32
	if prov, perr := sharedOmniProvider(); perr == nil {
		preVec, _ = prov.Encode(summary)
	}
	if _, err := s.enqueueInboxOp(inboxOp{
		OpID:       newInboxOpID(),
		Kind:       opResolution,
		Resolution: &rec,
		SearchText: summary,
		SearchVec:  preVec,
	}); err != nil {
		return ResolutionRecord{}, err
	}
	if _, err := s.corkFlushLocked(); err != nil {
		return ResolutionRecord{}, err
	}
	return rec, nil
}

func (s *Store) corkRecallResolutionsLocked(pipelineID, query string, limit int) ([]ResolutionRecord, error) {
	if _, err := s.corkFlushLocked(); err != nil {
		return nil, err
	}
	if !s.corkExists() {
		return nil, nil
	}
	db, err := s.openCorkRO()
	if err != nil {
		return nil, err
	}
	defer db.Close()

	rec, srch, err := openCorkCollectionsRO(db)
	if err != nil {
		return nil, err
	}

	filters := []corkscrewdb.FilterOption{corkscrewdb.Filter("kind", "resolution")}
	if pipelineID != "" {
		filters = append(filters, corkscrewdb.Filter("pipeline", pipelineID))
	}

	var matchedIDs []string
	if strings.TrimSpace(query) != "" {
		if sRes, serr := srch.SearchMulti(corkscrewdb.MultiQuery{
			Text:    query,
			Filters: filters,
		}, limit); serr == nil {
			for _, h := range sRes {
				matchedIDs = append(matchedIDs, h.ID)
			}
		}
	}

	allHits, err := searchCorkRecords(rec, nil, filters...)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]ResolutionRecord, len(allHits))
	var order []string
	for _, h := range allHits {
		var r ResolutionRecord
		if json.Unmarshal([]byte(h.Text), &r) == nil {
			byID[h.ID] = r
			order = append(order, h.ID)
		}
	}

	var out []ResolutionRecord
	seen := map[string]bool{}
	for _, id := range matchedIDs {
		if r, ok := byID[id]; ok && !seen[id] {
			seen[id] = true
			out = append(out, r)
		}
	}
	for _, id := range order {
		if len(out) >= limit {
			break
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, byID[id])
		}
	}
	return out, nil
}
