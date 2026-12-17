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

// Reproduce a failure in one of two parallel jobs before a human decision.
// Check side effects on disk as well as the receipt and replayed steps.
func TestFailedPrerequisiteBlocksApprovalChain(t *testing.T) {
	const workflow = `pipeline "film" {
  shell "frames" { command = "printf f >> frames" }
  shell "score" { command = "test -f ready" }
  approve "cut" {
    after frames, score
    message = "Export?"
  }
  shell "export" {
    after cut
    command = "printf e >> exported"
  }
  shell "publish" {
    after export
    command = "printf p >> published"
  }
}`
	for _, decision := range []string{"approve", "reject"} {
		t.Run(decision, func(t *testing.T) {
			ws := t.TempDir()
			rt := eusocia.Runtime{WorkDir: ws, RunsDir: filepath.Join(ws, "runs"), HistoryDir: filepath.Join(ws, "history")}
			plan := compileLocalTestPlan(t, workflow, nil)
			executor := local.NewExecutor(local.LocalOptions{RunID: "film"})
			checkFiles := func(exported bool) {
				t.Helper()
				for path, want := range map[string]string{"frames": "f", "exported": "e", "published": "p"} {
					data, err := os.ReadFile(filepath.Join(ws, path))
					if path != "frames" && !exported {
						if !os.IsNotExist(err) {
							t.Fatalf("%s ran without approval: %q, %v", path, data, err)
						}
					} else if err != nil || string(data) != want {
						t.Fatalf("%s = %q, %v, want %q", path, data, err, want)
					}
				}
			}
			r, err := executor.Execute(t.Context(), plan, rt)
			if err != nil || r.Status != "domain_failed" {
				t.Fatalf("initial run: %s, %v", r.Status, err)
			}
			checkFiles(false)
			blocked := map[string]bool{}
			for _, step := range r.Diagnostic.Steps {
				if step.Status == "blocked" {
					blocked[step.NodeID] = true
				}
			}
			for _, name := range []string{"cut", "export", "publish"} {
				if !blocked["root.film."+name] {
					t.Fatalf("%s not blocked: %+v", name, r.Diagnostic.Steps)
				}
			}
			if err := os.WriteFile(filepath.Join(ws, "ready"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			r, err = executor.Resume(t.Context(), "film", plan, rt)
			if err != nil || r.Status != "waiting" || r.WaitingNodeID != "root.film.cut" {
				t.Fatalf("resume: %s, %s, %v", r.Status, r.WaitingNodeID, err)
			}
			checkFiles(false)
			store, err := journal.NewStore(rt.RunsDir)
			if err != nil {
				t.Fatal(err)
			}
			approve := decision == "approve"
			if _, err := store.RecordApproval("film", r.WaitingNodeID, approve, "", "tester"); err != nil {
				t.Fatal(err)
			}
			r, err = executor.Resume(t.Context(), "film", plan, rt)
			if err != nil || r.Succeeded != approve || (!approve && r.Status != "domain_failed") {
				t.Fatalf("after %s: %s, %v", decision, r.Status, err)
			}
			checkFiles(approve)
		})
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

func TestDurableManualPauseAndResume(t *testing.T) {
	ws := t.TempDir()
	counterFile := filepath.Join(ws, "step1.count")
	gateFile := filepath.Join(ws, "release_step1")
	step2File := filepath.Join(ws, "step2.count")
	runsDir := filepath.Join(ws, ".eusocia", "runs")

	src := fmt.Sprintf(`pipeline "pause_pipe" {
  shell "step1" {
    command = "printf x >> %s; until [ -f %s ]; do sleep 0.01; done; echo one"
  }
  shell "step2" {
    after step1
    command = "printf y >> %s && echo two"
  }
}`, counterFile, gateFile, step2File)

	plan := compileLocalTestPlan(t, src, nil)
	exec := local.NewExecutor(local.LocalOptions{RunID: "manual-pause-1"})
	rt := eusocia.Runtime{
		WorkDir:    ws,
		HistoryDir: filepath.Join(ws, ".eusocia", "history"),
		RunsDir:    runsDir,
	}

	type execResult struct {
		receipt eusocia.Receipt
		err     error
	}
	resultCh := make(chan execResult, 1)
	go func() {
		r, err := exec.Execute(context.Background(), plan, rt)
		resultCh <- execResult{receipt: r, err: err}
	}()

	// Wait for step1 to start; it blocks on gateFile until released below.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(counterFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("step1 did not start within 5s")
		}
		time.Sleep(10 * time.Millisecond)
	}

	jstore, err := journal.NewStore(runsDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jstore.RecordPause("manual-pause-1", "lunch"); err != nil {
		t.Fatalf("RecordPause: %v", err)
	}
	if err := os.WriteFile(gateFile, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	var r1 eusocia.Receipt
	select {
	case res := <-resultCh:
		if res.err != nil {
			t.Fatalf("Execute err: %v", res.err)
		}
		r1 = res.receipt
	case <-time.After(5 * time.Second):
		t.Fatal("Execute did not return after manual pause")
	}
	if r1.Succeeded || r1.Status != "waiting" || r1.WaitKind != "manual_pause" || r1.WaitingNodeID != "__run__" {
		t.Fatalf("expected manual_pause waiting receipt, got %+v", r1)
	}
	cntBytes, _ := os.ReadFile(counterFile)
	if string(cntBytes) != "x" {
		t.Fatalf("step1 count after pause = %q, want \"x\"", string(cntBytes))
	}
	if _, statErr := os.Stat(step2File); !os.IsNotExist(statErr) {
		t.Fatalf("step2 ran despite manual pause!")
	}

	r2, err := exec.Resume(context.Background(), "manual-pause-1", plan, rt)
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
	step2Bytes, err := os.ReadFile(step2File)
	if err != nil {
		t.Fatal(err)
	}
	if string(step2Bytes) != "y" {
		t.Fatalf("step2 count after resume = %q, want \"y\"", string(step2Bytes))
	}
}

func TestDurableCancelInterruptsLiveRunAndBlocksResume(t *testing.T) {
	ws := t.TempDir()
	runsDir := filepath.Join(ws, ".eusocia", "runs")

	src := `pipeline "cancel_pipe" {
  shell "slow" {
    command = "sleep 5"
  }
}`

	plan := compileLocalTestPlan(t, src, nil)
	exec := local.NewExecutor(local.LocalOptions{RunID: "cancel-1"})
	rt := eusocia.Runtime{
		WorkDir:    ws,
		HistoryDir: filepath.Join(ws, ".eusocia", "history"),
		RunsDir:    runsDir,
	}

	type execResult struct {
		receipt eusocia.Receipt
		err     error
	}
	resultCh := make(chan execResult, 1)
	go func() {
		r, err := exec.Execute(context.Background(), plan, rt)
		resultCh <- execResult{receipt: r, err: err}
	}()

	// Wait briefly for the run journal to appear, then request cancel.
	statePath := filepath.Join(runsDir, "cancel-1", "state.json")
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(statePath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("run state %s did not appear within 2s", statePath)
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(80 * time.Millisecond)

	jstore, err := journal.NewStore(runsDir)
	if err != nil {
		t.Fatal(err)
	}
	cancelStart := time.Now()
	if _, err := jstore.RecordCancel("cancel-1", "stop"); err != nil {
		t.Fatalf("RecordCancel: %v", err)
	}

	select {
	case res := <-resultCh:
		if elapsed := time.Since(cancelStart); elapsed >= 2*time.Second {
			t.Fatalf("Execute took %v to exit after cancel, want <2s", elapsed)
		}
		if res.err == nil {
			t.Fatalf("expected canceled Execute error, got receipt %+v", res.receipt)
		}
		if res.receipt.Status != "canceled" {
			t.Fatalf("expected canceled receipt, got %+v", res.receipt)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Execute did not exit within 2s after cancel")
	}

	if _, err := exec.Resume(context.Background(), "cancel-1", plan, rt); err == nil {
		t.Fatalf("expected Resume of canceled run to error")
	}
}

type compositeTestDialect struct{}

func (compositeTestDialect) ID() eusocia.DialectRef {
	return eusocia.DialectRef{Name: "custom", Version: "1"}
}

func (compositeTestDialect) Schema() eusocia.Schema {
	return eusocia.Schema{
		Kinds: map[string]eusocia.KindSpec{
			"composite": {
				Attributes: map[string]eusocia.AttrSpec{
					"msg": {Type: eusocia.Type{Kind: eusocia.TypeString}},
				},
				Outputs: []eusocia.PortSpec{
					{Name: "summary", Type: eusocia.Type{Kind: eusocia.TypeString}},
				},
				Controls: eusocia.ControlSet{Timeout: true},
			},
		},
	}
}

func TestKindHandlerCompositeNodeAndDurableReplay(t *testing.T) {
	ws := t.TempDir()
	runsDir := filepath.Join(ws, ".eusocia", "runs")
	historyDir := filepath.Join(ws, ".eusocia", "history")
	src := `pipeline "comp_pipe" {
  composite "comp" {
    msg = "hello"
    shell "c1" {
      command = "printf leaked > leaked.txt"
    }
  }
  approve "gate" {
    after comp
    message = "ok?"
  }
  shell "finish" {
    after gate
    env = { S = comp.summary }
    command = "printf '%s' \"$S\" > out.txt"
  }
}`
	ir, diags, err := compile.Source("comp.eus", []byte(src), compile.Options{
		Dialects:   []eusocia.Dialect{core.Dialect(), compositeTestDialect{}},
		TargetName: local.TargetID,
	})
	if err != nil {
		t.Fatalf("compile.Source: %v", err)
	}
	if eusocia.HasErrors(diags) {
		t.Fatalf("compile diagnostics: %+v", diags)
	}
	plan, ldiags := local.NewTarget().Lower(ir, eusocia.LowerOptions{})
	if eusocia.HasErrors(ldiags) {
		t.Fatalf("lower diagnostics: %+v", ldiags)
	}

	var calls int
	var mu sync.Mutex
	var gotChildIDs []string
	exec := local.NewExecutor(local.LocalOptions{
		RunID: "comp-run-1",
		KindHandlers: map[string]local.NodeHandler{
			"custom.composite": func(ctx context.Context, req local.NodeRequest) (local.NodeResponse, error) {
				mu.Lock()
				calls++
				for _, ch := range req.ChildNodes {
					gotChildIDs = append(gotChildIDs, ch.ID)
				}
				mu.Unlock()
				return local.NodeResponse{
					Status: "ok",
					Outputs: map[string]eusocia.Value{
						"summary": {Kind: eusocia.ValueString, String: "handled:hello"},
					},
				}, nil
			},
		},
	})
	rt := eusocia.Runtime{
		WorkDir:    ws,
		HistoryDir: historyDir,
		RunsDir:    runsDir,
	}

	r1, err := exec.Execute(context.Background(), plan, rt)
	if err != nil {
		t.Fatalf("Execute 1 err: %v", err)
	}
	if r1.Succeeded || r1.Status != "waiting" || r1.WaitKind != "approve" {
		t.Fatalf("expected approve waiting receipt, got %+v", r1)
	}
	if calls != 1 {
		t.Fatalf("handler calls after Execute 1 = %d, want 1", calls)
	}
	if len(gotChildIDs) != 1 || gotChildIDs[0] != "root.comp_pipe.comp.c1" {
		t.Fatalf("req.ChildNodes IDs = %v, want [root.comp_pipe.comp.c1]", gotChildIDs)
	}
	if _, statErr := os.Stat(filepath.Join(ws, "leaked.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("leaked.txt created: child shell node was not skipped by KindHandler")
	}

	jstore, err := journal.NewStore(runsDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jstore.RecordApproval("comp-run-1", "", true, "ship", "draco"); err != nil {
		t.Fatalf("RecordApproval: %v", err)
	}

	r2, err := exec.Resume(context.Background(), "comp-run-1", plan, rt)
	if err != nil {
		t.Fatalf("Resume err: %v", err)
	}
	if !r2.Succeeded || r2.Status != "ok" {
		t.Fatalf("expected resume success, got %+v", r2)
	}
	if calls != 1 {
		t.Fatalf("handler re-invoked on Resume! calls = %d, want 1", calls)
	}
	gotOut, err := os.ReadFile(filepath.Join(ws, "out.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotOut) != "handled:hello" {
		t.Fatalf("out.txt = %q, want \"handled:hello\"", string(gotOut))
	}
}

func TestDurable_RejectCompletedResumeAndValidateUnknownHandlerStatus(t *testing.T) {
	ws := t.TempDir()
	runsDir := filepath.Join(ws, ".eusocia", "runs")
	rt := eusocia.Runtime{WorkDir: ws, RunsDir: runsDir}
	badExec := local.NewExecutor(local.LocalOptions{
		RunID:   "bad-handler-1",
		RunsDir: runsDir,
		KindHandlers: map[string]local.NodeHandler{
			"custom.step": func(_ context.Context, req local.NodeRequest) (local.NodeResponse, error) {
				return local.NodeResponse{Status: "bogus_status"}, nil
			},
		},
	})
	ir := &eusocia.IR{
		Version: eusocia.IRVersion,
		Root: eusocia.Region{
			ID:   "root",
			Kind: eusocia.RegionGraph,
			Nodes: []eusocia.Node{{
				ID:   "root.bad",
				Kind: eusocia.KindRef{Name: "custom.step"},
			}},
		},
	}
	plan, ldiags := local.NewTarget().Lower(ir, eusocia.LowerOptions{})
	if eusocia.HasErrors(ldiags) {
		t.Fatalf("lower diags: %+v", ldiags)
	}
	rBad, err := badExec.Execute(context.Background(), plan, rt)
	if err == nil || !strings.Contains(err.Error(), "unsupported status") {
		t.Fatalf("Execute err = %v, want unsupported status error", err)
	}
	if rBad.Status != "infra_error" {
		t.Fatalf("unknown handler status -> %q, want infra_error", rBad.Status)
	}

	okExec := local.NewExecutor(local.LocalOptions{RunID: "done-run-1", RunsDir: runsDir})
	okPlan := compileLocalTestPlan(t, "pipeline \"okp\" { shell \"done\" { command = \"echo ok\" } }", nil)
	rOK, err := okExec.Execute(context.Background(), okPlan, rt)
	if err != nil || rOK.Status != "ok" {
		t.Fatalf("Execute done run = (%+v, %v)", rOK, err)
	}
	if _, err := okExec.Resume(context.Background(), "done-run-1", okPlan, rt); err == nil {
		t.Fatal("expected Resume on completed run to fail")
	}
}

func TestDurableFaultTrapAndPatchedResume(t *testing.T) {
	ws := t.TempDir()
	runsDir := filepath.Join(ws, ".eusocia", "runs")
	rt := eusocia.Runtime{WorkDir: ws, RunsDir: runsDir}

	baseIR := &eusocia.IR{
		Version: eusocia.IRVersion,
		Root: eusocia.Region{
			ID:   "root",
			Kind: eusocia.RegionGraph,
			Nodes: []eusocia.Node{
				{ID: "root.a1", Kind: eusocia.KindRef{Name: "custom.step"}},
				{ID: "root.a2", Kind: eusocia.KindRef{Name: "custom.step"}},
				{ID: "root.b1", Kind: eusocia.KindRef{Name: "custom.step"}},
				{ID: "root.b2", Kind: eusocia.KindRef{Name: "custom.step"}},
			},
			Edges: []eusocia.Edge{
				{From: eusocia.Endpoint{Node: "root.a1"}, To: eusocia.Endpoint{Node: "root.a2"}, Kind: eusocia.EdgeRequiresSuccess},
				{From: eusocia.Endpoint{Node: "root.b1"}, To: eusocia.Endpoint{Node: "root.b2"}, Kind: eusocia.EdgeRequiresSuccess},
			},
		},
	}
	plan1, ldiags := local.NewTarget().Lower(baseIR, eusocia.LowerOptions{})
	if eusocia.HasErrors(ldiags) {
		t.Fatalf("lower plan1: %+v", ldiags)
	}

	var mu sync.Mutex
	calls := map[string]int{}
	faultA1 := true
	handler := func(_ context.Context, req local.NodeRequest) (local.NodeResponse, error) {
		mu.Lock()
		calls[req.Node.ID]++
		shouldFault := faultA1 && req.Node.ID == "root.a1"
		mu.Unlock()
		if shouldFault {
			return local.NodeResponse{
				Status:         "waiting",
				WaitKind:       "scope_fault",
				WaitMessage:    "need pkg/extra.go",
				FaultKind:      "scope_fault",
				FaultDigest:    "worker a1 needs pkg/extra.go",
				FaultResources: []string{"pkg/extra.go"},
			}, nil
		}
		return local.NodeResponse{Status: "ok"}, nil
	}

	exec1 := local.NewExecutor(local.LocalOptions{
		RunID:        "fault-trap-1",
		RunsDir:      runsDir,
		KindHandlers: map[string]local.NodeHandler{"custom.step": handler},
	})
	rec1, err := exec1.Execute(context.Background(), plan1, rt)
	if err != nil {
		t.Fatalf("Execute plan1: %v", err)
	}
	if rec1.Status != journal.StatusWaiting || rec1.WaitKind != "scope_fault" || rec1.WaitingNodeID != "root.a1" {
		t.Fatalf("unexpected receipt1: %+v", rec1)
	}
	// Independent branch B1 + B2 completed while faulted subgraph A2 did not run.
	if calls["root.b1"] != 1 || calls["root.b2"] != 1 || calls["root.a2"] != 0 {
		t.Fatalf("unexpected branch calls during fault trap: %+v", calls)
	}

	jstore, err := journal.NewStore(runsDir)
	if err != nil {
		t.Fatalf("journal.NewStore: %v", err)
	}
	st, err := jstore.LoadState("fault-trap-1")
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if rec, ok := st.Faults["root.a1"]; !ok || rec.FaultKind != "scope_fault" || len(rec.Resources) != 1 || rec.Resources[0] != "pkg/extra.go" {
		t.Fatalf("RunState.Faults missing expected record: %+v", st.Faults)
	}

	// Patch plan (new SemanticPlanHash via extra config attribute on root.a1).
	patchedIR := *baseIR
	patchedIR.Root.Nodes = append([]eusocia.Node(nil), baseIR.Root.Nodes...)
	patchedIR.Root.Nodes[0].Config = []eusocia.Attribute{{
		Name:  "granted",
		Value: eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "pkg/extra.go"}},
	}}
	plan2, _ := local.NewTarget().Lower(&patchedIR, eusocia.LowerOptions{})

	mu.Lock()
	faultA1 = false
	mu.Unlock()

	execNoPatch := local.NewExecutor(local.LocalOptions{
		RunsDir:      runsDir,
		KindHandlers: map[string]local.NodeHandler{"custom.step": handler},
	})
	if _, err := execNoPatch.Resume(context.Background(), "fault-trap-1", plan2, rt); err == nil {
		t.Fatal("expected Resume without AllowPlanPatch to reject hash mismatch")
	}

	execPatch := local.NewExecutor(local.LocalOptions{
		RunsDir:        runsDir,
		AllowPlanPatch: true,
		KindHandlers:   map[string]local.NodeHandler{"custom.step": handler},
	})
	rec2, err := execPatch.Resume(context.Background(), "fault-trap-1", plan2, rt)
	if err != nil {
		t.Fatalf("Resume with AllowPlanPatch: %v", err)
	}
	if rec2.Status != "ok" || !rec2.Succeeded {
		t.Fatalf("unexpected resumed receipt: %+v", rec2)
	}
	if calls["root.b1"] != 1 || calls["root.b2"] != 1 {
		t.Fatalf("completed branch B re-executed unexpectedly: %+v", calls)
	}
	if calls["root.a1"] != 2 || calls["root.a2"] != 1 {
		t.Fatalf("patched branch A calls = %+v, want a1=2, a2=1", calls)
	}
}

func TestLocalManifestAndFilePairsScatterExecution(t *testing.T) {
	ws := t.TempDir()
	readsDir := filepath.Join(ws, "reads")
	if err := os.MkdirAll(readsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"s1_R1.fastq.gz", "s1_R2.fastq.gz", "s2_R1.fastq.gz", "s2_R2.fastq.gz"} {
		if err := os.WriteFile(filepath.Join(readsDir, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tsv := "id\tr1\tr2\ns1\treads/s1_R1.fastq.gz\treads/s1_R2.fastq.gz\ns2\treads/s2_R1.fastq.gz\treads/s2_R2.fastq.gz\n"
	if err := os.WriteFile(filepath.Join(ws, "samples.tsv"), []byte(tsv), 0o644); err != nil {
		t.Fatal(err)
	}

	outLog := filepath.Join(ws, "pairs.log")
	ir, diags, err := compile.Source("bio.eus", []byte(`
pipeline "bio" {
  for_each sample in manifest("samples.tsv") {
    shell "log_manifest" {
      command = "printf '%s:%s:%s\n' \"${sample.id}\" \"${sample.r1}\" \"${sample.r2}\" >> pairs.log"
    }
  }
  for_each pair in file_pairs("reads/*_R{1,2}.fastq.gz") {
    shell "log_pair" {
      command = "printf 'pair:%s:%s\n' \"${pair.id}\" \"${pair.r2}\" >> pairs.log"
    }
  }
}
`), compile.Options{
		Dialects:   []eusocia.Dialect{core.Dialect()},
		TargetName: local.TargetID,
	})
	if err != nil || eusocia.HasErrors(diags) {
		t.Fatalf("compile.Source: err=%v diags=%+v", err, diags)
	}
	plan, ldiags := local.NewTarget().Lower(ir, eusocia.LowerOptions{})
	if eusocia.HasErrors(ldiags) {
		t.Fatalf("Lower: %+v", ldiags)
	}
	exec := local.NewExecutor(local.LocalOptions{
		CacheDigestMode:   "stat",
		ZeroCopyArtifacts: true,
	})
	rt := eusocia.Runtime{
		WorkDir:    ws,
		HistoryDir: filepath.Join(ws, "history"),
		RunsDir:    filepath.Join(ws, ".eusocia", "runs"),
	}
	rec, err := exec.Execute(context.Background(), plan, rt)
	if err != nil || !rec.Succeeded {
		t.Fatalf("Execute: rec=%+v err=%v", rec, err)
	}
	gotRaw, err := os.ReadFile(outLog)
	if err != nil {
		t.Fatal(err)
	}
	got := string(gotRaw)
	for _, want := range []string{
		"s1:reads/s1_R1.fastq.gz:reads/s1_R2.fastq.gz",
		"s2:reads/s2_R1.fastq.gz:reads/s2_R2.fastq.gz",
		"pair:s1:reads/s1_R2.fastq.gz",
		"pair:s2:reads/s2_R2.fastq.gz",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("pairs.log missing %q:\n%s", want, got)
		}
	}
}

func TestLocalRunEndDoesNotReadUnrelatedWorkspaceFiles(t *testing.T) {
	ws := t.TempDir()
	// Make an unreadable regular file in WorkDir. If local.Execute walked and
	// opened all files in WorkDir at run end, reading it would either fail or
	// waste I/O hashing unrelated files.
	unreadable := filepath.Join(ws, "unreadable.bin")
	if err := os.WriteFile(unreadable, []byte("secret-bytes"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o644) })

	plan := compileLocalTestPlan(t, `pipeline "no_full_scan" {
  shell "ok" {
    command = "echo hi"
  }
}`, nil)
	rt := eusocia.Runtime{
		WorkDir:    ws,
		HistoryDir: filepath.Join(t.TempDir(), "history"),
		RunsDir:    filepath.Join(t.TempDir(), "runs"),
	}
	rec, err := local.NewExecutor(local.LocalOptions{}).Execute(context.Background(), plan, rt)
	if err != nil || !rec.Succeeded {
		t.Fatalf("Execute: rec=%+v err=%v", rec, err)
	}
	if rec.Diagnostic.WorkspaceDigest != "" {
		t.Fatalf("default auto WorkspaceDigest in non-git dir = %q, want empty (no full walk)", rec.Diagnostic.WorkspaceDigest)
	}
}
