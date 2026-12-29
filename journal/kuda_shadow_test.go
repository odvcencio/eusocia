package journal

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
)

func checkShadow(t *testing.T, store *Store, runID string) ShadowReport {
	t.Helper()
	want, err := store.LoadState(runID)
	if err != nil {
		t.Fatal(err)
	}
	report, err := store.ReplayShadow(runID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(want, report.State) {
		t.Fatalf("shadow differs from LoadState after %d revisions", report.Revisions)
	}
	return report
}

// Exercise the actual journal writer, including commits from a second handle.
// Each check opens the files again and verifies every prefix from revision one.
func TestKudaShadowRestart(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	store, err := NewStore(t.TempDir())
	must(err)
	const runID = "batch"
	param := eusocia.Value{Kind: eusocia.ValueString, String: "orders"}
	log, err := store.CreateRun(RunMeta{RunID: runID, PipelineID: "import", ActivePID: 701, Params: map[string]eusocia.Value{"source": param}})
	must(err)
	first := NodeRef{NodeID: "batch.work", InstanceID: "batch[0].work"}
	second := NodeRef{NodeID: "batch.work", InstanceID: "batch[1].work"}
	must(log.RecordExpansion("batch", []eusocia.Value{param, param}))
	must(log.RecordRegionAttempt("batch", 3, 5))
	must(log.RecordRaceWon("batch", first.Key()))
	must(log.RecordStarted(first, "a", "store", "api", "store"))
	must(log.RecordStopped(first, "retry", 1, 7))
	must(log.RecordStarted(first, "b", "api"))
	must(log.RecordFaulted(first, "io", "unavailable", []string{"store"}, "v1"))
	must(log.RecordCompletion(first, Completion{Status: StatusDomainFailed, CostMicros: 12, Provisional: true, Interrupted: true}))
	raw := eusocia.Value{Kind: eusocia.ValueString, String: "\xff\x00"}
	must(log.RecordCompletion(second, Completion{Status: StatusOK, CostMicros: 4, Outputs: map[string]eusocia.Value{"raw": raw}}))
	must(log.RecordRunCompleted(StatusDomainFailed, 16))
	before := checkShadow(t, store, runID)
	if before.State.Completed[first.Key()].Interrupted == nil || before.State.Completed[second.Key()].Outputs["raw"].String != raw.String {
		t.Fatal("missing interrupted step or raw payload")
	}

	log, _, err = store.OpenRun(runID)
	must(err)
	must(log.RecordResumed(702, false))
	resumed := checkShadow(t, store, runID)
	if resumed.State.Started[first.Key()].Seq != resumed.MaxSeq || resumed.State.Tries[first.Key()].CostMicros != 12 || resumed.State.RegionTries["batch"].Base != 3 {
		t.Fatal("resume did not restore the interrupted step and region base")
	}
	must(log.RecordCompletion(first, Completion{Status: StatusOK, CostMicros: 21}))
	must(log.RecordNodeWaiting("gate", "approve", "ship?", "", ""))
	_, err = store.RecordApproval(runID, "gate", true, "ready", "operator")
	must(err)
	_, err = store.RecordPause(runID, "break")
	must(err)
	must(log.RecordResumed(703, true))
	must(log.RecordCompletion(NodeRef{NodeID: "gate"}, Completion{Status: StatusOK}))
	_, err = store.RecordSignal(runID, "items", "one")
	must(err)
	_, err = store.RecordSignal(runID, "items", "two")
	must(err)
	must(log.RecordWaiting(first, "signal", "another?", "items", ""))
	must(log.RecordRunSuspended())
	waiting := checkShadow(t, store, runID)
	if !waiting.State.PauseRequested || waiting.State.TotalCostMicros != 25 || len(waiting.State.Deliveries["items"]) != 2 {
		t.Fatal("incorrect unattended resume, replaced cost or signal history")
	}
	_, err = store.RecordCancel(runID, "stop")
	must(err)
	must(log.RecordWaiting(second, "timer", "late", "", "2030-01-02T00:00:00Z"))
	must(log.RecordRunSuspended())
	final := checkShadow(t, store, runID)
	if final.State.Status != StatusCanceled || final.State.WaitingNodeID != "" || final.State.CancelReason != "stop" {
		t.Fatal("late wait revived canceled run")
	}
}

func TestKudaShadowCheckpointFailure(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	log, err := store.CreateRun(RunMeta{RunID: "restart"})
	if err != nil {
		t.Fatal(err)
	}
	// Force the state rename to fail after the durable append.
	if err = os.Rename(log.statePath, log.statePath+".previous"); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(log.statePath, 0700); err != nil {
		t.Fatal(err)
	}
	if err = log.RecordStarted(NodeRef{NodeID: "write"}, "key"); err == nil {
		t.Fatal("checkpoint unexpectedly succeeded")
	}
	report := checkShadow(t, store, "restart")
	if report.Revisions != 2 || report.State.Started["write"].IdempotencyKey != "key" {
		t.Fatal("lost committed start")
	}
	if info, err := os.Stat(log.statePath); err != nil || !info.IsDir() {
		t.Fatal("shadow altered the failed checkpoint")
	}
}

func TestKudaShadowPhysicalPrefix(t *testing.T) {
	const head = "{\"seq\":9,\"kind\":\"run_started\",\"owner_lock\":true,\"active_pid\":92}\n"
	const signal = "{\"seq\":2,\"kind\":\"signal_received\",\"signal_name\":\"q\",\"future\":{\"tag\":0}}\r\n"
	const unknown = "{\"seq\":0,\"kind\":\"future\",\"token\":\"cursor\"}\n"
	const waiting = "{\"seq\":3,\"kind\":\"node_waiting\",\"node_id\":\"x\"}\n"
	prefix := head + "\n" + signal + signal + unknown + waiting
	for _, tail := range []string{"", "{\"seq\":10", "{\"seq\":10,\"kind\":\"run_canceled\"}", "{\n\n"} {
		store, err := NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(store.Root(), "old")
		if err = os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "journal.jsonl")
		if err = os.WriteFile(path, []byte(prefix+tail), 0600); err != nil {
			t.Fatal(err)
		}
		report := checkShadow(t, store, "old")
		if report.ValidBytes != int64(len(prefix)) || report.MaxSeq != 9 || report.Revisions != 5 || report.State.Token != "cursor" || report.State.ActivePID != 92 || len(report.State.Deliveries["q"]) != 2 {
			t.Fatalf("invalid committed prefix for tail %q", tail)
		}
		entries := report.Records(2)
		if len(entries) != 2 || entries[0].Revision != 2 || entries[1].Revision != 3 || entries[1].RunID != "old" || entries[1].Raw != signal || entries[0].PayloadSHA256 != sha256.Sum256([]byte(signal)) {
			t.Fatal("physical duplicates or unknown payload fields lost")
		}
		entries[0].Raw = ""
		if report.Records(2)[0].Raw != signal {
			t.Fatal("caller modified revision index")
		}
		after, err := os.ReadFile(path)
		if err != nil || string(after) != prefix+tail {
			t.Fatal("changed journal bytes")
		}
	}
	if _, err := replayShadow("old", strings.NewReader(head+"{\n"+signal)); err == nil {
		t.Fatal("accepted interior corruption")
	}
	if _, err := replayShadow("old", strings.NewReader(strings.Repeat("\n", shadowLines+1))); err == nil {
		t.Fatal("accepted oversized journal")
	}
	if _, err := replayShadow("old", strings.NewReader("")); err == nil {
		t.Fatal("accepted empty journal")
	}
}

func TestKudaShadowReorderedEvents(t *testing.T) {
	kinds := []EventKind{EventRunStarted, EventRunResumed, EventRunSuspended, EventRunPaused,
		EventRunCanceled, EventRunCompleted, EventNodeStarted, EventNodeStopped,
		EventNodeCompleted, EventNodeFaulted, EventNodeWaiting, EventSignalReceived,
		EventApprovalDecide, EventRaceWon, EventRegionAttempt, EventRegionExpanded}
	statuses := []string{StatusOK, "skipped", StatusDomainFailed, StatusInfraError, "legacy"}
	for seed := int64(1); seed <= 5; seed++ {
		rng := rand.New(rand.NewSource(seed))
		var input bytes.Buffer
		enc := json.NewEncoder(&input)
		// The same identifier can name a signal, a node and a region.
		keys := []string{"__run__", "a", "b", "c"}
		for i := range 100 {
			key := keys[rng.Intn(len(keys))]
			ev := Event{Kind: kinds[rng.Intn(len(kinds))], Seq: uint64(rng.Intn(20)), At: fmt.Sprint(i),
				RunID: "test", NodeID: key, RegionID: key, SignalName: key, SignalPayload: fmt.Sprint(i),
				OwnerLock: i%2 == 0, Unattended: i%3 == 0, Interrupted: i%5 == 0, Attempt: i,
				NodeStatus: statuses[rng.Intn(len(statuses))], Status: statuses[rng.Intn(len(statuses))],
				CostMicros: rng.Int63(), TotalCostMicros: int64(rng.Intn(2) * 50), Secrets: []string{key, "a"}}
			if err := enc.Encode(ev); err != nil {
				t.Fatal(err)
			}
		}
		got, err := replayShadow("test", &input)
		if err != nil || got.Revisions != 100 {
			t.Fatalf("seed %d replayed %d events: %v", seed, got.Revisions, err)
		}
	}
}

func TestKudaShadowBounds(t *testing.T) {
	const signal = "{\"seq\":1,\"kind\":\"future\"}\n"
	prefix := strings.Repeat(signal, shadowRecords)
	got, err := replayShadow("historical", strings.NewReader(prefix))
	if err != nil || got.Revisions != shadowRecords {
		t.Fatalf("at the limit: %d events, %v", got.Revisions, err)
	}
	names := make([]string, shadowSlots)
	for i := range names {
		names[i] = fmt.Sprint(i)
	}
	start := func(ids []string) string {
		data, err := json.Marshal(Event{Kind: EventNodeStarted, NodeID: "step", Seq: 1, Secrets: ids})
		if err != nil {
			t.Fatal(err)
		}
		return string(data) + "\n"
	}
	for _, tc := range []struct{ name, src string }{
		{"too many events", prefix + signal},
		{"too many distinct keys", start(names)},
		{"too many names on one start", start(make([]string, shadowSlots+1))},
		{"malformed raw completion", "{\"seq\":1,\"kind\":\"node_completed\",\"raw\":{\"x\":\"/w==\"}}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			partial, err := replayShadow("bounded", strings.NewReader(tc.src))
			if err == nil || partial.Revisions != 0 {
				t.Fatalf("expected rejection without partial state, got %d events and %v", partial.Revisions, err)
			}
		})
	}
}
