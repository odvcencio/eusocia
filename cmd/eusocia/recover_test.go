package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/journal"
	"github.com/odvcencio/eusocia/target/local"
)

func TestCLIRecoverInspectAndResumeCrashedRun(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "job.eus")
	src := `
pipeline "recover_smoke" {
  exec "step1" {
    argv = ["sh", "-c", "printf 'one\n' >> steps.log"]
  }
  exec "step2" {
    after step1
    argv = ["sh", "-c", "printf 'two\n' >> steps.log"]
  }
}
`
	if err := os.WriteFile(script, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	runsDir := filepath.Join(dir, ".eusocia", "runs")
	store, err := journal.NewStore(runsDir)
	if err != nil {
		t.Fatal(err)
	}
	rl, err := store.CreateRun(journal.RunMeta{
		RunID:      "run_dead_worker",
		PipelineID: "recover_smoke",
		SourcePath: script,
		ActivePID:  999999, // dead PID
		Now:        time.Now().UTC().Add(-time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	ir, diags, err := compile.Source("job.eus", []byte(src), compile.Options{TargetName: local.TargetID})
	if err != nil || eusocia.HasErrors(diags) {
		t.Fatalf("compile failed: %v %+v", err, diags)
	}
	step1ID := findNodeIDByLabel(&ir.Root, "step1")
	if step1ID == "" {
		t.Fatalf("could not find compiled node ID for step1 in %+v", ir.Root)
	}
	if err := rl.RecordNodeCompleted(step1ID, journal.StatusOK, nil, eusocia.StepDiagnostic{NodeID: step1ID, Status: journal.StatusOK}, 0); err != nil {
		t.Fatal(err)
	}

	// Inspect-only finds the crashed PID run without mutating it.
	var out, errB bytes.Buffer
	if code := run([]string{"recover", "--dir", dir, "--format", "json"}, &out, &errB); code != 0 {
		t.Fatalf("recover inspect code=%d stderr=%s", code, errB.String())
	}
	var rep recoverReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("decode recover report: %v", err)
	}
	if rep.Candidates != 1 || rep.Runs[0].Candidate.Reason != journal.ReasonCrashedPID {
		t.Fatalf("unexpected recover candidates: %+v", rep)
	}

	// Resume replays step1 (already done) and executes only step2.
	out.Reset()
	errB.Reset()
	if code := run([]string{"recover", "--dir", dir, "--resume", "--format", "json"}, &out, &errB); code != 0 {
		t.Fatalf("recover --resume code=%d out=%s stderr=%s", code, out.String(), errB.String())
	}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Resumed != 1 || rep.Failed != 0 || rep.Runs[0].NewStatus != journal.StatusOK {
		t.Fatalf("unexpected recover --resume report: %+v", rep)
	}
	gotLog, err := os.ReadFile(filepath.Join(dir, "steps.log"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotLog) != "two\n" {
		t.Fatalf("expected only step2 to run after replay, got steps.log=%q", string(gotLog))
	}
}

func findNodeIDByLabel(r *eusocia.Region, label string) string {
	for _, n := range r.Nodes {
		if n.Label == label {
			return n.ID
		}
	}
	for i := range r.Children {
		if id := findNodeIDByLabel(&r.Children[i], label); id != "" {
			return id
		}
	}
	return ""
}
