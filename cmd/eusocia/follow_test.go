package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/odvcencio/eusocia/journal"
)

func TestFollowReadsOtherWritersAndDoesNotResume(t *testing.T) {
	id, dir, _, _, _ := startWaitingApproveRunForCLI(t)
	store, err := journal.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	reader, writer := io.Pipe()
	defer reader.Close()
	go func() {
		err := watchStatus(ctx, store, id, "json", true, writer, io.Discard)
		writer.CloseWithError(err)
	}()
	decoder := json.NewDecoder(reader)
	read := func(status, state string) liveStatus {
		t.Helper()
		var s liveStatus
		if err := decoder.Decode(&s); err != nil {
			t.Fatal(err)
		}
		if s.Status != status || s.State != state || s.RunID != id {
			t.Fatalf("got %+v want %s %s", s, status, state)
		}
		return s
	}
	first := read("waiting", "blocked")
	if first.Kind != "permission" || first.Approvals != 1 {
		t.Fatalf("approval %+v", first)
	}
	if _, err = store.RecordApproval(id, "", true, "private-reason", "operator"); err != nil {
		t.Fatal(err)
	}
	next := read("waiting", "blocked")
	if next.Kind != "" || next.Approvals != 0 || !strings.Contains(next.Message, "Ready to resume") {
		t.Fatalf("approved %+v", next)
	}
	if _, err = store.RecordCancel(id, "private-reason"); err != nil {
		t.Fatal(err)
	}
	read("canceled", "idle")
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		t.Fatalf("after cancel: %v", err)
	}
}

func TestStatusFollowInterruptAndOSC(t *testing.T) {
	id, dir, _, _, _ := startWaitingApproveRunForCLI(t)
	out, stderr, code := runCmd(t, "status", "--runs-dir", dir, "--format", "osc", id)
	if code != 0 || !strings.Contains(out, "\x1b]7501;state=blocked:app=eusocia:kind=permission") || strings.Contains(out, id) || strings.Contains(out, dir) {
		t.Fatalf("OSC %q, %q, %d", out, stderr, code)
	}
	_, _, code = runCmd(t, "status", "--runs-dir", dir, "--events", "--follow", id)
	if code != exitUsage {
		t.Fatalf("--events --follow = %d", code)
	}
	store, err := journal.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var b bytes.Buffer
	if err := watchStatus(ctx, store, id, "osc", true, &b, io.Discard); err != nil || !strings.HasSuffix(b.String(), "\x1b]7501;state=idle:app=eusocia\x1b\\") {
		t.Fatalf("%q %v", b.String(), err)
	}
	st, err := store.LoadState(id)
	if err != nil || st.Status != "waiting" || st.CancelRequested || st.ResumeCount != 0 {
		t.Fatalf("watch changed run: %+v %v", st, err)
	}
}

func TestStatusWaitKinds(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct{ kind, signal, until, want string }{
		{"approve", "", "", "blocked"}, {"pause", "", "", "blocked"}, {"pause", "ready", "", "working"},
		{"pause", "", now.Add(time.Hour).Format(time.RFC3339Nano), "working"},
		{"pause", "", now.Add(-time.Hour).Format(time.RFC3339Nano), "blocked"},
		{"subscribe", "", "", "working"},
	} {
		s := summarizeRun(&journal.RunState{Status: "waiting", WaitKind: tc.kind, Waits: map[string]journal.WaitingNode{"w": {NodeID: "w", Kind: tc.kind, Signal: tc.signal, WakeAt: tc.until, Message: "PRIVATE"}}}, false, now)
		if s.State != tc.want || strings.Contains(s.Message, "PRIVATE") {
			t.Errorf("%+v: %+v", tc, s)
		}
	}
}
