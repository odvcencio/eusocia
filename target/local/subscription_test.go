package local_test

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/dialect/core"
	"github.com/odvcencio/eusocia/journal"
	"github.com/odvcencio/eusocia/target/githubactions"
	"github.com/odvcencio/eusocia/target/local"
	"github.com/odvcencio/eusocia/target/slurm"
	"strings"
)

func TestSubscriptionReadyWholeRunAndDelayedNodeCompletion(t *testing.T) {
	runsDir := filepath.Join(t.TempDir(), ".eusocia", "runs")
	store, err := journal.NewStore(runsDir)
	if err != nil {
		t.Fatal(err)
	}
	sourceRunID := "subscription-source"
	sourceNodeID := "root.build.prepare"

	source, err := store.CreateRun(journal.RunMeta{
		RunID:      sourceRunID,
		PipelineID: "build",
		Now:        time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}

	ready, err := journal.SubscriptionReady(store, sourceRunID, "")
	if err != nil || ready {
		t.Fatalf("whole-run readiness before completion = (%v, %v), want (false, nil)", ready, err)
	}
	ready, err = journal.SubscriptionReady(store, sourceRunID, sourceNodeID)
	if err != nil || ready {
		t.Fatalf("node readiness before completion = (%v, %v), want (false, nil)", ready, err)
	}

	if err := source.RecordNodeCompleted(sourceNodeID, "ok", nil, eusocia.StepDiagnostic{}, 0); err != nil {
		t.Fatal(err)
	}
	ready, err = journal.SubscriptionReady(store, sourceRunID, sourceNodeID)
	if err != nil || !ready {
		t.Fatalf("node readiness while source run is active = (%v, %v), want (true, nil)", ready, err)
	}
	ready, err = journal.SubscriptionReady(store, sourceRunID, "")
	if err != nil || ready {
		t.Fatalf("whole-run readiness while source run is active = (%v, %v), want (false, nil)", ready, err)
	}

	if err := source.RecordRunCompleted("ok", 0); err != nil {
		t.Fatal(err)
	}
	ready, err = journal.SubscriptionReady(store, sourceRunID, "")
	if err != nil || !ready {
		t.Fatalf("whole-run readiness after completion = (%v, %v), want (true, nil)", ready, err)
	}
}

func TestSubscribeWaitIgnoresSpoofedSignalAndResumesOnSourceNodeCompletion(t *testing.T) {
	ws := t.TempDir()
	runsDir := filepath.Join(ws, ".eusocia", "runs")
	store, err := journal.NewStore(runsDir)
	if err != nil {
		t.Fatal(err)
	}

	sourceRunID := "subscription-source"
	sourceNodeID := "root.build.prepare"
	source, err := store.CreateRun(journal.RunMeta{
		RunID:      sourceRunID,
		PipelineID: "build",
		Now:        time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}

	src := fmt.Sprintf(`pipeline "target_pipe" {
  subscribe "wait_source" {
    run = %q
    node = %q
  }
  shell "after" {
    after wait_source
    env = {
      SOURCE_RUN = wait_source.run_id
    }
    command = "printf '%%s' \"$SOURCE_RUN\""
  }
}`, sourceRunID, sourceNodeID)
	plan := compileLocalTestPlan(t, src, nil)
	runtime := eusocia.Runtime{
		WorkDir:    ws,
		RunsDir:    runsDir,
		HistoryDir: filepath.Join(ws, ".eusocia", "history"),
	}
	executor := local.NewExecutor(local.LocalOptions{RunID: "subscription-target"})

	first, err := executor.Execute(context.Background(), plan, runtime)
	if err != nil || first.Status != "waiting" {
		t.Fatalf("initial execute = (%+v, %v), want waiting", first, err)
	}
	wantSignal := journal.SubscriptionKey(sourceRunID, sourceNodeID)
	if first.WaitSignal != wantSignal {
		t.Fatalf("wait signal = %q, want subscription key %q", first.WaitSignal, wantSignal)
	}

	if _, err := store.RecordSignal("subscription-target", wantSignal, "spoofed-source-completion"); err != nil {
		t.Fatal(err)
	}
	spoofed, err := executor.Resume(context.Background(), "subscription-target", plan, runtime)
	if err != nil || spoofed.Status != "waiting" {
		t.Fatalf("resume after spoofed signal = (%+v, %v), want waiting", spoofed, err)
	}

	if err := source.RecordNodeCompleted(sourceNodeID, "ok", nil, eusocia.StepDiagnostic{}, 0); err != nil {
		t.Fatal(err)
	}
	resumed, err := executor.Resume(context.Background(), "subscription-target", plan, runtime)
	if err != nil || !resumed.Succeeded {
		t.Fatalf("resume after source node completion = (%+v, %v), want success", resumed, err)
	}
	if got := resumed.Outputs["root.target_pipe.after.stdout"].String; got != sourceRunID {
		t.Fatalf("downstream subscribe.run_id output = %q, want %q", got, sourceRunID)
	}
}

func TestSubscribeCompilesWithRunNodeAndDownstreamOutputReference(t *testing.T) {
	src := `pipeline "subscribe_compile" {
  subscribe "done" {
    run = "source-run"
    node = "root.build.prepare"
  }
  exec "consume" {
    after done
    argv = ["printf", "%s",done.run_id]
 
  }
}`
	compileLocalTestPlan(t, src, nil)
}

func TestSubscribeRejectsMissingRunAndWrongRunType(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{
			name: "missing run",
			body: `node = "root.build.prepare"`,
		},
		{
			name: "wrong run type",
			body: `run = 42
    node = "root.build.prepare"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := fmt.Sprintf(`pipeline "subscribe_invalid" {
  subscribe "done" {
    %s
  }
}`, tc.body)
			_, diags, err := compile.Source("example.eus", []byte(src), compile.Options{
				Dialects:   []eusocia.Dialect{core.Dialect()},
				TargetName: local.TargetID,
			})
			if err == nil && !eusocia.HasErrors(diags) {
				t.Fatal("expected subscribe compilation to fail")
			}
		})
	}
}

func TestSubscribeRejectedByUnsupportedBackends(t *testing.T) {
	src := `pipeline "subscribe_backend" {
  subscribe "done" {
    run = "source-run"
    node = "root.build.prepare"
  }
}`

	for _, tc := range []struct {
		name   string
		target eusocia.Target
	}{
		{name: "githubactions", target: githubactions.NewTarget()},
		{name: "slurm", target: slurm.NewTarget()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ir, diags, err := compile.Source("example.eus", []byte(src), compile.Options{
				Dialects:   []eusocia.Dialect{core.Dialect()},
				TargetName: tc.target.ID(),
			})
			if err != nil {
				if strings.Contains(err.Error(), "EUS4201") {
					return
				}
				t.Fatalf("compile.Source: %v", err)
			}
			if eusocia.HasErrors(diags) {
				if strings.Contains(fmt.Sprintf("%+v", diags), "EUS4201") {
					return
				}
				t.Fatalf("compile diagnostics: %+v", diags)
			}

			_, lowerDiags := tc.target.Lower(ir, eusocia.LowerOptions{})
			if !eusocia.HasErrors(lowerDiags) {
				t.Fatal("expected backend lowering to reject subscribe")
			}
			if !strings.Contains(fmt.Sprintf("%+v", lowerDiags), "EUS4201") {
				t.Fatalf("expected EUS4201 diagnostic, got %+v", lowerDiags)
			}
		})
	}
}
