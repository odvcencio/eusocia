package history

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

func TestSafeSegmentPreservesCleanIDs(t *testing.T) {
	for _, id := range []string{"pipeline-1", "a.b_c", "x"} {
		if got := safeSegment(id, "fallback"); got != id {
			t.Errorf("safeSegment(%q) = %q, want unchanged", id, got)
		}
	}
}

func TestSafeSegmentHashesChangedIDs(t *testing.T) {
	ids := []string{"a/b", "a?b"}
	got := make(map[string]bool)
	for _, id := range ids {
		segment := safeSegment(id, "fallback")
		sum := sha256.Sum256([]byte(id))
		wantSuffix := hex.EncodeToString(sum[:4])
		if !strings.HasSuffix(segment, "-"+wantSuffix) {
			t.Errorf("safeSegment(%q) = %q, want suffix %q", id, segment, wantSuffix)
		}
		got[segment] = true
	}
	if len(got) != len(ids) {
		t.Fatalf("distinct IDs collided: %v", got)
	}

	long := strings.Repeat("x", 101)
	if segment := safeSegment(long, "fallback"); len(segment) > 100 {
		t.Errorf("safeSegment returned %d-byte ID, want at most 100", len(segment))
	}
}

func TestCorkScanLimitReportsTruncation(t *testing.T) {
	if err := checkCorkScanLimit(maxCorkScan - 1); err != nil {
		t.Fatalf("below scan limit: %v", err)
	}
	if err := checkCorkScanLimit(maxCorkScan); !errors.Is(err, ErrScanTruncated) {
		t.Fatalf("at scan limit: got %v, want ErrScanTruncated", err)
	}
}
