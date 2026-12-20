// Package ax implements the AX (ax.io/v1alpha1) manifest backend for Eusocia.
//
// It lowers a validated Eusocia IR into AX Gateway, SandboxTemplate, and
// Workflow specifications emitted as deterministic multi-document YAML.
package ax

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	eusocia "github.com/odvcencio/eusocia"
)

// TargetID is the Eusocia target identifier for AX manifest lowering.
const TargetID = "ax"

var _ eusocia.Target = Target{}

// Target lowers an Eusocia IR to an AX Plan.
type Target struct{}

// NewTarget returns a new AX target.
func NewTarget() *Target { return &Target{} }

// ID returns TargetID ("ax").
func (Target) ID() string { return TargetID }

// Capabilities reports what the AX target faithfully represents.
func (Target) Capabilities() eusocia.Capabilities {
	return eusocia.Capabilities{
		StaticMatrix:      true,
		BoundedScatter:    false,
		TypedArtifacts:    true,
		SecretHandles:     true,
		Retry:             true,
		Backoff:           false,
		Race:              false,
		BoundedLoop:       false,
		Approval:          false,
		EntityClaims:      false,
		IsolatedWorkspace: true,
		CostAccounting:    false,
		StructuredArgv:    true,
		RunTelemetry:      true,
	}
}

// Validate statically checks an IR for compatibility with the AX target.
func (Target) Validate(ir *eusocia.IR, opts eusocia.CheckOptions) []eusocia.Diagnostic {
	if ir == nil {
		return []eusocia.Diagnostic{{
			Code:     "EUS1301",
			Severity: eusocia.SeverityError,
			Message:  "nil IR",
		}}
	}
	var diags []eusocia.Diagnostic
	if ir.Lifecycle != nil && ir.Lifecycle.Status == eusocia.LifecycleSunset && !opts.AllowSunset {
		diags = append(diags, eusocia.Diagnostic{
			Code:     "EUS1702",
			Severity: eusocia.SeverityError,
			Message:  `lifecycle status is "sunset"`,
			Hint:     "Pass --allow-sunset to emit a sunset configuration",
		})
	}
	var walk func(*eusocia.Region)
	walk = func(r *eusocia.Region) {
		switch r.Kind {
		case eusocia.RegionRace, eusocia.RegionLoop, eusocia.RegionScatter:
			diags = append(diags, eusocia.Diagnostic{
				Code:     "EUS4201",
				Severity: eusocia.SeverityError,
				Message:  fmt.Sprintf("target %q does not support region kind %q (%s)", TargetID, r.Kind, r.ID),
			})
		}
		for i := range r.Nodes {
			n := &r.Nodes[i]
			switch strings.ToLower(n.Kind.Name) {
			case "subscribe", "approve", "pause":
				diags = append(diags, eusocia.Diagnostic{
					Code:     "EUS4201",
					Severity: eusocia.SeverityError,
					Message:  fmt.Sprintf("target %q does not support node kind %q (%s)", TargetID, n.Kind.Name, n.ID),
				})
			}
		}
		for i := range r.Children {
			walk(&r.Children[i])
		}
	}
	walk(&ir.Root)
	return diags
}

// GatewaySpec models an ax.io/v1alpha1 Gateway egress policy.
type GatewaySpec struct {
	Name      string   `json:"name"`
	Allowlist []string `json:"allowlist,omitempty"`
	Secrets   []string `json:"secrets,omitempty"`
}

// SandboxTemplateSpec models an ax.io/v1alpha1 SandboxTemplate.
type SandboxTemplateSpec struct {
	Name      string   `json:"name"`
	Image     string   `json:"image,omitempty"`
	CPU       string   `json:"cpu,omitempty"`
	Memory    string   `json:"memory,omitempty"`
	Network   string   `json:"network,omitempty"`
	Allowlist []string `json:"allowlist,omitempty"`
	Gateway   string   `json:"gateway,omitempty"`
}

// StepSpec models one lowered Workflow DAG step.
type StepSpec struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Template  string            `json:"template,omitempty"`
	Command   string            `json:"command,omitempty"`
	Argv      []string          `json:"argv,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Artifacts []string          `json:"artifacts,omitempty"`
	Secrets   []string          `json:"secrets,omitempty"`
	Timeout   string            `json:"timeout,omitempty"`
	Retries   uint32            `json:"retries,omitempty"`
	DependsOn []string          `json:"depends_on,omitempty"`
}

// Plan is a lowered AX manifest plan.
type Plan struct {
	ir        *eusocia.IR
	Pipeline  string                `json:"pipeline"`
	PlanHash  string                `json:"semantic_hash"`
	Gateways  []GatewaySpec         `json:"gateways,omitempty"`
	Templates []SandboxTemplateSpec `json:"templates,omitempty"`
	Steps     []StepSpec            `json:"steps,omitempty"`
}

var _ eusocia.Plan = (*Plan)(nil)

// TargetID returns "ax".
func (p *Plan) TargetID() string { return TargetID }

// SemanticHash returns the deterministic IR semantic hash.
func (p *Plan) SemanticHash() string {
	if p == nil {
		return ""
	}
	if p.PlanHash == "" && p.ir != nil {
		p.PlanHash, _ = p.ir.SemanticHash()
	}
	return p.PlanHash
}

// IR returns the underlying IR.
func (p *Plan) IR() *eusocia.IR {
	if p == nil {
		return nil
	}
	return p.ir
}

// Lower compiles a validated IR into a deterministic AX Plan.
func (Target) Lower(ir *eusocia.IR, opts eusocia.LowerOptions) (eusocia.Plan, []eusocia.Diagnostic) {
	if ir == nil {
		return nil, []eusocia.Diagnostic{{
			Code:     "EUS1301",
			Severity: eusocia.SeverityError,
			Message:  "nil IR",
		}}
	}
	if diags := (Target{}).Validate(ir, eusocia.CheckOptions{}); eusocia.HasErrors(diags) {
		return nil, diags
	}
	hash, err := ir.SemanticHash()
	if err != nil {
		return nil, []eusocia.Diagnostic{{
			Code:     "EUS1301",
			Severity: eusocia.SeverityError,
			Message:  fmt.Sprintf("compute semantic hash: %v", err),
		}}
	}

	pipeline := sanitizeAXName(ir.Metadata.Name)
	if pipeline == "" {
		pipeline = "workflow"
	}

	plan := &Plan{
		ir:       ir,
		Pipeline: pipeline,
		PlanHash: hash,
	}

	deps := make(map[string]map[string]bool)
	addDep := func(to, from string) {
		if to == "" || from == "" || to == from {
			return
		}
		if deps[to] == nil {
			deps[to] = make(map[string]bool)
		}
		deps[to][from] = true
	}

	allowlistSet := make(map[string]bool)
	secretSet := make(map[string]bool)
	templateIdx := make(map[string]bool)
	var collect func(*eusocia.Region)
	collect = func(reg *eusocia.Region) {
		for _, e := range reg.Edges {
			addDep(e.To.Node, e.From.Node)
		}
		for i := range reg.Nodes {
			n := &reg.Nodes[i]
			kind := strings.ToLower(n.Kind.Name)
			switch kind {
			case "exec", "shell", "cell", "container", "verify":
			default:
				continue
			}
			step := StepSpec{
				ID:   n.ID,
				Name: sanitizeAXName(firstNonEmpty(n.Label, n.ID)),
			}
			if n.Controls.Timeout != nil && *n.Controls.Timeout > 0 {
				step.Timeout = formatDuration(*n.Controls.Timeout)
			}
			if n.Controls.Retry != nil {
				step.Retries = n.Controls.Retry.AdditionalAttempts
			}
			var image, cpu, memory, network, gateway string
			var allowlist []string
			for _, a := range n.Config {
				switch a.Name {
				case "command":
					step.Command = exprString(a.Value, opts.Params)
				case "argv":
					step.Argv = exprStringList(a.Value, opts.Params)
				case "image":
					image = exprString(a.Value, opts.Params)
				case "cpu":
					cpu = exprString(a.Value, opts.Params)
				case "memory":
					memory = exprString(a.Value, opts.Params)
				case "network":
					network = exprString(a.Value, opts.Params)
				case "network_allowlist":
					allowlist = append(allowlist, exprStringList(a.Value, opts.Params)...)
				case "egress", "gateway":
					gateway = exprString(a.Value, opts.Params)
				case "artifacts":
					step.Artifacts = append(step.Artifacts, exprStringList(a.Value, opts.Params)...)
				case "secrets":
					step.Secrets = append(step.Secrets, exprStringList(a.Value, opts.Params)...)
				case "env":
					if a.Value.Kind == eusocia.ExprRecord && len(a.Value.Record) > 0 {
						if step.Env == nil {
							step.Env = make(map[string]string, len(a.Value.Record))
						}
						for k, v := range a.Value.Record {
							step.Env[k] = exprString(v, opts.Params)
						}
					}
				}
			}
			for _, h := range allowlist {
				if strings.TrimSpace(h) != "" {
					allowlistSet[strings.TrimSpace(h)] = true
				}
			}
			for _, s := range step.Secrets {
				if strings.TrimSpace(s) != "" {
					secretSet[strings.TrimSpace(s)] = true
				}
			}
			if image != "" || cpu != "" || memory != "" || network != "" || len(allowlist) > 0 || gateway != "" {
				tmplName := sanitizeAXName(pipeline + "-" + firstNonEmpty(n.Label, n.ID))
				if gateway == "" && (len(allowlist) > 0 || len(step.Secrets) > 0) {
					gateway = pipeline + "-gateway"
				}
				if !templateIdx[tmplName] {
					templateIdx[tmplName] = true
					plan.Templates = append(plan.Templates, SandboxTemplateSpec{
						Name:      tmplName,
						Image:     image,
						CPU:       cpu,
						Memory:    memory,
						Network:   network,
						Allowlist: sortedUnique(allowlist),
						Gateway:   gateway,
					})
				}
				step.Template = tmplName
			}
			plan.Steps = append(plan.Steps, step)
		}
		for i := range reg.Children {
			collect(&reg.Children[i])
		}
	}
	collect(&ir.Root)

	for i := range plan.Steps {
		id := plan.Steps[i].ID
		if len(deps[id]) > 0 {
			list := make([]string, 0, len(deps[id]))
			for d := range deps[id] {
				list = append(list, d)
			}
			sort.Strings(list)
			plan.Steps[i].DependsOn = list
		}
	}

	if len(allowlistSet) > 0 || len(secretSet) > 0 {
		plan.Gateways = append(plan.Gateways, GatewaySpec{
			Name:      pipeline + "-gateway",
			Allowlist: sortedKeys(allowlistSet),
			Secrets:   sortedKeys(secretSet),
		})
	}
	return plan, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func sanitizeAXName(raw string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func sortedKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedUnique(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	m := make(map[string]bool, len(in))
	for _, s := range in {
		if t := strings.TrimSpace(s); t != "" {
			m[t] = true
		}
	}
	return sortedKeys(m)
}

func formatDuration(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	return d.String()
}

func exprString(e eusocia.Expr, params map[string]eusocia.Value) string {
	switch e.Kind {
	case eusocia.ExprLiteral:
		if e.Literal == nil {
			return ""
		}
		return valueString(*e.Literal)
	case eusocia.ExprIdent:
		if v, ok := params[e.Ident]; ok {
			return valueString(v)
		}
		return e.Ident
	case eusocia.ExprCall:
		if len(e.Args) > 0 {
			return exprString(e.Args[0], params)
		}
		return e.Callee
	default:
		return ""
	}
}

func exprStringList(e eusocia.Expr, params map[string]eusocia.Value) []string {
	if e.Kind == eusocia.ExprList {
		out := make([]string, 0, len(e.List))
		for _, el := range e.List {
			if s := exprString(el, params); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	if e.Kind == eusocia.ExprLiteral && e.Literal != nil && e.Literal.Kind == eusocia.ValueList {
		out := make([]string, 0, len(e.Literal.List))
		for _, el := range e.Literal.List {
			if s := valueString(el); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	if s := exprString(e, params); s != "" {
		return []string{s}
	}
	return nil
}

func valueString(v eusocia.Value) string {
	switch v.Kind {
	case eusocia.ValueString:
		return v.String
	case eusocia.ValueCommand:
		return v.String
	case eusocia.ValuePath:
		return v.String
	case eusocia.ValueInt:
		return strconv.FormatInt(v.Int, 10)
	case eusocia.ValueDecimal:
		return v.Decimal
	case eusocia.ValueBool:
		return strconv.FormatBool(v.Bool)
	case eusocia.ValueDuration:
		return v.Duration.String()
	case eusocia.ValueBytes:
		return strconv.FormatInt(v.Bytes, 10)
	default:
		return v.String
	}
}
