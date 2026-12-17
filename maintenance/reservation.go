package main

import (
	"encoding/json"
	"fmt"

	"os"
	"path/filepath"
	"strings"
	"time"
)

type plannerReservation struct {
	Dir             string
	Key             string
	Evidence        string
	Phase           string
	PredecessorHash string
	ChargeID        string
}

func reserveRecon(dir string, g goal) error {
	return reservePhase(dir, g, "recon")
}

func reservePlanner(dir string, g goal) error {
	return reservePhase(dir, g, "planner")
}

func reserveImplementers(dir string, g goal) error {
	return reservePhase(dir, g, "implementers")
}

func reservePhase(dir string, g goal, phase string) error {
	if !g.innovative() {
		return fmt.Errorf("goal is not innovative")
	}
	evidence := g.fingerprint()
	if strings.TrimSpace(g.Design.Evidence) == "" {
		return fmt.Errorf("goal fingerprint is blank")
	}

	return withLedger(dir, func(l *ledger) error {
		now := time.Now()
		room, charge := 5, 2
		switch phase {
		case "recon":
			actions, e := decideEvents(dir, "admit", []policyEvent{{Goal: g, Ledger: *l, Now: now}})
			if e != nil {
				return e
			}
			if actions[0] != "recon" {
				return fmt.Errorf("goal is not ready for recon")
			}
		case "planner":
			room, charge = 3, 1
		case "implementers":
			room = 2
		default:
			return fmt.Errorf("unknown reservation phase %q", phase)
		}

		predecessorHash := ""
		if phase != "recon" {
			predecessor := "recon"
			evidenceFile := filepath.Join(dir, "recon.json")
			if phase == "implementers" {
				predecessor = "planner"
				evidenceFile = filepath.Join(dir, "planner.json")
			}
			r := l.DesignPass
			if r == nil || r.Phase != predecessor ||
				r.Dir != dir || r.Key != g.key() || r.Evidence != evidence {
				return fmt.Errorf("matching %s reservation required", predecessor)
			}

			data, err := os.ReadFile(evidenceFile)
			if err != nil {
				return fmt.Errorf("read %s evidence: %w", predecessor, err)
			}
			event := policyEvent{Goal: g, Ledger: *l, Now: now}
			expected, stage := "plan", "recon"
			if phase == "planner" {
				var findings []finding
				if err := json.Unmarshal(data, &findings); err != nil {
					return err
				}
				if len(findings) < 1 || len(findings) > 2 {
					return fmt.Errorf("invalid scout count")
				}
				seen := map[string]bool{}
				for _, f := range findings {
					if (f.Scout != "maple" && f.Scout != "pine") || seen[f.Scout] || len(f.Quote) < 8 || len(f.Quote) > 180 || len(f.Observation) < 16 || len(f.Observation) > 360 {
						return fmt.Errorf("invalid finding")
					}
					seen[f.Scout] = true
				}
				event.Findings = len(findings)
			} else {
				if err := validatePlannerEvidence(data); err != nil {
					return err
				}
				expected, stage, event.Valid = "implement", "plan", true
			}
			actions, err := decideEvents(dir, stage, []policyEvent{event})
			if err != nil {
				return err
			}
			if actions[0] != expected {
				return fmt.Errorf("policy denied %s", phase)
			}
			predecessorHash = digest(data)
		}

		if l.Requests > allowance-room || l.DesignRequests > designAllowance-room {
			return fmt.Errorf("insufficient budget for remaining phases")
		}

		chargeID := stablePhaseChargeID(g.key(), evidence, phase)
		l.Requests += charge
		l.DesignRequests += charge
		if phase == "recon" {
			l.Seen[evidence] = true
			triedKey := g.key()
			if strings.HasPrefix(g.Package, "workload/") {
				triedKey = "workload-planner"
			}
			l.Tried[triedKey] = now
		}
		l.DesignPass = &plannerReservation{
			Dir:             dir,
			Key:             g.key(),
			Evidence:        evidence,
			Phase:           phase,
			PredecessorHash: predecessorHash,
			ChargeID:        chargeID,
		}
		return nil
	})
}

func stablePhaseChargeID(key, evidence, phase string) string {
	return digest([]byte(phase + "\x00" + key + "\x00" + evidence))
}

func validatePlannerEvidence(data []byte) error {
	var answer struct {
		Directive string `json:"directive"`
		Model     string `json:"model"`
	}
	if err := decodeTool(data, &answer); err != nil {
		return fmt.Errorf("invalid planner evidence: %w", err)
	}
	if strings.TrimSpace(answer.Directive) == "" || answer.Model != "openai/gpt-6.3-astra" {
		return fmt.Errorf("planner evidence is not authorized")
	}
	return nil
}
