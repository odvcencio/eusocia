package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/odvcencio/eusocia/policy"
)

//go:embed architect.arb
var architect []byte

type policyEvent struct {
	Goal      goal
	Ledger    ledger
	Now       time.Time
	Findings  int
	Round     int
	Valid     bool
	Passed    bool
	Retryable bool
}

type policyAuditEntry struct {
	Ref          string         `json:"ref"`
	Fields       map[string]any `json:"fields"`
	Outcome      string         `json:"outcome"`
	Rule         string         `json:"rule"`
	GoalKey      string         `json:"goal_key"`
	Fingerprint  string         `json:"fingerprint"`
	PolicyDigest string         `json:"policy_digest"`
}

func decideEvents(dir string, phase string, events []policyEvent) ([]string, error) {
	if len(events) == 0 {
		return []string{}, nil
	}
	switch phase {
	case "admit", "recon", "plan", "verify":
	default:
		return nil, fmt.Errorf("unknown maintenance policy phase %q", phase)
	}

	policyDigest := digest(architect)

	facts := make(map[string]map[string]any, len(events))
	refs := make([]string, len(events))
	seenRefs := make(map[string]bool, len(events))
	entryFields := make([]map[string]any, len(events))

	for i, event := range events {
		snapshot := event.Ledger
		g := event.Goal
		fingerprint := g.fingerprint()
		workload := g.innovative() && strings.HasPrefix(g.Package, "workload/")
		triedKey := g.key()
		if workload {
			triedKey = "workload-planner"
		}

		now := event.Now
		if now.IsZero() {
			return nil, fmt.Errorf("missing event time")
		}
		elapsed := 86400.0
		if tried, ok := snapshot.Tried[triedKey]; ok {
			elapsed = now.Sub(tried).Seconds()
			if elapsed < 0 {
				elapsed = 0
			}
			if elapsed > 86400 {
				elapsed = 86400
			}
		}

		round := event.Round
		if round == 0 {
			round = 1
		}
		if round != 1 && round != 2 {
			return nil, fmt.Errorf("invalid round %d", round)
		}

		fields := map[string]any{
			"phase":       phase,
			"design":      g.innovative(),
			"seen":        fingerprint != "" && snapshot.Seen[fingerprint],
			"workload":    workload,
			"elapsed":     elapsed,
			"total_left":  float64(allowance - snapshot.Requests),
			"design_left": float64(designAllowance - snapshot.DesignRequests),
			"findings":    float64(event.Findings),
			"valid":       event.Valid,
			"passed":      event.Passed,
			"retryable":   event.Retryable,
			"round":       float64(round),
		}

		refInput := struct {
			Dir          string         `json:"dir"`
			Phase        string         `json:"phase"`
			GoalKey      string         `json:"goal_key"`
			Fingerprint  string         `json:"fingerprint"`
			SignalKind   string         `json:"signal_kind"`
			Fields       map[string]any `json:"fields"`
			PolicyDigest string         `json:"policy_digest"`
		}{
			Dir:          dir,
			Phase:        phase,
			GoalKey:      g.key(),
			Fingerprint:  fingerprint,
			SignalKind:   g.Signal.Kind,
			Fields:       fields,
			PolicyDigest: policyDigest,
		}
		refBytes, err := json.Marshal(refInput)
		if err != nil {
			return nil, fmt.Errorf("marshal maintenance event reference: %w", err)
		}
		ref := digest(refBytes)
		if seenRefs[ref] {
			return nil, fmt.Errorf("duplicate maintenance event key %s", ref)
		}
		seenRefs[ref] = true
		refs[i] = ref

		fields["ref"] = ref
		facts[ref] = fields
		entryFields[i] = fields
	}

	decisions, err := policy.Decide(context.Background(), architect, "maintainer", "eusocia://maintenance", facts)
	if err != nil {
		return nil, fmt.Errorf("decide maintenance events: %w", err)
	}
	if len(decisions) != len(events) {
		return nil, fmt.Errorf("maintenance policy returned %d decisions for %d events", len(decisions), len(events))
	}

	actions := make([]string, len(events))
	audit := make([]policyAuditEntry, len(events))
	for i, event := range events {
		ref := refs[i]
		decision, ok := decisions[ref]
		if !ok {
			return nil, fmt.Errorf("maintenance policy omitted decision for %s", ref)
		}
		switch phase {
		case "admit":
			if decision.Action != "recon" && decision.Action != "repair" && decision.Action != "hold" {
				return nil, fmt.Errorf("invalid maintenance admission action %q", decision.Action)
			}
		case "recon":
			if decision.Action != "plan" && decision.Action != "stop" {
				return nil, fmt.Errorf("invalid maintenance reconnaissance action %q", decision.Action)
			}
		case "plan":
			if decision.Action != "implement" && decision.Action != "stop" {
				return nil, fmt.Errorf("invalid maintenance planning action %q", decision.Action)
			}
		case "verify":
			if decision.Action != "finish" && decision.Action != "retry" && decision.Action != "stop" {
				return nil, fmt.Errorf("invalid maintenance verification action %q", decision.Action)
			}
		}
		actions[i] = decision.Action
		audit[i] = policyAuditEntry{
			Ref:          ref,
			Fields:       entryFields[i],
			Outcome:      decision.Action,
			Rule:         decision.Rule,
			GoalKey:      event.Goal.key(),
			Fingerprint:  event.Goal.fingerprint(),
			PolicyDigest: policyDigest,
		}
	}

	if dir != "" {
		auditBytes, err := json.Marshal(audit)
		if err != nil {
			return nil, fmt.Errorf("marshal maintenance policy audit: %w", err)
		}
		auditPath := filepath.Join(dir, "policy-"+digest(auditBytes)+".json")
		if err := save(auditPath, audit); err != nil {
			return nil, fmt.Errorf("save maintenance policy audit: %w", err)
		}
	}

	return actions, nil
}
