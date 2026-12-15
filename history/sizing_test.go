package history

import (
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
)

func TestSummarizeSizingAndCorkscrewHistory(t *testing.T) {
	runs := []eusocia.RunDiagnostic{
		{
			RunID:      "r1",
			PipelineID: "sweep",
			Status:     "ok",
			Steps: []eusocia.StepDiagnostic{
				{NodeID: "w1", Kind: "worker", Model: "ember", ClaimedLOC: 450, ClaimedFiles: 1, Status: "ok"},
				{NodeID: "w2", Kind: "worker", Model: "ember", ClaimedLOC: 700, ClaimedFiles: 2, Status: "ok"},
				{NodeID: "w3", Kind: "worker", Model: "ember", ClaimedLOC: 1200, ClaimedFiles: 3, Status: "domain_failed"},
				{NodeID: "w4", Kind: "worker", Model: "ember", ClaimedLOC: 2400, ClaimedFiles: 5, Status: "domain_failed"},
			},
		},
		{
			RunID:      "r2",
			PipelineID: "sweep",
			Status:     "domain_failed",
			Steps: []eusocia.StepDiagnostic{
				{NodeID: "w5", Kind: "worker", Model: "ember", ClaimedLOC: 3100, ClaimedFiles: 6, Status: "domain_failed"},
				{NodeID: "w6", Kind: "worker", Model: "other", ClaimedLOC: 3100, ClaimedFiles: 6, Status: "ok"},
			},
		},
	}

	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	for _, r := range runs {
		if _, err := store.RecordRun(r); err != nil {
			t.Fatalf("RecordRun(%s): %v", r.RunID, err)
		}
	}
	res, err := store.Query(QueryFilter{PipelineID: "sweep"})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}

	sum := SummarizeSizing(res.DetailedRuns, "ember")
	if sum.TotalSamples != 5 {
		t.Fatalf("TotalSamples = %d, want 5", sum.TotalSamples)
	}
	if sum.RecommendedMax != 900 {
		t.Fatalf("RecommendedMax = %d, want 900", sum.RecommendedMax)
	}
	small, ok := sum.BucketForLOC(500)
	if !ok || small.Passed != 2 || small.Samples != 2 || small.PassRate != 1.0 {
		t.Fatalf("small bucket = %+v (ok=%v), want 2/2 100%%", small, ok)
	}
	large, ok := sum.BucketForLOC(3000)
	if !ok || large.Failed != 2 || large.Samples != 2 || large.PassRate != 0 {
		t.Fatalf("large bucket = %+v (ok=%v), want 0/2 0%%", large, ok)
	}
	adv := sum.FormatAdvisory("w_reconcile", "ember", 2400, 5)
	if !strings.Contains(adv, "2400 LOC") || !strings.Contains(adv, "0%") {
		t.Fatalf("unexpected advisory text: %q", adv)
	}
}
