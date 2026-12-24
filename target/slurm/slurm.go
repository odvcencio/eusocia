// Package slurm implements the Slurm HPC batch backend for Eusocia.
//
// It lowers a validated Eusocia IR into a DAG of Slurm batch jobs (mapping
// node cpu, memory, gpu, partition, account, timeout controls and RegionScatter
// arrays to sbatch directives and --dependency=afterok chains) and emits a
// deterministic submission script or submits directly via sbatch while recording
// runs into CorkscrewDB history.
package slurm

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	eusocia "github.com/odvcencio/eusocia"
)

// TargetID is the Eusocia target identifier for the Slurm batch backend.
const TargetID = "slurm"

var _ eusocia.Target = Target{}

// Target lowers an Eusocia IR to a Slurm batch Plan.
type Target struct{}

// NewTarget returns a Slurm target.
func NewTarget() *Target { return &Target{} }

// ID returns TargetID ("slurm").
func (Target) ID() string { return TargetID }

// Capabilities reports what the Slurm target supports.
func (Target) Capabilities() eusocia.Capabilities {
	return eusocia.Capabilities{
		StaticMatrix:      true,
		BoundedScatter:    true,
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

// Validate statically checks an IR for the Slurm target.
func (Target) Validate(ir *eusocia.IR, opts eusocia.CheckOptions) []eusocia.Diagnostic {
	if ir == nil {
		return []eusocia.Diagnostic{{
			Code:     "EUS1301",
			Severity: eusocia.SeverityError,
			Message:  "nil IR",
		}}
	}
	if ir.Lifecycle != nil && ir.Lifecycle.Status == eusocia.LifecycleSunset && !opts.AllowSunset {
		return []eusocia.Diagnostic{{
			Code:     "EUS1702",
			Severity: eusocia.SeverityError,
			Message:  `lifecycle status is "sunset"`,
			Hint:     "Pass --allow-sunset to emit or run a sunset configuration",
		}}
	}
	return subscriptionDiagnostics(ir)
}

func subscriptionDiagnostics(ir *eusocia.IR) []eusocia.Diagnostic {
	if ir == nil {
		return nil
	}

	var diagnostics []eusocia.Diagnostic
	var walk func(*eusocia.Region)
	walk = func(region *eusocia.Region) {
		for _, node := range region.Nodes {
			if node.Kind.Name == "subscribe" && (node.Kind.Dialect == "core" || node.Kind.Dialect == "") {
				diagnostics = append(diagnostics, eusocia.Diagnostic{
					Code:     "EUS4201",
					Severity: eusocia.SeverityError,
					Message:  fmt.Sprintf("Slurm does not support subscribe node %q", node.ID),
				})
			}
		}
		for i := range region.Children {
			walk(&region.Children[i])
		}
	}
	walk(&ir.Root)
	return diagnostics
}

// Job represents one lowered Slurm sbatch submission unit.
type Job struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Kind       string            `json:"kind"`
	RegionID   string            `json:"region_id,omitempty"`
	CPUs       int               `json:"cpus,omitempty"`
	MemoryMB   int64             `json:"memory_mb,omitempty"`
	GPU        string            `json:"gpu,omitempty"`
	Partition  string            `json:"partition,omitempty"`
	Account    string            `json:"account,omitempty"`
	TimeLimit  string            `json:"time_limit,omitempty"`
	ArraySpec  string            `json:"array_spec,omitempty"`
	BindVar    string            `json:"bind_var,omitempty"`
	Retries    uint32            `json:"retries,omitempty"`
	WorkingDir string            `json:"working_dir,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	Command    string            `json:"command,omitempty"`
	Argv       []string          `json:"argv,omitempty"`
	DependsOn  []string          `json:"depends_on,omitempty"`
}

// Plan is a lowered Slurm batch DAG plan.
type Plan struct {
	ir       *eusocia.IR
	Pipeline string `json:"pipeline"`
	PlanHash string `json:"semantic_hash"`
	Jobs     []Job  `json:"jobs"`
}

var _ eusocia.Plan = (*Plan)(nil)

// TargetID returns "slurm".
func (p *Plan) TargetID() string { return TargetID }

// SemanticHash returns the deterministic IR hash of the plan.
func (p *Plan) SemanticHash() string {
	if p == nil {
		return ""
	}
	if p.PlanHash == "" && p.ir != nil {
		p.PlanHash, _ = p.ir.SemanticHash()
	}
	return p.PlanHash
}

// IR returns the underlying IR wrapped by this plan.
func (p *Plan) IR() *eusocia.IR {
	if p == nil {
		return nil
	}
	return p.ir
}

// Lower compiles an IR into a deterministic Slurm Plan.
func (Target) Lower(ir *eusocia.IR, opts eusocia.LowerOptions) (eusocia.Plan, []eusocia.Diagnostic) {
	if ir == nil {
		return nil, []eusocia.Diagnostic{{
			Code:     "EUS1301",
			Severity: eusocia.SeverityError,
			Message:  "nil IR",
		}}
	}
	if d := subscriptionDiagnostics(ir); len(d) > 0 {
		return nil, d
	}
	hash, err := ir.SemanticHash()
	if err != nil {
		return nil, []eusocia.Diagnostic{{
			Code:     "EUS1301",
			Severity: eusocia.SeverityError,
			Message:  fmt.Sprintf("slurm lower: compute semantic hash: %v", err),
		}}
	}
	pipeline := firstNonEmpty(ir.Metadata.Name, ir.Root.Label, ir.Root.ID, "pipeline")

	var jobs []Job
	depsByTarget := map[string]map[string]bool{}
	var collectEdges func(r *eusocia.Region)
	collectEdges = func(r *eusocia.Region) {
		for _, e := range r.Edges {
			if e.To.Node == "" || e.From.Node == "" || e.Kind == eusocia.EdgeMention {
				continue
			}
			m := depsByTarget[e.To.Node]
			if m == nil {
				m = map[string]bool{}
				depsByTarget[e.To.Node] = m
			}
			m[e.From.Node] = true
		}
		for i := range r.Children {
			collectEdges(&r.Children[i])
		}
	}
	collectEdges(&ir.Root)

	var walk func(r *eusocia.Region, inheritedArray string, inheritedBind string, inheritedDeps []string) []string
	walk = func(r *eusocia.Region, inheritedArray string, inheritedBind string, inheritedDeps []string) []string {
		arraySpec := inheritedArray
		bindVar := inheritedBind
		if r.Kind == eusocia.RegionScatter && r.MaxBound > 0 && arraySpec == "" {
			arraySpec = fmt.Sprintf("0-%d", r.MaxBound-1)
			bindVar = r.BindVar
		}

		var producedIDs []string
		for _, n := range r.Nodes {
			job := nodeToSlurmJob(n, r, arraySpec, bindVar, opts.Params)
			depSet := map[string]bool{}
			for _, d := range inheritedDeps {
				depSet[d] = true
			}
			for d := range depsByTarget[n.ID] {
				depSet[d] = true
			}
			for _, inp := range n.Inputs {
				if inp.Value.Kind == eusocia.ExprPort && inp.Value.Ident != "" {
					depSet[inp.Value.Ident] = true
				}
			}
			delete(depSet, n.ID)
			if len(depSet) > 0 {
				deps := make([]string, 0, len(depSet))
				for d := range depSet {
					deps = append(deps, d)
				}
				sort.Strings(deps)
				job.DependsOn = deps
			}
			jobs = append(jobs, job)
			producedIDs = append(producedIDs, job.ID)
		}

		if r.Kind == eusocia.RegionSeq {
			seqDeps := append([]string(nil), inheritedDeps...)
			for i := range r.Children {
				childJobs := walk(&r.Children[i], arraySpec, bindVar, seqDeps)
				if len(childJobs) > 0 {
					seqDeps = childJobs
				}
				producedIDs = append(producedIDs, childJobs...)
			}
			return producedIDs
		}

		for i := range r.Children {
			childJobs := walk(&r.Children[i], arraySpec, bindVar, inheritedDeps)
			producedIDs = append(producedIDs, childJobs...)
		}
		return producedIDs
	}

	walk(&ir.Root, "", "", nil)

	// Remap region-level dependency IDs to concrete job IDs emitted inside that region.
	jobsByRegion := map[string][]string{}
	jobExists := map[string]bool{}
	for _, j := range jobs {
		jobExists[j.ID] = true
		if j.RegionID != "" {
			jobsByRegion[j.RegionID] = append(jobsByRegion[j.RegionID], j.ID)
		}
	}
	for i := range jobs {
		if len(jobs[i].DependsOn) == 0 {
			continue
		}
		expanded := make([]string, 0, len(jobs[i].DependsOn))
		seen := map[string]bool{}
		for _, dep := range jobs[i].DependsOn {
			if jobExists[dep] {
				if !seen[dep] {
					seen[dep] = true
					expanded = append(expanded, dep)
				}
				continue
			}
			for _, sub := range jobsByRegion[dep] {
				if sub != jobs[i].ID && !seen[sub] {
					seen[sub] = true
					expanded = append(expanded, sub)
				}
			}
		}
		sort.Strings(expanded)
		jobs[i].DependsOn = expanded
	}
	jobs = topoSortJobs(jobs)

	return &Plan{
		ir:       ir,
		Pipeline: pipeline,
		PlanHash: hash,
		Jobs:     jobs,
	}, nil
}

func topoSortJobs(jobs []Job) []Job {
	if len(jobs) <= 1 {
		return jobs
	}
	idxByID := make(map[string]int, len(jobs))
	for i, j := range jobs {
		idxByID[j.ID] = i
	}
	indeg := make([]int, len(jobs))
	adj := make([][]int, len(jobs))
	for i, j := range jobs {
		for _, dep := range j.DependsOn {
			if di, ok := idxByID[dep]; ok && di != i {
				indeg[i]++
				adj[di] = append(adj[di], i)
			}
		}
	}
	var ready []int
	for i := range jobs {
		if indeg[i] == 0 {
			ready = append(ready, i)
		}
	}
	out := make([]Job, 0, len(jobs))
	placed := make([]bool, len(jobs))
	for len(ready) > 0 {
		sort.Ints(ready)
		cur := ready[0]
		ready = ready[1:]
		out = append(out, jobs[cur])
		placed[cur] = true
		for _, nxt := range adj[cur] {
			indeg[nxt]--
			if indeg[nxt] == 0 {
				ready = append(ready, nxt)
			}
		}
	}
	for i := range jobs {
		if !placed[i] {
			out = append(out, jobs[i])
		}
	}
	return out
}

func nodeToSlurmJob(n eusocia.Node, reg *eusocia.Region, arraySpec, bindVar string, params map[string]eusocia.Value) Job {
	name := n.Label
	if name == "" {
		name = n.Kind.Name
	}
	j := Job{
		ID:        n.ID,
		Name:      name,
		Kind:      n.Kind.Name,
		RegionID:  reg.ID,
		ArraySpec: arraySpec,
		BindVar:   bindVar,
	}
	timeout := reg.Controls.Timeout
	if n.Controls.Timeout != nil {
		timeout = n.Controls.Timeout
	}
	if timeout != nil && *timeout > 0 {
		j.TimeLimit = formatSlurmDuration(*timeout)
	}
	if n.Controls.Retry != nil {
		j.Retries = n.Controls.Retry.AdditionalAttempts
	}

	attrs := append([]eusocia.Attribute(nil), reg.Config...)
	attrs = append(attrs, n.Config...)
	for _, a := range attrs {
		switch a.Name {
		case "cpu":
			j.CPUs = parseSlurmCPUs(a.Value, params)
		case "memory":
			j.MemoryMB = parseSlurmMemoryMB(a.Value, params)
		case "gpu":
			j.GPU = exprScalarString(a.Value, params)
		case "partition":
			j.Partition = exprScalarString(a.Value, params)
		case "account":
			j.Account = exprScalarString(a.Value, params)
		case "working_dir":
			j.WorkingDir = exprScalarString(a.Value, params)
		case "command":
			j.Command = exprScalarString(a.Value, params)
		case "argv":
			j.Argv = exprStringSlice(a.Value, params)
		case "env":
			if a.Value.Kind == eusocia.ExprRecord && len(a.Value.Record) > 0 {
				if j.Env == nil {
					j.Env = make(map[string]string, len(a.Value.Record))
				}
				for k, v := range a.Value.Record {
					j.Env[k] = exprScalarString(v, params)
				}
			}
		}
	}
	return j
}

func formatSlurmDuration(d time.Duration) string {
	totalSecs := int64(d.Round(time.Second).Seconds())
	if totalSecs < 1 {
		totalSecs = 1
	}
	days := totalSecs / 86400
	rem := totalSecs % 86400
	hrs := rem / 3600
	mins := (rem % 3600) / 60
	secs := rem % 60
	if days > 0 {
		return fmt.Sprintf("%d-%02d:%02d:%02d", days, hrs, mins, secs)
	}
	return fmt.Sprintf("%02d:%02d:%02d", hrs, mins, secs)
}

func parseSlurmCPUs(ex eusocia.Expr, params map[string]eusocia.Value) int {
	val, ok := resolveStaticExpr(ex, params)
	if !ok {
		return 0
	}
	switch val.Kind {
	case eusocia.ValueInt:
		if val.Int > 0 {
			return int(val.Int)
		}
	case eusocia.ValueDecimal, eusocia.ValueString:
		if f, err := strconv.ParseFloat(strings.TrimSpace(exprValueString(val)), 64); err == nil && f > 0 {
			c := int(f + 0.999)
			if c < 1 {
				c = 1
			}
			return c
		}
	}
	return 0
}

func parseSlurmMemoryMB(ex eusocia.Expr, params map[string]eusocia.Value) int64 {
	val, ok := resolveStaticExpr(ex, params)
	if !ok {
		return 0
	}
	var bytesVal int64
	switch val.Kind {
	case eusocia.ValueBytes:
		bytesVal = val.Bytes
	case eusocia.ValueInt:
		return val.Int
	default:
		return 0
	}
	if bytesVal <= 0 {
		return 0
	}
	mb := (bytesVal + (1<<20 - 1)) / (1 << 20)
	if mb < 1 {
		mb = 1
	}
	return mb
}

func resolveStaticExpr(ex eusocia.Expr, params map[string]eusocia.Value) (eusocia.Value, bool) {
	if ex.Literal != nil {
		return *ex.Literal, true
	}
	if ex.Kind == eusocia.ExprIdent && params != nil {
		if v, ok := params[ex.Ident]; ok {
			return v, true
		}
	}
	return eusocia.Value{}, false
}

func exprScalarString(ex eusocia.Expr, params map[string]eusocia.Value) string {
	if v, ok := resolveStaticExpr(ex, params); ok {
		return exprValueString(v)
	}
	if ex.Kind == eusocia.ExprIdent {
		return "${" + ex.Ident + "}"
	}
	if ex.Kind == eusocia.ExprPort {
		return "${" + ex.Ident + "." + ex.Port + "}"
	}
	if ex.Kind == eusocia.ExprBinary && ex.Op == "+" && ex.Left != nil && ex.Right != nil {
		return exprScalarString(*ex.Left, params) + exprScalarString(*ex.Right, params)
	}
	return ""
}

func exprStringSlice(ex eusocia.Expr, params map[string]eusocia.Value) []string {
	var raw []eusocia.Expr
	if len(ex.List) > 0 {
		raw = ex.List
	} else if ex.Literal != nil && ex.Literal.Kind == eusocia.ValueList {
		out := make([]string, 0, len(ex.Literal.List))
		for _, el := range ex.Literal.List {
			out = append(out, exprValueString(el))
		}
		return out
	}
	out := make([]string, 0, len(raw))
	for _, el := range raw {
		out = append(out, exprScalarString(el, params))
	}
	return out
}

func exprValueString(v eusocia.Value) string {
	switch v.Kind {
	case eusocia.ValueString:
		return v.String
	case eusocia.ValueCommand:
		return v.Command
	case eusocia.ValuePath:
		return v.Path
	case eusocia.ValueArtifactRef:
		return v.ArtifactRef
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
	case eusocia.ValueSecretRef:
		return "$" + v.SecretRef
	case eusocia.ValueEnvRef:
		return "$" + v.EnvRef
	default:
		return v.String
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
