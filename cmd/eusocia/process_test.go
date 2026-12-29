//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/odvcencio/eusocia/adapter/stdio"
)

// With this set, the test binary is the eusocia command, so tests can kill a
// real engine process.
const actAsCLI = "EUSOCIA_TEST_ACT_AS_CLI"

func TestMain(m *testing.M) {
	if os.Getenv(actAsCLI) != "" {
		os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

type cliRig struct {
	t      *testing.T
	dir    string
	stderr bytes.Buffer
}

func newCLIRig(t *testing.T, src string) *cliRig {
	t.Helper()
	r := &cliRig{t: t, dir: t.TempDir()}
	r.write("w.eus", src)
	r.write("rows.csv", "id\na\nb\nc\nd\ne\n")
	// Only the blocked row publishes a PID. Earlier rows can finish before
	// the next process has even started.
	r.write("work.sh", `if test $1 = c; then
  echo $$ > pid
  for i in $(seq 3000); do test -f release && break; sleep 0.01; done
fi
echo $1 >> done.log
`)
	return r
}

func (r *cliRig) write(name, data string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte(data), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *cliRig) lines(name string) []string {
	data, _ := os.ReadFile(filepath.Join(r.dir, name))
	return strings.Fields(string(data))
}

func (r *cliRig) start(args ...string) *exec.Cmd {
	r.t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), actAsCLI+"=1")
	cmd.Stderr = &r.stderr
	if err := cmd.Start(); err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() {
		// An orderly stop also ends the steps, so none outlives the test.
		_ = cmd.Process.Signal(syscall.SIGTERM)
		kill := time.AfterFunc(10*time.Second, func() { _ = cmd.Process.Kill() })
		defer kill.Stop()
		_ = cmd.Wait()
	})
	return cmd
}

func (r *cliRig) waitFor(what string, ok func() bool) {
	r.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			r.t.Fatalf("timed out waiting for %s\n%s", what, r.stderr.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (r *cliRig) onlyRun() string {
	r.t.Helper()
	runs, err := os.ReadDir(filepath.Join(r.dir, ".eusocia", "runs"))
	if err != nil || len(runs) != 1 {
		r.t.Fatalf("runs = %v, %v: want one", runs, err)
	}
	return runs[0].Name()
}

func (r *cliRig) stepAlive() bool {
	r.t.Helper()
	pids := r.lines("pid")
	if len(pids) == 0 {
		r.t.Fatal("no step recorded its pid")
	}
	return exec.Command("kill", "-0", pids[len(pids)-1]).Run() == nil
}

const rowsWorkflow = `param source: string = "rows.csv"
pipeline "p" {
  for_each row in manifest(source) { concurrency = 1 exec "work" { argv = ["sh", "work.sh", row.id] } }
}`

func TestEngineProcessCanDieAtAnyMomentWithoutLosingRows(t *testing.T) {
	for _, tc := range []struct {
		name string
		sig  syscall.Signal
	}{
		{"kill -9", syscall.SIGKILL},
		{"service stop", syscall.SIGTERM},
		{"ctrl-c", syscall.SIGINT},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCLIRig(t, rowsWorkflow)
			cmd := r.start("run", "--dir", r.dir, filepath.Join(r.dir, "w.eus"))
			r.waitFor("two rows", func() bool { return len(r.lines("done.log")) == 2 })
			r.waitFor("row c to start", func() bool {
				data, _ := os.ReadFile(filepath.Join(r.dir, ".eusocia", "runs", r.onlyRun(), "journal.jsonl"))
				return bytes.Contains(data, []byte(`for_row[2]`)) && len(r.lines("pid")) == 1 && r.stepAlive()
			})
			id := r.onlyRun()
			if err := cmd.Process.Signal(tc.sig); err != nil {
				t.Fatal(err)
			}
			err := cmd.Wait()
			if tc.sig != syscall.SIGKILL {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 1 {
					t.Fatalf("engine ended with %v, want an orderly exit 1", err)
				}
				if r.stepAlive() {
					t.Error("the step is still running after the engine stopped")
				}
				if !strings.Contains(r.stderr.String(), "eusocia resume "+id) {
					t.Errorf("stderr does not say how to continue: %s", r.stderr.String())
				}
			}
			// After kill -9 the old step is still running. Let row c finish only
			// once the resumed engine has replaced it.
			old := r.lines("pid")[0]
			resumed := r.start("resume", "--dir", r.dir, id)
			r.waitFor("row c to start again", func() bool {
				pid := r.lines("pid")
				return len(pid) == 1 && pid[0] != old
			})
			if exec.Command("kill", "-0", old).Run() == nil {
				t.Error("the old step runs beside its replacement")
			}
			r.write("release", "")
			if err := resumed.Wait(); err != nil {
				t.Fatalf("resume: %v\n%s", err, r.stderr.String())
			}
			if got := strings.Join(r.lines("done.log"), " "); got != "a b c d e" {
				t.Fatalf("rows processed = %s, want each exactly once", got)
			}
		})
	}
}

// The same with many rows in flight at once: rows 11 and up take until "release"
// exists, and six of them run when the engine dies.
func TestEngineProcessCanDieWithManyRowsInFlight(t *testing.T) {
	r := newCLIRig(t, strings.Replace(rowsWorkflow, "concurrency = 1", "", 1))
	var rows strings.Builder
	rows.WriteString("id\n")
	for i := 1; i <= 40; i++ {
		fmt.Fprintln(&rows, i)
	}
	r.write("rows.csv", rows.String())
	r.write("work.sh", `if test $1 -gt 10; then
  echo $$ >> pids
  for i in $(seq 3000); do test -f release && break; sleep 0.01; done
fi
echo $1 >> done.log
`)
	alive := func(pids []string) (n int) {
		for _, pid := range pids {
			if exec.Command("kill", "-0", pid).Run() == nil {
				n++
			}
		}
		return n
	}
	cmd := r.start("run", "--dir", r.dir, "--max-parallel", "6", filepath.Join(r.dir, "w.eus"))
	r.waitFor("six slow rows", func() bool { return len(r.lines("done.log")) == 10 && len(r.lines("pids")) == 6 })
	// The ten quick rows are done, and the engine has had time to record it.
	time.Sleep(50 * time.Millisecond)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	old := r.lines("pids")
	if n := alive(old); n != 6 {
		t.Fatalf("%d of 6 steps outlived the engine, so this tests nothing", n)
	}
	resumed := r.start("resume", "--dir", r.dir, "--max-parallel", "6", r.onlyRun())
	r.waitFor("the six rows to start again", func() bool { return len(r.lines("pids")) == 12 })
	if n := alive(old); n != 0 {
		t.Errorf("%d old steps run beside their replacements", n)
	}
	r.write("release", "")
	if err := resumed.Wait(); err != nil {
		t.Fatalf("resume: %v\n%s", err, r.stderr.String())
	}
	done := map[string]int{}
	for _, row := range r.lines("done.log") {
		done[row]++
	}
	for i := 1; i <= 40; i++ {
		if n := done[fmt.Sprint(i)]; n != 1 {
			t.Errorf("row %d was processed %d times", i, n)
		}
	}
}

// Stopping a run stops its steps. It must not signal the engine process, which
// may be a daemon with other runs, or may be gone and its PID reused.
func TestStopEndsTheStepsAndNotTheEngineProcess(t *testing.T) {
	r := newCLIRig(t, rowsWorkflow)
	cmd := r.start("run", "--dir", r.dir, filepath.Join(r.dir, "w.eus"))
	r.waitFor("two rows", func() bool { return len(r.lines("done.log")) == 2 })
	r.waitFor("row c to run", func() bool { return len(r.lines("pid")) == 1 && r.stepAlive() })
	out, errOut, code := runCmd(t, "stop", "--dir", r.dir, r.onlyRun())
	if code != 0 || !strings.Contains(out, "Status: canceled") {
		t.Fatalf("stop exit %d\n%s\n%s", code, out, errOut)
	}
	var exit *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &exit) || !exit.Exited() {
		t.Errorf("engine ended with %v, want an orderly exit", err)
	}
	if r.stepAlive() {
		t.Error("the step is still running after the run was stopped")
	}
}

func TestStoppingOneRunLeavesTheDaemonRunning(t *testing.T) {
	r := newCLIRig(t, rowsWorkflow)
	r.write("trigger", "")
	daemon := r.start("serve", "--dir", r.dir, "--watch", "trigger=w.eus", filepath.Join(r.dir, "w.eus"))
	size := 0
	r.waitFor("the daemon to start a run", func() bool {
		// The daemon only notices changes after its first look at the file.
		size++
		r.write("trigger", strings.Repeat("x", size/50))
		return len(r.lines("done.log")) >= 2 && len(r.lines("pid")) == 1
	})
	runs, err := os.ReadDir(filepath.Join(r.dir, ".eusocia", "runs"))
	if err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := runCmd(t, "stop", "--dir", r.dir, runs[0].Name()); code != 0 {
		t.Fatalf("stop exit %d\n%s\n%s", code, out, errOut)
	}
	time.Sleep(300 * time.Millisecond)
	if err := daemon.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("stopping one run ended the daemon: %v", err)
	}
	var status syscall.WaitStatus
	if pid, _ := syscall.Wait4(daemon.Process.Pid, &status, syscall.WNOHANG, nil); pid != 0 {
		t.Fatalf("stopping one run ended the daemon: %v", status)
	}
}

func TestStopEndsStepsThatOutlivedTheEngine(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("process recovery requires Linux or macOS")
	}
	r := newCLIRig(t, rowsWorkflow)
	cmd := r.start("run", "--dir", r.dir, filepath.Join(r.dir, "w.eus"))
	r.waitFor("two rows", func() bool { return len(r.lines("done.log")) == 2 })
	r.waitFor("row c to run", func() bool { return len(r.lines("pid")) == 1 && r.stepAlive() })
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if !r.stepAlive() {
		t.Fatal("the step died with the engine, so this test proves nothing")
	}
	if out, errOut, code := runCmd(t, "stop", "--dir", r.dir, r.onlyRun()); code != 0 {
		t.Fatalf("stop exit %d\n%s\n%s", code, out, errOut)
	}
	if r.stepAlive() {
		t.Error("the step is still running after the run was stopped")
	}
}

func TestRecoverDoesNotEndPausesThatWaitForAPerson(t *testing.T) {
	r := newCLIRig(t, `pipeline "p" {
  pause "nap" { delay = 1ms }
  exec "after_nap" { after nap argv = ["touch", "napped"] }
  pause "hold" { message = "a person decides" }
  exec "after_hold" { after hold argv = ["touch", "released"] }
}`)
	if out, errOut, code := runCmd(t, "run", "--dir", r.dir, filepath.Join(r.dir, "w.eus")); code != 0 {
		t.Fatalf("run exit %d\n%s\n%s", code, out, errOut)
	}
	time.Sleep(5 * time.Millisecond)
	if out, errOut, code := runCmd(t, "recover", "--resume", "--dir", r.dir); code != 0 {
		t.Fatalf("recover exit %d\n%s\n%s", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "napped")); err != nil {
		t.Error("recover did not act on the due timer")
	}
	if _, err := os.Stat(filepath.Join(r.dir, "released")); err == nil {
		t.Error("recover ended a pause that was waiting for a person")
	}
}

func TestApproveAndStatusNameTheExactItem(t *testing.T) {
	r := newCLIRig(t, `param source: string = "rows.csv"
pipeline "p" {
  for_each row in manifest(source) {
    approve "gate" { message = "ship?" }
    exec "ship" { after gate argv = ["sh", "-c", "echo $0 >> done.log", row.id] }
  }
}`)
	r.write("rows.csv", "id\na\nb\n")
	if out, errOut, code := runCmd(t, "run", "--dir", r.dir, filepath.Join(r.dir, "w.eus")); code != 0 {
		t.Fatalf("run exit %d\n%s\n%s", code, out, errOut)
	}
	id := r.onlyRun()
	out, _, _ := runCmd(t, "status", "--dir", r.dir, id)
	for _, want := range []string{"Waiting: root.p.for_row[0].gate (approve): ship?", "Waiting: root.p.for_row[1].gate (approve): ship?"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	if _, errOut, code := runCmd(t, "approve", "--dir", r.dir, "--node", "gate", id); code == 0 || !strings.Contains(errOut, "for_row[1].gate") {
		t.Errorf("an ambiguous approval exited %d: %s", code, errOut)
	}
	out, errOut, code := runCmd(t, "approve", "--dir", r.dir, "--node", "root.p.for_row[1].gate", id)
	if code != 0 || !strings.Contains(out, "Node: root.p.for_row[1].gate") {
		t.Errorf("approve exit %d names the wrong step:\n%s\n%s", code, out, errOut)
	}
	out, errOut, code = runCmd(t, "resume", "--dir", r.dir, id)
	if code != 0 || strings.Join(r.lines("done.log"), " ") != "b" {
		t.Errorf("resume exit %d shipped %v, want only b\n%s\n%s", code, r.lines("done.log"), out, errOut)
	}
	out, _, _ = runCmd(t, "status", "--dir", r.dir, "--format", "json", id)
	var status struct {
		Waiting  []struct{ Node, Kind, Message string }
		InFlight []string `json:"in_flight"`
	}
	if err := json.Unmarshal([]byte(out), &status); err != nil || len(status.Waiting) != 1 || status.Waiting[0].Node != "root.p.for_row[0].gate" || len(status.InFlight) != 0 {
		t.Errorf("status --format json = %+v, %v: want one waiting step and none in flight", status, err)
	}
}

// kill -9 also leaves behind what steps do not start themselves: the engine's
// adapter processes, and the steps of an eusocia run inside a step. The resume
// has to end those too, or the work is done twice.
func TestResumeEndsEveryKindOfLeftover(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("process recovery requires Linux or macOS")
	}
	const charge = `echo $$ >> started; for i in $(seq 1500); do test -f release && break; sleep 0.01; done; echo charged >> done.log`
	for _, tc := range []struct {
		name  string
		setup func(r *cliRig) string
	}{
		{"adapter", func(r *cliRig) string {
			r.write("adapter.sh", `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"type":"prepare"'*) printf '{"type":"prepare","payload":{"ready":true,"runtime_version":"x"}}\n' ;;
    *'"type":"invoke"'*) `+charge+`
      printf '{"type":"result","result":{"status":"ok","outputs":{"result":{"kind":"string","string":"x"}}}}\n' ;;
  esac
done
`)
			script := filepath.Join(r.dir, "adapter.sh")
			if err := os.Chmod(script, 0o755); err != nil {
				r.t.Fatal(err)
			}
			digest, err := stdio.SHA256File(script)
			if err != nil {
				r.t.Fatal(err)
			}
			r.write("adapter.schema.json", `{"version":"eusocia.adapter/v1","name":"fake","dialect":"fk","dialect_version":"1",
 "kinds":[{"name":"eval","requires_label":true,"attributes":{"code":{"type":"string","required":true}},"outputs":[{"name":"result","type":"string","required":true}]}],"capabilities":{}}`)
			r.write("eusocia.adapters.lock", `{"version":"eusocia.adapter/v1","adapters":[{"name":"fake","dialect":"fk","command":"`+script+`","sha256":"`+digest+`","schema":"adapter.schema.json"}]}`)
			return "use fk\npipeline \"p\" { fk.eval \"charge\" { code = \"x\" } }"
		}},
		{"nested run", func(r *cliRig) string {
			r.write("charge.sh", charge)
			r.write("child.eus", `pipeline "c" { shell "charge" { command = "sh charge.sh" } }`)
			return `pipeline "p" { shell "nest" { command = "'` + os.Args[0] + `' run --dir . --runs-dir child-runs child.eus" } }`
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCLIRig(t, "")
			r.write("w.eus", tc.setup(r))
			t.Chdir(r.dir)
			cmd := r.start("run", "--dir", r.dir, "w.eus")
			r.waitFor("the step to start", func() bool { return len(r.lines("started")) == 1 })
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			resumed := r.start("resume", "--dir", r.dir, r.onlyRun(), "w.eus")
			r.waitFor("the step to start again", func() bool { return len(r.lines("started")) == 2 })
			r.write("release", "")
			if err := resumed.Wait(); err != nil {
				t.Fatalf("resume: %v\n%s", err, r.stderr.String())
			}
			time.Sleep(100 * time.Millisecond)
			if got := r.lines("done.log"); len(got) != 1 {
				t.Fatalf("charged %d times, want once", len(got))
			}
		})
	}
}
