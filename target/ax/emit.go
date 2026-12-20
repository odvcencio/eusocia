package ax

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
)

const apiVersion = "ax.io/v1alpha1"

// Emitter renders a lowered AX Plan as deterministic multi-document YAML.
type Emitter struct{}

var _ eusocia.Emitter = Emitter{}

// NewEmitter returns a new AX YAML emitter.
func NewEmitter() *Emitter { return &Emitter{} }

// Emit writes AX Gateway, SandboxTemplate, and Workflow YAML documents to w.
func (Emitter) Emit(plan eusocia.Plan, w io.Writer) error {
	p, ok := plan.(*Plan)
	if !ok || p == nil {
		return fmt.Errorf("ax: expected *ax.Plan, got %T", plan)
	}
	if w == nil {
		return fmt.Errorf("ax: nil writer")
	}
	_, err := io.WriteString(w, RenderYAML(p))
	return err
}

// RenderYAML renders plan as deterministic multi-document ax.io/v1alpha1 YAML.
func RenderYAML(p *Plan) string {
	var docs []string

	for _, gw := range p.Gateways {
		var b strings.Builder
		b.WriteString("apiVersion: " + apiVersion + "\n")
		b.WriteString("kind: Gateway\n")
		b.WriteString("metadata:\n")
		fmt.Fprintf(&b, "  name: %s\n", yamlQuote(gw.Name))
		b.WriteString("spec:\n")
		if len(gw.Allowlist) > 0 {
			b.WriteString("  allowlist:\n")
			for _, h := range gw.Allowlist {
				fmt.Fprintf(&b, "    - %s\n", yamlQuote(h))
			}
		}
		if len(gw.Secrets) > 0 {
			b.WriteString("  secrets:\n")
			for _, s := range gw.Secrets {
				fmt.Fprintf(&b, "    - %s\n", yamlQuote(s))
			}
		}
		if len(gw.Allowlist) == 0 && len(gw.Secrets) == 0 {
			b.WriteString("  allowlist: []\n")
		}
		docs = append(docs, b.String())
	}

	for _, tmpl := range p.Templates {
		var b strings.Builder
		b.WriteString("apiVersion: " + apiVersion + "\n")
		b.WriteString("kind: SandboxTemplate\n")
		b.WriteString("metadata:\n")
		fmt.Fprintf(&b, "  name: %s\n", yamlQuote(tmpl.Name))
		b.WriteString("spec:\n")
		if tmpl.Image != "" {
			fmt.Fprintf(&b, "  image: %s\n", yamlQuote(tmpl.Image))
		}
		if tmpl.CPU != "" || tmpl.Memory != "" {
			b.WriteString("  resources:\n")
			if tmpl.CPU != "" {
				fmt.Fprintf(&b, "    cpu: %s\n", yamlQuote(tmpl.CPU))
			}
			if tmpl.Memory != "" {
				fmt.Fprintf(&b, "    memory: %s\n", yamlQuote(tmpl.Memory))
			}
		}
		if tmpl.Isolation != "" {
			fmt.Fprintf(&b, "  isolation: %s\n", yamlQuote(tmpl.Isolation))
		}
		if tmpl.Network != "" {
			fmt.Fprintf(&b, "  network: %s\n", yamlQuote(tmpl.Network))
		}
		if tmpl.Gateway != "" {
			fmt.Fprintf(&b, "  gateway: %s\n", yamlQuote(tmpl.Gateway))
		}
		if len(tmpl.Allowlist) > 0 {
			b.WriteString("  allowlist:\n")
			for _, h := range tmpl.Allowlist {
				fmt.Fprintf(&b, "    - %s\n", yamlQuote(h))
			}
		}
		docs = append(docs, b.String())
	}

	var wf strings.Builder
	wf.WriteString("apiVersion: " + apiVersion + "\n")
	wf.WriteString("kind: Workflow\n")
	wf.WriteString("metadata:\n")
	fmt.Fprintf(&wf, "  name: %s\n", yamlQuote(p.Pipeline))
	if h := p.SemanticHash(); h != "" {
		wf.WriteString("  annotations:\n")
		fmt.Fprintf(&wf, "    eusocia.io/semantic-hash: %s\n", yamlQuote(h))
	}
	wf.WriteString("spec:\n")
	wf.WriteString("  steps:\n")
	for _, step := range p.Steps {
		fmt.Fprintf(&wf, "    - id: %s\n", yamlQuote(step.ID))
		fmt.Fprintf(&wf, "      name: %s\n", yamlQuote(step.Name))
		if step.Kind != "" {
			fmt.Fprintf(&wf, "      kind: %s\n", yamlQuote(step.Kind))
		}
		if step.Template != "" {
			fmt.Fprintf(&wf, "      template: %s\n", yamlQuote(step.Template))
		}
		if step.Model != "" {
			fmt.Fprintf(&wf, "      model: %s\n", yamlQuote(step.Model))
		}
		if step.Task != "" {
			fmt.Fprintf(&wf, "      task: %s\n", yamlQuote(step.Task))
		}
		if step.VerifyCommand != "" {
			fmt.Fprintf(&wf, "      verifyCommand: %s\n", yamlQuote(step.VerifyCommand))
		}
		if len(step.Resources) > 0 {
			wf.WriteString("      resources:\n")
			for _, r := range step.Resources {
				fmt.Fprintf(&wf, "        - %s\n", yamlQuote(r))
			}
		}
		if step.Command != "" {
			fmt.Fprintf(&wf, "      command: %s\n", yamlQuote(step.Command))
		}
		if len(step.Argv) > 0 {
			wf.WriteString("      argv:\n")
			for _, a := range step.Argv {
				fmt.Fprintf(&wf, "        - %s\n", yamlQuote(a))
			}
		}
		if len(step.Env) > 0 {
			keys := make([]string, 0, len(step.Env))
			for k := range step.Env {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			wf.WriteString("      env:\n")
			for _, k := range keys {
				fmt.Fprintf(&wf, "        %s: %s\n", yamlQuote(k), yamlQuote(step.Env[k]))
			}
		}
		if len(step.Artifacts) > 0 {
			wf.WriteString("      artifacts:\n")
			for _, a := range step.Artifacts {
				fmt.Fprintf(&wf, "        - %s\n", yamlQuote(a))
			}
		}
		if len(step.Secrets) > 0 {
			wf.WriteString("      secrets:\n")
			for _, s := range step.Secrets {
				fmt.Fprintf(&wf, "        - %s\n", yamlQuote(s))
			}
		}
		if step.Timeout != "" {
			fmt.Fprintf(&wf, "      timeout: %s\n", yamlQuote(step.Timeout))
		}
		if step.Retries > 0 {
			fmt.Fprintf(&wf, "      retries: %d\n", step.Retries)
		}
		if len(step.DependsOn) > 0 {
			wf.WriteString("      dependsOn:\n")
			for _, d := range step.DependsOn {
				fmt.Fprintf(&wf, "        - %s\n", yamlQuote(d))
			}
		}
	}
	docs = append(docs, wf.String())

	return strings.Join(docs, "---\n")
}

func yamlQuote(s string) string {
	return strconv.Quote(s)
}
