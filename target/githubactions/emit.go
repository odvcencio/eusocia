package githubactions

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
)

var _ eusocia.Emitter = (*Emitter)(nil)

// Emitter renders a GitHub Actions workflow plan as deterministic
// YAML. It is stateless.
type Emitter struct{}

// NewEmitter returns a new GitHub Actions YAML emitter.
func NewEmitter() *Emitter {
	return &Emitter{}
}

// Emit writes plan to out as a GitHub Actions workflow document:
// the workflow name, the standard push/pull_request/workflow_dispatch
// triggers, and the jobs in plan order, each starting with an
// actions/checkout@v4 step. Map keys (matrix axes, env vars, step
// `with` inputs) are emitted in sorted order, so emitting the same
// plan twice always produces identical bytes. Only plans produced
// by this target (*Plan) can be emitted.
func (*Emitter) Emit(plan eusocia.Plan, out io.Writer) error {
	if out == nil {
		return fmt.Errorf("github-actions: emit: nil writer")
	}
	if plan == nil {
		return fmt.Errorf("github-actions: emit: nil plan")
	}
	p, ok := plan.(*Plan)
	if !ok {
		return fmt.Errorf("github-actions: emit: unsupported plan type %T (want *githubactions.Plan)", plan)
	}
	if p == nil {
		return fmt.Errorf("github-actions: emit: nil plan")
	}

	var b strings.Builder
	name := firstNonEmpty(p.Name, p.Workflow, "main")
	b.WriteString("name: " + yamlScalar(name) + "\n")
	b.WriteString("on: [push, pull_request, workflow_dispatch]\n")
	if len(p.Jobs) == 0 {
		b.WriteString("jobs: {}\n")
		return writeAll(out, b.String())
	}
	b.WriteString("jobs:\n")
	for i := range p.Jobs {
		writeJob(&b, &p.Jobs[i], i)
	}
	return writeAll(out, b.String())
}

func writeAll(out io.Writer, s string) error {
	if _, err := io.WriteString(out, s); err != nil {
		return fmt.Errorf("github-actions: emit: write workflow: %w", err)
	}
	return nil
}

func writeJob(b *strings.Builder, job *Job, index int) {
	jobID := job.ID
	if jobID == "" {
		if job.Name != "" {
			jobID = sanitizeJobID(job.Name)
		} else {
			jobID = fmt.Sprintf("job-%d", index+1)
		}
	}
	b.WriteString("  " + yamlScalar(jobID) + ":\n")

	if job.Name != "" && job.Name != jobID {
		b.WriteString("    name: " + yamlScalar(job.Name) + "\n")
	}

	runsOn := firstNonEmpty(job.RunsOn, job.Runner, "ubuntu-latest")
	b.WriteString("    runs-on: " + yamlScalar(runsOn) + "\n")

	needs := dedupeStrings(append([]string(nil), job.Needs...))
	kept := needs[:0]
	for _, n := range needs {
		if n != "" && n != jobID {
			kept = append(kept, n)
		}
	}
	if len(kept) > 0 {
		parts := make([]string, 0, len(kept))
		for _, n := range kept {
			parts = append(parts, yamlScalar(n))
		}
		b.WriteString("    needs: [" + strings.Join(parts, ", ") + "]\n")
	}

	if cond := firstNonEmpty(job.If, job.Condition); cond != "" {
		b.WriteString("    if: " + yamlScalar(cond) + "\n")
	}

	if container := firstNonEmpty(job.Container, job.ContainerImage); container != "" {
		b.WriteString("    container: " + yamlScalar(container) + "\n")
	}

	matrix := job.Matrix
	if len(matrix) == 0 {
		matrix = job.StrategyMatrix
	}
	if len(matrix) > 0 {
		b.WriteString("    strategy:\n")
		b.WriteString("      matrix:\n")
		for _, axis := range sortedKeys(matrix) {
			values := matrix[axis]
			if len(values) == 0 {
				b.WriteString("        " + yamlScalar(axis) + ": []\n")
				continue
			}
			b.WriteString("        " + yamlScalar(axis) + ":\n")
			for _, v := range values {
				b.WriteString("          - " + yamlScalar(v) + "\n")
			}
		}
	}

	if len(job.Env) > 0 {
		b.WriteString("    env:\n")
		writeStringMap(b, "      ", job.Env)
	}

	if job.TimeoutMinutes > 0 {
		b.WriteString("    timeout-minutes: " + strconv.Itoa(job.TimeoutMinutes) + "\n")
	}

	b.WriteString("    steps:\n")
	steps := job.Steps
	hasCheckout := len(steps) == 0 || strings.HasPrefix(steps[0].Uses, "actions/checkout")
	if !hasCheckout {
		writeStep(b, &Step{Name: "Checkout", Uses: checkoutAction})
	}
	for i := range steps {
		writeStep(b, &steps[i])
	}
}

func writeStep(b *strings.Builder, step *Step) {
	first := true
	hasAction := false
	line := func(key, value string) {
		prefix := "        "
		if first {
			prefix = "      - "
			first = false
		}
		b.WriteString(prefix + key + ": " + value + "\n")
	}
	block := func(key string, m map[string]string) {
		prefix := "        "
		if first {
			prefix = "      - "
			first = false
		}
		b.WriteString(prefix + key + ":\n")
		writeStringMap(b, "          ", m)
	}

	if step.Name != "" {
		line("name", yamlScalar(step.Name))
	}
	run := firstNonEmpty(step.Run, step.Command)
	switch {
	case step.Uses != "":
		hasAction = true
		line("uses", yamlScalar(step.Uses))
		if len(step.With) > 0 {
			block("with", step.With)
		}
	case run != "":
		hasAction = true
		line("run", yamlScalar(run))
	}
	if step.WorkingDirectory != "" {
		line("working-directory", yamlScalar(step.WorkingDirectory))
	}
	if step.Shell != "" {
		line("shell", yamlScalar(step.Shell))
	}
	if len(step.Env) > 0 {
		block("env", step.Env)
	}
	if cond := firstNonEmpty(step.If, step.Condition); cond != "" {
		line("if", yamlScalar(cond))
	}
	if !hasAction {
		// Ensure every step defines `uses` or `run` for valid GitHub Actions syntax.
		line("run", yamlScalar("true"))
	}
}

func writeStringMap(b *strings.Builder, indent string, m map[string]string) {
	for _, k := range sortedKeys(m) {
		b.WriteString(indent + yamlScalar(k) + ": " + yamlScalar(m[k]) + "\n")
	}
}

// yamlScalar renders s as a YAML scalar: plain when that is safe and
// unambiguous, otherwise a double-quoted string using Go quoting,
// whose escapes (\n, \", \\, \t, \xNN, \uNNNN) are also valid YAML
// double-quoted escapes.
func yamlScalar(s string) string {
	if isPlainSafe(s) {
		return s
	}
	return strconv.Quote(s)
}

func isPlainSafe(s string) bool {
	if s == "" || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	switch strings.ToLower(s) {
	case "true", "false", "null", "~", "on", "off", "yes", "no", "y", "n",
		"inf", "-inf", "+inf", "nan", ".inf", "-.inf", ".nan":
		return false
	}
	if looksNumeric(s) {
		return false
	}
	first := s[0]
	if strings.ContainsRune("-?:,[]{}#&*!|>'\"%@`", rune(first)) {
		if first == '-' && len(s) > 1 && s[1] != ' ' {
			// "-foo" is a plain scalar; only a leading "- " (or a
			// lone "-") is a sequence indicator.
		} else {
			return false
		}
	}
	if strings.Contains(s, ": ") || strings.HasSuffix(s, ":") || strings.Contains(s, " #") {
		return false
	}
	if strings.ContainsAny(s, "[]{},#&*!|>'\"%@`") {
		return false
	}
	return true
}

func looksNumeric(s string) bool {
	if s == "" {
		return false
	}
	c := s[0]
	if !(c >= '0' && c <= '9' || c == '-' || c == '+' || c == '.') {
		return false
	}
	_, err := strconv.ParseFloat(s, 64)
	return err == nil
}
