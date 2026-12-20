package slurm_test

import (
	"strings"
	"testing"

	"github.com/odvcencio/eusocia/target/slurm"
)

func TestRenderBatchScriptExportsScatterBindVar(t *testing.T) {
	script := slurm.RenderBatchScript(slurm.Job{
		ArraySpec: "0-3",
		BindVar:   "item_index",
		Command:   "echo \"$item_index\"",
	})
	if !strings.Contains(script, `export item_index="${SLURM_ARRAY_TASK_ID:-0}"`) {
		t.Fatalf("scatter bind variable was not exported:\n%s", script)
	}

	script = slurm.RenderBatchScript(slurm.Job{ArraySpec: "0-3", BindVar: "9;item"})
	if !strings.Contains(script, `export _9_item="${SLURM_ARRAY_TASK_ID:-0}"`) {
		t.Fatalf("scatter bind variable was not sanitized:\n%s", script)
	}
}

func TestRenderBatchScriptRetriesCommand(t *testing.T) {
	script := slurm.RenderBatchScript(slurm.Job{Retries: 2, Command: "run-task"})
	for _, expected := range []string{
		"for ((attempt=1; attempt<=3; attempt++)); do",
		"  if bash -euo pipefail -c 'run-task\n'; then",
		"retrying attempt %d\\n",
		"exit \"$status\"",
	} {
		if !strings.Contains(script, expected) {
			t.Fatalf("retry script missing %q:\n%s", expected, script)
		}
	}
}
