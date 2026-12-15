package slurm_test

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/dialect/core"
	"github.com/odvcencio/eusocia/history"
	"github.com/odvcencio/eusocia/target/slurm"
)

func TestSlurmTargetLowerEmitAndExecuteChain(t *testing.T) {
	src := `
pipeline "rnaseq" {
  for_each sample in manifest("samples.tsv") {
    cell "align" {
      cpu = 8
      memory = 32Gi
      gpu = "a100:1"
      partition = "gpu"
      account = "bio-lab"
      timeout = 2h
      command = "align --r1 ${sample.r1} --r2 ${sample.r2}"
    }
  }

  shell "summarize" {
    after align
    cpu = 2
    memory = 4Gi
    command = "multiqc ."
  }
}
`
	ir, diags, err := compile.Source("rnaseq.eus", []byte(src), compile.Options{
		Dialects:   []eusocia.Dialect{core.Dialect()},
		TargetName: slurm.TargetID,
	})
	if err != nil {
		t.Fatalf("compile.Source: %v", err)
	}
	if eusocia.HasErrors(diags) {
		t.Fatalf("unexpected compile diags: %+v", diags)
	}

	var emitted bytes.Buffer
	ediags, err := compile.EmitTarget(ir, slurm.TargetID, &emitted)
	if err != nil || eusocia.HasErrors(ediags) {
		t.Fatalf("EmitTarget(slurm): err=%v diags=%+v", err, ediags)
	}
	script := emitted.String()
	for _, want := range []string{
		"#SBATCH --cpus-per-task=8",
		"#SBATCH --mem=32768M",
		"#SBATCH --gres=gpu:a100:1",
		"#SBATCH --partition=gpu",
		"#SBATCH --account=bio-lab",
		"#SBATCH --time=02:00:00",
		"#SBATCH --array=0-255",
		`--dependency="afterok:${JOB_1}"`,
		"multiqc .",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("emitted slurm script missing %q:\n%s", want, script)
		}
	}

	plan, ldiags := slurm.NewTarget().Lower(ir, eusocia.LowerOptions{})
	if eusocia.HasErrors(ldiags) {
		t.Fatalf("Lower: %+v", ldiags)
	}

	ws := t.TempDir()
	var seenArgs [][]string
	seq := 100
	exec := slurm.NewExecutor(slurm.Options{
		SubmitRunner: func(_ context.Context, args []string, _ string, _ string) (string, error) {
			seenArgs = append(seenArgs, append([]string(nil), args...))
			seq++
			return fmt.Sprintf("%d", seq), nil
		},
	})
	rt := eusocia.Runtime{
		WorkDir:    ws,
		RunsDir:    filepath.Join(ws, ".eusocia", "runs"),
		HistoryDir: filepath.Join(ws, ".eusocia", "history"),
	}
	rec, err := exec.Execute(context.Background(), plan, rt)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !rec.Succeeded || len(seenArgs) != 2 {
		t.Fatalf("unexpected receipt=%+v args=%+v", rec, seenArgs)
	}
	if gotDep := strings.Join(seenArgs[1], " "); !strings.Contains(gotDep, "--dependency=afterok:101") {
		t.Fatalf("second job args %q missing dependency on job 101", gotDep)
	}

	hs, err := history.NewStore(rt.HistoryDir)
	if err != nil {
		t.Fatal(err)
	}
	q, err := hs.Query(history.QueryFilter{PipelineID: "rnaseq"})
	if err != nil || q.TotalRuns != 1 {
		t.Fatalf("expected 1 run in Corkscrew history, got %+v err=%v", q, err)
	}
}
