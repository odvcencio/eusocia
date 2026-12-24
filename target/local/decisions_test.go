package local_test

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/history"
	"github.com/odvcencio/eusocia/journal"
	"github.com/odvcencio/eusocia/target/local"
)

func isCompleted(node string) func(journal.Event) bool {
	return func(ev journal.Event) bool {
		return ev.Kind == journal.EventNodeCompleted && strings.HasSuffix(ev.NodeID, "."+node)
	}
}

func isStarted(node string) func(journal.Event) bool {
	return func(ev journal.Event) bool {
		return ev.Kind == journal.EventNodeStarted && strings.HasSuffix(ev.NodeID, "."+node)
	}
}

// A step that must not be repeated blindly stays protected however often the
// run is resumed.
func TestInterruptPolicyHoldsForEveryResume(t *testing.T) {
	t.Run("fail", func(t *testing.T) {
		r := interruptedRig(t, `on_interrupt = "fail"`)
		for range 3 {
			rec, err := r.resume()
			wantStatus(t, rec, err, "domain_failed")
			wantDone(t, r.done())
		}
	})
	t.Run("a rejected rerun is asked about again", func(t *testing.T) {
		r := interruptedRig(t, `on_interrupt = "ask"`)
		for i, approve := range []bool{false, false, true} {
			rec, err := r.resume()
			wantStatus(t, rec, err, "waiting")
			wantDone(t, r.done())
			if _, err := r.store().RecordApproval("r", "", approve, "", ""); err != nil {
				t.Fatalf("decision %d: %v", i, err)
			}
			rec, err = r.resume()
			if !approve {
				wantStatus(t, rec, err, "domain_failed")
				continue
			}
			wantStatus(t, rec, err, "ok")
			wantDone(t, r.done(), "charged", "receipt")
		}
	})
}

// The first finisher decides a race for good. A deadline that passes while the
// engine is down must not turn the result around, or add a second winner.
func TestADecidedRaceStaysDecided(t *testing.T) {
	for name, src := range map[string]string{
		"step": `pipeline "p" {
  race "r" {
    shell "yes" { command = "true" }
    pause "deadline" { delay = 20ms }
  }
  shell "ship" { after r when = yes.ok command = "echo ship >> done.log" }
  shell "abort" { after r when = deadline.ok command = "echo abort >> done.log" }
}`,
		"stage": `pipeline "p" {
  race "r" {
    stage "s" { shell "yes" { command = "true" } }
    pause "deadline" { delay = 20ms }
  }
  shell "ship" { after r when = yes.ok command = "echo ship >> done.log" }
  shell "abort" { after r when = deadline.ok command = "echo abort >> done.log" }
}`,
	} {
		t.Run(name, func(t *testing.T) {
			ref := newCrashRig(t, src)
			rec, err := ref.run()
			wantStatus(t, rec, err, "ok")
			wantDone(t, ref.done(), "ship")
			time.Sleep(20 * time.Millisecond)
			lines := ref.journalLines()
			decided := false
			for n := 1; n < len(lines); n++ {
				var ev journal.Event
				if err := json.Unmarshal(lines[n-1], &ev); err != nil {
					t.Fatal(err)
				}
				decided = decided || ev.Kind == journal.EventRaceWon || name == "step" && isCompleted("yes")(ev)
				r := newCrashRig(t, src)
				r.restore(lines, n, false)
				_ = os.Remove(filepath.Join(r.ws, "done.log"))
				rec, err := r.resume()
				wantStatus(t, rec, err, "ok")
				got := strings.Join(r.done(), " ")
				if shipped := isCompleted("ship")(ev) || ev.Kind == journal.EventNodeCompleted && strings.HasSuffix(ev.NodeID, ".abort"); shipped {
					continue
				}
				if got != "ship" && (decided || got != "abort") {
					t.Fatalf("crash after event %d (%s %s): ran %q", n, ev.Kind, ev.NodeID, got)
				}
			}
			if !decided {
				t.Fatal("the journal never recorded who won")
			}
		})
	}
}

// A pause request outlives a crash. Only a person resuming the run lifts it.
func TestRecoveryHonorsAPauseRequest(t *testing.T) {
	r := newCrashRig(t, `pipeline "p" {
  shell "one" { command = "echo one >> done.log" }
  shell "two" { after one command = "echo two >> done.log" }
}`)
	rec, err := r.run()
	wantStatus(t, rec, err, "ok")
	r.crashAt(isStarted("one"))
	if _, err := r.store().RecordPause("r", "hold on"); err != nil {
		t.Fatal(err)
	}
	rec, err = local.NewExecutor(local.LocalOptions{Unattended: true}).Resume(t.Context(), "r", r.plan, r.rt)
	wantStatus(t, rec, err, "waiting")
	wantDone(t, r.done())
	rec, err = r.resume()
	wantStatus(t, rec, err, "ok")
	wantDone(t, r.done(), "one", "two")
}

// Stopping a run is final, even when it lands while the engine is suspending.
func TestStopWinsOverSuspending(t *testing.T) {
	r := newCrashRig(t, `pipeline "p" { worker "w" { command = "x" } }`)
	rec, err := local.NewExecutor(local.LocalOptions{RunID: "r", KindHandlers: map[string]local.NodeHandler{
		"worker": func(context.Context, local.NodeRequest) (local.NodeResponse, error) {
			if _, err := r.store().RecordCancel("r", "stop"); err != nil {
				return local.NodeResponse{}, err
			}
			return local.NodeResponse{Status: "waiting", WaitKind: "review"}, nil
		},
	}}).Execute(t.Context(), r.plan, r.rt)
	st, lerr := r.store().LoadState("r")
	if lerr != nil {
		t.Fatal(lerr)
	}
	if rec.Status != "canceled" || err == nil || st.Status != journal.StatusCanceled {
		t.Fatalf("receipt %s, err %v, journal %s: want a canceled run", rec.Status, err, st.Status)
	}
}

// Money that was spent is spent, whatever the step made of it.
func TestABudgetCountsEveryAttempt(t *testing.T) {
	run := func(t *testing.T, src, status string, cost int64) (*crashRig, *int, local.LocalOptions) {
		r, calls := newCrashRig(t, src), new(int)
		return r, calls, local.LocalOptions{RunID: "r", HistoryBackend: "json", KindHandlers: map[string]local.NodeHandler{
			"worker": func(context.Context, local.NodeRequest) (local.NodeResponse, error) {
				*calls++
				return local.NodeResponse{Status: status, CostMicros: cost}, nil
			},
		}}
	}
	t.Run("attempts that broke", func(t *testing.T) {
		r, calls, opts := run(t, `pipeline "p" { budget = $1.00 worker "a" { command = "x" } }`, "infra_error", 900_000)
		_, _ = local.NewExecutor(opts).Execute(t.Context(), r.plan, r.rt)
		var rec eusocia.Receipt
		for range 4 {
			rec, _ = local.NewExecutor(opts).Resume(t.Context(), "r", r.plan, r.rt)
		}
		if *calls != 2 || rec.CostMicros != 1_800_000 {
			t.Fatalf("%d calls, total %d micros; want 2 and 1800000", *calls, rec.CostMicros)
		}
	})
	for _, tc := range []struct{ name, src string }{
		{"retries before a crash", `pipeline "p" { worker "a" { budget = $1.00 retry 5 command = "x" } }`},
		{"stage retries before a crash", `pipeline "p" { stage "s" { budget = $1.00 retry 5 worker "a" { command = "x" } } }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, calls, opts := run(t, tc.src, "domain_failed", 600_000)
			want, err := local.NewExecutor(opts).Execute(t.Context(), r.plan, r.rt)
			wantStatus(t, want, err, "domain_failed")
			if *calls != 2 {
				t.Fatalf("uninterrupted: %d calls, want 2", *calls)
			}
			// The second attempt had just begun.
			starts := 0
			r.crashAt(func(ev journal.Event) bool {
				if ev.Kind == journal.EventNodeStarted {
					starts++
				}
				return starts == 2
			})
			*calls = 1
			rec, err := local.NewExecutor(opts).Resume(t.Context(), "r", r.plan, r.rt)
			wantStatus(t, rec, err, "domain_failed")
			if *calls != 2 || rec.CostMicros != want.CostMicros {
				t.Fatalf("%d calls, total %d micros; want 2 and %d", *calls, rec.CostMicros, want.CostMicros)
			}
		})
	}
}

// A crash does not hand a step a fresh set of retries.
func TestRetriesAreCountedAcrossACrash(t *testing.T) {
	r := newCrashRig(t, `pipeline "p" { shell "a" { retry 3 command = "echo try >> done.log; exit 1" } }`)
	rec, err := r.run()
	wantStatus(t, rec, err, "domain_failed")
	wantDone(t, r.done(), "try", "try", "try", "try")
	starts := 0
	r.crashAt(func(ev journal.Event) bool {
		if ev.Kind == journal.EventNodeStarted {
			starts++
		}
		return starts == 3
	})
	r.write("done.log", "try\ntry\n")
	rec, err = r.resume()
	wantStatus(t, rec, err, "domain_failed")
	wantDone(t, r.done(), "try", "try", "try", "try")
	// A person who resumes the failed run asks for a new set.
	rec, err = r.resume()
	wantStatus(t, rec, err, "domain_failed")
	if n := len(r.done()); n != 8 {
		t.Fatalf("%d tries after resuming the failed run, want 8", n)
	}
}

// Labels are free text, so they can look like the engine's own item and retry
// tags. Two steps must never share one identity.
func TestAmbiguousLabelsAreRejected(t *testing.T) {
	for _, src := range []string{
		`pipeline "p" {
  stage "s" { retry 1 shell "x" { command = "true" } }
  stage "s~2" { after s shell "x" { command = "true" } }
}`,
		`pipeline "p" {
  loop "l"(max = 2) { shell "x" { command = "true" } } until false
  stage "l[1]" { after l shell "x" { command = "true" } }
}`,
	} {
		_, err := newCrashRig(t, src).run()
		if err == nil || !strings.Contains(err.Error(), "rename") {
			t.Errorf("err = %v, want advice to rename\n%s", err, src)
		}
	}
	rec, err := newCrashRig(t, `pipeline "p" { stage "s~2" { shell "x" { command = "true" } } }`).run()
	wantStatus(t, rec, err, "ok")
}

// Output need not be text. A replayed step has to hand on the same bytes.
func TestReplayedOutputKeepsItsBytes(t *testing.T) {
	r := newCrashRig(t, `pipeline "p" {
  shell "a" { command = "printf 'caf\\351'" }
  exec "b" { after a argv = ["sh", "-c", "printf %s \"$0\" | od -An -tx1 >> done.log", a.stdout] }
}`)
	rec, err := r.run()
	wantStatus(t, rec, err, "ok")
	wantDone(t, r.done(), "63", "61", "66", "e9")
	r.crashAt(isCompleted("a"))
	_ = os.Remove(filepath.Join(r.ws, "done.log"))
	rec, err = r.resume()
	wantStatus(t, rec, err, "ok")
	wantDone(t, r.done(), "63", "61", "66", "e9")
}

// A finished run cannot be resumed, so its history has to be safe before the
// journal says that it is finished.
func TestHistoryIsWrittenBeforeTheRunIsFinished(t *testing.T) {
	r := newCrashRig(t, `pipeline "p" { shell "a" { command = "true" } }`)
	rec, err := local.NewExecutor(local.LocalOptions{RunID: "r", HistoryBackend: "json"}).Execute(t.Context(), r.plan, r.rt)
	wantStatus(t, rec, err, "ok")
	events, err := r.store().ReadEvents("r")
	if err != nil {
		t.Fatal(err)
	}
	last := events[len(events)-1]
	finished, err := time.Parse(time.RFC3339Nano, last.At)
	if err != nil || last.Kind != journal.EventRunCompleted {
		t.Fatalf("last event %+v, %v", last, err)
	}
	var newest time.Time
	err = filepath.WalkDir(filepath.Join(r.rt.HistoryDir, "runs"), func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err == nil && info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if newest.IsZero() || newest.After(finished) {
		t.Fatalf("history written %v, run finished %v", newest, finished)
	}
	hist, err := history.NewStoreWithBackend(r.rt.HistoryDir, history.BackendKind("json"))
	if err != nil {
		t.Fatal(err)
	}
	if res, err := hist.Query(history.QueryFilter{}); err != nil || len(res.DetailedRuns) != 1 {
		t.Fatalf("history: %+v, %v, want one run", res.DetailedRuns, err)
	}
}

func (r *crashRig) filesWith(value string) []string {
	r.t.Helper()
	var hits []string
	err := filepath.WalkDir(r.ws, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		if strings.Contains(string(data), value) {
			hits = append(hits, d.Name())
		}
		return err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	slices.Sort(hits)
	return hits
}

func TestSecretsStayMasked(t *testing.T) {
	const value = "s3cr3t-value"
	t.Run("after a resume", func(t *testing.T) {
		t.Setenv("EUSOCIA_SECRET_DEPLOY_TOKEN", value)
		r := newCrashRig(t, `pipeline "p" {
  shell "login" { env = { TOKEN = secret("deploy-token") } command = "echo $TOKEN > cred" }
  shell "show" { after login command = "cat cred" }
}`)
		r.rt.Secrets = local.EnvSecrets
		rec, err := r.run()
		wantStatus(t, rec, err, "ok")
		r.crashAt(isCompleted("login"))
		// Without the value the engine could not mask it, so it must not go on.
		if err := os.Unsetenv("EUSOCIA_SECRET_DEPLOY_TOKEN"); err != nil {
			t.Fatal(err)
		}
		if _, err := r.resume(); err == nil || !strings.Contains(err.Error(), "EUSOCIA_SECRET_DEPLOY_TOKEN") {
			t.Fatalf("resume without the secret: %v, want an error that names it", err)
		}
		t.Setenv("EUSOCIA_SECRET_DEPLOY_TOKEN", value)
		rec, err = r.resume()
		wantStatus(t, rec, err, "ok")
		if got := r.filesWith(value); !slices.Equal(got, []string{"cred"}) {
			t.Fatalf("the secret is in %v, want only the file that the step wrote", got)
		}
	})
	t.Run("ends in a newline", func(t *testing.T) {
		t.Setenv("EUSOCIA_SECRET_KEY", "-----BEGIN-----\nabcdef\n-----END-----\n")
		r := newCrashRig(t, `pipeline "p" { shell "a" { env = { K = secret("key") } command = "printf %s \"$K\"" } }`)
		r.rt.Secrets = local.EnvSecrets
		rec, err := r.run()
		wantStatus(t, rec, err, "ok")
		if got := r.filesWith("abcdef"); len(got) != 0 {
			t.Fatalf("the secret is in %v", got)
		}
	})
	t.Run("one is the start of another", func(t *testing.T) {
		t.Setenv("EUSOCIA_SECRET_USER", "admin")
		t.Setenv("EUSOCIA_SECRET_PASS", "admin-hunter2")
		r := newCrashRig(t, `pipeline "p" { shell "a" { env = { U = secret("user"), P = secret("pass") } command = "echo $P" } }`)
		r.rt.Secrets = local.EnvSecrets
		for range 8 {
			rec, err := local.NewExecutor(local.LocalOptions{}).Execute(t.Context(), r.plan, r.rt)
			wantStatus(t, rec, err, "ok")
		}
		if got := r.filesWith("hunter2"); len(got) != 0 {
			t.Fatalf("the end of the longer secret is in %v", got)
		}
	})
	t.Run("cached", func(t *testing.T) {
		t.Setenv("EUSOCIA_SECRET_DEPLOY_TOKEN", value)
		r := newCrashRig(t, `pipeline "p" {
  shell "login" { env = { TOKEN = secret("deploy-token") } command = "echo $TOKEN > cred" }
  shell "show" { after login cache = true command = "cat cred" }
}`)
		r.rt.Secrets = local.EnvSecrets
		rec, err := local.NewExecutor(local.LocalOptions{RunID: "r", CacheDir: filepath.Join(r.ws, "cachedir")}).Execute(t.Context(), r.plan, r.rt)
		wantStatus(t, rec, err, "ok")
		if got := r.filesWith(value); !slices.Equal(got, []string{"cred"}) {
			t.Fatalf("the secret is in %v, want only the file that the step wrote", got)
		}
	})
}
