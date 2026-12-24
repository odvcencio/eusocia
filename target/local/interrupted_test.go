//go:build unix

package local_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/journal"
	"github.com/odvcencio/eusocia/target/local"
)

func interruptedRig(t *testing.T, attr string) *crashRig {
	t.Helper()
	r := newCrashRig(t, `pipeline "p" {
  exec "charge" { `+attr+` argv = ["sh", "-c", "echo charged >> done.log"] }
  exec "after_charge" { after charge argv = ["sh", "-c", "echo receipt >> done.log"] }
}`)
	rec, err := r.run()
	wantStatus(t, rec, err, "ok")
	// Whether the first attempt had its effect is unknown, which is the point.
	r.crashAt(func(ev journal.Event) bool { return ev.Kind == journal.EventNodeStarted })
	return r
}

func TestInterruptedStepFollowsItsPolicy(t *testing.T) {
	t.Run("default reruns", func(t *testing.T) {
		r := interruptedRig(t, "")
		rec, err := r.resume()
		wantStatus(t, rec, err, "ok")
		wantDone(t, r.done(), "charged", "receipt")
	})
	t.Run("fail", func(t *testing.T) {
		r := interruptedRig(t, `on_interrupt = "fail"`)
		rec, err := r.resume()
		wantStatus(t, rec, err, "domain_failed")
		wantDone(t, r.done())
		if msg := rec.Diagnostic.Steps[0].Error; !strings.Contains(msg, "interrupted") {
			t.Fatalf("step error %q does not say the step was interrupted", msg)
		}
	})
	t.Run("ask then approve", func(t *testing.T) {
		r := interruptedRig(t, `on_interrupt = "ask"`)
		rec, err := r.resume()
		wantStatus(t, rec, err, "waiting")
		wantDone(t, r.done())
		if rec.WaitKind != "approve" || rec.WaitingNodeID != "root.p.charge" {
			t.Fatalf("waiting on %s %q, want approval of the interrupted step", rec.WaitKind, rec.WaitingNodeID)
		}
		if _, err := r.store().RecordApproval("r", "", true, "", ""); err != nil {
			t.Fatal(err)
		}
		// One approval is good for one rerun, not for the next interruption.
		rec, err = r.resume()
		wantStatus(t, rec, err, "ok")
		wantDone(t, r.done(), "charged", "receipt")
		starts := 0
		r.crashAt(func(ev journal.Event) bool {
			if ev.Kind == journal.EventNodeStarted {
				starts++
			}
			return starts == 2
		})
		rec, err = r.resume()
		wantStatus(t, rec, err, "waiting")
		wantDone(t, r.done())
	})
	t.Run("ask then reject", func(t *testing.T) {
		r := interruptedRig(t, `on_interrupt = "ask"`)
		rec, err := r.resume()
		wantStatus(t, rec, err, "waiting")
		if _, err := r.store().RecordApproval("r", "", false, "already paid", ""); err != nil {
			t.Fatal(err)
		}
		rec, err = r.resume()
		wantStatus(t, rec, err, "domain_failed")
		wantDone(t, r.done())
	})
}

// kill -9 on the engine leaves its steps running. A resume must stop them
// before it starts the same step again.
func TestResumeStopsStepsThatOutlivedTheEngine(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("finding leftover steps needs /proc")
	}
	r := interruptedRig(t, "")
	st, err := r.store().LoadState("r")
	if err != nil {
		t.Fatal(err)
	}
	key := st.Started["root.p.charge"].IdempotencyKey
	_, step, ok := strings.Cut(key, ":")
	if !ok || st.Token == "" {
		t.Fatalf("no identity for the step in flight: token %q, %+v", st.Token, st.Started)
	}
	spawn := func(origin string) *exec.Cmd {
		// The shell's child must go too, not only the process we can name.
		cmd := exec.Command("sh", "-c", "sleep 60 & wait")
		cmd.Env = append(os.Environ(), "EUSOCIA_ORIGIN="+origin)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
		return cmd
	}
	mine := st.Token + "/" + step
	leftovers := map[string]string{
		"the step":                  mine,
		"a run inside the step":     mine + ",0123/4567",
		"a step of a run in a step": "0123/4567," + mine,
		"an adapter":                st.Token + "/adapter",
	}
	bystanders := map[string]string{
		"a finished step of this run": st.Token + "/0000",
		"the same step elsewhere":     "0123/" + step,
		"a longer name":               mine + "0",
	}
	running := map[string]*exec.Cmd{}
	for name, origin := range leftovers {
		running[name] = spawn(origin)
	}
	for name, origin := range bystanders {
		running[name] = spawn(origin)
	}
	time.Sleep(50 * time.Millisecond)

	rec, err := r.resume()
	wantStatus(t, rec, err, "ok")
	for name := range leftovers {
		gone := make(chan error, 1)
		go func() { gone <- running[name].Wait() }()
		select {
		case <-gone:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s is still running next to its replacement", name)
		}
	}
	for name := range bystanders {
		if err := syscall.Kill(running[name].Process.Pid, 0); err != nil {
			t.Errorf("%s was stopped: %v", name, err)
		}
	}
	if left := processesFrom(t, mine); left != 0 {
		t.Fatalf("%d processes of the interrupted step are still running", left)
	}
}

func processesFrom(t *testing.T, origin string) int {
	t.Helper()
	envs, err := filepath.Glob("/proc/[0-9]*/environ")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, path := range envs {
		data, _ := os.ReadFile(path)
		if strings.Contains(string(data)+"\x00", "EUSOCIA_ORIGIN="+origin+"\x00") {
			n++
		}
	}
	return n
}

// Stopping the engine is not a decision about the run. A plain cancel is.
func TestAnInterruptedEngineLeavesTheRunResumable(t *testing.T) {
	for _, tc := range []struct {
		name, attrs string
		cause       error
		resumed     string
		done        []string
	}{
		{"interrupted", "", local.ErrInterrupted, "ok", []string{"charged", "charged"}},
		{"interrupted, on_interrupt fail", `on_interrupt = "fail"`, local.ErrInterrupted, "domain_failed", []string{"charged"}},
		{"canceled", "", nil, "", []string{"charged"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCrashRig(t, strings.Replace(chargeOnce, "argv", tc.attrs+" argv", 1))
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			type result struct {
				rec eusocia.Receipt
				err error
			}
			ended := make(chan result, 1)
			go func() {
				rec, err := local.NewExecutor(local.LocalOptions{RunID: "r"}).Execute(ctx, r.plan, r.rt)
				ended <- result{rec, err}
			}()
			waitForDone(t, r, 1)
			cancel(tc.cause)
			got := <-ended
			if got.err == nil || got.rec.Succeeded {
				t.Fatalf("receipt %+v, err %v: want an error", got.rec, got.err)
			}
			st, err := r.store().LoadState("r")
			if err != nil {
				t.Fatal(err)
			}
			r.write("release", "")
			rec, err := r.resume()
			if tc.cause == nil {
				if st.Status != journal.StatusCanceled || err == nil {
					t.Fatalf("journal says %s and resume returned %v, want a run that is canceled for good", st.Status, err)
				}
			} else {
				if !errors.Is(got.err, local.ErrInterrupted) || st.Status != journal.StatusRunning || r.store().RunActive(st, nil) {
					t.Fatalf("err %v, journal status %s: want an interrupted run that nobody owns", got.err, st.Status)
				}
				wantStatus(t, rec, err, tc.resumed)
			}
			wantDone(t, r.done(), tc.done...)
		})
	}
}
