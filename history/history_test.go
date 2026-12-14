package history

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
)

const testPlanHash = "plan1234567890abcdef"

var testBase = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func testEnv(fingerprint, target string) eusocia.EnvironmentSnapshot {
	return eusocia.EnvironmentSnapshot{
		Target:          target,
		HostClass:       "local",
		OS:              "linux",
		Arch:            "amd64",
		CPUCount:        4,
		EusociaVersion:  "0.1.0",
		AdapterVersions: map[string]string{"py": "1.2.0"},
		Fingerprint:     fingerprint,
	}
}

// makeRun builds a diagnostic with build+test steps.
func makeRun(label, pipeline string, env eusocia.EnvironmentSnapshot, start time.Time, totalMS int64, status string, cost int64, buildMS int64, buildStatus, testStatus string) eusocia.RunDiagnostic {
	buildCost := cost / 2
	return eusocia.RunDiagnostic{
		RunID:              label,
		PipelineID:         pipeline,
		SourcePath:         "pipelines/" + pipeline + ".eus",
		SourceDigest:       "sha256:source",
		SemanticPlanHash:   testPlanHash,
		ConfigVersion:      "1",
		LifecycleStatus:    eusocia.LifecycleActive,
		Environment:        env,
		StartedAt:          start.UTC().Format(time.RFC3339),
		FinishedAt:         start.UTC().Add(time.Duration(totalMS) * time.Millisecond).Format(time.RFC3339),
		TotalDurationMS:    totalMS,
		QueueDurationMS:    5,
		Status:             status,
		TotalCostMicrosUSD: cost,
		Steps: []eusocia.StepDiagnostic{
			{NodeID: "build", Kind: "build", Attempt: 1, Status: buildStatus, DurationMS: buildMS, CostMicrosUSD: buildCost},
			{NodeID: "test", Kind: "test", Attempt: 1, Status: testStatus, DurationMS: totalMS - buildMS, CostMicrosUSD: cost - buildCost},
		},
	}
}

func mustStore(t *testing.T, root string) *Store {
	t.Helper()
	s, err := NewStore(root)
	if err != nil {
		t.Fatalf("NewStore(%q): %v", root, err)
	}
	return s
}

func mustRecord(t *testing.T, s *Store, diag eusocia.RunDiagnostic) eusocia.RunDiagnostic {
	t.Helper()
	got, err := s.RecordRun(diag)
	if err != nil {
		t.Fatalf("RecordRun(%s): %v", diag.RunID, err)
	}
	return got
}

func mustQuery(t *testing.T, s *Store, filter QueryFilter) QueryResult {
	t.Helper()
	got, err := s.Query(filter)
	if err != nil {
		t.Fatalf("Query(%+v): %v", filter, err)
	}
	return got
}

func runNumbers(runs []eusocia.RunDiagnostic) []uint64 {
	out := make([]uint64, len(runs))
	for i, r := range runs {
		out[i] = r.RunNumber
	}
	return out
}

func assertStats(t *testing.T, what string, got, want eusocia.DurationStats) {
	t.Helper()
	if got != want {
		t.Fatalf("%s = %+v, want %+v", what, got, want)
	}
}

func dirJSONBytes(t *testing.T, dirs ...string) int64 {
	t.Helper()
	var total int64
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if d.IsDir() || !strings.HasSuffix(d.Name(), ".json") || strings.HasPrefix(d.Name(), ".") {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			total += info.Size()
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	return total
}

func countJSONFiles(t *testing.T, dir string) int {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		t.Fatalf("glob %s: %v", dir, err)
	}
	// Glob also matches dotfiles only via explicit pattern; tmp files
	// from atomic writes never linger after a rename, so this is exact.
	return len(matches)
}

func isHex16(s string) bool {
	if len(s) != 16 {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func TestCaptureEnvironmentFingerprint(t *testing.T) {
	workDir := t.TempDir() // not a git checkout: git fields must stay empty

	hostCases := []struct {
		name      string
		ci        string
		ghActions string
		wantHost  string // "" means local/container per /.dockerenv
	}{
		{name: "ci env", ci: "true", ghActions: "", wantHost: "ci"},
		{name: "github actions env", ci: "", ghActions: "true", wantHost: "ci"},
		{name: "local or container", ci: "", ghActions: "", wantHost: ""},
	}
	for _, tc := range hostCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CI", tc.ci)
			t.Setenv("GITHUB_ACTIONS", tc.ghActions)
			adapters := map[string]string{"py": "1.2.0", "go": "2.0.0"}
			a := CaptureEnvironment(workDir, "eusocia-native", adapters)
			b := CaptureEnvironment(workDir, "eusocia-native", map[string]string{"go": "2.0.0", "py": "1.2.0"})

			if !isHex16(a.Fingerprint) {
				t.Fatalf("Fingerprint = %q, want 16 hex chars", a.Fingerprint)
			}
			if a.Fingerprint != b.Fingerprint {
				t.Fatalf("fingerprints differ for identical inputs: %q vs %q", a.Fingerprint, b.Fingerprint)
			}
			if a.OS == "" || a.Arch == "" || a.CPUCount <= 0 {
				t.Fatalf("snapshot missing runtime fields: %+v", a)
			}
			wantHost := tc.wantHost
			if wantHost == "" {
				wantHost = "local"
				if _, err := os.Stat("/.dockerenv"); err == nil {
					wantHost = "container"
				}
			}
			if a.HostClass != wantHost {
				t.Fatalf("HostClass = %q, want %q", a.HostClass, wantHost)
			}
			if a.Target != "eusocia-native" {
				t.Fatalf("Target = %q", a.Target)
			}
			if a.GitCommit != "" || a.GitBranch != "" || a.GitDirty {
				t.Fatalf("non-git dir produced git fields: %+v", a)
			}
			// AdapterVersions must be cloned, not aliased.
			adapters["py"] = "mutated"
			if a.AdapterVersions["py"] != "1.2.0" {
				t.Fatalf("AdapterVersions aliased caller map: %v", a.AdapterVersions)
			}
		})
	}

	variants := []struct {
		name     string
		target   string
		adapters map[string]string
		wantSame bool
	}{
		{name: "same inputs", target: "t1", adapters: map[string]string{"py": "1"}, wantSame: true},
		{name: "different target", target: "t2", adapters: map[string]string{"py": "1"}, wantSame: false},
		{name: "different adapter version", target: "t1", adapters: map[string]string{"py": "2"}, wantSame: false},
		{name: "extra adapter", target: "t1", adapters: map[string]string{"py": "1", "go": "1"}, wantSame: false},
		{name: "no adapters vs adapters", target: "t1", adapters: nil, wantSame: false},
	}
	t.Run("fingerprint sensitivity", func(t *testing.T) {
		t.Setenv("CI", "")
		t.Setenv("GITHUB_ACTIONS", "")
		base := CaptureEnvironment(workDir, "t1", map[string]string{"py": "1"})
		for _, tc := range variants {
			got := CaptureEnvironment(workDir, tc.target, tc.adapters)
			same := got.Fingerprint == base.Fingerprint
			if same != tc.wantSame {
				t.Fatalf("%s: same fingerprint = %v, want %v (%q vs %q)", tc.name, same, tc.wantSame, got.Fingerprint, base.Fingerprint)
			}
		}
	})

	t.Run("hostname and user are never recorded", func(t *testing.T) {
		t.Setenv("CI", "")
		t.Setenv("GITHUB_ACTIONS", "")
		t.Setenv("HOSTNAME", "alice-host")
		t.Setenv("USER", "alice")
		a := CaptureEnvironment(workDir, "t1", map[string]string{"py": "1"})
		t.Setenv("HOSTNAME", "bob-host")
		t.Setenv("USER", "bob")
		b := CaptureEnvironment(workDir, "t1", map[string]string{"py": "1"})
		if a.Fingerprint != b.Fingerprint {
			t.Fatalf("fingerprint depends on hostname/user: %q vs %q", a.Fingerprint, b.Fingerprint)
		}
	})
}

func TestRecordRunMonotonicAcrossEnvironments(t *testing.T) {
	root := t.TempDir()
	store, err := NewJSONStore(root)
	if err != nil {
		t.Fatalf("NewJSONStore: %v", err)
	}
	envA := testEnv("env-a", "target-a")
	envB := testEnv("env-b", "target-b")

	steps := []struct {
		diag eusocia.RunDiagnostic
	}{
		{makeRun("run-1", "release", envA, testBase, 100, "ok", 1000, 10, "ok", "ok")},
		{makeRun("run-2", "release", envB, testBase.Add(time.Hour), 200, "domain_failed", 2000, 20, "ok", "domain_failed")},
		{makeRun("run-3", "release", envA, testBase.Add(2*time.Hour), 300, "ok", 3000, 30, "ok", "ok")},
		{makeRun("run-4", "release", envB, testBase.Add(3*time.Hour), 400, "infra_error", 4000, 40, "infra_error", "ok")},
	}
	for i, tc := range steps {
		got := mustRecord(t, store, tc.diag)
		if want := uint64(i + 1); got.RunNumber != want {
			t.Fatalf("run %d RunNumber = %d, want %d", i+1, got.RunNumber, want)
		}
		path := filepath.Join(root, "runs", "release", fmt.Sprintf("%08d-%s.json", got.RunNumber, got.RunID))
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("run file %s missing: %v", path, err)
		}
	}

	// Numbering persists across Store instances on the same root, and a
	// run without an ID gets one generated.
	reopened, err := NewJSONStore(root)
	if err != nil {
		t.Fatalf("reopen JSON store: %v", err)
	}
	fifth := makeRun("", "release", envA, testBase.Add(4*time.Hour), 500, "canceled", 5000, 50, "ok", "canceled")
	got5 := mustRecord(t, reopened, fifth)
	if got5.RunNumber != 5 {
		t.Fatalf("after reopen RunNumber = %d, want 5", got5.RunNumber)
	}
	if got5.RunID == "" {
		t.Fatal("expected a generated RunID")
	}

	q := mustQuery(t, reopened, QueryFilter{PipelineID: "release"})
	if q.TotalRuns != 5 || q.SuccessCount != 2 || q.DomainFailCount != 1 || q.InfraFailCount != 1 || q.CanceledCount != 1 {
		t.Fatalf("counts = total %d ok %d domain %d infra %d canceled %d, want 5/2/1/1/1",
			q.TotalRuns, q.SuccessCount, q.DomainFailCount, q.InfraFailCount, q.CanceledCount)
	}
	if q.TotalCostMicrosUSD != 15000 {
		t.Fatalf("TotalCostMicrosUSD = %d, want 15000", q.TotalCostMicrosUSD)
	}
	assertStats(t, "TotalDuration", q.TotalDuration, eusocia.DurationStats{MinMS: 100, MeanMS: 300, P50MS: 300, P95MS: 500, P99MS: 500, MaxMS: 500, SumMS: 1500})

	build := q.StepRollups["build"]
	if build.Count != 5 || build.PassCount != 4 || build.FailCount != 1 || build.CostMicrosUSD != 7500 {
		t.Fatalf("build rollup = %+v, want count5 pass4 fail1 cost7500", build)
	}
	assertStats(t, "build duration", build.Duration, eusocia.DurationStats{MinMS: 10, MeanMS: 30, P50MS: 30, P95MS: 50, P99MS: 50, MaxMS: 50, SumMS: 150})
	testStep := q.StepRollups["test"]
	if testStep.Count != 5 || testStep.PassCount != 3 || testStep.FailCount != 1 {
		t.Fatalf("test rollup = %+v, want count5 pass3 fail1", testStep)
	}
	assertStats(t, "test duration", testStep.Duration, eusocia.DurationStats{MinMS: 90, MeanMS: 270, P50MS: 270, P95MS: 450, P99MS: 450, MaxMS: 450, SumMS: 1350})

	if len(q.Environments) != 2 {
		t.Fatalf("Environments = %+v, want 2 distinct fingerprints", q.Environments)
	}
	if got := runNumbers(q.DetailedRuns); !reflect.DeepEqual(got, []uint64{1, 2, 3, 4, 5}) {
		t.Fatalf("DetailedRuns numbers = %v, want [1 2 3 4 5]", got)
	}

	// Environment filtering.
	qA := mustQuery(t, reopened, QueryFilter{PipelineID: "release", EnvFingerprint: "env-a"})
	if qA.TotalRuns != 3 || len(qA.Environments) != 1 {
		t.Fatalf("env-a query total=%d envs=%v, want 3 runs / 1 env", qA.TotalRuns, qA.Environments)
	}

	// Unknown pipeline is an empty (but well-formed) result.
	qE := mustQuery(t, reopened, QueryFilter{PipelineID: "nope"})
	if qE.TotalRuns != 0 || len(qE.DetailedRuns) != 0 || qE.StepRollups == nil {
		t.Fatalf("empty query = %+v", qE)
	}
}

func TestRecordRunConcurrentMonotonic(t *testing.T) {
	store := mustStore(t, t.TempDir())
	env := testEnv("env-a", "target-a")
	const n = 24
	var wg sync.WaitGroup
	var mu sync.Mutex
	numbers := map[uint64]bool{}
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			diag := makeRun(fmt.Sprintf("conc-%02d", i), "conc", env, testBase, 100, "ok", 100, 10, "ok", "ok")
			got, err := store.RecordRun(diag)
			if err != nil {
				errs <- err
				return
			}
			mu.Lock()
			numbers[got.RunNumber] = true
			mu.Unlock()
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent RecordRun: %v", err)
	}
	if len(numbers) != n {
		t.Fatalf("got %d unique run numbers, want %d: %v", len(numbers), n, numbers)
	}
	for i := 1; i <= n; i++ {
		if !numbers[uint64(i)] {
			t.Fatalf("missing run number %d in %v", i, numbers)
		}
	}
	q := mustQuery(t, store, QueryFilter{PipelineID: "conc"})
	if q.TotalRuns != n || len(q.DetailedRuns) != n {
		t.Fatalf("query total=%d detailed=%d, want %d", q.TotalRuns, len(q.DetailedRuns), n)
	}
	// DetailedRuns must come back sorted by run number.
	sorted := sort.SliceIsSorted(q.DetailedRuns, func(i, j int) bool {
		return q.DetailedRuns[i].RunNumber < q.DetailedRuns[j].RunNumber
	})
	if !sorted {
		t.Fatalf("DetailedRuns not sorted: %v", runNumbers(q.DetailedRuns))
	}
}

func TestCompactMultiRoundExactPercentiles(t *testing.T) {
	root := t.TempDir()
	store, err := NewJSONStore(root)
	if err != nil {
		t.Fatalf("NewJSONStore: %v", err)
	}
	env := testEnv("env-a", "target-a")

	recordRun := func(i int) { // i is 1-based
		total := int64(i * 100)
		status, buildStatus, testStatus := "ok", "ok", "ok"
		switch i {
		case 3:
			status, testStatus = "domain_failed", "domain_failed"
		case 5:
			status, buildStatus = "infra_error", "infra_error"
		}
		diag := makeRun(fmt.Sprintf("run-%02d", i), "release", env,
			testBase.Add(time.Duration(i-1)*time.Hour), total, status, int64(i*1000), total/10, buildStatus, testStatus)
		mustRecord(t, store, diag)
	}
	for i := 1; i <= 12; i++ {
		recordRun(i)
	}

	runsDir := filepath.Join(root, "runs", "release")
	rollupsDir := filepath.Join(root, "rollups", "release")
	before1 := dirJSONBytes(t, runsDir, rollupsDir)
	rep1, err := store.Compact("release", eusocia.RetentionPolicy{KeepDetailedRuns: 4}, testBase.Add(48*time.Hour))
	if err != nil {
		t.Fatalf("Compact round 1: %v", err)
	}
	after1 := dirJSONBytes(t, runsDir, rollupsDir)
	if rep1.RunsCompacted != 8 || rep1.RollupsUpdated != 1 {
		t.Fatalf("round1 report = %+v, want 8 compacted / 1 rollup updated", rep1)
	}
	if rep1.BytesBefore != before1 || rep1.BytesAfter != after1 || rep1.BytesReclaimed != before1-after1 {
		t.Fatalf("round1 bytes before=%d after=%d reclaimed=%d, measured before=%d after=%d",
			rep1.BytesBefore, rep1.BytesAfter, rep1.BytesReclaimed, before1, after1)
	}
	if rep1.BytesReclaimed <= 0 {
		t.Fatalf("round1 BytesReclaimed = %d, want > 0", rep1.BytesReclaimed)
	}

	q := mustQuery(t, store, QueryFilter{PipelineID: "release"})
	if q.TotalRuns != 12 || q.SuccessCount != 10 || q.DomainFailCount != 1 || q.InfraFailCount != 1 {
		t.Fatalf("round1 query counts total=%d ok=%d domain=%d infra=%d, want 12/10/1/1",
			q.TotalRuns, q.SuccessCount, q.DomainFailCount, q.InfraFailCount)
	}
	if got := runNumbers(q.DetailedRuns); !reflect.DeepEqual(got, []uint64{9, 10, 11, 12}) {
		t.Fatalf("round1 detailed = %v, want [9 10 11 12]", got)
	}
	if len(q.Rollups) != 1 || q.Rollups[0].RunCount != 8 {
		t.Fatalf("round1 rollups = %+v, want one bucket of 8", q.Rollups)
	}
	assertStats(t, "round1 rollup duration", q.Rollups[0].TotalDuration,
		eusocia.DurationStats{MinMS: 100, MeanMS: 450, P50MS: 400, P95MS: 800, P99MS: 800, MaxMS: 800, SumMS: 3600})
	assertStats(t, "round1 query total duration", q.TotalDuration,
		eusocia.DurationStats{MinMS: 100, MeanMS: 650, P50MS: 600, P95MS: 1200, P99MS: 1200, MaxMS: 1200, SumMS: 7800})
	if len(q.Rollups[0].FoldedRunIDsDigest) != 64 {
		t.Fatalf("FoldedRunIDsDigest = %q, want 64 hex chars", q.Rollups[0].FoldedRunIDsDigest)
	}
	digest1 := q.Rollups[0].FoldedRunIDsDigest

	// Round 2: four more runs, then compact again. The merged bucket
	// must retain exact percentiles over all 12 folded runs.
	for i := 13; i <= 16; i++ {
		recordRun(i)
	}
	before2 := dirJSONBytes(t, runsDir, rollupsDir)
	rep2, err := store.Compact("release", eusocia.RetentionPolicy{KeepDetailedRuns: 4}, testBase.Add(72*time.Hour))
	if err != nil {
		t.Fatalf("Compact round 2: %v", err)
	}
	after2 := dirJSONBytes(t, runsDir, rollupsDir)
	if rep2.RunsCompacted != 4 || rep2.RollupsUpdated != 1 {
		t.Fatalf("round2 report = %+v, want 4 compacted / 1 rollup updated", rep2)
	}
	if rep2.BytesBefore != before2 || rep2.BytesAfter != after2 || rep2.BytesReclaimed != before2-after2 || rep2.BytesReclaimed <= 0 {
		t.Fatalf("round2 bytes before=%d after=%d reclaimed=%d, measured before=%d after=%d",
			rep2.BytesBefore, rep2.BytesAfter, rep2.BytesReclaimed, before2, after2)
	}

	q = mustQuery(t, store, QueryFilter{PipelineID: "release"})
	if q.TotalRuns != 16 || q.SuccessCount != 14 || q.DomainFailCount != 1 || q.InfraFailCount != 1 {
		t.Fatalf("round2 query counts total=%d ok=%d domain=%d infra=%d, want 16/14/1/1",
			q.TotalRuns, q.SuccessCount, q.DomainFailCount, q.InfraFailCount)
	}
	if got := runNumbers(q.DetailedRuns); !reflect.DeepEqual(got, []uint64{13, 14, 15, 16}) {
		t.Fatalf("round2 detailed = %v, want [13 14 15 16]", got)
	}
	if len(q.Rollups) != 1 || q.Rollups[0].RunCount != 12 {
		t.Fatalf("round2 rollups = %+v, want one bucket of 12", q.Rollups)
	}
	assertStats(t, "round2 rollup duration", q.Rollups[0].TotalDuration,
		eusocia.DurationStats{MinMS: 100, MeanMS: 650, P50MS: 600, P95MS: 1200, P99MS: 1200, MaxMS: 1200, SumMS: 7800})
	assertStats(t, "round2 query total duration", q.TotalDuration,
		eusocia.DurationStats{MinMS: 100, MeanMS: 850, P50MS: 800, P95MS: 1600, P99MS: 1600, MaxMS: 1600, SumMS: 13600})
	build := q.StepRollups["build"]
	if build.Count != 16 || build.PassCount != 15 || build.FailCount != 1 {
		t.Fatalf("round2 build rollup = %+v, want count16 pass15 fail1", build)
	}
	assertStats(t, "round2 build duration", build.Duration,
		eusocia.DurationStats{MinMS: 10, MeanMS: 85, P50MS: 80, P95MS: 160, P99MS: 160, MaxMS: 160, SumMS: 1360})
	if q.Rollups[0].FoldedRunIDsDigest == digest1 || len(q.Rollups[0].FoldedRunIDsDigest) != 64 {
		t.Fatalf("digest did not update across rounds: %q -> %q", digest1, q.Rollups[0].FoldedRunIDsDigest)
	}
	if q.TotalCostMicrosUSD != 136000 {
		t.Fatalf("round2 total cost = %d, want 136000", q.TotalCostMicrosUSD)
	}

	// Idempotence: compacting again with the same policy folds nothing.
	rep3, err := store.Compact("release", eusocia.RetentionPolicy{KeepDetailedRuns: 4}, testBase.Add(72*time.Hour))
	if err != nil {
		t.Fatalf("Compact round 3: %v", err)
	}
	if rep3.RunsCompacted != 0 || rep3.RollupsUpdated != 0 || rep3.BytesReclaimed != 0 {
		t.Fatalf("round3 report = %+v, want a no-op", rep3)
	}
}

func TestCompactKeepPolicies(t *testing.T) {
	cases := []struct {
		name   string
		policy eusocia.RetentionPolicy
		now    time.Time
		want   []uint64
	}{
		{
			name:   "newest two kept",
			policy: eusocia.RetentionPolicy{KeepDetailedRuns: 2},
			now:    testBase.Add(200 * time.Hour),
			want:   []uint64{4, 5},
		},
		{
			name:   "within 48h kept",
			policy: eusocia.RetentionPolicy{KeepDetailedFor: 48 * time.Hour},
			now:    testBase.Add(108 * time.Hour), // 12h after run 5 (starts at +96h)
			want:   []uint64{4, 5},
		},
		{
			name:   "zero policy folds all",
			policy: eusocia.RetentionPolicy{},
			now:    testBase.Add(108 * time.Hour),
			want:   []uint64{},
		},
		{
			name:   "keep more than total",
			policy: eusocia.RetentionPolicy{KeepDetailedRuns: 99},
			now:    testBase.Add(108 * time.Hour),
			want:   []uint64{1, 2, 3, 4, 5},
		},
		{
			name:   "union of count and recency",
			policy: eusocia.RetentionPolicy{KeepDetailedRuns: 1, KeepDetailedFor: 36 * time.Hour},
			now:    testBase.Add(108 * time.Hour), // cutoff +72h (inclusive) keeps runs 4,5; count alone would keep only run 5
			want:   []uint64{4, 5},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := mustStore(t, t.TempDir())
			env := testEnv("env-a", "target-a")
			for i := 1; i <= 5; i++ {
				start := testBase.Add(time.Duration(i-1) * 24 * time.Hour)
				diag := makeRun(fmt.Sprintf("run-%d", i), "pipe", env, start, int64(i*100), "ok", int64(i*1000), int64(i*10), "ok", "ok")
				mustRecord(t, store, diag)
			}
			rep, err := store.Compact("pipe", tc.policy, tc.now)
			if err != nil {
				t.Fatalf("Compact: %v", err)
			}
			q := mustQuery(t, store, QueryFilter{PipelineID: "pipe"})
			if got := runNumbers(q.DetailedRuns); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("kept detailed = %v, want %v (report %+v)", got, tc.want, rep)
			}
			if want := 5 - len(tc.want); rep.RunsCompacted != want {
				t.Fatalf("RunsCompacted = %d, want %d", rep.RunsCompacted, want)
			}
			if q.TotalRuns != 5 {
				t.Fatalf("TotalRuns after compact = %d, want 5 (history must be preserved)", q.TotalRuns)
			}
		})
	}
}

func gunzipBase64(t *testing.T, encoded string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("base64 decode: %v", err)
	}
	r, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer r.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("gunzip: %v", err)
	}
	return string(out)
}

func TestSunsetCompressedPruneAndQuery(t *testing.T) {
	root := t.TempDir()
	srcDir := t.TempDir()
	sourcePath := filepath.Join(srcDir, "old.eus")
	sourceText := strings.Repeat("pipeline old {\n  build\n}\n", 20)
	if err := os.WriteFile(sourcePath, []byte(sourceText), 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}

	store, err := NewJSONStore(root)
	if err != nil {
		t.Fatalf("NewJSONStore: %v", err)
	}
	envA := testEnv("env-a", "target-a")
	envB := testEnv("env-b", "target-b")
	envs := []eusocia.EnvironmentSnapshot{envA, envA, envA, envB, envB, envB}
	statuses := []string{"ok", "ok", "domain_failed", "ok", "infra_error", "ok"}
	for i := 1; i <= 6; i++ {
		buildStatus, testStatus := "ok", "ok"
		if statuses[i-1] == "domain_failed" {
			testStatus = "domain_failed"
		}
		if statuses[i-1] == "infra_error" {
			buildStatus = "infra_error"
		}
		diag := makeRun(fmt.Sprintf("run-%d", i), "oldpipe", envs[i-1],
			testBase.Add(time.Duration(i-1)*time.Hour), int64(i*100), statuses[i-1], int64(i*1000), int64(i*10), buildStatus, testStatus)
		mustRecord(t, store, diag)
	}

	// Compact first so sunset must also fold an existing hot rollup.
	if _, err := store.Compact("oldpipe", eusocia.RetentionPolicy{KeepDetailedRuns: 2}, testBase.Add(48*time.Hour)); err != nil {
		t.Fatalf("pre-sunset Compact: %v", err)
	}

	sunsetNow := testBase.Add(72 * time.Hour)
	report, err := store.Sunset(SunsetOptions{
		PipelineID:  "oldpipe",
		SourcePath:  sourcePath,
		Reason:      "Migrated to v2",
		ReplacedBy:  "newpipe",
		ArchiveMode: eusocia.ArchiveCompressed,
		PruneSource: true,
		Now:         sunsetNow,
	})
	if err != nil {
		t.Fatalf("Sunset: %v", err)
	}

	sum := sha256.Sum256([]byte(sourceText))
	wantDigest := "sha256:" + hex.EncodeToString(sum[:])
	rec := report.Record
	if rec.PipelineID != "oldpipe" || rec.SourcePath != sourcePath || rec.Reason != "Migrated to v2" || rec.ReplacedBy != "newpipe" {
		t.Fatalf("sunset record header = %+v", rec)
	}
	if rec.ArchiveMode != eusocia.ArchiveCompressed {
		t.Fatalf("ArchiveMode = %q, want compressed", rec.ArchiveMode)
	}
	if rec.SourceDigest != wantDigest {
		t.Fatalf("SourceDigest = %q, want %q", rec.SourceDigest, wantDigest)
	}
	if rec.SourceText != "" {
		t.Fatalf("SourceText = %q, want empty for compressed archive", rec.SourceText)
	}
	if rec.SourceGzipBase64 == "" || gunzipBase64(t, rec.SourceGzipBase64) != sourceText {
		t.Fatal("SourceGzipBase64 does not round-trip to the original source")
	}
	if rec.SunsetAt != sunsetNow.UTC().Format(time.RFC3339) {
		t.Fatalf("SunsetAt = %q, want %q", rec.SunsetAt, sunsetNow.UTC().Format(time.RFC3339))
	}
	if rec.TotalRuns != 6 || len(rec.Rollups) != 2 {
		t.Fatalf("record total=%d rollups=%d, want 6 runs in 2 env buckets", rec.TotalRuns, len(rec.Rollups))
	}
	if rec.SemanticPlanHash != testPlanHash || rec.ConfigVersion != "1" {
		t.Fatalf("record meta plan=%q config=%q", rec.SemanticPlanHash, rec.ConfigVersion)
	}
	if report.RunsFolded != 2 {
		t.Fatalf("RunsFolded = %d, want 2 detailed runs folded at sunset (4 were already in a rollup)", report.RunsFolded)
	}
	if report.BytesReclaimed <= 0 {
		t.Fatalf("BytesReclaimed = %d, want > 0", report.BytesReclaimed)
	}
	if !report.SourcePruned {
		t.Fatal("SourcePruned = false, want true")
	}
	if _, err := os.Stat(sourcePath); !os.IsNotExist(err) {
		t.Fatalf("source file still exists after prune (err=%v)", err)
	}
	if n := countJSONFiles(t, filepath.Join(root, "runs", "oldpipe")); n != 0 {
		t.Fatalf("runs dir still has %d files after sunset", n)
	}
	if n := countJSONFiles(t, filepath.Join(root, "rollups", "oldpipe")); n != 0 {
		t.Fatalf("rollups dir still has %d files after sunset", n)
	}
	if n := countJSONFiles(t, filepath.Join(root, "sunset")); n != 1 {
		t.Fatalf("sunset dir has %d files, want exactly 1 tombstone", n)
	}

	// The whole history remains queryable with a default filter.
	q := mustQuery(t, store, QueryFilter{PipelineID: "oldpipe"})
	if q.TotalRuns != 6 || q.SuccessCount != 4 || q.DomainFailCount != 1 || q.InfraFailCount != 1 || q.CanceledCount != 0 {
		t.Fatalf("post-sunset counts total=%d ok=%d domain=%d infra=%d canceled=%d, want 6/4/1/1/0",
			q.TotalRuns, q.SuccessCount, q.DomainFailCount, q.InfraFailCount, q.CanceledCount)
	}
	if q.TotalCostMicrosUSD != 21000 {
		t.Fatalf("post-sunset cost = %d, want 21000", q.TotalCostMicrosUSD)
	}
	assertStats(t, "post-sunset total duration", q.TotalDuration,
		eusocia.DurationStats{MinMS: 100, MeanMS: 350, P50MS: 300, P95MS: 600, P99MS: 600, MaxMS: 600, SumMS: 2100})
	if len(q.DetailedRuns) != 0 {
		t.Fatalf("post-sunset DetailedRuns = %v, want none", runNumbers(q.DetailedRuns))
	}
	if len(q.Sunsets) != 1 || q.Sunsets[0].TotalRuns != 6 || q.Sunsets[0].SourceDigest != wantDigest {
		t.Fatalf("post-sunset Sunsets = %+v", q.Sunsets)
	}
	if len(q.Rollups) != 2 {
		t.Fatalf("post-sunset Rollups = %+v, want 2 env buckets", q.Rollups)
	}
	fps := map[string]bool{}
	for _, e := range q.Environments {
		fps[e.Fingerprint] = true
	}
	if len(q.Environments) != 2 || !fps["env-a"] || !fps["env-b"] {
		t.Fatalf("post-sunset Environments = %+v, want env-a and env-b", q.Environments)
	}
	build := q.StepRollups["build"]
	if build.Count != 6 || build.PassCount != 5 || build.FailCount != 1 {
		t.Fatalf("post-sunset build rollup = %+v, want count6 pass5 fail1", build)
	}
	assertStats(t, "post-sunset build duration", build.Duration,
		eusocia.DurationStats{MinMS: 10, MeanMS: 35, P50MS: 30, P95MS: 60, P99MS: 60, MaxMS: 60, SumMS: 210})
	testStep := q.StepRollups["test"]
	if testStep.Count != 6 || testStep.PassCount != 5 || testStep.FailCount != 1 {
		t.Fatalf("post-sunset test rollup = %+v, want count6 pass5 fail1", testStep)
	}
	assertStats(t, "post-sunset test duration", testStep.Duration,
		eusocia.DurationStats{MinMS: 90, MeanMS: 315, P50MS: 270, P95MS: 540, P99MS: 540, MaxMS: 540, SumMS: 1890})

	// Explicit inclusion behaves like the default; exclusion drops it.
	qInc := mustQuery(t, store, QueryFilter{PipelineID: "oldpipe", IncludeSunset: true})
	if qInc.TotalRuns != 6 {
		t.Fatalf("IncludeSunset query total = %d, want 6", qInc.TotalRuns)
	}
	qExc := mustQuery(t, store, QueryFilter{PipelineID: "oldpipe", ExcludeSunset: true})
	if qExc.TotalRuns != 0 || len(qExc.Sunsets) != 0 || len(qExc.Rollups) != 0 || len(qExc.Environments) != 0 {
		t.Fatalf("ExcludeSunset query = total %d sunsets %d rollups %d envs %d, want all zero",
			qExc.TotalRuns, len(qExc.Sunsets), len(qExc.Rollups), len(qExc.Environments))
	}
}

func TestSunsetArchiveModes(t *testing.T) {
	cases := []struct {
		name     string
		mode     eusocia.ArchiveSourceMode
		wantText bool
		wantGzip bool
	}{
		{name: "hash only", mode: eusocia.ArchiveHash, wantText: false, wantGzip: false},
		{name: "compressed", mode: eusocia.ArchiveCompressed, wantText: false, wantGzip: true},
		{name: "full text", mode: eusocia.ArchiveFull, wantText: true, wantGzip: false},
		{name: "empty mode defaults to hash", mode: "", wantText: false, wantGzip: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			srcDir := t.TempDir()
			sourcePath := filepath.Join(srcDir, "pipe.eus")
			content := "pipeline x { build }\n"
			if err := os.WriteFile(sourcePath, []byte(content), 0o644); err != nil {
				t.Fatalf("write source: %v", err)
			}
			store := mustStore(t, root)
			env := testEnv("env-a", "target-a")
			for i := 1; i <= 2; i++ {
				mustRecord(t, store, makeRun(fmt.Sprintf("run-%d", i), "pipe", env,
					testBase.Add(time.Duration(i)*time.Hour), int64(i*100), "ok", 1000, int64(i*10), "ok", "ok"))
			}
			report, err := store.Sunset(SunsetOptions{
				PipelineID:  "pipe",
				SourcePath:  sourcePath,
				Reason:      "test",
				ArchiveMode: tc.mode,
				PruneSource: false,
				Now:         testBase.Add(48 * time.Hour),
			})
			if err != nil {
				t.Fatalf("Sunset: %v", err)
			}
			rec := report.Record
			sum := sha256.Sum256([]byte(content))
			if want := "sha256:" + hex.EncodeToString(sum[:]); rec.SourceDigest != want {
				t.Fatalf("SourceDigest = %q, want %q", rec.SourceDigest, want)
			}
			if tc.wantText && rec.SourceText != content {
				t.Fatalf("SourceText = %q, want original content", rec.SourceText)
			}
			if !tc.wantText && rec.SourceText != "" {
				t.Fatalf("SourceText = %q, want empty", rec.SourceText)
			}
			if tc.wantGzip {
				if rec.SourceGzipBase64 == "" || gunzipBase64(t, rec.SourceGzipBase64) != content {
					t.Fatal("compressed archive does not round-trip")
				}
			} else if rec.SourceGzipBase64 != "" {
				t.Fatalf("SourceGzipBase64 = %q, want empty", rec.SourceGzipBase64)
			}
			if report.SourcePruned {
				t.Fatal("SourcePruned = true, want false (PruneSource was false)")
			}
			if _, err := os.Stat(sourcePath); err != nil {
				t.Fatalf("source removed despite PruneSource=false: %v", err)
			}
			q := mustQuery(t, store, QueryFilter{PipelineID: "pipe"})
			if q.TotalRuns != 2 {
				t.Fatalf("query after sunset total = %d, want 2", q.TotalRuns)
			}
		})
	}
}

func TestNewStoreDefaultRootAndEmptyPipelineErrors(t *testing.T) {
	// Empty pipeline IDs are rejected by the mutating operations.
	store := mustStore(t, t.TempDir())
	if _, err := store.RecordRun(eusocia.RunDiagnostic{}); err == nil {
		t.Fatal("RecordRun with empty pipeline: want error")
	}
	if _, err := store.Compact("", eusocia.RetentionPolicy{}, testBase); err == nil {
		t.Fatal("Compact with empty pipeline: want error")
	}
	if _, err := store.Sunset(SunsetOptions{Now: testBase}); err == nil {
		t.Fatal("Sunset with empty pipeline: want error")
	}
	if _, err := store.Sunset(SunsetOptions{PipelineID: "x", ArchiveMode: "bogus"}); err == nil {
		t.Fatal("Sunset with bogus archive mode: want error")
	}
	// Querying an empty store is valid and empty.
	q := mustQuery(t, store, QueryFilter{})
	if q.TotalRuns != 0 || len(q.DetailedRuns) != 0 {
		t.Fatalf("empty store query = %+v", q)
	}
}
