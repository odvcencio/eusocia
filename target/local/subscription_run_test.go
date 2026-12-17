package local_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/journal"
	"github.com/odvcencio/eusocia/target/local"
)

func TestSubscribeWholeRunWaitIgnoresSignalAndResumesOnCompletion(t *testing.T) {
	ws := t.TempDir()
	runsDir := filepath.Join(ws, ".eusocia", "runs")
	store, err := journal.NewStore(runsDir)
	if err != nil {
		t.Fatal(err)
	}

	sourceRunID := "subscription-whole-run-source"
	source, err := store.CreateRun(journal.RunMeta{
		RunID:      sourceRunID,
		PipelineID: "source",
		Now:        time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}

	src := fmt.Sprintf(`pipeline "target_pipe" {
  subscribe "wait_source" {
    run = %q
  }
  shell "after" {
    after wait_source
    env = {
      SOURCE_RUN = wait_source.run_id
    }
    command = "printf '%%s' \"$SOURCE_RUN\""
  }
}`, sourceRunID)
	plan := compileLocalTestPlan(t, src, nil)
	runtime := eusocia.Runtime{
		WorkDir:    ws,
		RunsDir:    runsDir,
		HistoryDir: filepath.Join(ws, ".eusocia", "history"),
	}
	executor := local.NewExecutor(local.LocalOptions{RunID: "subscription-whole-run-target"})

	first, err := executor.Execute(context.Background(), plan, runtime)
	if err != nil || first.Status != "waiting" {
		t.Fatalf("initial execute = (%+v, %v), want waiting", first, err)
	}

	wantSignal := journal.SubscriptionKey(sourceRunID, "")
	if first.WaitSignal != wantSignal {
		t.Fatalf("wait signal = %q, want subscription key %q", first.WaitSignal, wantSignal)
	}
	if _, err := store.RecordSignal("subscription-whole-run-target", wantSignal, "spoofed-source-completion"); err != nil {
		t.Fatal(err)
	}

	spoofed, err := executor.Resume(context.Background(), "subscription-whole-run-target", plan, runtime)
	if err != nil || spoofed.Status != "waiting" {
		t.Fatalf("resume after spoofed signal = (%+v, %v), want waiting", spoofed, err)
	}

	if err := source.RecordRunCompleted("ok", 0); err != nil {
		t.Fatal(err)
	}
	resumed, err := executor.Resume(context.Background(), "subscription-whole-run-target", plan, runtime)
	if err != nil || !resumed.Succeeded {
		t.Fatalf("resume after source run completion = (%+v, %v), want success", resumed, err)
	}
	if got := resumed.Outputs["root.target_pipe.after.stdout"].String; got != sourceRunID {
		t.Fatalf("after stdout = %q, want source run ID %q", got, sourceRunID)
	}
}

func TestSubscribeWholeRunSucceedsImmediatelyWhenSourceIsComplete(t *testing.T) {
	ws := t.TempDir()
	runsDir := filepath.Join(ws, ".eusocia", "runs")
	store, err := journal.NewStore(runsDir)
	if err != nil {
		t.Fatal(err)
	}

	sourceRunID := "subscription-complete-source"
	source, err := store.CreateRun(journal.RunMeta{
		RunID:      sourceRunID,
		PipelineID: "source",
		Now:        time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := source.RecordRunCompleted("ok", 0); err != nil {
		t.Fatal(err)
	}

	src := fmt.Sprintf(`pipeline "immediate_pipe" {
  subscribe "wait_source" {
    run = %q
  }
  shell "after" {
    after wait_source
    env = {
      SOURCE_RUN = wait_source.run_id
    }
    command = "printf '%%s' \"$SOURCE_RUN\""
  }
}`, sourceRunID)
	plan := compileLocalTestPlan(t, src, nil)
	runtime := eusocia.Runtime{
		WorkDir:    ws,
		RunsDir:    runsDir,
		HistoryDir: filepath.Join(ws, ".eusocia", "history"),
	}
	executor := local.NewExecutor(local.LocalOptions{RunID: "subscription-immediate-target"})

	result, err := executor.Execute(context.Background(), plan, runtime)
	if err != nil || !result.Succeeded {
		t.Fatalf("execute with completed source = (%+v, %v), want success", result, err)
	}
	if got := result.Outputs["root.immediate_pipe.after.stdout"].String; got != sourceRunID {
		t.Fatalf("after stdout = %q, want source run ID %q", got, sourceRunID)
	}
}

func TestSubscribeRejectsCurrentRun(t *testing.T) {
	ws := t.TempDir()
	runsDir := filepath.Join(ws, ".eusocia", "runs")
	sourceRunID := "subscription-self"

	src := fmt.Sprintf(`pipeline "self_pipe" {
  subscribe "wait_self" {
    run = %q
  }
  shell "after" {
    after wait_self
    command = "echo should-not-run"
  }
}`, sourceRunID)
	plan := compileLocalTestPlan(t, src, nil)
	runtime := eusocia.Runtime{
		WorkDir:    ws,
		RunsDir:    runsDir,
		HistoryDir: filepath.Join(ws, ".eusocia", "history"),
	}
	executor := local.NewExecutor(local.LocalOptions{RunID: sourceRunID})

	result, err := executor.Execute(context.Background(), plan, runtime)
	details := fmt.Sprintf("%+v %v", result, err)
	if !strings.Contains(details, "cannot subscribe to the current run") {
		t.Fatalf("self subscription result = (%+v, %v), want current-run subscription error", result, err)
	}
	if result.Succeeded {
		t.Fatalf("self subscription unexpectedly succeeded: %+v", result)
	}
}
