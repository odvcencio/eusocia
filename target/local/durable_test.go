package local_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/dialect/core"
	"github.com/odvcencio/eusocia/journal"
	"github.com/odvcencio/eusocia/target/local"
)

func compileLocalTestPlan(t *testing.T, src string, params map[string]eusocia.Value) eusocia.Plan {
	t.Helper()
	ir, diags, err := compile.Source("test.eus", []byte(src), compile.Options{
		Dialects:   []eusocia.Dialect{core.Dialect()},
		TargetName: local.TargetID,
		Params:     params,
	})
	if err != nil {
		t.Fatalf("compile.Source: %v", err)
	}
	if eusocia.HasErrors(diags) {
		t.Fatalf("compile diagnostics: %+v", diags)
	}
	plan, ldiags := local.NewTarget().Lower(ir, eusocia.LowerOptions{Params: params})
	if eusocia.HasErrors(ldiags) {
		t.Fatalf("lower diagnostics: %+v", ldiags)
	}
	return plan
}

func TestDurableCrashRecoveryReplaysWithoutRerunningCompletedStep(t *testing.T) {
	ws := t.TempDir()
	counterFile := filepath.Join(ws, "step1.count")
	flagFile := filepath.Join(ws, "allow_step2")

	src := fmt.Sprintf(`pipeline "recover_pipe" {
  shell "step1" {
    command = "printf x >> %s && echo one"
  }
  shell "step2" {
    after step1
    command = "test -f %s && echo two"
  }
}`, counterFile, flagFile)

	plan := compileLocalTestPlan(t, src, nil)
	exec := local.NewExecutor(local.LocalOptions{RunID: "crash-test-1"})
	rt := eusocia.Runtime{
		WorkDir:    ws,
		HistoryDir: filepath.Join(ws, ".eusocia", "history"),
		RunsDir:    filepath.Join(ws, ".eusocia", "runs"),
	}

	r1, err := exec.Execute(context.Background(), plan, rt)
	if err != nil {
		t.Fatalf("Execute 1 err: %v", err)
	}
	if r1.Succeeded || r1.Status != "domain_failed" {
		t.Fatalf("expected step2 failure on run 1, got %+v", r1)
	}
	cntBytes, _ := os.ReadFile(counterFile)
	if string(cntBytes) != "x" {
		t.Fatalf("step1 count after run 1 = %q, want \"x\"", string(cntBytes))
	}

	if err := os.WriteFile(flagFile, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	r2, err := exec.Resume(context.Background(), "crash-test-1", plan, rt)
	if err != nil {
		t.Fatalf("Resume err: %v", err)
	}
	if !r2.Succeeded || r2.Status != "ok" {
		t.Fatalf("expected resume success, got %+v", r2)
	}
	cntBytes2, _ := os.ReadFile(counterFile)
	if string(cntBytes2) != "x" {
		t.Fatalf("step1 re-executed on Resume! count = %q, want \"x\"", string(cntBytes2))
	}
	if got := r2.Outputs["root.recover_pipe.step1.stdout"].String; got != "one" {
		t.Fatalf("replayed step1.stdout = %q, want one (outputs=%+v)", got, r2.Outputs)
	}
	if got := r2.Outputs["root.recover_pipe.step2.stdout"].String; got != "two" {
		t.Fatalf("step2.stdout = %q, want two", got)
	}
}

func TestDurableApproveSuspendApproveAndReject(t *testing.T) {
	for _, approve := range []bool{true, false} {
		name := "approve"
		if !approve {
			name = "reject"
		}
		t.Run(name, func(t *testing.T) {
			ws := t.TempDir()
			marker := filepath.Join(ws, "deployed")
			src := fmt.Sprintf(`pipeline "gate_pipe" {
  shell "prep" {
    command = "echo prepared"
  }
  approve "prod_gate" {
    after prep
    message = "Approve prod?"
  }
  shell "deploy" {
    after prod_gate
    env = {
      WHO = prod_gate.decided_by,
      WHY = prod_gate.reason
    }
    command = %q
  }
}`, fmt.Sprintf(`printf '%s' > %s && printf '%%s:%%s' "$WHO" "$WHY"`, name, marker))

			plan := compileLocalTestPlan(t, src, nil)
			exec := local.NewExecutor(local.LocalOptions{RunID: "approve-" + name})
			runsDir := filepath.Join(ws, ".eusocia", "runs")
			rt := eusocia.Runtime{
				WorkDir:    ws,
				HistoryDir: filepath.Join(ws, ".eusocia", "history"),
				RunsDir:    runsDir,
			}

			r1, err := exec.Execute(context.Background(), plan, rt)
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if r1.Succeeded || r1.Status != "waiting" || r1.WaitingNodeID != "root.gate_pipe.prod_gate" || r1.WaitKind != "approve" {
				t.Fatalf("expected waiting receipt, got %+v", r1)
			}
			if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
				t.Fatalf("deploy ran before approval!")
			}

			jstore, err := journal.NewStore(runsDir)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := jstore.RecordApproval("approve-"+name, "", approve, "checked", "bob"); err != nil {
				t.Fatalf("RecordApproval: %v", err)
			}

			r2, err := exec.Resume(context.Background(), "approve-"+name, plan, rt)
			if err != nil {
				t.Fatalf("Resume: %v", err)
			}
			if approve {
				if !r2.Succeeded || r2.Status != "ok" {
					t.Fatalf("expected resume ok, got %+v", r2)
				}
				if got := r2.Outputs["root.gate_pipe.deploy.stdout"].String; got != "bob:checked" {
					t.Fatalf("deploy.stdout = %q, want bob:checked (outputs=%+v)", got, r2.Outputs)
				}
			} else {
				if r2.Succeeded || r2.Status != "domain_failed" {
					t.Fatalf("expected domain_failed on reject, got %+v", r2)
				}
				if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
					t.Fatalf("deploy ran despite rejection!")
				}
			}
		})
	}
}

func TestDurablePauseSignalAndTimerAndPlanMismatch(t *testing.T) {
	ws := t.TempDir()
	runsDir := filepath.Join(ws, ".eusocia", "runs")

	srcSig := `pipeline "sig_pipe" {
  pause "wait_sig" {
    message = "Waiting for canary signal"
    signal = "canary_ok"
  }
  shell "after_sig" {
    after wait_sig
    env = {
      PAYLOAD = wait_sig.payload,
      BY = wait_sig.resumed_by
    }
    command = "printf 'got:%s:%s' \"$PAYLOAD\" \"$BY\""
  }
}`
	sigPlan := compileLocalTestPlan(t, srcSig, nil)
	execSig := local.NewExecutor(local.LocalOptions{RunID: "sig-1"})
	rt := eusocia.Runtime{WorkDir: ws, RunsDir: runsDir, HistoryDir: filepath.Join(ws, ".eusocia", "history")}

	r1, err := execSig.Execute(context.Background(), sigPlan, rt)
	if err != nil || r1.Status != "waiting" || r1.WaitSignal != "canary_ok" {
		t.Fatalf("signal pause 1 = (%+v, %v)", r1, err)
	}
	jstore, _ := journal.NewStore(runsDir)
	if _, err := jstore.RecordSignal("sig-1", "canary_ok", "sha999"); err != nil {
		t.Fatal(err)
	}
	r2, err := execSig.Resume(context.Background(), "sig-1", sigPlan, rt)
	if err != nil || !r2.Succeeded || r2.Outputs["root.sig_pipe.after_sig.stdout"].String != "got:sha999:signal" {
		t.Fatalf("signal resume = (%+v, %v)", r2, err)
	}

	// Deterministic durable timer test.
	var mu sync.Mutex
	curTime := time.Date(2026, 12, 14, 2, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return curTime
	}

	srcTimer := `pipeline "timer_pipe" {
  pause "cooldown" {
    delay = 5s
  }
  shell "finish" {
    after cooldown
    env = {
      BY = cooldown.resumed_by
    }
    command = "printf 'done:%s' \"$BY\""
  }
}`
	timerPlan := compileLocalTestPlan(t, srcTimer, nil)
	execTimer := local.NewExecutor(local.LocalOptions{RunID: "timer-1", Now: nowFn})
	tr1, err := execTimer.Execute(context.Background(), timerPlan, rt)
	if err != nil || tr1.Status != "waiting" || tr1.WaitUntil == "" {
		t.Fatalf("timer execute 1 = (%+v, %v)", tr1, err)
	}

	mu.Lock()
	curTime = curTime.Add(2 * time.Second)
	mu.Unlock()
	tr2, err := execTimer.Resume(context.Background(), "timer-1", timerPlan, rt)
	if err != nil || tr2.Status != "waiting" || tr2.WaitUntil != tr1.WaitUntil {
		t.Fatalf("timer resume +2s = (%+v, %v), want waitUntil=%s", tr2, err, tr1.WaitUntil)
	}

	mutatedPlan := compileLocalTestPlan(t, `pipeline "timer_pipe" { shell "finish" { command = "echo mutated" } }`, nil)
	if _, merr := execTimer.Resume(context.Background(), "timer-1", mutatedPlan, rt); merr == nil || !strings.Contains(merr.Error(), "mismatch") {
		t.Fatalf("expected plan mismatch error, got %v", merr)
	}

	mu.Lock()
	curTime = curTime.Add(4 * time.Second)
	mu.Unlock()
	tr3, err := execTimer.Resume(context.Background(), "timer-1", timerPlan, rt)
	if err != nil || !tr3.Succeeded || tr3.Outputs["root.timer_pipe.finish.stdout"].String != "done:timer" {
		t.Fatalf("timer resume +6s = (%+v, %v)", tr3, err)
	}
}
