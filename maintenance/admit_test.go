package main

import (
	"encoding/json"
	"os"
	"path/filepath"

	"testing"
	"time"
)

func TestAdmitFiltersSeenDesignAndAuditsReconAndHold(t *testing.T) {
	dir := t.TempDir()
	seen := ledgerTestGoal("seen-target", "seen-evidence")
	unseen := ledgerTestGoal("unseen-target", "unseen-evidence")

	if err := save(filepath.Join(dir, "observed.json"), observation{
		Candidates: []goal{seen, unseen},
	}); err != nil {
		t.Fatalf("save observed.json: %v", err)
	}
	if err := save(ledgerFile(dir), ledger{
		Day:  time.Now().UTC().Format(time.DateOnly),
		Seen: map[string]bool{seen.fingerprint(): true},
	}); err != nil {
		t.Fatalf("save ledger: %v", err)
	}

	if err := admit(dir); err != nil {
		t.Fatalf("admit: %v", err)
	}

	scanData, err := os.ReadFile(filepath.Join(dir, "scan.json"))
	if err != nil {
		t.Fatalf("read scan.json: %v", err)
	}
	var scanned observation
	if err := json.Unmarshal(scanData, &scanned); err != nil {
		t.Fatalf("decode scan.json as observation: %v", err)
	}
	if len(scanned.Candidates) != 1 {
		t.Fatalf("scan contains %d candidates, want 1: %+v", len(scanned.Candidates), scanned.Candidates)
	}
	if got := scanned.Candidates[0].fingerprint(); got != unseen.fingerprint() {
		t.Fatalf("scan contains fingerprint %q, want unseen fingerprint %q", got, unseen.fingerprint())
	}

	entries := admissionPolicyTestAudits(t, dir)
	if len(entries) != 2 || entries[0].Outcome != "hold" || entries[1].Outcome != "recon" {
		t.Fatalf("unexpected admission decisions %+v", entries)
	}
}
