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
	Isolation string   `json:"isolation,omitempty"`
	Network   string   `json:"network,omitempty"`
	Allowlist []string `json:"allowlist,omitempty"`
	Gateway   string   `json:"gateway,omitempty"`
}

// StepSpec models one lowered Workflow DAG step.
type StepSpec struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Kind          string            `json:"kind,omitempty"`
	Template      string            `json:"template,omitempty"`
	Model         string            `json:"model,omitempty"`
	Task          string            `json:"task,omitempty"`
	VerifyCommand string            `json:"verify_command,omitempty"`
	Resources     []string          `json:"resources,omitempty"`
	Command       string            `json:"command,omitempty"`
	Argv          []string          `json:"argv,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	Artifacts     []string          `json:"artifacts,omitempty"`
	Secrets       []string          `json:"secrets,omitempty"`
	Timeout       string            `json:"timeout,omitempty"`
	Retries       uint32            `json:"retries,omitempty"`
	DependsOn     []string          `json:"depends_on,omitempty"`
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

type nodeDefaults struct {
	image         string
	cpu           string
	memory        string
	isolation     string
	network       string
	gateway       string
	egress        string
	model         string
	verifyCommand string
	allowlist     []string
	secrets       []string
	artifacts     []string
	timeout       time.Duration
	retries       uint32
	hasRetries    bool
}

func extractNodeConfig(n *eusocia.Node, params map[string]eusocia.Value) nodeDefaults {
	var d nodeDefaults
	if n.Controls.Timeout != nil && *n.Controls.Timeout > 0 {
		d.timeout = *n.Controls.Timeout
	}
	if n.Controls.Retry != nil {
		d.retries = n.Controls.Retry.AdditionalAttempts
		d.hasRetries = true
	}
	for _, a := range n.Config {
		switch a.Name {
		case "image":
			d.image = exprString(a.Value, params)
		case "cpu":
			d.cpu = exprString(a.Value, params)
		case "memory":
			d.memory = exprString(a.Value, params)
		case "isolation":
			d.isolation = exprString(a.Value, params)
		case "network":
			d.network = exprString(a.Value, params)
		case "network_allowlist":
			d.allowlist = append(d.allowlist, exprStringList(a.Value, params)...)
		case "egress":
			d.egress = exprString(a.Value, params)
		case "gateway":
			d.gateway = exprString(a.Value, params)
		case "gateway_rules":
			hosts, secrets := extractGatewayRules(a.Value, params)
			d.allowlist = append(d.allowlist, hosts...)
			d.secrets = append(d.secrets, secrets...)
		case "model":
			d.model = exprString(a.Value, params)
		case "verification_command":
			d.verifyCommand = exprString(a.Value, params)
		case "artifacts":
			d.artifacts = append(d.artifacts, exprStringList(a.Value, params)...)
		case "secrets":
			d.secrets = append(d.secrets, exprStringList(a.Value, params)...)
		}
	}
	return d
}

func mergeDefaults(base, override nodeDefaults) nodeDefaults {
	out := base
	if override.image != "" {
		out.image = override.image
	}
	if override.cpu != "" {
		out.cpu = override.cpu
	}
	if override.memory != "" {
		out.memory = override.memory
	}
	if override.isolation != "" {
		out.isolation = override.isolation
	}
	if override.network != "" {
		out.network = override.network
	}
	if override.egress != "" {
		out.egress = override.egress
	}
	if override.gateway != "" {
		out.gateway = override.gateway
	}
	if override.model != "" {
		out.model = override.model
	}
	if override.verifyCommand != "" {
		out.verifyCommand = override.verifyCommand
	}
	if override.timeout > 0 {
		out.timeout = override.timeout
	}
	if override.hasRetries {
		out.retries = override.retries
		out.hasRetries = true
	}
	out.allowlist = sortedUnique(append(append([]string(nil), base.allowlist...), override.allowlist...))
	out.secrets = sortedUnique(append(append([]string(nil), base.secrets...), override.secrets...))
	out.artifacts = sortedUnique(append(append([]string(nil), base.artifacts...), override.artifacts...))
	return out
}

func extractGatewayRules(e eusocia.Expr, params map[string]eusocia.Value) (hosts []string, secrets []string) {
	extractRecord := func(rec map[string]eusocia.Expr) {
		for k, v := range rec {
			switch strings.ToLower(k) {
			case "host", "hosts", "url", "target":
				hosts = append(hosts, exprStringList(v, params)...)
			case "secret", "secrets":
				secrets = append(secrets, exprStringList(v, params)...)
			}
		}
	}
	extractValueRecord := func(rec map[string]eusocia.Value) {
		for k, v := range rec {
			switch strings.ToLower(k) {
			case "host", "hosts", "url", "target":
				if v.Kind == eusocia.ValueList {
					for _, el := range v.List {
						if s := valueString(el); s != "" {
							hosts = append(hosts, s)
						}
					}
				} else if s := valueString(v); s != "" {
					hosts = append(hosts, s)
				}
			case "secret", "secrets":
				if v.Kind == eusocia.ValueList {
					for _, el := range v.List {
						if s := valueString(el); s != "" {
							secrets = append(secrets, s)
						}
					}
				} else if s := valueString(v); s != "" {
					secrets = append(secrets, s)
				}
			}
		}
	}
	switch e.Kind {
	case eusocia.ExprList:
		for _, el := range e.List {
			if el.Kind == eusocia.ExprRecord {
				extractRecord(el.Record)
			} else if el.Kind == eusocia.ExprLiteral && el.Literal != nil && el.Literal.Kind == eusocia.ValueMap {
				extractValueRecord(el.Literal.Map)
			}
		}
	case eusocia.ExprRecord:
		extractRecord(e.Record)
	case eusocia.ExprLiteral:
		if e.Literal == nil {
			return nil, nil
		}
		if e.Literal.Kind == eusocia.ValueList {
			for _, el := range e.Literal.List {
				if el.Kind == eusocia.ValueMap {
					extractValueRecord(el.Map)
				}
			}
		} else if e.Literal.Kind == eusocia.ValueMap {
			extractValueRecord(e.Literal.Map)
		}
	}
	return hosts, secrets
}

func isSwarmKind(kindName string) bool {
	return strings.ToLower(kindName) == "swarm"
}

func isExecutableKind(kindName string) bool {
	switch strings.ToLower(kindName) {
	case "exec", "shell", "run", "cell", "container", "verify", "fw.exec", "worker", "agent", "task", "step", "job":
		return true
	default:
		return false
	}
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
	defaultGatewayName := pipeline + "-gateway"

	plan := &Plan{
		ir:       ir,
		Pipeline: pipeline,
		PlanHash: hash,
	}

	// Pre-pass: collect swarm group defaults so child workers inherit them.
	swarmDefaults := make(map[string]nodeDefaults)
	var collectSwarms func(*eusocia.Region)
	collectSwarms = func(reg *eusocia.Region) {
		for i := range reg.Nodes {
			n := &reg.Nodes[i]
			if isSwarmKind(n.Kind.Name) {
				swarmDefaults[n.ID] = extractNodeConfig(n, opts.Params)
			}
		}
		for i := range reg.Children {
			collectSwarms(&reg.Children[i])
		}
	}
	collectSwarms(&ir.Root)

	enclosingSwarmDefaults := func(nodeID string) nodeDefaults {
		bestID := ""
		for sid := range swarmDefaults {
			if strings.HasPrefix(nodeID, sid+".") && len(sid) > len(bestID) {
				bestID = sid
			}
		}
		if bestID == "" {
			return nodeDefaults{}
		}
		return swarmDefaults[bestID]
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

	rawDeps := make(map[string][]string)
	allowlistSet := make(map[string]bool)
	secretSet := make(map[string]bool)
	templateIdx := make(map[string]bool)
	gatewayRequested := false

	var collect func(*eusocia.Region)
	collect = func(reg *eusocia.Region) {
		for _, e := range reg.Edges {
			if e.Kind != eusocia.EdgeMention {
				addDep(e.To.Node, e.From.Node)
			}
		}
		for i := range reg.Nodes {
			n := &reg.Nodes[i]
			if !isExecutableKind(n.Kind.Name) {
				continue
			}
			merged := mergeDefaults(enclosingSwarmDefaults(n.ID), extractNodeConfig(n, opts.Params))

			step := StepSpec{
				ID:            n.ID,
				Name:          sanitizeAXName(firstNonEmpty(n.Label, n.ID)),
				Model:         merged.model,
				VerifyCommand: merged.verifyCommand,
				Artifacts:     merged.artifacts,
				Secrets:       merged.secrets,
			}
			if n.Kind.Dialect != "" && !strings.EqualFold(n.Kind.Dialect, "core") {
				step.Kind = n.Kind.Dialect + "." + n.Kind.Name
			}
			if merged.timeout > 0 {
				step.Timeout = formatDuration(merged.timeout)
			}
			if merged.hasRetries {
				step.Retries = merged.retries
			}
			for _, a := range n.Config {
				switch a.Name {
				case "command", "run":
					step.Command = exprString(a.Value, opts.Params)
				case "argv":
					step.Argv = exprStringList(a.Value, opts.Params)
				case "initial_task", "prompt":
					step.Task = exprString(a.Value, opts.Params)
				case "resources":
					step.Resources = append(step.Resources, exprStringList(a.Value, opts.Params)...)
				case "depends_on", "after":
					rawDeps[n.ID] = append(rawDeps[n.ID], exprStringList(a.Value, opts.Params)...)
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
			step.Resources = sortedUnique(step.Resources)

			for _, h := range merged.allowlist {
				if strings.TrimSpace(h) != "" {
					allowlistSet[strings.TrimSpace(h)] = true
				}
			}
			for _, s := range step.Secrets {
				if strings.TrimSpace(s) != "" {
					secretSet[strings.TrimSpace(s)] = true
				}
			}

			network := merged.network
			gateway := strings.TrimSpace(merged.gateway)
			egressLower := strings.ToLower(strings.TrimSpace(merged.egress))
			gatewayLower := strings.ToLower(gateway)
			if egressLower == "none" || egressLower == "deny" {
				gateway = ""
				if network == "" {
					network = "none"
				}
			} else {
				if egressLower == "gateway" || egressLower == "true" || egressLower == "enabled" ||
					gatewayLower == "gateway" || gatewayLower == "true" || gatewayLower == "enabled" ||
					strings.EqualFold(strings.TrimSpace(network), "gateway") {
					gateway = defaultGatewayName
					gatewayRequested = true
				}
				if gateway == "" && (len(merged.allowlist) > 0 || len(step.Secrets) > 0) {
					gateway = defaultGatewayName
					gatewayRequested = true
				}
				if gateway == defaultGatewayName {
					gatewayRequested = true
				}
			}

			if merged.image != "" || merged.cpu != "" || merged.memory != "" || network != "" || merged.isolation != "" || len(merged.allowlist) > 0 || gateway != "" {
				tmplName := sanitizeAXName(pipeline + "-" + firstNonEmpty(n.Label, n.ID))
				if !templateIdx[tmplName] {
					templateIdx[tmplName] = true
					plan.Templates = append(plan.Templates, SandboxTemplateSpec{
						Name:      tmplName,
						Image:     merged.image,
						CPU:       merged.cpu,
						Memory:    merged.memory,
						Isolation: merged.isolation,
						Network:   network,
						Allowlist: sortedUnique(merged.allowlist),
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

	// Build step resolution maps for depends_on/after attributes.
	stepIDSet := make(map[string]bool, len(plan.Steps))
	labelCounts := make(map[string]int, len(plan.Steps))
	labelToID := make(map[string]string, len(plan.Steps))
	for _, s := range plan.Steps {
		stepIDSet[s.ID] = true
		if s.Name != "" {
			labelCounts[s.Name]++
			labelToID[s.Name] = s.ID
		}
		if idx := strings.LastIndex(s.ID, "."); idx >= 0 {
			short := s.ID[idx+1:]
			if short != s.Name {
				labelCounts[short]++
				labelToID[short] = s.ID
			}
		}
	}
	resolveDep := func(fromStepID, ref string) string {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			return ""
		}
		if stepIDSet[ref] {
			return ref
		}
		if idx := strings.LastIndex(fromStepID, "."); idx >= 0 {
			sibling := fromStepID[:idx+1] + ref
			if stepIDSet[sibling] {
				return sibling
			}
		}
		if labelCounts[ref] == 1 {
			return labelToID[ref]
		}
		san := sanitizeAXName(ref)
		if labelCounts[san] == 1 {
			return labelToID[san]
		}
		return ref
	}
	for toID, refs := range rawDeps {
		for _, ref := range refs {
			resolved := resolveDep(toID, ref)
			addDep(toID, resolved)
		}
	}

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

	if len(allowlistSet) > 0 || len(secretSet) > 0 || gatewayRequested {
		plan.Gateways = append(plan.Gateways, GatewaySpec{
			Name:      defaultGatewayName,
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
