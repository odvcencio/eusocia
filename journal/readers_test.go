package journal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
)

func newTestRun(t *testing.T, id string) (*Store, *RunLog, string) {
	t.Helper()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rl, err := store.CreateRun(RunMeta{RunID: id, PipelineID: "p"})
	if err != nil {
		t.Fatal(err)
	}
	return store, rl, filepath.Join(store.Root(), id, "journal.jsonl")
}

func completeNode(t *testing.T, rl *RunLog, id string) {
	t.Helper()
	if err := rl.RecordNodeCompleted(id, StatusOK, nil, eusocia.StepDiagnostic{NodeID: id}, 0); err != nil {
		t.Fatal(err)
	}
}

func appendRaw(t *testing.T, path, data string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(data); err != nil {
		t.Fatal(err)
	}
}

// A reader can look at the journal while another process is halfway through
// writing a line. It must leave those bytes alone, or the writer loses the event.
func TestReadersLeaveAnAppendInProgressIntact(t *testing.T) {
	const line = `{"seq":2,"kind":"node_completed","at":"2026-12-24T00:00:00Z","node_id":"a","node_status":"ok"}` + "\n"
	reads := map[string]func(*Store) error{
		"OpenRun":   func(s *Store) error { _, _, err := s.OpenRun("r"); return err },
		"LoadState": func(s *Store) error { _, err := s.LoadState("r"); return err },
		"ListRuns":  func(s *Store) error { _, err := s.ListRuns(ListFilter{}); return err },
	}
	for name, read := range reads {
		t.Run(name, func(t *testing.T) {
			store, _, path := newTestRun(t, "r")
			appendRaw(t, path, line[:40])
			if err := read(store); err != nil {
				t.Fatal(err)
			}
			appendRaw(t, path, line[40:])
			st, err := store.LoadState("r")
			if err != nil {
				t.Fatalf("journal unreadable after a concurrent read: %v", err)
			}
			if _, ok := st.Completed["a"]; !ok {
				t.Fatal("the completion being written during the read was lost")
			}
		})
	}
}

// Damage in the middle of the file is not a torn tail. An append must report
// it instead of cutting away the valid events that follow it.
func TestAppendKeepsEventsAfterMidFileDamage(t *testing.T) {
	store, rl, path := newTestRun(t, "r")
	other, _, err := store.OpenRun("r")
	if err != nil {
		t.Fatal(err)
	}
	appendRaw(t, path, "{damaged\n")
	appendRaw(t, path, `{"seq":3,"kind":"node_completed","node_id":"b","node_status":"ok"}`+"\n")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, handle := range map[string]*RunLog{"writer": rl, "second handle": other} {
		if err := handle.RecordNodeCompleted("c", StatusOK, nil, eusocia.StepDiagnostic{}, 0); err == nil {
			t.Errorf("%s: append to a damaged journal succeeded", name)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(after), string(before)) {
		t.Fatalf("append removed events from a damaged journal:\nbefore %q\nafter  %q", before, after)
	}
}
