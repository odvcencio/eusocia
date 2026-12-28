package local_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/odvcencio/eusocia/journal"
)

// Work with outside effects must be on record before it starts, so a crash
// leaves evidence of what was in flight.
func TestStepsAreJournaledBeforeTheyStart(t *testing.T) {
	r := newCrashRig(t, `pipeline "p" {
  exec "peek" { argv = ["sh", "-c", "cat runs/r/journal.jsonl > seen.jsonl; echo $EUSOCIA_IDEMPOTENCY_KEY >> done.log"] }
}`)
	rec, err := r.run()
	wantStatus(t, rec, err, "ok")
	keys := r.done()
	if len(keys) != 1 || !strings.HasPrefix(keys[0], "r:") {
		t.Fatalf("step saw idempotency key %q, want one starting with the run ID", keys)
	}
	var started bool
	for _, line := range r.journalLines() {
		var ev map[string]any
		if err := json.Unmarshal(line, &ev); err != nil {
			t.Fatal(err)
		}
		if ev["kind"] == "node_started" && ev["node_id"] == "root.p.peek" {
			started = true
			if ev["idempotency_key"] != keys[0] {
				t.Fatalf("journal key %v differs from the key the step saw %q", ev["idempotency_key"], keys[0])
			}
		}
		if ev["kind"] == string(journal.EventNodeCompleted) && !started {
			t.Fatal("completion recorded without an earlier start")
		}
	}
	if !started {
		t.Fatal("the journal has no start record for the step")
	}
}
