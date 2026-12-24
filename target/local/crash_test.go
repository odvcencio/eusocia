package local_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/journal"
	"github.com/odvcencio/eusocia/target/local"
)

// crashRig runs a workflow whose steps append to done.log, then rewinds the
// journal to any earlier point, which is exactly what a crash leaves behind.
type crashRig struct {
	t    *testing.T
	ws   string
	rt   eusocia.Runtime
	plan eusocia.Plan
	// fixable runs fail until a person writes the file "fixed".
	fixable bool
}

func newCrashRig(t *testing.T, src string) *crashRig {
	t.Helper()
	ws := t.TempDir()
	return &crashRig{
		t: t, ws: ws, plan: compileLocalTestPlan(t, src, nil),
		rt: eusocia.Runtime{WorkDir: ws, RunsDir: filepath.Join(ws, "runs"), HistoryDir: filepath.Join(ws, "history")},
	}
}

func (r *crashRig) run() (eusocia.Receipt, error) {
	r.t.Helper()
	return local.NewExecutor(local.LocalOptions{RunID: "r"}).Execute(r.t.Context(), r.plan, r.rt)
}

func (r *crashRig) resume() (eusocia.Receipt, error) {
	r.t.Helper()
	return local.NewExecutor().Resume(r.t.Context(), "r", r.plan, r.rt)
}

func (r *crashRig) store() *journal.Store {
	r.t.Helper()
	s, err := journal.NewStore(r.rt.RunsDir)
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

func (r *crashRig) write(name, data string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.ws, name), []byte(data), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// done returns the lines that steps have appended to done.log so far.
func (r *crashRig) done() []string {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.ws, "done.log"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return strings.Fields(string(data))
}

func (r *crashRig) journalPath() string { return filepath.Join(r.rt.RunsDir, "r", "journal.jsonl") }

func (r *crashRig) journalLines() [][]byte {
	r.t.Helper()
	data, err := os.ReadFile(r.journalPath())
	if err != nil {
		r.t.Fatal(err)
	}
	return bytes.SplitAfter(bytes.TrimSuffix(data, []byte("\n")), []byte("\n"))
}

// crashAfter rewinds the journal to just after the nth completed step and
// rewinds done.log to match, as if the engine died before starting the next.
func (r *crashRig) crashAfter(completions int) {
	r.t.Helper()
	var kept []byte
	for _, line := range r.journalLines() {
		var ev journal.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			r.t.Fatal(err)
		}
		kept = append(kept, line...)
		if ev.Kind == journal.EventNodeCompleted {
			if completions--; completions == 0 {
				break
			}
		}
	}
	if !bytes.HasSuffix(kept, []byte("\n")) {
		kept = append(kept, '\n')
	}
	if err := os.WriteFile(r.journalPath(), kept, 0o644); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(r.rt.RunsDir, "r", "state.json")); err != nil && !os.IsNotExist(err) {
		r.t.Fatal(err)
	}
}

func wantDone(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("steps that ran = %v, want %v", got, want)
	}
}

func wantStatus(t *testing.T, rec eusocia.Receipt, err error, want string) {
	t.Helper()
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if rec.Status != want {
		t.Fatalf("status = %q, want %q (waiting on %q)", rec.Status, want, rec.WaitingNodeID)
	}
}
