package local_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/journal"
	"github.com/odvcencio/eusocia/target/local"
)

// step is a command that logs its name and idempotency key, so a test can tell
// which logical steps ran and whether any ran twice.
func step(name, extra string) string {
	return fmt.Sprintf(`shell %q { %s }`, name,
		strings.TrimSpace(extra)+fmt.Sprintf("\n command = \"echo %s $EUSOCIA_IDEMPOTENCY_KEY >> done.log; echo out-%s\"", name, name))
}

var crashWorkflows = map[string]string{
	"sequence and parallel": `pipeline "p" {
  ` + step("a", "") + `
  parallel "par" { ` + step("b", "") + "\n" + step("c", "") + ` }
  ` + step("d", "after a, par") + `
}`,
	"for_each": `param source: string = "in.csv"
pipeline "p" {
  for_each row in manifest(source) { ` + step("one", "") + "\n" + step("two", "after one") + ` }
  ` + step("last", "") + `
}`,
	"loop inside for_each": `param source: string = "in.csv"
pipeline "p" {
  for_each row in manifest(source) {
    loop "l"(max = 2) { ` + step("body", "") + ` } until false
  }
}`,
	"approval in for_each": `param source: string = "in.csv"
pipeline "p" {
  for_each row in manifest(source) {
    approve "ok" { message = "go?" }
    ` + step("ship", "after ok") + `
  }
}`,
	"signal and timer in loop": `pipeline "p" {
  loop "l"(max = 2) {
    pause "nap" { delay = 1ms }
    pause "go" { after nap signal = "go" }
    ` + step("act", "after go") + `
  } until false
}`,
	"plain pause beside work": `pipeline "p" {
  pause "hold" { message = "check it" }
  ` + step("side", "") + `
  ` + step("end", "after hold, side") + `
}`,
	// The first attempt at the stage fails, the second succeeds.
	"region retry": `pipeline "p" {
  stage "s" {
    retry 1
    ` + step("build", "") + `
    shell "flaky" {
      after build
      command = "k=$EUSOCIA_IDEMPOTENCY_KEY; grep flaky done.log | grep -qv $k; rc=$?; echo flaky $k >> done.log; exit $rc"
    }
  }
  ` + step("after_s", "after s") + `
}`,
	"stage retry after a timeout": `pipeline "p" {
  stage "s" {
    retry 1
    shell "slow" {
      timeout = 400ms
      command = "k=$EUSOCIA_IDEMPOTENCY_KEY; grep slow done.log | grep -qv $k; rc=$?; echo slow $k >> done.log; test $rc = 0 || sleep 5"
    }
  }
  ` + step("after_s", "after s") + `
}`,
	"stage retry after a gate command": `pipeline "p" {
  stage "s" {
    retry 1
    gate "smoke" {
      command = "k=$EUSOCIA_IDEMPOTENCY_KEY; grep smoke done.log | grep -qv $k; rc=$?; echo smoke $k >> done.log; exit $rc"
    }
  }
  ` + step("after_s", "after s") + `
}`,
	// The person fixes the cause and resumes the failed run.
	"failure that gets fixed": `pipeline "p" {
  ` + step("a", "") + `
  shell "deploy" { after a command = "test -f fixed && echo deploy $EUSOCIA_IDEMPOTENCY_KEY >> done.log" }
  ` + step("end", "after deploy") + `
}`,
	"failure": `pipeline "p" {
  ` + step("ok", "") + `
  shell "bad" { after ok command = "echo bad $EUSOCIA_IDEMPOTENCY_KEY >> done.log; exit 3" }
  ` + step("never", "after bad") + `
}`,
}

type outcome struct {
	status    string
	done      []string
	completed map[string]string
}

func (r *crashRig) fixed() bool {
	_, err := os.Stat(filepath.Join(r.ws, "fixed"))
	return err == nil
}

func (r *crashRig) prepare() {
	r.write("in.csv", "id\na\nb\n")
}

// drive runs to the end, playing the person who approves, signals and resumes.
func (r *crashRig) drive(rec eusocia.Receipt, err error) outcome {
	r.t.Helper()
	for range 40 {
		if err != nil {
			r.t.Fatal(err)
		}
		if rec.Status == journal.StatusDomainFailed && r.fixable && !r.fixed() {
			r.write("fixed", "")
			rec, err = r.resumeFast()
			continue
		}
		if rec.Status != journal.StatusWaiting {
			break
		}
		switch {
		case rec.WaitKind == "approve":
			_, err = r.store().RecordApproval("r", rec.WaitingNodeID, true, "", "")
		case rec.WaitSignal != "":
			_, err = r.store().RecordSignal("r", rec.WaitSignal, "")
		case rec.WaitUntil != "":
			time.Sleep(2 * time.Millisecond)
		}
		if err != nil {
			r.t.Fatal(err)
		}
		rec, err = r.resumeFast()
	}
	st, err := r.store().LoadState("r")
	if err != nil {
		r.t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(r.ws, "done.log"))
	if err != nil {
		r.t.Fatal(err)
	}
	out := outcome{status: rec.Status, completed: map[string]string{}}
	out.done = strings.Split(strings.TrimSpace(string(data)), "\n")
	slices.Sort(out.done)
	for id, c := range st.Completed {
		if len(st.Started) != 0 {
			r.t.Fatalf("finished run still lists steps in flight: %v", st.Started)
		}
		out.completed[id] = c.Status + " " + c.Outputs["stdout"].String
	}
	return out
}

func (r *crashRig) resumeFast() (eusocia.Receipt, error) {
	return local.NewExecutor(local.LocalOptions{HistoryBackend: "json"}).Resume(r.t.Context(), "r", r.plan, r.rt)
}

// The engine can die between any two journal writes, or in the middle of one.
// Wherever that happens, resuming must end exactly like a run that never died:
// same status, same outputs, and every logical step done exactly once.
func TestCrashAnywhereEndsLikeAnUninterruptedRun(t *testing.T) {
	for name, src := range crashWorkflows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ref := newCrashRig(t, src)
			ref.fixable = strings.Contains(src, "test -f fixed")
			ref.prepare()
			want := ref.drive(local.NewExecutor(local.LocalOptions{RunID: "r", HistoryBackend: "json"}).Execute(t.Context(), ref.plan, ref.rt))
			if n := len(slices.Compact(slices.Clone(want.done))); n != len(want.done) {
				t.Fatalf("the uninterrupted run repeated a step: %v", want.done)
			}
			lines := ref.journalLines()
			t.Logf("%d crash points, %d steps, ends %s", 2*(len(lines)-1), len(want.done), want.status)
			for n := 1; n < len(lines); n++ {
				for _, torn := range []bool{false, true} {
					r := &crashRig{t: t, ws: t.TempDir(), plan: ref.plan, fixable: ref.fixable}
					r.rt = eusocia.Runtime{WorkDir: r.ws, RunsDir: filepath.Join(r.ws, "runs"), HistoryDir: filepath.Join(r.ws, "history")}
					r.prepare()
					r.restore(lines, n, torn)
					got := r.drive(r.resumeFast())
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("crash after event %d of %d (torn=%v), %s\n got %+v\nwant %+v", n, len(lines), torn, lines[n-1], got, want)
					}
				}
			}
		})
	}
}

// restore rebuilds a workspace as a crash after the first n events leaves it:
// the effects of completed steps are there, those of later steps are not.
func (r *crashRig) restore(lines [][]byte, n int, torn bool) {
	r.t.Helper()
	keys := map[string]string{}
	var log strings.Builder
	for _, line := range lines[:n] {
		var ev journal.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			r.t.Fatal(err)
		}
		id := journal.NodeRef{NodeID: ev.NodeID, InstanceID: ev.InstanceID}.Key()
		switch ev.Kind {
		case journal.EventNodeStarted:
			keys[id] = ev.IdempotencyKey
		case journal.EventRunCompleted:
			if r.fixable && ev.Status == journal.StatusDomainFailed {
				r.write("fixed", "")
			}
		case journal.EventNodeCompleted:
			if r.fixable && ev.NodeStatus == journal.StatusDomainFailed {
				continue // It failed before it logged anything.
			}
			if key := keys[id]; key != "" {
				fmt.Fprintf(&log, "%s %s\n", ev.NodeID[strings.LastIndex(ev.NodeID, ".")+1:], key)
			}
		}
	}
	if log.Len() > 0 {
		r.write("done.log", log.String())
	}
	data := bytes.Join(lines[:n], nil)
	if torn {
		data = append(data, lines[n][:len(lines[n])/2]...)
	}
	if err := os.MkdirAll(filepath.Dir(r.journalPath()), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(r.journalPath(), data, 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// crashAt leaves the run as it was right after the first event that matches.
func (r *crashRig) crashAt(match func(journal.Event) bool) {
	r.t.Helper()
	lines := r.journalLines()
	for i, line := range lines {
		var ev journal.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			r.t.Fatal(err)
		}
		if match(ev) {
			if err := os.Remove(filepath.Join(r.ws, "done.log")); err != nil && !os.IsNotExist(err) {
				r.t.Fatal(err)
			}
			r.restore(lines, i+1, false)
			return
		}
	}
	r.t.Fatal("no matching event in the journal")
}

// A plain pause ends when a person resumes the run. The engine coming back by
// itself, after a crash or for another branch's timer, must not end it.
func TestOnlyAPersonEndsAPlainPause(t *testing.T) {
	const src = `pipeline "p" {
  pause "hold" { message = "check it" }
  shell "after_hold" { after hold command = "echo released >> done.log" }
}`
	t.Run("crash", func(t *testing.T) {
		r := newCrashRig(t, src)
		rec, err := r.run()
		wantStatus(t, rec, err, "waiting")
		r.crashAt(func(ev journal.Event) bool { return ev.Kind == journal.EventNodeWaiting })
		rec, err = r.resume()
		wantStatus(t, rec, err, "waiting")
		wantDone(t, r.done())
		rec, err = r.resume()
		wantStatus(t, rec, err, "ok")
		wantDone(t, r.done(), "released")
	})
	t.Run("unattended", func(t *testing.T) {
		r := newCrashRig(t, src)
		rec, err := r.run()
		wantStatus(t, rec, err, "waiting")
		rec, err = local.NewExecutor(local.LocalOptions{Unattended: true}).Resume(t.Context(), "r", r.plan, r.rt)
		wantStatus(t, rec, err, "waiting")
		wantDone(t, r.done())
	})
}

// A journal from before iterations were recorded cannot say which items are
// done. Guessing would skip or repeat work, so the resume has to refuse.
func TestResumeRefusesOldJournalsThatLostTrackOfItems(t *testing.T) {
	r := newCrashRig(t, forEachWork)
	r.prepare()
	rec, err := r.run()
	wantStatus(t, rec, err, "ok")
	r.crashAfter(1)
	var old []byte
	for _, line := range r.journalLines() {
		var ev map[string]any
		if err := json.Unmarshal(line, &ev); err != nil {
			t.Fatal(err)
		}
		if ev["kind"] == "node_started" || ev["kind"] == "region_expanded" {
			continue
		}
		for _, k := range []string{"instance_id", "format", "owner_lock", "active_pid"} {
			delete(ev, k)
		}
		data, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		old = append(append(old, data...), '\n')
	}
	if err := os.WriteFile(r.journalPath(), old, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.resume(); err == nil || !strings.Contains(err.Error(), "start a new run") {
		t.Fatalf("resume of an old journal: %v, want a refusal that says what to do", err)
	}
}

// Losing the record of a finished step means it runs again after a crash, so
// the run must not carry on as if nothing happened.
func TestRunFailsWhenAnOutcomeCannotBeRecorded(t *testing.T) {
	r := newCrashRig(t, `pipeline "p" {
  shell "breaks" { command = "echo one >> done.log; rm runs/r/journal.jsonl; mkdir runs/r/journal.jsonl" }
  shell "next" { after breaks command = "echo two >> done.log" }
}`)
	rec, err := r.run()
	if err == nil || rec.Succeeded {
		t.Fatalf("run reported %q, %v after losing its journal", rec.Status, err)
	}
	wantDone(t, r.done(), "one")
}
