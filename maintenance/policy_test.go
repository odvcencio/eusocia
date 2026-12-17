package main

import (
	"reflect"
	"testing"
	"time"
)

func policyTestGoal(target string, designGoal, workload bool) goal {
	g := goal{
		Signal:     signal{Kind: "feature", Target: target},
		SourceHash: target + "-source",
	}
	if designGoal {
		g.Design = &design{Evidence: target + "-evidence"}
	}
	if workload {
		g.Package = "workload/" + target
	}
	return g
}

func policyTestEvent(g goal, now time.Time) policyEvent {
	return policyEvent{
		Goal: g,
		Ledger: ledger{
			Seen:  map[string]bool{},
			Tried: map[string]time.Time{},
		},
		Now: now,
	}
}

func policyTestRun(t *testing.T, phase string, events ...policyEvent) []string {
	t.Helper()
	got, err := decideEvents(t.TempDir(), phase, events)
	if err != nil {
		t.Fatalf("decideEvents(%q): %v", phase, err)
	}
	return got
}

func TestPolicyAdmissionBoundaries(t *testing.T) {
	now := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name   string
		event  policyEvent
		action string
	}{
		{
			name: "ordinary elapsed just below threshold",
			event: func() policyEvent {
				e := policyTestEvent(policyTestGoal("ordinary-early", false, false), now)
				e.Ledger.Tried[e.Goal.key()] = now.Add(-24*time.Hour + time.Second)
				return e
			}(),
			action: "hold",
		},
		{
			name: "ordinary elapsed at threshold and enough total quota",
			event: func() policyEvent {
				e := policyTestEvent(policyTestGoal("ordinary-ready", false, false), now)
				e.Ledger.Tried[e.Goal.key()] = now.Add(-24 * time.Hour)
				e.Ledger.Requests = allowance - 2
				return e
			}(),
			action: "repair",
		},
		{
			name: "ordinary total quota below threshold",
			event: func() policyEvent {
				e := policyTestEvent(policyTestGoal("ordinary-quota", false, false), now)
				e.Ledger.Tried[e.Goal.key()] = now.Add(-24 * time.Hour)
				e.Ledger.Requests = allowance - 1
				return e
			}(),
			action: "hold",
		},
		{
			name: "design workload elapsed just below threshold",
			event: func() policyEvent {
				g := policyTestGoal("design-early", true, true)
				e := policyTestEvent(g, now)
				e.Ledger.Tried["workload-planner"] = now.Add(-3*time.Hour + time.Second)
				return e
			}(),
			action: "hold",
		},
		{
			name: "design workload elapsed at threshold and both quotas suffice",
			event: func() policyEvent {
				g := policyTestGoal("design-ready", true, true)
				e := policyTestEvent(g, now)
				e.Ledger.Tried["workload-planner"] = now.Add(-3 * time.Hour)
				e.Ledger.Requests = allowance - 5
				e.Ledger.DesignRequests = designAllowance - 5
				return e
			}(),
			action: "recon",
		},
		{
			name: "design workload total quota below threshold",
			event: func() policyEvent {
				g := policyTestGoal("design-total-quota", true, true)
				e := policyTestEvent(g, now)
				e.Ledger.Tried["workload-planner"] = now.Add(-3 * time.Hour)
				e.Ledger.Requests = allowance - 4
				e.Ledger.DesignRequests = designAllowance - 5
				return e
			}(),
			action: "hold",
		},
		{
			name: "design workload design quota below threshold",
			event: func() policyEvent {
				g := policyTestGoal("design-quota", true, true)
				e := policyTestEvent(g, now)
				e.Ledger.Tried["workload-planner"] = now.Add(-3 * time.Hour)
				e.Ledger.Requests = allowance - 5
				e.Ledger.DesignRequests = designAllowance - 4
				return e
			}(),
			action: "hold",
		},
		{
			name: "seen design fingerprint is held",
			event: func() policyEvent {
				g := policyTestGoal("design-seen", true, true)
				e := policyTestEvent(g, now)
				e.Ledger.Tried["workload-planner"] = now.Add(-3 * time.Hour)
				e.Ledger.Seen[g.fingerprint()] = true
				return e
			}(),
			action: "hold",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := policyTestRun(t, "admit", tt.event)
			if want := []string{tt.action}; !reflect.DeepEqual(got, want) {
				t.Fatalf("actions = %v, want %v", got, want)
			}
		})
	}
}

func TestPolicyPhaseTransitions(t *testing.T) {
	now := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name   string
		phase  string
		event  policyEvent
		action string
	}{
		{
			name:  "recon findings and both quotas at three",
			phase: "recon",
			event: func() policyEvent {
				e := policyTestEvent(policyTestGoal("recon-ready", true, false), now)
				e.Findings = 1
				e.Ledger.Requests = allowance - 3
				e.Ledger.DesignRequests = designAllowance - 3
				return e
			}(),
			action: "plan",
		},
		{
			name:  "recon without findings stops",
			phase: "recon",
			event: func() policyEvent {
				e := policyTestEvent(policyTestGoal("recon-empty", false, false), now)
				e.Ledger.Requests = allowance - 3
				e.Ledger.DesignRequests = designAllowance - 3
				return e
			}(),
			action: "stop",
		},
		{
			name:  "recon with insufficient total quota stops",
			phase: "recon",
			event: func() policyEvent {
				e := policyTestEvent(policyTestGoal("recon-quota", true, false), now)
				e.Findings = 2
				e.Ledger.Requests = allowance - 2
				e.Ledger.DesignRequests = designAllowance - 3
				return e
			}(),
			action: "stop",
		},
		{
			name:  "plan valid with both quotas at two",
			phase: "plan",
			event: func() policyEvent {
				e := policyTestEvent(policyTestGoal("plan-ready", true, false), now)
				e.Valid = true
				e.Ledger.Requests = allowance - 2
				e.Ledger.DesignRequests = designAllowance - 2
				return e
			}(),
			action: "implement",
		},
		{
			name:  "plan invalid stops",
			phase: "plan",
			event: func() policyEvent {
				e := policyTestEvent(policyTestGoal("plan-invalid", true, false), now)
				e.Ledger.Requests = allowance - 2
				e.Ledger.DesignRequests = designAllowance - 2
				return e
			}(),
			action: "stop",
		},
		{
			name:  "plan with insufficient design quota stops",
			phase: "plan",
			event: func() policyEvent {
				e := policyTestEvent(policyTestGoal("plan-quota", true, false), now)
				e.Valid = true
				e.Ledger.Requests = allowance - 2
				e.Ledger.DesignRequests = designAllowance - 1
				return e
			}(),
			action: "stop",
		},
		{
			name:  "verified proposal finishes",
			phase: "verify",
			event: func() policyEvent {
				e := policyTestEvent(policyTestGoal("verify-pass", false, false), now)
				e.Passed = true
				return e
			}(),
			action: "finish",
		},
		{
			name:  "retryable first round with two requests remaining retries",
			phase: "verify",
			event: func() policyEvent {
				e := policyTestEvent(policyTestGoal("verify-retry", false, false), now)
				e.Retryable = true
				e.Round = 1
				e.Ledger.Requests = allowance - 2
				return e
			}(),
			action: "retry",
		},
		{
			name:  "retryable first round with one request remaining stops",
			phase: "verify",
			event: func() policyEvent {
				e := policyTestEvent(policyTestGoal("verify-no-quota", false, false), now)
				e.Retryable = true
				e.Round = 1
				e.Ledger.Requests = allowance - 1
				return e
			}(),
			action: "stop",
		},
		{
			name:  "retryable second round stops",
			phase: "verify",
			event: func() policyEvent {
				e := policyTestEvent(policyTestGoal("verify-second-round", false, false), now)
				e.Retryable = true
				e.Round = 2
				e.Ledger.Requests = allowance - 2
				return e
			}(),
			action: "stop",
		},
		{
			name:  "nonretryable failure stops",
			phase: "verify",
			event: func() policyEvent {
				e := policyTestEvent(policyTestGoal("verify-failure", false, false), now)
				e.Round = 1
				e.Ledger.Requests = allowance - 2
				return e
			}(),
			action: "stop",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := policyTestRun(t, tt.phase, tt.event)
			if want := []string{tt.action}; !reflect.DeepEqual(got, want) {
				t.Fatalf("actions = %v, want %v", got, want)
			}
		})
	}
}

func TestPolicyBatchFiltering(t *testing.T) {
	now := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)

	ready := policyTestEvent(policyTestGoal("batch-ready", false, false), now)
	ready.Ledger.Tried[ready.Goal.key()] = now.Add(-24 * time.Hour)
	ready.Ledger.Requests = allowance - 2

	seenGoal := policyTestGoal("batch-seen", true, true)
	seen := policyTestEvent(seenGoal, now)
	seen.Ledger.Tried["workload-planner"] = now.Add(-3 * time.Hour)
	seen.Ledger.Seen[seenGoal.fingerprint()] = true

	designReady := policyTestEvent(policyTestGoal("batch-design", true, true), now)
	designReady.Ledger.Tried["workload-planner"] = now.Add(-3 * time.Hour)
	designReady.Ledger.Requests = allowance - 5
	designReady.Ledger.DesignRequests = designAllowance - 5

	got := policyTestRun(t, "admit", ready, seen, designReady)
	want := []string{"repair", "hold", "recon"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("actions = %v, want %v", got, want)
	}
}
