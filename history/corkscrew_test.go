package history

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
)

func TestCorkscrewDefaultStoreParityAndCompactSunset(t *testing.T) {
	root := t.TempDir()
	store := mustStore(t, root)
	if store.Backend() != BackendCorkscrew {
		t.Fatalf("Backend() = %q, want corkscrew", store.Backend())
	}

	envA := testEnv("env-a", "local-shell")
	for i := 1; i <= 6; i++ {
		st := "ok"
		if i == 3 {
			st = "domain_failed"
		}
		d := makeRun(fmt.Sprintf("cork-run-%d", i), "verify", envA,
			testBase.Add(time.Duration(i)*time.Minute), int64(i*100), st, 1000, int64(i*10), "ok", st)
		got, err := store.RecordRun(d)
		if err != nil {
			t.Fatalf("RecordRun %d: %v", i, err)
		}
		if got.RunNumber != uint64(i) {
			t.Fatalf("RunNumber = %d, want %d", got.RunNumber, i)
		}
	}

	rep, err := store.Compact("verify", eusocia.RetentionPolicy{KeepDetailedRuns: 2}, testBase.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if rep.RunsCompacted != 4 || rep.RollupsUpdated != 1 || rep.BytesReclaimed <= 0 {
		t.Fatalf("Compact report = %+v, want 4 compacted / 1 rollup / positive bytes reclaimed", rep)
	}

	q := mustQuery(t, store, QueryFilter{PipelineID: "verify"})
	if q.TotalRuns != 6 || q.SuccessCount != 5 || q.DomainFailCount != 1 || len(q.DetailedRuns) != 2 {
		t.Fatalf("post-compact query = %+v", q)
	}

	srcPath := filepath.Join(t.TempDir(), "verify.eus")
	if err := os.WriteFile(srcPath, []byte("pipeline \"verify\" {}"), 0o644); err != nil {
		t.Fatal(err)
	}
	sRep, err := store.Sunset(SunsetOptions{
		PipelineID:  "verify",
		SourcePath:  srcPath,
		Reason:      "replaced by v2",
		ArchiveMode: eusocia.ArchiveCompressed,
		PruneSource: true,
	})
	if err != nil {
		t.Fatalf("Sunset: %v", err)
	}
	if !sRep.SourcePruned || sRep.RunsFolded != 2 || sRep.Record.TotalRuns != 6 {
		t.Fatalf("Sunset report = %+v", sRep)
	}

	qAfter := mustQuery(t, store, QueryFilter{PipelineID: "verify"})
	if qAfter.TotalRuns != 6 || len(qAfter.Sunsets) != 1 || len(qAfter.DetailedRuns) != 0 {
		t.Fatalf("post-sunset query = %+v", qAfter)
	}
}

func TestCorkscrew16ConcurrentWritersAndReadersNoLostRuns(t *testing.T) {
	root := t.TempDir()
	env := testEnv("env-conc", "local-shell")

	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers*2)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			st, err := NewStore(root)
			if err != nil {
				errs <- err
				return
			}
			diag := makeRun(fmt.Sprintf("conc-%02d", idx), "concurrent", env,
				testBase.Add(time.Duration(idx)*time.Second), int64(50+idx), "ok", 100, 10, "ok", "ok")
			if _, err := st.RecordRun(diag); err != nil {
				errs <- err
				return
			}
			// Simultaneous read-only query while sibling writers are active.
			if _, err := st.Query(QueryFilter{PipelineID: "concurrent"}); err != nil {
				errs <- err
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent error: %v", err)
	}

	reader := mustStore(t, root)
	q := mustQuery(t, reader, QueryFilter{PipelineID: "concurrent"})
	if q.TotalRuns != workers || len(q.DetailedRuns) != workers {
		t.Fatalf("lost runs: TotalRuns=%d DetailedRuns=%d, want %d", q.TotalRuns, len(q.DetailedRuns), workers)
	}
	nums := runNumbers(q.DetailedRuns)
	for i := 0; i < workers; i++ {
		if nums[i] != uint64(i+1) {
			t.Fatalf("runNumbers = %v, want 1..%d", nums, workers)
		}
	}
}

func TestCorkscrewLegacyJSONAutoMigration(t *testing.T) {
	root := t.TempDir()
	legacy, err := NewJSONStore(root)
	if err != nil {
		t.Fatalf("NewJSONStore: %v", err)
	}
	env := testEnv("env-legacy", "local-shell")
	for i := 1; i <= 4; i++ {
		d := makeRun(fmt.Sprintf("leg-%d", i), "legacy-pipe", env,
			testBase.Add(time.Duration(i)*time.Minute), int64(i*100), "ok", 500, 20, "ok", "ok")
		mustRecord(t, legacy, d)
	}
	if _, err := legacy.Compact("legacy-pipe", eusocia.RetentionPolicy{KeepDetailedRuns: 2}, testBase.Add(time.Hour)); err != nil {
		t.Fatalf("legacy Compact: %v", err)
	}

	// Reopening with default CorkscrewDB auto-imports legacy records cleanly and leaves JSON files intact.
	cork := mustStore(t, root)
	q := mustQuery(t, cork, QueryFilter{PipelineID: "legacy-pipe"})
	if q.TotalRuns != 4 || len(q.DetailedRuns) != 2 || len(q.Rollups) != 1 {
		t.Fatalf("migrated Query = %+v, want TotalRuns=4 Detailed=2 Rollups=1", q)
	}
	// New run continues RunNumber monotonically at 5.
	got5 := mustRecord(t, cork, makeRun("leg-5", "legacy-pipe", env, testBase.Add(2*time.Hour), 500, "ok", 500, 20, "ok", "ok"))
	if got5.RunNumber != 5 {
		t.Fatalf("post-migration RunNumber = %d, want 5", got5.RunNumber)
	}
	// Legacy detailed run files were NOT deleted during auto-migration.
	if n := countJSONFiles(t, filepath.Join(root, "runs", "legacy-pipe")); n != 2 {
		t.Fatalf("legacy JSON run files = %d, want preserved 2", n)
	}
}

func TestCorkscrewSearchCompareQueryAtAndResolutions(t *testing.T) {
	root := t.TempDir()
	store := mustStore(t, root)
	envA := testEnv("env-chi1", "cells")
	envB := testEnv("env-buildbox", "cells")

	r1 := makeRun("run-v1-1", "verify", envA, testBase, 100, "ok", 0, 10, "ok", "ok")
	r1.SemanticPlanHash = "plan-v1"
	r1.ConfigVersion = "v1"
	mustRecord(t, store, r1)

	r2 := makeRun("run-v1-2", "verify", envA, testBase.Add(time.Minute), 120, "ok", 0, 12, "ok", "ok")
	r2.SemanticPlanHash = "plan-v1"
	r2.ConfigVersion = "v1"
	mustRecord(t, store, r2)

	// Capture point-in-time cutoff before regression runs arrive.
	time.Sleep(15 * time.Millisecond)
	cutoff := time.Now().UTC()
	time.Sleep(15 * time.Millisecond)

	r3 := makeRun("run-v2-1", "verify", envA, testBase.Add(2*time.Minute), 400, "domain_failed", 0, 10, "ok", "domain_failed")
	r3.SemanticPlanHash = "plan-v2"
	r3.ConfigVersion = "v2"
	r3.Tags = map[string]string{"diagnostic": "TestConcurrentWriter expected revision 14 got 13"}
	mustRecord(t, store, r3)

	r4 := makeRun("run-v2-envb", "verify", envB, testBase.Add(3*time.Minute), 200, "ok", 0, 10, "ok", "ok")
	r4.SemanticPlanHash = "plan-v2"
	r4.ConfigVersion = "v2"
	mustRecord(t, store, r4)

	// QueryAt before v2 runs only sees the 2 v1 runs.
	qAt, err := store.QueryAt(QueryFilter{PipelineID: "verify"}, cutoff)
	if err != nil {
		t.Fatalf("QueryAt: %v", err)
	}
	if qAt.TotalRuns != 2 {
		t.Fatalf("QueryAt TotalRuns = %d, want 2", qAt.TotalRuns)
	}

	// Compare plan v1 vs v2.
	cmpPlan, err := store.Compare(CompareOptions{
		PipelineID: "verify",
		FromPlan:   "v1",
		ToPlan:     "v2",
	})
	if err != nil {
		t.Fatalf("Compare plans: %v", err)
	}
	if cmpPlan.From.Runs != 2 || cmpPlan.To.Runs != 2 || cmpPlan.P50DeltaPct <= 0 {
		t.Fatalf("unexpected Compare plans report: %+v", cmpPlan)
	}

	// Compare envA vs envB.
	cmpEnv, err := store.Compare(CompareOptions{
		PipelineID: "verify",
		FromEnv:    envA.Fingerprint,
		ToEnv:      envB.Fingerprint,
	})
	if err != nil {
		t.Fatalf("Compare envs: %v", err)
	}
	if cmpEnv.From.Runs != 3 || cmpEnv.To.Runs != 1 {
		t.Fatalf("unexpected Compare envs report: %+v", cmpEnv)
	}

	// Search across failure diagnostics.
	hits, err := store.Search(SearchQuery{
		PipelineID: "verify",
		Query:      "concurrent writer revision mismatch",
		Limit:      5,
	})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) == 0 || hits[0].RunID != "run-v2-1" {
		t.Fatalf("Search hits = %+v, want top hit run-v2-1", hits)
	}

	// Record & recall failure resolutions.
	_, err = store.RecordResolution(ResolutionRecord{
		PipelineID:       "verify",
		FailureSignature: "sig-writer-rev",
		Diagnostic:       "TestConcurrentWriter expected committed revision 14, got 13",
		FixCommit:        "abc123",
		ChangedDecls:     []string{"storage::decl:Writer.Commit"},
		SuccessfulRunID:  "run-v2-envb",
		EnvFingerprint:   envB.Fingerprint,
		Explanation:      "Serialized revision publication after WAL commit",
	})
	if err != nil {
		t.Fatalf("RecordResolution: %v", err)
	}
	recs, err := store.RecallResolutions("verify", "revision mismatch WAL writer", 3)
	if err != nil {
		t.Fatalf("RecallResolutions: %v", err)
	}
	if len(recs) != 1 || recs[0].FixCommit != "abc123" {
		t.Fatalf("RecallResolutions = %+v, want FixCommit abc123", recs)
	}

	if _, err := store.RecordRun(eusocia.RunDiagnostic{
		PipelineID:         "verify",
		RunID:              "neg-cost",
		TotalCostMicrosUSD: -5,
	}); err == nil {
		t.Fatal("expected negative TotalCostMicrosUSD to be rejected")
	}

	// Compacting/sunsetting old runs must also purge them from search results.
	if _, err := store.Sunset(SunsetOptions{
		PipelineID: "verify",
		Reason:     "superseded",
	}); err != nil {
		t.Fatalf("Sunset: %v", err)
	}
	afterHits, err := store.Search(SearchQuery{
		PipelineID: "verify",
		Kind:       "run",
		Query:      "concurrent writer revision mismatch",
		Limit:      5,
	})
	if err != nil {
		t.Fatalf("Search after Sunset: %v", err)
	}
	for _, h := range afterHits {
		if h.RunID == "run-v2-1" {
			t.Fatalf("sunset run %q remained in search index: %+v", h.RunID, afterHits)
		}
	}
}
