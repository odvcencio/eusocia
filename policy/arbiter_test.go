package policy

import (
	"fmt"
	"reflect"
	"testing"
)

const batchSource = `arbiter maintainer {
 poll 5s
 source eusocia://maintenance
}

expert rule Name priority 10 per_fact {
 when {
  any e in facts.Event {
   e.phase == "plan"
  }
 }
 then emit Decision {
  key: e.ref,
  action: "implement",
 }
}`

const arbiterTemplate = `arbiter maintainer {
 poll 5s
 source eusocia://maintenance
}

expert rule Name priority 10 per_fact {
 when {
  any e in facts.Event {
   e.phase == "plan"
  }
 }
 then emit Decision {
%s
 }
}`

func TestDecideValidBatchReplay(t *testing.T) {
	events := map[string]map[string]any{
		"evt-1": {"phase": "plan"},
		"evt-3": {"phase": "plan"},
	}

	first, err := Decide(t.Context(), []byte(batchSource), "maintainer", "eusocia://maintenance", events)
	if err != nil {
		t.Fatalf("Decide returned an error: %v", err)
	}

	want := map[string]Decision{
		"evt-1": {Action: "implement", Rule: "Name"},
		"evt-3": {Action: "implement", Rule: "Name"},
	}
	if !reflect.DeepEqual(first, want) {
		t.Fatalf("Decide() = %#v, want %#v", first, want)
	}

	replayed, err := Decide(t.Context(), []byte(batchSource), "maintainer", "eusocia://maintenance", events)
	if err != nil {
		t.Fatalf("replay returned an error: %v", err)
	}
	if !reflect.DeepEqual(replayed, first) {
		t.Fatalf("replay = %#v, want %#v", replayed, first)
	}
}

func TestDecideInvalidSources(t *testing.T) {
	tests := []struct {
		name   string
		source string
	}{
		{name: "malformed", source: "arbiter maintainer {"},
		{name: "unknown declaration", source: "not an arb program"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Decide(t.Context(), []byte(tt.source), "maintainer", "eusocia://maintenance", nil)
			if err == nil {
				t.Fatal("Decide returned no error for invalid source")
			}
		})
	}
}

func TestDecideRejectsMissingUnknownAndAmbiguousKeys(t *testing.T) {
	tests := []struct {
		name   string
		fields string
		events map[string]map[string]any
	}{
		{
			name:   "missing key",
			fields: `action: "implement",`,
			events: map[string]map[string]any{
				"evt-1": {"phase": "plan"},
			},
		},
		{
			name: "unknown key",
			fields: `key: "not-present",
  action: "implement",`,
			events: map[string]map[string]any{
				"evt-1": {"phase": "plan"},
			},
		},
		{
			name: "ambiguous key",
			fields: `key: "evt-1",
  action: "implement",`,
			events: map[string]map[string]any{
				"evt-1": {"phase": "plan"},
				"evt-2": {"phase": "plan"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			source := fmt.Sprintf(arbiterTemplate, tt.fields)
			_, err := Decide(t.Context(), []byte(source), "maintainer", "eusocia://maintenance", tt.events)
			if err == nil {
				t.Fatal("Decide returned no error for invalid decision keys")
			}
		})
	}
}
