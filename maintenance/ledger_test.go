package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func ledgerTestGoal(target, evidence string) goal {
	return goal{
		Signal:     signal{Kind: "feature", Target: target},
		SourceHash: target,
		Design:     &design{Evidence: evidence},
	}
}

func ledgerTestDir(t *testing.T, parent, name string) string {
	t.Helper()
	dir := filepath.Join(parent, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func ledgerEvidence(t *testing.T, dir string) {
	t.Helper()
	if err := save(filepath.Join(dir, "recon.json"), []finding{{Scout: "maple", Quote: "test evidence", Observation: "verified test observation"}}); err != nil {
		t.Fatal(err)
	}
	if err := save(filepath.Join(dir, "planner.json"), map[string]string{"directive": "improve the test fixture", "model": "openai/gpt-6.3-astra"}); err != nil {
		t.Fatal(err)
	}
}
func ledgerTestPass(t *testing.T, dir string, g goal) error {
	t.Helper()
	if err := reserveRecon(dir, g); err != nil {
		return err
	}
	ledgerEvidence(t, dir)
	if err := reservePlanner(dir, g); err != nil {
		return err
	}
	return reserveImplementers(dir, g)
}

func TestReservePhasesChargeExactRequests(t *testing.T) {
	parent := t.TempDir()
	dir := ledgerTestDir(t, parent, "pass")
	g := ledgerTestGoal("target", "evidence")

	check := func(want int) {
		t.Helper()
		l, err := loadLedger(dir, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if l.DesignRequests != want {
			t.Fatalf("design requests = %d, want %d", l.DesignRequests, want)
		}
		if l.Requests != want {
			t.Fatalf("Requests = %d, want %d", l.Requests, want)
		}
	}

	if err := reserveRecon(dir, g); err != nil {
		t.Fatal(err)
	}
	check(2)
	ledgerEvidence(t, dir)
	if err := reservePlanner(dir, g); err != nil {
		t.Fatal(err)
	}
	check(3)
	if err := reserveImplementers(dir, g); err != nil {
		t.Fatal(err)
	}
	check(5)
}

func TestReserveRefusesWhenFewerThanFiveDesignRequestsRemain(t *testing.T) {
	parent := t.TempDir()
	dir := ledgerTestDir(t, parent, "pass")
	l, err := loadLedger(dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	l.DesignRequests = 20
	if err := save(ledgerFile(dir), l); err != nil {
		t.Fatal(err)
	}

	if err := ledgerTestPass(t, dir, ledgerTestGoal("target", "evidence")); err == nil {
		t.Fatal("expected reservation to fail with fewer than five design requests remaining")
	}
}

func TestReserveRefusesWhenFewerThanFiveTotalRequestsRemain(t *testing.T) {
	parent := t.TempDir()
	dir := ledgerTestDir(t, parent, "pass")
	l, err := loadLedger(dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	l.Requests = 92
	if err := save(ledgerFile(dir), l); err != nil {
		t.Fatal(err)
	}

	if err := ledgerTestPass(t, dir, ledgerTestGoal("target", "evidence")); err == nil {
		t.Fatal("expected reservation to fail with fewer than five total requests remaining")
	}
}

func TestReserveAllowsLastFiveRequests(t *testing.T) {
	parent := t.TempDir()
	dir := ledgerTestDir(t, parent, "pass")
	l, err := loadLedger(dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	l.DesignRequests = 19
	l.Requests = 91
	if err := save(ledgerFile(dir), l); err != nil {
		t.Fatal(err)
	}

	if err := ledgerTestPass(t, dir, ledgerTestGoal("target", "evidence")); err != nil {
		t.Fatalf("reservation with exactly five requests remaining failed: %v", err)
	}
}

func TestReserveRejectsOutOfOrderPhase(t *testing.T) {
	parent := t.TempDir()
	dir := ledgerTestDir(t, parent, "pass")
	if err := reservePlanner(dir, ledgerTestGoal("target", "evidence")); err == nil {
		t.Fatal("expected planner reservation out of order to fail")
	}
}

func TestReserveRejectsWrongGoal(t *testing.T) {
	parent := t.TempDir()
	dir := ledgerTestDir(t, parent, "pass")
	if err := reserveRecon(dir, ledgerTestGoal("target", "evidence")); err != nil {
		t.Fatal(err)
	}
	if err := reservePlanner(dir, ledgerTestGoal("other-target", "other-evidence")); err == nil {
		t.Fatal("expected reservation for a different goal to fail")
	}
}

func TestReserveRejectsWrongDirectory(t *testing.T) {
	parent := t.TempDir()
	reconDir := ledgerTestDir(t, parent, "recon")
	plannerDir := ledgerTestDir(t, parent, "planner")
	g := ledgerTestGoal("target", "evidence")

	if err := reserveRecon(reconDir, g); err != nil {
		t.Fatal(err)
	}
	if err := reservePlanner(plannerDir, g); err == nil {
		t.Fatal("expected reservation in a different directory to fail")
	}
}

func TestReserveRejectsDuplicatePhase(t *testing.T) {
	parent := t.TempDir()
	dir := ledgerTestDir(t, parent, "pass")
	g := ledgerTestGoal("target", "evidence")

	if err := reserveRecon(dir, g); err != nil {
		t.Fatal(err)
	}
	if err := reserveRecon(dir, g); err == nil {
		t.Fatal("expected duplicate phase reservation to fail")
	}
}

func TestReserveRejectsDuplicateEvidence(t *testing.T) {
	parent := t.TempDir()
	firstDir := ledgerTestDir(t, parent, "first")
	secondDir := ledgerTestDir(t, parent, "second")

	if err := reserveRecon(firstDir, ledgerTestGoal("first-target", "shared-evidence")); err != nil {
		t.Fatal(err)
	}
	if err := reserveRecon(secondDir, ledgerTestGoal("second-target", "shared-evidence")); err == nil {
		t.Fatal("expected duplicate evidence reservation to fail")
	}
}
func TestLedgerUTCRollover(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "pass")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	triedAt := time.Date(2026, time.May, 31, 23, 0, 0, 0, time.UTC)
	prior := ledger{
		Day:            "2026-05-31",
		Requests:       23,
		DesignRequests: 18,
		Seen:           map[string]bool{"feature:evidence": true},
		Tried:          map[string]time.Time{"target@source": triedAt},
	}
	b, err := json.Marshal(prior)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ledgerFile(dir), b, 0o600); err != nil {
		t.Fatal(err)
	}

	// This local time is already June 1 in UTC.
	now := time.Date(2026, time.May, 31, 20, 30, 0, 0, time.FixedZone("west", -4*60*60))
	l, err := loadLedger(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	if l.Day != "2026-06-01" {
		t.Fatalf("ledger day is %q; want 2026-06-01", l.Day)
	}
	if l.Requests != 0 || l.DesignRequests != 0 {
		t.Fatalf("usage did not reset at UTC rollover: requests=%d design requests=%d", l.Requests, l.DesignRequests)
	}
	if !l.Seen["feature:evidence"] {
		t.Fatal("UTC rollover discarded seen evidence")
	}
	if !l.Tried["target@source"].Equal(triedAt) {
		t.Fatal("UTC rollover discarded tried timestamp")
	}
}

func TestLedgerReadyWorkloadCooldownIsThreeHours(t *testing.T) {
	now := time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)
	workload := goal{
		Package: "workload/example", Design: &design{Evidence: "x"},
		Signal:     signal{Kind: "feature", Target: "workload-target"},
		SourceHash: "workload-source",
	}
	ordinary := goal{
		Package:    "example",
		Signal:     signal{Kind: "feature", Target: "ordinary-target"},
		SourceHash: "ordinary-source",
	}

	l := ledger{
		Seen: map[string]bool{},
		Tried: map[string]time.Time{
			"workload-planner": now.Add(-2 * time.Hour),
			ordinary.key():     now.Add(-2 * time.Hour),
		},
	}
	if l.ready(workload, now) {
		t.Fatal("workload goal was ready before its three-hour cooldown elapsed")
	}
	if l.ready(ordinary, now) {
		t.Fatal("ordinary goal was ready before its regular cooldown elapsed")
	}

	l.Tried["workload-planner"] = now.Add(-3 * time.Hour)
	if !l.ready(workload, now) {
		t.Fatal("workload goal was not ready after its three-hour cooldown")
	}
	l.Tried[ordinary.key()] = now.Add(-3 * time.Hour)
	if l.ready(ordinary, now) {
		t.Fatal("three-hour workload cooldown incorrectly applied to an ordinary goal")
	}
}
