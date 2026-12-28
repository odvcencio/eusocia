package compiler

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/internal/ast"
	"github.com/odvcencio/eusocia/internal/barrier"
)

// Compile statically compiles a parsed AST file to IR: it binds
// dialects and schemas, lowers the AST to the canonical IR graph, and
// validates the result. Diagnostics from all three phases are returned
// (deduplicated by code, severity, message, and span); the IR is returned on a
// best-effort basis even when errors are reported. Compilation never
// executes user code.
func Compile(file *ast.File, opts Options) (*eusocia.IR, []eusocia.Diagnostic) {
	opts = normalizeOptions(opts)
	if file == nil {
		ir := &eusocia.IR{
			Version: eusocia.IRVersion,
			Root:    eusocia.Region{ID: "root", Kind: eusocia.RegionGraph},
		}
		return ir, []eusocia.Diagnostic{{
			Code:     "EUS1500",
			Severity: eusocia.SeverityError,
			Message:  "cannot compile a nil file",
		}}
	}
	b := newBinder(file, opts)
	b.bind()
	opts.Params = b.resolveUnits(opts.Params)
	bindDiags := b.diags
	ir, comp := lower(file, opts, b)
	diags := make([]eusocia.Diagnostic, 0, len(bindDiags)+len(comp.diags))
	diags = append(diags, bindDiags...)
	diags = append(diags, comp.diags...)
	diags = append(diags, Validate(ir, opts)...)
	return ir, dedupeDiags(diags)
}

func dedupeDiags(in []eusocia.Diagnostic) []eusocia.Diagnostic {
	type diagKey struct {
		code      string
		severity  eusocia.Severity
		message   string
		startLine uint32
		startCol  uint32
		endLine   uint32
		endCol    uint32
	}
	seen := make(map[diagKey]bool)
	out := make([]eusocia.Diagnostic, 0, len(in))
	for _, d := range in {
		key := diagKey{
			code:      d.Code,
			severity:  d.Severity,
			message:   d.Message,
			startLine: d.Primary.StartLine,
			startCol:  d.Primary.StartCol,
			endLine:   d.Primary.EndLine,
			endCol:    d.Primary.EndCol,
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, d)
	}
	return out
}

// Validate statically checks an IR program: lifecycle/sunsetting,
// secret taint, bounded scatter/loop requirements, retry/budget/
// duration sanity, ancestor deadlines, graph shape (duplicates,
// cycles, contradictory ordering, unreachable nodes), and target
// capability negotiation. Validate never panics on a nil or partial IR.
func Validate(ir *eusocia.IR, opts Options) []eusocia.Diagnostic {
	opts = normalizeOptions(opts)
	v := &validator{opts: opts}
	if ir == nil {
		return []eusocia.Diagnostic{{
			Code:     "EUS1500",
			Severity: eusocia.SeverityError,
			Message:  "cannot validate a nil IR",
		}}
	}
	if opts.Target != nil {
		v.hasTarget = true
		v.targetID = opts.Target.ID()
		v.caps = opts.Target.Capabilities()
	}
	v.checkLifecycle(ir.Lifecycle)
	v.checkTelemetry(ir.Telemetry)
	v.checkRegion(&ir.Root, nil)
	// Graph-wide checks over every edge in every region.
	v.checkCyclesAndOrdering(&ir.Root)
	v.diags = append(v.diags, checkOutputPorts(ir, opts)...)
	return v.diags
}

type validator struct {
	opts      Options
	hasTarget bool
	targetID  string
	caps      eusocia.Capabilities
	diags     []eusocia.Diagnostic
	ids       map[string]bool
	edges     []eusocia.Edge
}

func (v *validator) add(code string, sev eusocia.Severity, msg string, span eusocia.Span) {
	v.diags = append(v.diags, eusocia.Diagnostic{Code: code, Severity: sev, Message: msg, Primary: span})
}

func (v *validator) addHint(code string, sev eusocia.Severity, msg, hint string, span eusocia.Span) {
	v.diags = append(v.diags, eusocia.Diagnostic{Code: code, Severity: sev, Message: msg, Hint: hint, Primary: span})
}

// --- lifecycle & sunsetting ----------------------------------------------

func (v *validator) checkLifecycle(lc *eusocia.LifecycleConfig) {
	if lc == nil {
		return
	}
	status := string(lc.Status)
	switch status {
	case "", string(eusocia.LifecycleActive):
		// unset means active for validation purposes
	case string(eusocia.LifecycleDeprecated):
		replaced := lc.ReplacedBy
		if replaced == "" {
			replaced = "(unset)"
		}
		window := "no sunset window is set"
		if lc.SunsetAfter != nil {
			window = fmt.Sprintf("sunset window ends after %s", lc.SunsetAfter.String())
		} else if lc.SunsetAt != "" {
			window = fmt.Sprintf("sunset window ends at %s", lc.SunsetAt)
		}
		v.add("EUS1701", eusocia.SeverityWarning,
			fmt.Sprintf("lifecycle is deprecated: replaced_by=%q; %s", replaced, window),
			eusocia.Span{})
	case string(eusocia.LifecycleSunset):
		if !v.opts.AllowSunset {
			v.addHint("EUS1702", eusocia.SeverityError,
				"lifecycle status is \"sunset\"",
				"Pass --allow-sunset to inspect or archive a sunset configuration",
				eusocia.Span{})
		}
	default:
		v.add("EUS1703", eusocia.SeverityError,
			fmt.Sprintf("invalid lifecycle status %q: must be active, deprecated or sunset", status),
			eusocia.Span{})
	}
	if lc.SunsetAfter != nil && *lc.SunsetAfter < 0 {
		v.add("EUS1703", eusocia.SeverityError,
			fmt.Sprintf("invalid sunset_after %s: must not be negative", lc.SunsetAfter.String()),
			eusocia.Span{})
	}
	if lc.Retention != nil {
		r := lc.Retention
		if r.KeepDetailedRuns < 0 {
			v.add("EUS1703", eusocia.SeverityError,
				fmt.Sprintf("invalid keep_detailed_runs %d: must not be negative", r.KeepDetailedRuns),
				eusocia.Span{})
		}
		if r.KeepDetailedFor < 0 {
			v.add("EUS1703", eusocia.SeverityError,
				fmt.Sprintf("invalid keep_detailed_for %s: must not be negative", r.KeepDetailedFor.String()),
				eusocia.Span{})
		}
		switch r.ArchiveSource {
		case "", eusocia.ArchiveHash, eusocia.ArchiveCompressed, eusocia.ArchiveFull:
		default:
			v.add("EUS1703", eusocia.SeverityError,
				fmt.Sprintf("invalid archive_source %q: must be hash, compressed or full", string(r.ArchiveSource)),
				eusocia.Span{})
		}
	}
}

// --- telemetry ------------------------------------------------------------

func (v *validator) checkTelemetry(tc *eusocia.TelemetryConfig) {
	if tc == nil {
		return
	}
	if tc.SlowStepWarn != nil && *tc.SlowStepWarn < 0 {
		v.add("EUS1501", eusocia.SeverityError,
			fmt.Sprintf("invalid slow_step_warn %s: must not be negative", tc.SlowStepWarn.String()),
			eusocia.Span{})
	}
	for _, key := range sortedKeys(tc.Tags) {
		val := tc.Tags[key]
		if strings.HasPrefix(val, "secret:") || strings.Contains(val, "secret(") {
			v.add("EUS1204", eusocia.SeverityError,
				fmt.Sprintf("secret value flows into telemetry tag %q", key),
				eusocia.Span{})
		}
	}
	if v.hasTarget && !v.caps.RunTelemetry {
		v.addHint("EUS4201", eusocia.SeverityError,
			fmt.Sprintf("target %q does not support run telemetry", v.targetID),
			"choose a target with RunTelemetry", eusocia.Span{})
	}
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// --- region / node walking -------------------------------------------------

func (v *validator) checkRegion(r *eusocia.Region, ancestorTimeout *time.Duration) {
	if v.ids == nil {
		v.ids = make(map[string]bool)
	}
	if r.ID != "" {
		if v.ids[r.ID] {
			v.add("EUS1301", eusocia.SeverityError, fmt.Sprintf("duplicate node identity %q", r.ID), eusocia.Span{})
		} else {
			v.ids[r.ID] = true
		}
	}
	v.edges = append(v.edges, r.Edges...)

	// Bounded regions.
	switch r.Kind {
	case eusocia.RegionScatter:
		if r.MaxBound <= 0 {
			v.add("EUS1405", eusocia.SeverityError,
				"scatter requires a static positive integer max", eusocia.Span{})
		}
	case eusocia.RegionLoop:
		if r.MaxBound <= 0 {
			v.add("EUS1404", eusocia.SeverityError,
				"loop requires a static max > 0", eusocia.Span{})
		}
	}

	// Target capabilities for the region kind and its controls.
	if v.hasTarget {
		switch r.Kind {
		case eusocia.RegionRace:
			v.requireCap(v.caps.Race, "race regions", "Race", eusocia.Span{})
		case eusocia.RegionScatter:
			v.requireCap(v.caps.BoundedScatter, "bounded scatter", "BoundedScatter", eusocia.Span{})
		case eusocia.RegionMatrix:
			v.requireCap(v.caps.StaticMatrix, "static matrix", "StaticMatrix", eusocia.Span{})
		case eusocia.RegionLoop:
			v.requireCap(v.caps.BoundedLoop, "bounded loop", "BoundedLoop", eusocia.Span{})
		}
		v.checkControlCaps(r.Controls, eusocia.Span{}, r.ID)
	}

	effectiveTimeout := ancestorTimeout
	if r.Controls.Timeout != nil {
		v.checkControls(r.Controls, eusocia.Span{}, r.ID, ancestorTimeout)
		if ancestorTimeout == nil || *r.Controls.Timeout < *ancestorTimeout {
			t := *r.Controls.Timeout
			effectiveTimeout = &t
		}
	} else {
		v.checkControls(r.Controls, eusocia.Span{}, r.ID, ancestorTimeout)
	}

	// Region exports must not carry secrets unless secret-typed.
	for _, out := range r.Exports {
		if out.Value != nil && out.Type.Kind != eusocia.TypeSecret && containsSecret(*out.Value) {
			v.add("EUS1204", eusocia.SeverityError,
				fmt.Sprintf("secret value flows into non-secret export %q of region %q", out.Name, r.ID),
				eusocia.Span{})
		}
	}

	for i := range r.Nodes {
		v.checkNode(&r.Nodes[i], effectiveTimeout)
	}

	// Unreachable leaf nodes: in a region with edges, a node incident
	// to no edge cannot be reached by the graph.
	if len(r.Nodes) >= 2 && len(r.Edges) > 0 {
		incident := make(map[string]bool)
		for _, e := range r.Edges {
			incident[e.From.Node] = true
			incident[e.To.Node] = true
		}
		for _, n := range r.Nodes {
			if !incident[n.ID] {
				span := spanFromOrigin(n.Origin)
				v.add("EUS1304", eusocia.SeverityWarning,
					fmt.Sprintf("unreachable node %q", n.ID), span)
			}
		}
	}

	for i := range r.Children {
		v.checkRegion(&r.Children[i], effectiveTimeout)
	}
}

func spanFromOrigin(o eusocia.Origin) eusocia.Span {
	return eusocia.Span{
		File:      o.File,
		StartLine: o.StartLine,
		StartCol:  o.StartCol,
		EndLine:   o.EndLine,
		EndCol:    o.EndCol,
	}
}

func (v *validator) checkNode(n *eusocia.Node, ancestorTimeout *time.Duration) {
	span := spanFromOrigin(n.Origin)
	if n.ID != "" {
		if v.ids[n.ID] {
			v.add("EUS1301", eusocia.SeverityError, fmt.Sprintf("duplicate node identity %q", n.ID), span)
		} else {
			v.ids[n.ID] = true
		}
	}
	v.checkControls(n.Controls, span, n.ID, ancestorTimeout)
	v.checkNodeConfig(n, span)

	if v.hasTarget {
		if n.Kind.Name == "approve" && !v.caps.Approval {
			v.requireCap(false, "approval (approve nodes)", "Approval", span)
		}
		v.checkControlCaps(n.Controls, span, n.ID)
		if len(n.Claims) > 0 && !v.caps.EntityClaims {
			v.requireCap(false, "entity claims", "EntityClaims", span)
		}
		hasArgv := false
		for _, a := range n.Config {
			if a.Name == "argv" {
				hasArgv = true
			}
		}
		if hasArgv && !v.caps.StructuredArgv {
			v.requireCap(false, "structured argv", "StructuredArgv", span)
		}
		typed := false
		for _, out := range n.Outputs {
			if out.Type.Kind == eusocia.TypeArtifact || out.Type.Kind == eusocia.TypeEvidence {
				typed = true
			}
		}
		if typed && !v.caps.TypedArtifacts {
			v.requireCap(false, "typed artifacts", "TypedArtifacts", span)
		}
		if !v.caps.SecretHandles && NodeContainsSecret(n) {
			v.requireCap(false, "secret handles", "SecretHandles", span)
		}
	}
}

// NodeContainsSecret inspects expressions without resolving any secret.
func NodeContainsSecret(n *eusocia.Node) bool {
	for _, a := range n.Config {
		if containsSecret(a.Value) {
			return true
		}
	}
	for _, in := range n.Inputs {
		if containsSecret(in.Value) {
			return true
		}
	}
	if n.Controls.Cache != nil {
		for _, k := range n.Controls.Cache.Key {
			if containsSecret(k) {
				return true
			}
		}
	}
	if n.Controls.Condition != nil && containsSecret(*n.Controls.Condition) {
		return true
	}
	return false
}

func (v *validator) checkControlCaps(c eusocia.Controls, span eusocia.Span, owner string) {
	if c.Retry != nil && !v.caps.Retry {
		v.requireCap(false, "retry", "Retry", span)
	}
	if c.Retry != nil && c.Retry.InitialBackoff > 0 && !v.caps.Backoff {
		v.requireCap(false, "retry backoff", "Backoff", span)
	}
	if c.Retry != nil && c.Retry.Fallback != nil && !v.caps.RetryFallback {
		v.requireCap(false, "retry fallback", "RetryFallback", span)
	}
	if c.Budget != nil && !v.caps.CostAccounting {
		v.requireCap(false, "cost accounting (budget)", "CostAccounting", span)
	}
	_ = owner
}

func (v *validator) requireCap(supported bool, feature, capField string, span eusocia.Span) {
	if supported {
		return
	}
	targetLabel := v.targetID
	if targetLabel == "" {
		targetLabel = "target"
	}
	v.addHint("EUS4201", eusocia.SeverityError,
		fmt.Sprintf("target %q does not support %s", targetLabel, feature),
		fmt.Sprintf("choose a target with %s", capField), span)
}

// checkControls validates retry/budget/duration sanity (EUS1501),
// secret cache keys (EUS1504), and ancestor deadlines (EUS1503).
func (v *validator) checkControls(c eusocia.Controls, span eusocia.Span, owner string, ancestorTimeout *time.Duration) {
	ownerLabel := owner
	if ownerLabel == "" {
		ownerLabel = "?"
	}
	if c.Timeout != nil {
		if *c.Timeout < 0 {
			v.add("EUS1501", eusocia.SeverityError,
				fmt.Sprintf("invalid timeout %s on %q: must not be negative", c.Timeout.String(), ownerLabel), span)
		}
		if ancestorTimeout != nil && *c.Timeout > *ancestorTimeout {
			v.add("EUS1503", eusocia.SeverityWarning,
				fmt.Sprintf("timeout %s on %q exceeds ancestor deadline %s", c.Timeout.String(), ownerLabel, ancestorTimeout.String()), span)
		}
	}
	if c.Budget != nil && c.Budget.Micros < 0 {
		v.add("EUS1501", eusocia.SeverityError,
			fmt.Sprintf("invalid budget %s on %q: must not be negative", c.Budget.String(), ownerLabel), span)
	}
	if c.Retry != nil && c.Retry.InitialBackoff < 0 {
		v.add("EUS1501", eusocia.SeverityError,
			fmt.Sprintf("invalid retry backoff %s on %q: must not be negative", c.Retry.InitialBackoff.String(), ownerLabel), span)
	}
	if c.Concurrency != nil && *c.Concurrency <= 0 {
		v.add("EUS1501", eusocia.SeverityError,
			fmt.Sprintf("invalid concurrency %d on %q: must be positive", *c.Concurrency, ownerLabel), span)
	}
	if c.Cache != nil {
		for _, key := range c.Cache.Key {
			if containsSecret(key) {
				v.add("EUS1504", eusocia.SeverityError,
					fmt.Sprintf("secret value must not be used in a cache key on %q", ownerLabel), span)
				break
			}
		}
	}
}

func (v *validator) checkNodeConfig(n *eusocia.Node, span eusocia.Span) {
	for _, a := range n.Config {
		switch a.Name {
		case "message", "diagnostic", "diagnostics":
			if containsSecret(a.Value) {
				v.add("EUS1204", eusocia.SeverityError,
					fmt.Sprintf("secret value flows into plain %s attribute %q of node %q", a.Name, a.Name, n.ID), span)
			}
		case "timeout":
			if a.Value.Kind == eusocia.ExprLiteral && a.Value.Literal != nil && a.Value.Literal.Kind == eusocia.ValueDuration && a.Value.Literal.Duration < 0 {
				v.add("EUS1501", eusocia.SeverityError,
					fmt.Sprintf("invalid timeout on node %q: must not be negative", n.ID), span)
			}
		case "budget":
			if a.Value.Kind == eusocia.ExprLiteral && a.Value.Literal != nil && a.Value.Literal.Kind == eusocia.ValueMoney && a.Value.Literal.Money.Micros < 0 {
				v.add("EUS1501", eusocia.SeverityError,
					fmt.Sprintf("invalid budget on node %q: must not be negative", n.ID), span)
			}
		case "on_interrupt":
			if lit := a.Value.Literal; a.Value.Kind != eusocia.ExprLiteral || lit == nil || !slices.Contains([]string{"rerun", "ask", "fail"}, lit.String) {
				v.add("EUS1501", eusocia.SeverityError,
					fmt.Sprintf("invalid on_interrupt on node %q: use rerun, ask or fail", n.ID), span)
			}
			if v.hasTarget && !v.caps.InterruptPolicy {
				v.requireCap(false, "on_interrupt", "InterruptPolicy", span)
			}
		case "retry":
			if a.Value.Kind == eusocia.ExprLiteral && a.Value.Literal != nil && a.Value.Literal.Kind == eusocia.ValueInt && a.Value.Literal.Int < 0 {
				v.add("EUS1501", eusocia.SeverityError,
					fmt.Sprintf("invalid retry count on node %q: must not be negative", n.ID), span)
			}
		}
	}
}

// containsSecret reports whether an IR expression contains a secret
// reference or a secret(...) call anywhere inside it.
func containsSecret(e eusocia.Expr) bool {
	if e.Kind == eusocia.ExprLiteral && e.Literal != nil && e.Literal.Kind == eusocia.ValueSecretRef {
		return true
	}
	if e.Kind == eusocia.ExprCall && e.Callee == "secret" {
		return true
	}
	if e.Left != nil && containsSecret(*e.Left) {
		return true
	}
	if e.Right != nil && containsSecret(*e.Right) {
		return true
	}
	for _, a := range e.Args {
		if containsSecret(a) {
			return true
		}
	}
	for _, a := range e.NamedArgs {
		if containsSecret(a) {
			return true
		}
	}
	for _, el := range e.List {
		if containsSecret(el) {
			return true
		}
	}
	for _, val := range e.Record {
		if containsSecret(val) {
			return true
		}
	}
	return false
}

// --- cycles & contradictory ordering ---------------------------------------

func (v *validator) checkCyclesAndOrdering(root *eusocia.Region) {
	// Contradictory ordering: a pipe edge a->b together with an
	// after (requires_success) edge b->a.
	pipe := make(map[[2]string]eusocia.Span)
	after := make(map[[2]string]bool)
	for _, e := range v.edges {
		pair := [2]string{e.From.Node, e.To.Node}
		switch e.Kind {
		case eusocia.EdgePipe:
			if _, ok := pipe[pair]; !ok {
				pipe[pair] = spanFromOrigin(e.Origin)
			}
		case eusocia.EdgeRequiresSuccess:
			after[pair] = true
		}
	}
	contradictions := make([][2]string, 0)
	for pair := range pipe {
		if after[[2]string{pair[1], pair[0]}] {
			contradictions = append(contradictions, pair)
		}
	}
	sort.Slice(contradictions, func(i, j int) bool {
		if contradictions[i][0] != contradictions[j][0] {
			return contradictions[i][0] < contradictions[j][0]
		}
		return contradictions[i][1] < contradictions[j][1]
	})
	for _, pair := range contradictions {
		v.add("EUS1303", eusocia.SeverityError, contradictoryMsg(pair[0], pair[1]), pipe[pair])
	}

	// Dependency cycles via Tarjan SCC.
	cycles := findCycles(v.edges)
	for _, cycle := range cycles {
		v.add("EUS1302", eusocia.SeverityError,
			fmt.Sprintf("dependency cycle: %s", strings.Join(cycle.path, " -> ")), cycle.span)
	}
	if len(cycles) == 0 {
		v.checkBlockCycles(root)
	}
}

// checkBlockCycles finds blocks that wait for each other although no two steps
// do, because of the order of blocks or because of what is in them.
func (v *validator) checkBlockCycles(r *eusocia.Region) {
	if ids := barrier.Cycle(r); ids != nil && r.Kind != eusocia.RegionRace {
		ids = append(ids, ids[0])
		v.add("EUS1302", eusocia.SeverityError,
			fmt.Sprintf("dependency cycle: %s (a block waits for everything that its steps wait for, and blocks next to each other run in the order they are written)", strings.Join(ids, " -> ")), eusocia.Span{})
	}
	for i := range r.Children {
		v.checkBlockCycles(&r.Children[i])
	}
}

type foundCycle struct {
	path []string
	span eusocia.Span
}

// findCycles returns one short witness cycle per cyclic strongly
// connected component of the edge graph.
func findCycles(edges []eusocia.Edge) []foundCycle {
	adjacency := make(map[string][]string)
	seenEdge := make(map[[2]string]bool)
	selfLoop := make(map[string]bool)
	nodeSet := make(map[string]bool)
	edgeSpan := make(map[[2]string]eusocia.Span)
	for _, e := range edges {
		from, to := e.From.Node, e.To.Node
		if from == "" || to == "" {
			continue
		}
		nodeSet[from] = true
		nodeSet[to] = true
		if from == to {
			selfLoop[from] = true
		}
		key := [2]string{from, to}
		if _, ok := edgeSpan[key]; !ok {
			edgeSpan[key] = spanFromOrigin(e.Origin)
		}
		if !seenEdge[key] {
			seenEdge[key] = true
			adjacency[from] = append(adjacency[from], to)
		}
	}
	nodes := make([]string, 0, len(nodeSet))
	for n := range nodeSet {
		nodes = append(nodes, n)
	}
	sort.Strings(nodes)
	for from := range adjacency {
		sort.Strings(adjacency[from])
	}

	// Tarjan's algorithm (recursive; graph sizes here are modest).
	index := make(map[string]int)
	lowlink := make(map[string]int)
	onStack := make(map[string]bool)
	var stack []string
	var sccs [][]string
	counter := 0
	var strongConnect func(string)
	strongConnect = func(n string) {
		index[n] = counter
		lowlink[n] = counter
		counter++
		stack = append(stack, n)
		onStack[n] = true
		for _, m := range adjacency[n] {
			if _, visited := index[m]; !visited {
				strongConnect(m)
				if lowlink[m] < lowlink[n] {
					lowlink[n] = lowlink[m]
				}
			} else if onStack[m] {
				if index[m] < lowlink[n] {
					lowlink[n] = index[m]
				}
			}
		}
		if lowlink[n] == index[n] {
			var scc []string
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[w] = false
				scc = append(scc, w)
				if w == n {
					break
				}
			}
			sccs = append(sccs, scc)
		}
	}
	for _, n := range nodes {
		if _, visited := index[n]; !visited {
			strongConnect(n)
		}
	}

	var cycles []foundCycle
	for _, scc := range sccs {
		cyclic := len(scc) > 1
		if len(scc) == 1 && selfLoop[scc[0]] {
			cyclic = true
		}
		if !cyclic {
			continue
		}
		inSCC := make(map[string]bool, len(scc))
		for _, n := range scc {
			inSCC[n] = true
		}
		sorted := append([]string(nil), scc...)
		sort.Strings(sorted)
		path := witnessCycle(sorted[0], inSCC, adjacency)
		if path == nil {
			path = append(sorted, sorted[0])
		}
		span := eusocia.Span{}
		if len(path) >= 2 {
			span = edgeSpan[[2]string{path[0], path[1]}]
		}
		cycles = append(cycles, foundCycle{path: path, span: span})
	}
	sort.Slice(cycles, func(i, j int) bool {
		return strings.Join(cycles[i].path, "->") < strings.Join(cycles[j].path, "->")
	})
	return cycles
}

func witnessCycle(start string, inSCC map[string]bool, adjacency map[string][]string) []string {
	var path []string
	visited := make(map[string]bool)
	var dfs func(string) bool
	dfs = func(cur string) bool {
		path = append(path, cur)
		visited[cur] = true
		for _, next := range adjacency[cur] {
			if next == start {
				path = append(path, start)
				return true
			}
			if inSCC[next] && !visited[next] {
				if dfs(next) {
					return true
				}
			}
		}
		path = path[:len(path)-1]
		return false
	}
	if dfs(start) {
		return append([]string(nil), path...)
	}
	return nil
}
