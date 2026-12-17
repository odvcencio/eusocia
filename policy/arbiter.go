// Package policy evaluates Arbiter decisions over snapshots of Eusocia events.
package policy

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"m31labs.dev/arbiter/expert"
	"m31labs.dev/arbiter/workflow"
)

// Decision names the action chosen for an event and the rule that emitted it.
type Decision struct {
	Action string
	Rule   string
}

// Decide runs one isolated policy tick. Each input becomes an Event fact with
// ref set to its map key. The named arbiter must emit one Decision per key.
// The caller validates allowed actions and owns all effects.
func Decide(ctx context.Context, source []byte, name, uri string, events map[string]map[string]any) (map[string]Decision, error) {
	if len(strings.TrimSpace(name)) == 0 {
		return nil, fmt.Errorf("arbiter name is empty")
	}
	if len(strings.TrimSpace(uri)) == 0 {
		return nil, fmt.Errorf("source URI is empty")
	}

	ids := make([]string, 0, len(events))
	for id := range events {
		if len(strings.TrimSpace(id)) == 0 {
			return nil, fmt.Errorf("event key is empty")
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)

	facts := make([]expert.Fact, 0, len(ids))
	for _, id := range ids {
		fields := make(map[string]any, len(events[id])+1)
		for key, value := range events[id] {
			fields[key] = value
		}
		fields["ref"] = id
		facts = append(facts, expert.Fact{
			Type:   "Event",
			Key:    id,
			Fields: fields,
		})
	}

	w, err := workflow.Compile(source, workflow.Options{})
	if err != nil {
		return nil, fmt.Errorf("compile workflow: %w", err)
	}
	if sources := w.ExternalSources(); len(sources) != 1 || sources[0] != uri {
		return nil, fmt.Errorf("expected only source %q, got %v", uri, sources)
	}
	if err := w.SetSourceFacts(uri, facts); err != nil {
		return nil, fmt.Errorf("set source facts: %w", err)
	}

	result, err := w.Run(ctx)
	if err != nil {
		return nil, fmt.Errorf("run workflow: %w", err)
	}
	arbiter, ok := result.Arbiters[name]
	if !ok {
		return nil, fmt.Errorf("workflow result has no arbiter %q", name)
	}
	delta := arbiter.Delta
	if delta.StopReason != "quiescent" {
		return nil, fmt.Errorf("arbiter %q stopped with reason %q, want quiescent", name, delta.StopReason)
	}

	decisions := make(map[string]Decision, len(ids))
	for _, outcome := range delta.Outcomes {
		if outcome.Name != "Decision" {
			return nil, fmt.Errorf("arbiter %q produced unexpected outcome %q", name, outcome.Name)
		}
		if outcome.Params == nil {
			return nil, fmt.Errorf("arbiter %q produced a decision with no parameters", name)
		}

		key, ok := outcome.Params["key"].(string)
		if !ok || len(strings.TrimSpace(key)) == 0 {
			return nil, fmt.Errorf("arbiter %q produced a decision with an invalid key", name)
		}
		if _, ok := events[key]; !ok {
			return nil, fmt.Errorf("arbiter %q produced a decision for unknown key %q", name, key)
		}
		if _, duplicate := decisions[key]; duplicate {
			return nil, fmt.Errorf("arbiter %q produced ambiguous decisions for key %q", name, key)
		}

		action, ok := outcome.Params["action"].(string)
		if !ok || len(strings.TrimSpace(action)) == 0 {
			return nil, fmt.Errorf("arbiter %q produced an invalid action for key %q", name, key)
		}
		if len(strings.TrimSpace(outcome.Rule)) == 0 {
			return nil, fmt.Errorf("arbiter %q produced an empty rule for key %q", name, key)
		}

		decisions[key] = Decision{Action: action, Rule: outcome.Rule}
	}

	for _, id := range ids {
		if _, ok := decisions[id]; !ok {
			return nil, fmt.Errorf("arbiter %q produced no decision for key %q", name, id)
		}
	}

	return decisions, nil
}
