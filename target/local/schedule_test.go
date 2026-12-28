package local_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/target/local"
)

// gauge runs "worker" steps and lets a test decide how long each one takes.
type gauge struct {
	mu       sync.Mutex
	running  int
	peak     int
	started  map[string]chan struct{}
	finished []string
	during   func(ctx context.Context, g *gauge, id string) error
}

func (g *gauge) startedChan(id string) chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.started == nil {
		g.started = map[string]chan struct{}{}
	}
	if g.started[id] == nil {
		g.started[id] = make(chan struct{})
	}
	return g.started[id]
}

// await fails the step, not the whole test binary, when id never starts.
func (g *gauge) await(ctx context.Context, id string) error {
	select {
	case <-g.startedChan(id):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(3 * time.Second):
		return fmt.Errorf("%s did not start while this step was running", id)
	}
}

func (g *gauge) handle(ctx context.Context, req local.NodeRequest) (local.NodeResponse, error) {
	id := strings.TrimPrefix(req.InstanceID, "root.p.")
	ch := g.startedChan(id)
	g.mu.Lock()
	select {
	case <-ch:
	default:
		close(ch)
	}
	g.running++
	g.peak = max(g.peak, g.running)
	g.mu.Unlock()
	var err error
	if g.during != nil {
		err = g.during(ctx, g, id)
	}
	g.mu.Lock()
	g.running--
	g.finished = append(g.finished, id)
	g.mu.Unlock()
	return local.NodeResponse{Status: "ok", Outputs: map[string]eusocia.Value{"stdout": {Kind: eusocia.ValueString, String: "out of " + id}}}, err
}

func (g *gauge) run(t *testing.T, src string, opts local.LocalOptions, rows int) (*crashRig, eusocia.Receipt) {
	t.Helper()
	r := newCrashRig(t, src)
	var csv strings.Builder
	csv.WriteString("id\n")
	for i := range rows {
		fmt.Fprintf(&csv, "%d\n", i)
	}
	r.write("in.csv", csv.String())
	opts.RunID, opts.HistoryBackend = "r", "json"
	opts.KindHandlers = map[string]local.NodeHandler{"worker": g.handle}
	rec, err := local.NewExecutor(opts).Execute(t.Context(), r.plan, r.rt)
	wantStatus(t, rec, err, "ok")
	return r, rec
}

// Each case can only finish if the named step starts while another still runs.
func TestAStepStartsAsSoonAsItsOwnInputsAreDone(t *testing.T) {
	for _, tc := range []struct{ name, src, blocked, needs string }{
		{"beside a slow step", `pipeline "p" {
  worker "a" { command = "x" } worker "b" { after a command = "x" }
  worker "slow" { command = "x" } }`, "slow", "b"},
		{"after a short stage beside a slow step", `pipeline "p" { parallel "all" {
  stage "short" { worker "a" { command = "x" } }
  worker "b" { after short command = "x" }
  worker "slow" { command = "x" } } }`, "all.slow", "all.b"},
		{"next item of a for_each", `param source: string = "in.csv"
pipeline "p" { for_each row in manifest(source) { worker "w" { command = "x" } } }`, "for_row[0].w", "for_row[2].w"},
		{"later step of another item", `param source: string = "in.csv"
pipeline "p" { for_each row in manifest(source) {
  worker "w" { command = "x" } worker "v" { after w command = "x" } } }`, "for_row[0].w", "for_row[2].v"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := &gauge{during: func(ctx context.Context, g *gauge, id string) error {
				if id == tc.blocked {
					return g.await(ctx, tc.needs)
				}
				return nil
			}}
			g.run(t, tc.src, local.LocalOptions{}, 3)
		})
	}
}

func TestParallelismLimits(t *testing.T) {
	many := `pipeline "p" { parallel "all" {` + strings.Repeat("\n", 1)
	for i := range 12 {
		many += fmt.Sprintf("  worker \"w%d\" { command = \"x\" }\n", i)
	}
	many += "} }"
	each := func(setting string) string {
		return `param source: string = "in.csv"
pipeline "p" { for_each row in manifest(source) { ` + setting + ` worker "w" { command = "x" } } }`
	}
	for _, tc := range []struct {
		name, src string
		opts      local.LocalOptions
		peak      int
	}{
		{"steps of the whole run", many, local.LocalOptions{MaxParallel: 3}, 3},
		{"items, by the limit of the run", each(""), local.LocalOptions{MaxParallel: 3}, 3},
		{"items, by their own limit", each("concurrency = 2"), local.LocalOptions{}, 2},
		{"items, one at a time", each("concurrency = 1"), local.LocalOptions{}, 1},
		{"items of a literal list", strings.Replace(each("concurrency = 2"), "manifest(source)", "[1, 2, 3, 4, 5, 6, 7, 8]", 1), local.LocalOptions{}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := &gauge{during: func(ctx context.Context, g *gauge, id string) error {
				time.Sleep(20 * time.Millisecond)
				return nil
			}}
			g.run(t, tc.src, tc.opts, 12)
			if g.peak != tc.peak {
				t.Fatalf("at most %d steps ran at once, want %d", g.peak, tc.peak)
			}
		})
	}
}

// Items finish in reverse here. Each must still see its own values, and what
// follows the for_each sees the last item, as when items ran in turn.
func TestParallelItemsKeepTheirResultsApart(t *testing.T) {
	r := newCrashRig(t, `param source: string = "in.csv"
pipeline "p" {
  for_each row in manifest(source) {
    exec "one" { argv = ["sh", "-c", "sleep 0.$((5 - $0)); echo one-$0", row.id] }
    exec "two" { after one argv = ["sh", "-c", "echo $0/$1 >> done.log", row.id, one.stdout] }
  }
  exec "after" { after row argv = ["sh", "-c", "echo last:$0 >> done.log", one.stdout] }
}`)
	r.write("in.csv", "id\n1\n2\n3\n4\n")
	rec, err := r.run()
	wantStatus(t, rec, err, "ok")
	got := r.done()
	want := "4/one-4 3/one-3 2/one-2 1/one-1 last:one-4"
	if strings.Join(got, " ") != want {
		t.Fatalf("got %v, want %s", got, want)
	}
}

// Rounds of a loop still run in turn, and see what the round before produced.
func TestLoopRoundsSeeThePreviousRound(t *testing.T) {
	r := newCrashRig(t, `pipeline "p" {
  loop "l"(max = 5, seed = "x") {
    exec "n" { argv = ["sh", "-c", "echo $0 >> done.log; printf %s x$0", state] }
    yield = n.stdout
  } until n.stdout == "xxxx"
}`)
	rec, err := r.run()
	wantStatus(t, rec, err, "ok")
	wantDone(t, r.done(), "x", "xx", "xxx")
}

// Waiting for a free slot is not the step's fault, so it does not count
// against the step's timeout. It shows up as queue time.
func TestQueueTimeIsNotRunTime(t *testing.T) {
	g := &gauge{during: func(context.Context, *gauge, string) error {
		time.Sleep(300 * time.Millisecond)
		return nil
	}}
	_, rec := g.run(t, `pipeline "p" {
  worker "a" { timeout = 500ms command = "x" }
  worker "b" { timeout = 500ms command = "x" }
  worker "c" { timeout = 500ms command = "x" }
}`, local.LocalOptions{MaxParallel: 1}, 0)
	var queued int64
	for _, step := range rec.Diagnostic.Steps {
		queued = max(queued, step.QueueMS)
		if step.DurationMS > 500 {
			t.Errorf("%s: %d ms of run time include the wait for a slot", step.NodeID, step.DurationMS)
		}
	}
	if queued < 500 {
		t.Errorf("the last step reports %d ms in the queue, want about 600", queued)
	}
}

// A step that never got its turn before the run was stopped must not look as if
// it had started.
func TestCanceledInTheQueueMeansNeverStarted(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	g := &gauge{during: func(ctx context.Context, _ *gauge, _ string) error {
		cancel()
		<-ctx.Done()
		return ctx.Err()
	}}
	r := newCrashRig(t, `pipeline "p" { worker "a" { command = "x" } worker "b" { command = "x" } }`)
	_, err := local.NewExecutor(local.LocalOptions{
		RunID: "r", HistoryBackend: "json", MaxParallel: 1,
		KindHandlers: map[string]local.NodeHandler{"worker": g.handle},
	}).Execute(ctx, r.plan, r.rt)
	if err == nil {
		t.Fatal("a canceled run reported success")
	}
	started := 0
	for _, line := range r.journalLines() {
		if strings.Contains(string(line), `"kind":"node_started"`) {
			started++
		}
	}
	if started != 1 || len(g.finished) != 1 {
		t.Fatalf("%d steps recorded a start and %d ran, want 1 and 1", started, len(g.finished))
	}
}

// Two items must never be released by the same delivery.
func TestParallelItemsShareSignalsFairly(t *testing.T) {
	r := newCrashRig(t, `param source: string = "in.csv"
pipeline "p" {
  for_each row in manifest(source) {
    pause "go" { signal = "go" }
    exec "act" { after go argv = ["sh", "-c", "echo $0 >> done.log", row.id] }
  }
}`)
	r.write("in.csv", "id\na\nb\nc\nd\n")
	rec, err := r.run()
	wantStatus(t, rec, err, "waiting")
	for range 2 {
		if _, err := r.store().RecordSignal("r", "go", ""); err != nil {
			t.Fatal(err)
		}
	}
	rec, err = r.resume()
	wantStatus(t, rec, err, "waiting")
	if n := len(r.done()); n != 2 {
		t.Fatalf("2 signals released %d items: %v", n, r.done())
	}
}

// A matrix runs its body for every combination, and the body can use the axes
// by name.
func TestMatrixRunsEveryCombination(t *testing.T) {
	const body = `exec "a" { argv = ["sh", "-c", "echo $0-$1-$2 >> done.log", os, v, matrix.os] }`
	want := "a-1-a a-2-a b-1-b b-2-b c-1-c c-2-c"
	for _, tc := range []struct{ name, axes, want string }{
		{"axes", `axes = { v = [1, 2], os = ["a", "b", "c"] }`, want},
		{"axes as settings", `v = [1, 2] os = ["a", "b", "c"]`, want},
		{"one at a time", `concurrency = 1 v = [1, 2] os = ["a", "b", "c"]`, want},
		{"after is not an axis", `after = ["x", "y"] v = [1, 2] os = ["a", "b", "c"]`, want},
		{"an empty axis", `v = [] os = ["a", "b", "c"]`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCrashRig(t, `pipeline "p" { exec "x" { argv = ["true"] } exec "y" { argv = ["true"] } matrix "m" { `+tc.axes+" "+body+` } }`)
			rec, err := r.run()
			wantStatus(t, rec, err, "ok")
			got := r.done()
			if !strings.Contains(tc.axes, "concurrency") {
				slices.Sort(got)
			}
			if strings.Join(got, " ") != tc.want {
				t.Fatalf("ran %v, want %s", got, tc.want)
			}
		})
	}
}

// A pause holds the run even if an item fails before the others have ended.
func TestPauseHoldsWhenAnItemFails(t *testing.T) {
	r := newCrashRig(t, `pipeline "p" { for_each x in ["a", "b", "c"] { concurrency = 1
		exec "w" { argv = ["sh", "-c", "echo $0 >> done.log; sleep 0.4; test $0 != a", x] } } }`)
	go func() {
		for len(r.done()) == 0 {
			time.Sleep(5 * time.Millisecond)
		}
		_, _ = r.store().RecordPause("r", "hold on")
	}()
	rec, _ := r.run()
	if rec.Status != "waiting" {
		t.Fatalf("status %q, want waiting", rec.Status)
	}
}

// Output can end a little after the step does, more so on a busy machine: the
// pipe is still open in a process it left behind, or in one just being started.
func TestLateOutputIsNoFailure(t *testing.T) {
	r := newCrashRig(t, `pipeline "p" { exec "one" { argv = ["sh", "-c", "(sleep 0.6; echo late) & echo now"] }
		exec "two" { argv = ["sh", "-c", "echo $0 | tr ' ' - >> done.log", one.stdout] } }`)
	rec, err := r.run()
	wantStatus(t, rec, err, "ok")
	wantDone(t, r.done(), "now-late")
}
