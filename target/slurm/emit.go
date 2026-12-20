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
	b.WriteString(fmt.Sprintf("# Pipeline: %s\n", sanitizeSlurmComment(p.Pipeline)))
	b.WriteString(fmt.Sprintf("# SemanticHash: %s\n\n", p.SemanticHash()))

	for _, j := range p.Jobs {
		for k := range j.Env {
			if !isValidEnvVarName(k) {
				return fmt.Errorf("slurm: emit: job %q has invalid env var name %q", j.ID, k)
			}
		}
	}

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
	body := RenderBatchScript(j)
	delim := uniqueHeredocDelimiter(body, "EUSOCIA_SBATCH")
	fmt.Fprintf(&b, "%s=$(sbatch \"${%s_ARGS[@]}\" <<'%s'\n", varName, varName, delim)
	b.WriteString(body)
	fmt.Fprintf(&b, "%s\n)\n", delim)
	fmt.Fprintf(&b, "printf 'submitted %%s (%%s)\\n' %s \"${%s}\"\n", shellQuote(j.ID), varName)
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
		fmt.Fprintf(&b, "#SBATCH --partition=%s\n", sanitizeSlurmToken(j.Partition))
	}
	if j.Account != "" {
		fmt.Fprintf(&b, "#SBATCH --account=%s\n", sanitizeSlurmToken(j.Account))
	}
	if j.CPUs > 0 {
		fmt.Fprintf(&b, "#SBATCH --cpus-per-task=%d\n", j.CPUs)
	}
	if j.MemoryMB > 0 {
		fmt.Fprintf(&b, "#SBATCH --mem=%dM\n", j.MemoryMB)
	}
	if j.GPU != "" {
		fmt.Fprintf(&b, "#SBATCH --gres=gpu:%s\n", sanitizeSlurmToken(j.GPU))
	}
	if j.TimeLimit != "" {
		fmt.Fprintf(&b, "#SBATCH --time=%s\n", sanitizeSlurmToken(j.TimeLimit))
	}
	if j.ArraySpec != "" {
		fmt.Fprintf(&b, "#SBATCH --array=%s\n", sanitizeSlurmToken(j.ArraySpec))
	}
	b.WriteByte('\n')
	if j.BindVar != "" && j.ArraySpec != "" {
		fmt.Fprintf(&b, "export %s=\"${SLURM_ARRAY_TASK_ID:-0}\"\n", sanitizeShellIdentifier(j.BindVar))
	}

	if j.WorkingDir != "" {
		fmt.Fprintf(&b, "cd %s\n", shellQuote(j.WorkingDir))
	}
	if len(j.Env) > 0 {
		keys := make([]string, 0, len(j.Env))
		for k := range j.Env {
			if isValidEnvVarName(k) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "export %s=%s\n", k, shellQuote(j.Env[k]))
		}
	}
	var command string
	switch {
	case j.Command != "":
		command = j.Command
		if !strings.HasSuffix(j.Command, "\n") {
			command += "\n"
		}
	case len(j.Argv) > 0:
		quoted := make([]string, len(j.Argv))
		for i, a := range j.Argv {
			quoted[i] = shellQuote(a)
		}
		command = "exec " + strings.Join(quoted, " ") + "\n"
	default:
		command = "true\n"
	}
	if j.Retries == 0 {
		b.WriteString(command)
	} else {
		attempts := uint64(j.Retries) + 1
		fmt.Fprintf(&b, "for ((attempt=1; attempt<=%d; attempt++)); do\n", attempts)
		fmt.Fprintf(&b, "  if bash -euo pipefail -c %s; then\n    exit 0\n  else\n    status=$?\n  fi\n", shellQuote(command))
		fmt.Fprintf(&b, "  if (( attempt < %d )); then printf 'retrying attempt %%d\\n' \"$((attempt + 1))\" >&2; fi\n", attempts)
		b.WriteString("done\nexit \"$status\"\n")
	}
	return b.String()
}

func sanitizeShellIdentifier(name string) string {
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		valid := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c >= '0' && c <= '9'
		if valid {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "_"
	}
	if first := b.String()[0]; first >= '0' && first <= '9' {
		return "_" + b.String()
	}
	return b.String()
}

func sanitizeSlurmToken(s string) string {
	trimmed := strings.TrimSpace(s)
	return strings.Map(func(r rune) rune {
		if r <= ' ' || r == 0x7f || r == '/' {
			return '_'
		}
		return r
	}, trimmed)
}

func sanitizeSlurmComment(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}

func isValidEnvVarName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' {
			continue
		}
		if i > 0 && c >= '0' && c <= '9' {
			continue
		}
		return false
	}
	return true
}

func uniqueHeredocDelimiter(body, base string) string {
	delim := base
	for idx := 1; hasExactLine(body, delim); idx++ {
		delim = fmt.Sprintf("%s_%d", base, idx)
	}
	return delim
}

func hasExactLine(body, target string) bool {
	for _, line := range strings.Split(body, "\n") {
		if strings.TrimSuffix(line, "\r") == target {
			return true
		}
	}
	return false
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}
