package slurm

import (
	"fmt"
	"io"
	"sort"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
)

var _ eusocia.Emitter = (*Emitter)(nil)

// Emitter renders a deterministic executable Slurm submission script using
// sbatch --parsable and --dependency=afterok chains.
type Emitter struct{}

// NewEmitter returns a Slurm sbatch Emitter.
func NewEmitter() *Emitter { return &Emitter{} }

// Emit renders plan to out.
func (*Emitter) Emit(plan eusocia.Plan, out io.Writer) error {
	if out == nil {
		return fmt.Errorf("slurm: emit: nil writer")
	}
	p, ok := plan.(*Plan)
	if !ok || p == nil {
		return fmt.Errorf("slurm: emit: expected *slurm.Plan, got %T", plan)
	}

	var b strings.Builder
	b.WriteString("#!/usr/bin/env bash\n")
	b.WriteString("set -euo pipefail\n")
	b.WriteString(fmt.Sprintf("# Pipeline: %s\n", p.Pipeline))
	b.WriteString(fmt.Sprintf("# SemanticHash: %s\n\n", p.SemanticHash()))

	if len(p.Jobs) == 0 {
		b.WriteString("# no jobs\n")
		_, err := io.WriteString(out, b.String())
		return err
	}

	varNames := map[string]string{}
	for idx, j := range p.Jobs {
		varNames[j.ID] = fmt.Sprintf("JOB_%d", idx+1)
	}

	for _, j := range p.Jobs {
		b.WriteString(renderSubmitBlock(j, varNames))
		b.WriteByte('\n')
	}

	_, err := io.WriteString(out, b.String())
	return err
}

func renderSubmitBlock(j Job, varNames map[string]string) string {
	var b strings.Builder
	varName := varNames[j.ID]
	fmt.Fprintf(&b, "%s_ARGS=(--parsable)\n", varName)
	if len(j.DependsOn) > 0 {
		depExprs := make([]string, 0, len(j.DependsOn))
		for _, dep := range j.DependsOn {
			if dv, ok := varNames[dep]; ok {
				depExprs = append(depExprs, fmt.Sprintf("${%s}", dv))
			}
		}
		if len(depExprs) > 0 {
			fmt.Fprintf(&b, "%s_ARGS+=(--dependency=\"afterok:%s\")\n", varName, strings.Join(depExprs, ":"))
		}
	}
	fmt.Fprintf(&b, "%s=$(sbatch \"${%s_ARGS[@]}\" <<'EUSOCIA_SBATCH'\n", varName, varName)
	b.WriteString(RenderBatchScript(j))
	b.WriteString("EUSOCIA_SBATCH\n)\n")
	fmt.Fprintf(&b, "echo \"submitted %s (${%s})\"\n", j.ID, varName)
	return b.String()
}

// RenderBatchScript renders one standalone sbatch script body for job j.
func RenderBatchScript(j Job) string {
	var b strings.Builder
	b.WriteString("#!/usr/bin/env bash\n")
	b.WriteString("set -euo pipefail\n")
	if j.Name != "" {
		fmt.Fprintf(&b, "#SBATCH --job-name=%s\n", sanitizeSlurmToken(j.Name))
	}
	if j.Partition != "" {
		fmt.Fprintf(&b, "#SBATCH --partition=%s\n", j.Partition)
	}
	if j.Account != "" {
		fmt.Fprintf(&b, "#SBATCH --account=%s\n", j.Account)
	}
	if j.CPUs > 0 {
		fmt.Fprintf(&b, "#SBATCH --cpus-per-task=%d\n", j.CPUs)
	}
	if j.MemoryMB > 0 {
		fmt.Fprintf(&b, "#SBATCH --mem=%dM\n", j.MemoryMB)
	}
	if j.GPU != "" {
		fmt.Fprintf(&b, "#SBATCH --gres=gpu:%s\n", j.GPU)
	}
	if j.TimeLimit != "" {
		fmt.Fprintf(&b, "#SBATCH --time=%s\n", j.TimeLimit)
	}
	if j.ArraySpec != "" {
		fmt.Fprintf(&b, "#SBATCH --array=%s\n", j.ArraySpec)
	}
	b.WriteByte('\n')

	if j.WorkingDir != "" {
		fmt.Fprintf(&b, "cd %s\n", shellQuote(j.WorkingDir))
	}
	if len(j.Env) > 0 {
		keys := make([]string, 0, len(j.Env))
		for k := range j.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "export %s=%s\n", k, shellQuote(j.Env[k]))
		}
	}
	switch {
	case j.Command != "":
		b.WriteString(j.Command)
		if !strings.HasSuffix(j.Command, "\n") {
			b.WriteByte('\n')
		}
	case len(j.Argv) > 0:
		quoted := make([]string, len(j.Argv))
		for i, a := range j.Argv {
			quoted[i] = shellQuote(a)
		}
		b.WriteString("exec " + strings.Join(quoted, " ") + "\n")
	default:
		b.WriteString("true\n")
	}
	return b.String()
}

func sanitizeSlurmToken(s string) string {
	r := strings.NewReplacer(" ", "_", "\t", "_", "\n", "_", "/", "_")
	return r.Replace(strings.TrimSpace(s))
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}
