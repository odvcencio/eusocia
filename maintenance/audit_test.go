package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAdmitBatchRunsOfflinePolicyAndDeduplicates(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "maintenance")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	candidates := make([]goal, 80)
	for i := range candidates {
		target := fmt.Sprintf("candidate-%02d", i)
		candidates[i] = goal{
			Signal:     signal{Kind: "feature", Target: target},
			SourceHash: "source-" + target,
		}
		if i%2 == 1 {
			candidates[i].Design = &design{Evidence: "evidence-" + target}
		}
	}

	l := ledger{Seen: map[string]bool{candidates[1].fingerprint(): true}}
	admitted, err := admitBatch(dir, candidates, l, now.Add(time.Second))
	if err != nil {
		t.Fatalf("admit 80 candidates: %v", err)
	}

	for _, g := range admitted {
		if g.Signal.Target == candidates[1].Signal.Target {
			t.Fatalf("admitted goal already present in ledger Seen: %q", g.Signal.Target)
		}
	}
	if len(admitted) != len(candidates)-1 {
		t.Fatalf("admitted %d goals from a batch of 80 with one seen goal", len(admitted))
	}

	audits := admissionPolicyTestAudits(t, dir)
	if len(audits) != 80 {
		t.Fatal("admission produced no policy audit entries")
	}
	wantDigest := digest(architect)
	for i, entry := range audits {
		if entry.Outcome == "" || entry.Rule == "" || entry.Ref == "" || entry.GoalKey == "" {
			t.Errorf("audit entry %d is missing a required string field: %+v", i, entry)
		}
		if entry.PolicyDigest != wantDigest {
			t.Errorf("audit entry %d policy digest = %q, want %q", i, entry.PolicyDigest, wantDigest)
		}
	}

	matches, err := filepath.Glob(filepath.Join(dir, "policy-*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) == 0 {
		t.Fatal("no policy-*.json audit files were written")
	}
	for _, path := range matches {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Errorf("policy audit %s is not private: mode %o", filepath.Base(path), info.Mode().Perm())
		}
	}
}

func admissionPolicyTestAudits(t *testing.T, dir string) []policyAuditEntry {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "policy-*.json"))
	if err != nil {
		t.Fatal(err)
	}
	var entries []policyAuditEntry
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var batch []policyAuditEntry
		if err := json.Unmarshal(data, &batch); err == nil {
			entries = append(entries, batch...)
			continue
		}
		var entry policyAuditEntry
		if err := json.Unmarshal(data, &entry); err != nil {
			t.Fatalf("decode policy audit %s: %v", filepath.Base(path), err)
		}
		entries = append(entries, entry)
	}
	return entries
}
