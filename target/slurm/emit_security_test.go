package slurm_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/odvcencio/eusocia/target/slurm"
)

func TestEmitterHardensInjections(t *testing.T) {
	plan := &slurm.Plan{
		Pipeline: "bad\nrm -rf /\r#injected",
		Jobs: []slurm.Job{
			{
				ID:        `step$(id)"evil`,
				Name:      "job\n#SBATCH --partition=evil",
				Partition: "gpu\n#SBATCH --begin=now",
				Account:   "acct\r\n#SBATCH --qos=high",
				GPU:       "a100\n#SBATCH --exclusive",
				TimeLimit: "01:00:00\n#SBATCH --mail-type=ALL",
				ArraySpec: "0-1\n#SBATCH --requeue",
				Command:   "cat <<'INNER'\nEUSOCIA_SBATCH\nINNER\n",
			},
		},
	}

	var out bytes.Buffer
	if err := slurm.NewEmitter().Emit(plan, &out); err != nil {
		t.Fatalf("Emit failed: %v", err)
	}
	script := out.String()

	if strings.Contains(script, "\nrm -rf /") || strings.Contains(script, "\n#injected") {
		t.Fatalf("pipeline comment injected raw newline:\n%s", script)
	}
	if strings.Contains(script, `echo "submitted `) {
		t.Fatalf("submit echo still interpolates unquoted job ID:\n%s", script)
	}
	if !strings.Contains(script, `'step$(id)"evil'`) {
		t.Fatalf("expected shell-quoted job ID in submit block:\n%s", script)
	}
	if !strings.Contains(script, "<<'EUSOCIA_SBATCH_1'") {
		t.Fatalf("expected collision-free heredoc delimiter EUSOCIA_SBATCH_1:\n%s", script)
	}
	for _, injected := range []string{
		"\n#SBATCH --partition=evil",
		"\n#SBATCH --begin=now",
		"\n#SBATCH --qos=high",
		"\n#SBATCH --exclusive",
		"\n#SBATCH --mail-type=ALL",
		"\n#SBATCH --requeue",
	} {
		if strings.Contains(script, injected) {
			t.Fatalf("SBATCH directive injected extra line %q:\n%s", injected, script)
		}
	}
}

func TestEmitterRejectsInvalidEnvVarName(t *testing.T) {
	plan := &slurm.Plan{
		Pipeline: "envcheck",
		Jobs: []slurm.Job{
			{
				ID:      "j1",
				Command: "echo ok",
				Env: map[string]string{
					"FOO=bar; rm -rf /": "val",
				},
			},
		},
	}

	var out bytes.Buffer
	if err := slurm.NewEmitter().Emit(plan, &out); err == nil {
		t.Fatalf("expected Emit to fail on invalid env var name, emitted:\n%s", out.String())
	}

	rendered := slurm.RenderBatchScript(plan.Jobs[0])
	if strings.Contains(rendered, "rm -rf") {
		t.Fatalf("RenderBatchScript should skip invalid env keys:\n%s", rendered)
	}
}
