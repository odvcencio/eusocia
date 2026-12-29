// Package explain renders a human- and machine-readable explanation of
// an eusocia IR plan.
//
// Explain is pure compilation: it inspects the IR only. It never
// executes user code or adapters. The resulting Report is deterministic
// for a given IR: dialects, claims, effects and the nodes inside each
// execution wave are sorted, and RenderJSON encodes maps with sorted
// keys.
package explain

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/internal/barrier"
	"github.com/odvcencio/eusocia/internal/effects"
)

// Cost kinds reported in CostSummary.Kind.
const (
	// CostKindHardCeiling indicates the pipeline root declares a budget
	// that caps the whole run.
	CostKindHardCeiling = "Hard budget ceiling"
	// CostKindDerivedUpperBound indicates no hard ceiling is declared
	// but every step's budget is bounded, so an upper bound can be
	// derived from the declared budgets.
	CostKindDerivedUpperBound = "Derived upper bound"
	// CostKindUnknown indicates the cost cannot be bounded from the
	// budgets declared in the IR.
	CostKindUnknown = "Unknown cost"
)

// maxExplainDepth bounds recursion over Region trees in Explain.
// Deeper trees are rejected with an explicit error instead of
// recursing unboundedly (and potentially overflowing the stack).
const maxExplainDepth = 512

// checkRegionDepth iteratively verifies that no Region in the tree
// rooted at root is nested deeper than maxExplainDepth.
func checkRegionDepth(root *eusocia.Region) error {
	if root == nil {
		return nil
	}
	type frame struct {
		r     *eusocia.Region
		depth int
	}
	stack := []frame{{r: root, depth: 0}}
	for len(stack) > 0 {
		f := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if f.depth > maxExplainDepth {
			return fmt.Errorf("maximum nesting depth exceeded")
		}
		for i := range f.r.Children {
			stack = append(stack, frame{r: &f.r.Children[i], depth: f.depth + 1})
		}
	}
	return nil
}

// Report is a machine-readable explanation of one IR pipeline.
type Report struct {
	Pipeline       string               `json:"pipeline"`
	SemanticHash   string               `json:"semantic_hash"`
	Dialects       []eusocia.DialectRef `json:"dialects"`
	Lifecycle      *LifecycleSummary    `json:"lifecycle,omitempty"`
	Telemetry      *TelemetrySummary    `json:"telemetry,omitempty"`
	NodeCount      int                  `json:"node_count"`
	Waves          []Wave               `json:"waves"`
	Regions        []RegionSummary      `json:"regions"`
	ResourceClaims []string             `json:"resource_claims"`
	Effects        []string             `json:"effects"`
	EffectPolicies []EffectPolicy       `json:"effect_policies,omitempty"`
	FixturePreview *FixturePreview      `json:"fixture_preview,omitempty"`
	Cost           CostSummary          `json:"cost"`
	CriticalPathMS int64                `json:"critical_path_ms"`
}

// EffectPolicy lists the controls a step's effects allow. A step still
// needs explicit controls and a complete identity to use the local cache.
type EffectPolicy struct {
	NodeID  string           `json:"node_id"`
	Effects []eusocia.Effect `json:"effects"`
	effects.Policy
}

// LifecycleSummary mirrors the lifecycle configuration declared on the
// IR, in a form suitable for rendering.
type LifecycleSummary struct {
	Version     string                   `json:"version"`
	Status      eusocia.LifecycleStatus  `json:"status"`
	SunsetAfter *time.Duration           `json:"sunset_after,omitempty"`
	SunsetAt    string                   `json:"sunset_at,omitempty"`
	ReplacedBy  string                   `json:"replaced_by,omitempty"`
	Reason      string                   `json:"reason,omitempty"`
	Retention   *eusocia.RetentionPolicy `json:"retention,omitempty"`
}

// TelemetrySummary mirrors the telemetry configuration declared on the
// IR, in a form suitable for rendering.
type TelemetrySummary struct {
	CaptureEnvironment bool              `json:"capture_environment"`
	CaptureStepTimings bool              `json:"capture_step_timings"`
	CaptureCosts       bool              `json:"capture_costs"`
	SlowStepWarn       *time.Duration    `json:"slow_step_warn,omitempty"`
	Tags               map[string]string `json:"tags,omitempty"`
}

// Wave is one level of the topologically levelled execution plan: the
// listed nodes may run once every node in earlier waves (and every
// stage barrier) has completed.
type Wave struct {
	Index   int      `json:"index"`
	Nodes   []string `json:"nodes"`
	Regions []string `json:"regions,omitempty"`
}

// RegionSummary describes one region of the IR tree.
type RegionSummary struct {
	ID              string             `json:"id"`
	Kind            eusocia.RegionKind `json:"kind"`
	Label           string             `json:"label,omitempty"`
	Depth           int                `json:"depth"`
	NodeCount       int                `json:"node_count"`
	DirectNodeCount int                `json:"direct_node_count"`
	ChildCount      int                `json:"child_count"`
	MaxBound        int                `json:"max_bound,omitempty"`
	TimeoutMS       int64              `json:"timeout_ms,omitempty"`
	BudgetUSD       string             `json:"budget_usd,omitempty"`
}

// CostSummary distinguishes a hard budget ceiling declared on the
// pipeline from an upper bound derived by summing/multiplying the
// budgets declared on steps and regions. MaxMicrosUSD is the hard
// ceiling in micro-USD when Kind is "Hard budget ceiling", the derived
// upper bound in micro-USD when Kind is "Derived upper bound", and 0
// when Kind is "Unknown cost".
type CostSummary struct {
	Kind            string `json:"kind"`
	HardCeilingUSD  string `json:"hard_ceiling_usd,omitempty"`
	DerivedUpperUSD string `json:"derived_upper_usd,omitempty"`
	MaxMicrosUSD    int64  `json:"max_micros_usd"`
}

// Explain computes a Report for ir. It returns an error for a nil IR,
// for an IR whose semantic hash cannot be computed, and for an IR
// whose edges (combined with stage barriers) form a cycle.
func Explain(ir *eusocia.IR) (Report, error) {
	return ExplainWithFixtures(ir, nil)
}

// ExplainWithFixtures also checks static fixture coverage when fixtures is supplied.
func ExplainWithFixtures(ir *eusocia.IR, fixtures io.Reader) (Report, error) {
	if ir == nil {
		return Report{}, fmt.Errorf("eusocia explain: nil IR")
	}
	if err := checkRegionDepth(&ir.Root); err != nil {
		return Report{}, fmt.Errorf("eusocia explain: %w", err)
	}
	hash, err := ir.SemanticHash()
	if err != nil {
		return Report{}, fmt.Errorf("eusocia explain: %w", err)
	}

	dialects := append([]eusocia.DialectRef(nil), ir.Dialects...)
	sort.Slice(dialects, func(i, j int) bool {
		if dialects[i].Name != dialects[j].Name {
			return dialects[i].Name < dialects[j].Name
		}
		return dialects[i].Version < dialects[j].Version
	})
	if dialects == nil {
		dialects = []eusocia.DialectRef{}
	}

	pipeline := ir.Metadata.Name
	if pipeline == "" {
		pipeline = ir.Root.Label
	}
	if pipeline == "" {
		pipeline = ir.Root.ID
	}

	c := &collector{
		nodeByID:         map[string]nodeInfo{},
		subtreeByRegion:  map[*eusocia.Region][]string{},
		subtreeIDsByName: map[string][]string{},
		claimSet:         map[string]bool{},
		effectSet:        map[string]bool{},
	}
	c.walk(&ir.Root, 0)
	if c.depthExceeded {
		return Report{}, fmt.Errorf("eusocia explain: maximum nesting depth exceeded")
	}

	waves, err := c.waves()
	if err != nil {
		return Report{}, err
	}

	var preview *FixturePreview
	if fixtures != nil {
		preview, err = previewFixtures(fixtures, c.nodeByID)
		if err != nil {
			return Report{}, err
		}
	}
	claims := sortedKeys(c.claimSet)
	if claims == nil {
		claims = []string{}
	}
	sort.Slice(c.policies, func(i, j int) bool { return c.policies[i].NodeID < c.policies[j].NodeID })
	effects := sortedKeys(c.effectSet)
	if effects == nil {
		effects = []string{}
	}
	regions := c.regions
	if regions == nil {
		regions = []RegionSummary{}
	}
	if waves == nil {
		waves = []Wave{}
	}

	return Report{
		Pipeline:       pipeline,
		SemanticHash:   hash,
		Dialects:       dialects,
		Lifecycle:      lifecycleSummary(ir.Lifecycle),
		Telemetry:      telemetrySummary(ir.Telemetry),
		NodeCount:      c.nodeCount,
		Waves:          waves,
		Regions:        regions,
		ResourceClaims: claims,
		Effects:        effects,
		EffectPolicies: c.policies,
		FixturePreview: preview,
		Cost:           costSummary(ir),
		CriticalPathMS: regionCriticalPath(&ir.Root),
	}, nil
}

// RenderText renders r as readable plain text.
func RenderText(r Report) string {
	var b strings.Builder

	fmt.Fprintf(&b, "Pipeline: %s\n", orUnnamed(r.Pipeline))
	if r.SemanticHash != "" {
		fmt.Fprintf(&b, "Semantic hash: %s\n", r.SemanticHash)
	}
	if len(r.Dialects) > 0 {
		parts := make([]string, 0, len(r.Dialects))
		for _, d := range r.Dialects {
			if d.Version != "" {
				parts = append(parts, d.Name+"@"+d.Version)
			} else {
				parts = append(parts, d.Name)
			}
		}
		fmt.Fprintf(&b, "Dialects: %s\n", strings.Join(parts, ", "))
	}
	fmt.Fprintf(&b, "Nodes: %d\n", r.NodeCount)

	if r.Lifecycle != nil {
		l := r.Lifecycle
		b.WriteString("Lifecycle:\n")
		fmt.Fprintf(&b, "  version: %s\n", l.Version)
		fmt.Fprintf(&b, "  status: %s\n", string(l.Status))
		if l.ReplacedBy != "" {
			fmt.Fprintf(&b, "  replaced_by: %s\n", l.ReplacedBy)
		}
		if l.SunsetAfter != nil {
			fmt.Fprintf(&b, "  sunset_after: %s\n", l.SunsetAfter.String())
		}
		if l.SunsetAt != "" {
			fmt.Fprintf(&b, "  sunset_at: %s\n", l.SunsetAt)
		}
		if l.Reason != "" {
			fmt.Fprintf(&b, "  reason: %s\n", l.Reason)
		}
		if l.Retention != nil {
			rt := l.Retention
			fmt.Fprintf(&b, "  retention: keep_detailed_runs=%d keep_detailed_for=%s rollup_by=%s archive_source=%s\n",
				rt.KeepDetailedRuns, rt.KeepDetailedFor.String(), rt.RollupBy, string(rt.ArchiveSource))
		}
	}

	if r.Telemetry != nil {
		t := r.Telemetry
		b.WriteString("Telemetry:\n")
		fmt.Fprintf(&b, "  capture_environment: %t\n", t.CaptureEnvironment)
		fmt.Fprintf(&b, "  capture_step_timings: %t\n", t.CaptureStepTimings)
		fmt.Fprintf(&b, "  capture_costs: %t\n", t.CaptureCosts)
		if t.SlowStepWarn != nil {
			fmt.Fprintf(&b, "  slow_step_warn: %s\n", t.SlowStepWarn.String())
		}
		if len(t.Tags) > 0 {
			keys := make([]string, 0, len(t.Tags))
			for k := range t.Tags {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			parts := make([]string, 0, len(keys))
			for _, k := range keys {
				parts = append(parts, k+"="+t.Tags[k])
			}
			fmt.Fprintf(&b, "  tags: %s\n", strings.Join(parts, ", "))
		}
	}

	costKind := r.Cost.Kind
	if costKind == "" {
		costKind = CostKindUnknown
	}
	b.WriteString("Cost: " + costKind + "\n")
	if r.Cost.HardCeilingUSD != "" {
		fmt.Fprintf(&b, "  hard_ceiling: %s\n", r.Cost.HardCeilingUSD)
	}
	if r.Cost.DerivedUpperUSD != "" {
		fmt.Fprintf(&b, "  derived_upper_bound: %s\n", r.Cost.DerivedUpperUSD)
	}
	if r.Cost.Kind == CostKindHardCeiling || r.Cost.Kind == CostKindDerivedUpperBound {
		fmt.Fprintf(&b, "  max_micros_usd: %d\n", r.Cost.MaxMicrosUSD)
	}

	fmt.Fprintf(&b, "Critical path: %d ms\n", r.CriticalPathMS)

	b.WriteString("Waves:\n")
	if len(r.Waves) == 0 {
		b.WriteString("  (none)\n")
	}
	for _, w := range r.Waves {
		line := fmt.Sprintf("  %d: %s", w.Index+1, strings.Join(w.Nodes, ", "))
		if len(w.Regions) > 0 {
			line += " (regions: " + strings.Join(w.Regions, ", ") + ")"
		}
		b.WriteString(line + "\n")
	}

	if len(r.ResourceClaims) > 0 {
		b.WriteString("Resource claims:\n")
		for _, c := range r.ResourceClaims {
			b.WriteString("  - " + c + "\n")
		}
	}
	if len(r.Effects) > 0 {
		b.WriteString("Effects:\n")
		for _, e := range r.Effects {
			b.WriteString("  - " + e + "\n")
		}
	}
	if len(r.EffectPolicies) > 0 {
		b.WriteString("Controls allowed by declared effects:\n")
		for _, p := range r.EffectPolicies {
			fmt.Fprintf(&b, "  - %s %v  cache=%t  retry=%t  region_retry=%t\n", p.NodeID, p.Effects, p.Cache, p.Retry, p.RegionRetry)
		}
	}
	if p := r.FixturePreview; p != nil {
		fmt.Fprintf(&b, "Fixture preview (static, %d missing)\n", p.Missing)
		for _, f := range p.Steps {
			fmt.Fprintf(&b, "  - %s  effects=%v  fixture=%s  output names=%v\n", f.NodeID, f.Effects, f.Status, f.Outputs)
		}
	}
	if len(r.Regions) > 0 {
		b.WriteString("Regions:\n")
		for _, reg := range r.Regions {
			var sb strings.Builder
			fmt.Fprintf(&sb, "  - %s (%s)", reg.ID, string(reg.Kind))
			if reg.Label != "" {
				fmt.Fprintf(&sb, " %q", reg.Label)
			}
			fmt.Fprintf(&sb, ": %d nodes", reg.NodeCount)
			if reg.MaxBound > 0 {
				fmt.Fprintf(&sb, ", max_bound=%d", reg.MaxBound)
			}
			if reg.TimeoutMS > 0 {
				fmt.Fprintf(&sb, ", timeout=%dms", reg.TimeoutMS)
			}
			if reg.BudgetUSD != "" {
				fmt.Fprintf(&sb, ", budget=%s", reg.BudgetUSD)
			}
			b.WriteString(sb.String() + "\n")
		}
	}

	return b.String()
}

// RenderJSON renders r as deterministic, indented JSON.
func RenderJSON(r Report) ([]byte, error) {
	data, err := json.MarshalIndent(normalizeReport(r), "", "  ")
	if err != nil {
		return nil, fmt.Errorf("eusocia explain: render JSON: %w", err)
	}
	return append(data, '\n'), nil
}

func normalizeReport(r Report) Report {
	out := r
	if out.Cost.Kind == "" {
		out.Cost.Kind = CostKindUnknown
	}
	if r.Dialects == nil {
		out.Dialects = []eusocia.DialectRef{}
	} else {
		out.Dialects = append([]eusocia.DialectRef(nil), r.Dialects...)
		if len(out.Dialects) == 0 {
			out.Dialects = []eusocia.DialectRef{}
		}
	}
	if r.ResourceClaims == nil {
		out.ResourceClaims = []string{}
	} else {
		out.ResourceClaims = append([]string(nil), r.ResourceClaims...)
		if len(out.ResourceClaims) == 0 {
			out.ResourceClaims = []string{}
		}
	}
	if r.Effects == nil {
		out.Effects = []string{}
	} else {
		out.Effects = append([]string(nil), r.Effects...)
		if len(out.Effects) == 0 {
			out.Effects = []string{}
		}
	}
	if r.Regions == nil {
		out.Regions = []RegionSummary{}
	} else {
		out.Regions = append([]RegionSummary(nil), r.Regions...)
		if len(out.Regions) == 0 {
			out.Regions = []RegionSummary{}
		}
	}
	if r.Waves == nil {
		out.Waves = []Wave{}
	} else {
		out.Waves = append([]Wave(nil), r.Waves...)
		if len(out.Waves) == 0 {
			out.Waves = []Wave{}
		}
		for i := range out.Waves {
			if out.Waves[i].Nodes == nil {
				out.Waves[i].Nodes = []string{}
			} else {
				out.Waves[i].Nodes = append([]string(nil), out.Waves[i].Nodes...)
				if len(out.Waves[i].Nodes) == 0 {
					out.Waves[i].Nodes = []string{}
				}
			}
			if out.Waves[i].Regions != nil {
				out.Waves[i].Regions = append([]string(nil), out.Waves[i].Regions...)
			}
		}
	}
	return out
}

func lifecycleSummary(l *eusocia.LifecycleConfig) *LifecycleSummary {
	if l == nil {
		return nil
	}
	out := &LifecycleSummary{
		Version:    l.Version,
		Status:     l.Status,
		SunsetAt:   l.SunsetAt,
		ReplacedBy: l.ReplacedBy,
		Reason:     l.Reason,
	}
	if l.SunsetAfter != nil {
		v := *l.SunsetAfter
		out.SunsetAfter = &v
	}
	if l.Retention != nil {
		rt := *l.Retention
		out.Retention = &rt
	}
	return out
}

func telemetrySummary(t *eusocia.TelemetryConfig) *TelemetrySummary {
	if t == nil {
		return nil
	}
	out := &TelemetrySummary{
		CaptureEnvironment: t.CaptureEnvironment,
		CaptureStepTimings: t.CaptureStepTimings,
		CaptureCosts:       t.CaptureCosts,
	}
	if t.SlowStepWarn != nil {
		v := *t.SlowStepWarn
		out.SlowStepWarn = &v
	}
	if len(t.Tags) > 0 {
		out.Tags = make(map[string]string, len(t.Tags))
		for k, v := range t.Tags {
			out.Tags[k] = v
		}
	}
	return out
}

// --- collection ---------------------------------------------------------

type nodeInfo struct {
	node     eusocia.Node
	regionID string
}

type collector struct {
	regions          []RegionSummary
	regionPtrs       []*eusocia.Region
	nodeCount        int
	nodeByID         map[string]nodeInfo
	subtreeByRegion  map[*eusocia.Region][]string
	subtreeIDsByName map[string][]string
	claimSet         map[string]bool
	effectSet        map[string]bool
	policies         []EffectPolicy
	depthExceeded    bool
}

// walk records regions (pre-order) and nodes, returning the subtree
// node count of r.
func (c *collector) walk(r *eusocia.Region, depth int) int {
	if r == nil {
		return 0
	}
	if depth > maxExplainDepth {
		c.depthExceeded = true
		return 0
	}
	idx := len(c.regions)
	summary := RegionSummary{
		ID:              r.ID,
		Kind:            r.Kind,
		Label:           r.Label,
		Depth:           depth,
		DirectNodeCount: len(r.Nodes),
		ChildCount:      len(r.Children),
		MaxBound:        r.MaxBound,
	}
	if r.Controls.Timeout != nil {
		summary.TimeoutMS = r.Controls.Timeout.Milliseconds()
	}
	if micros, ok := moneyUSDMicros(r.Controls.Budget); ok {
		summary.BudgetUSD = eusocia.Money{Micros: micros, Currency: "USD"}.String()
	}
	c.regions = append(c.regions, summary)
	c.regionPtrs = append(c.regionPtrs, r)

	subtreeIDs := make([]string, 0, len(r.Nodes))
	for _, n := range r.Nodes {
		c.nodeCount++
		subtreeIDs = append(subtreeIDs, n.ID)
		if _, exists := c.nodeByID[n.ID]; !exists {
			c.nodeByID[n.ID] = nodeInfo{node: n, regionID: r.ID}
		}
		for _, cl := range n.Claims {
			c.claimSet[formatClaim(cl)] = true
		}
		if len(n.Effects) > 0 {
			declared := slices.Clone(n.Effects)
			slices.Sort(declared)
			c.policies = append(c.policies, EffectPolicy{NodeID: n.ID, Effects: declared, Policy: effects.For(&n)})
		}
		for _, e := range n.Effects {
			if e != "" {
				c.effectSet[string(e)] = true
			}
		}
	}

	total := len(r.Nodes)
	for i := range r.Children {
		total += c.walk(&r.Children[i], depth+1)
		subtreeIDs = append(subtreeIDs, c.subtreeByRegion[&r.Children[i]]...)
	}
	c.subtreeByRegion[r] = subtreeIDs
	if r.ID != "" {
		if _, exists := c.subtreeIDsByName[r.ID]; !exists {
			c.subtreeIDsByName[r.ID] = subtreeIDs
		}
	}
	c.regions[idx].NodeCount = total
	return total
}

func formatClaim(cl eusocia.Claim) string {
	path := cl.Path
	if cl.Symbol != "" {
		path += ":" + cl.Symbol
	}
	if cl.Mode != "" {
		return fmt.Sprintf("%s (%s)", path, cl.Mode)
	}
	return path
}

// expandEndpoint resolves an edge endpoint to node IDs. Endpoints
// normally name a node; a region ID expands to every node in that
// region's subtree, and a dotted "node.port" name resolves to its
// node. Unknown names expand to nothing.
func (c *collector) expandEndpoint(name string) []string {
	if name == "" {
		return nil
	}
	if _, ok := c.nodeByID[name]; ok {
		return []string{name}
	}
	if ids, ok := c.subtreeIDsByName[name]; ok {
		return ids
	}
	if idx := strings.Index(name, "."); idx > 0 {
		return c.expandEndpoint(name[:idx])
	}
	return nil
}

// isRegionContainingAny reports whether endpoint names a region (not a
// concrete node) whose subtree contains any of targetNodeIDs.
func (c *collector) isRegionContainingAny(endpoint string, targetNodeIDs []string) bool {
	if endpoint == "" || len(targetNodeIDs) == 0 {
		return false
	}
	if _, isNode := c.nodeByID[endpoint]; isNode {
		return false
	}
	ids, ok := c.subtreeIDsByName[endpoint]
	if !ok {
		if idx := strings.Index(endpoint, "."); idx > 0 {
			return c.isRegionContainingAny(endpoint[:idx], targetNodeIDs)
		}
		return false
	}
	for _, tid := range targetNodeIDs {
		for _, id := range ids {
			if id == tid {
				return true
			}
		}
	}
	return false
}

// --- waves ------------------------------------------------------

func (c *collector) waves() ([]Wave, error) {
	succ := map[string]map[string]bool{}
	graphNodes := map[string]bool{}
	for id := range c.nodeByID {
		graphNodes[id] = true
	}
	addEdge := func(from, to string) {
		if from == "" || to == "" {
			return
		}
		graphNodes[from] = true
		graphNodes[to] = true
		if succ[from] == nil {
			succ[from] = map[string]bool{}
		}
		succ[from][to] = true
	}
	addEdgeExpanded := func(froms, tos []string) {
		for _, f := range froms {
			for _, t := range tos {
				addEdge(f, t)
			}
		}
	}

	// Stage barriers: in a sequential container, every node of an
	// earlier sibling group must complete before any node of the next
	// sibling group starts. A synthetic barrier node keeps this O(n)
	// instead of a complete bipartite wiring between groups.
	barrierSeq := 0
	var wire func(r *eusocia.Region)
	wire = func(r *eusocia.Region) {
		var previous []string
		for _, group := range barrier.Groups(r) {
			var current []string
			for _, id := range group {
				current = append(current, c.expandEndpoint(id)...)
			}
			if len(current) == 0 {
				continue
			}
			if len(previous) > 0 {
				var barrier string
				for {
					barrier = fmt.Sprintf("__explain_barrier_%d", barrierSeq)
					barrierSeq++
					if !graphNodes[barrier] {
						break
					}
				}
				graphNodes[barrier] = true
				for _, id := range previous {
					addEdge(id, barrier)
				}
				for _, id := range current {
					addEdge(barrier, id)
				}
			}
			previous = current
		}
		for i := range r.Children {
			wire(&r.Children[i])
		}
	}
	if len(c.regionPtrs) > 0 {
		wire(c.regionPtrs[0])
	}

	// Explicit edges.
	for _, r := range c.regionPtrs {
		for _, e := range r.Edges {
			froms := c.expandEndpoint(e.From.Node)
			tos := c.expandEndpoint(e.To.Node)
			if e.From.Node != e.To.Node &&
				(c.isRegionContainingAny(e.From.Node, tos) || c.isRegionContainingAny(e.To.Node, froms)) {
				continue
			}
			addEdgeExpanded(froms, tos)
		}
	}

	// Kahn levelisation.
	indeg := make(map[string]int, len(graphNodes))
	for id := range graphNodes {
		indeg[id] = 0
	}
	for _, tos := range succ {
		for to := range tos {
			indeg[to]++
		}
	}
	var current []string
	for id, d := range indeg {
		if d == 0 {
			current = append(current, id)
		}
	}
	sort.Strings(current)
	processed := 0
	var waves []Wave
	for len(current) > 0 {
		processed += len(current)
		var real []string
		regionSet := map[string]bool{}
		for _, id := range current {
			if info, ok := c.nodeByID[id]; ok {
				real = append(real, id)
				if info.regionID != "" {
					regionSet[info.regionID] = true
				}
			}
		}
		if len(real) > 0 {
			w := Wave{
				Index: len(waves),
				Nodes: real,
			}
			if len(regionSet) > 0 {
				w.Regions = sortedKeys(regionSet)
			}
			waves = append(waves, w)
		}
		var next []string
		for _, id := range current {
			for to := range succ[id] {
				indeg[to]--
				if indeg[to] == 0 {
					next = append(next, to)
				}
			}
		}
		sort.Strings(next)
		current = next
	}
	if processed != len(graphNodes) {
		var remaining []string
		for id, d := range indeg {
			if d > 0 {
				if _, ok := c.nodeByID[id]; ok {
					remaining = append(remaining, id)
				}
			}
		}
		sort.Strings(remaining)
		return nil, fmt.Errorf("eusocia explain: cycle detected involving nodes %s", strings.Join(remaining, ", "))
	}
	if waves == nil {
		waves = []Wave{}
	}
	return waves, nil
}

// --- critical path ----------------------------------------------------

// regionCriticalPath returns the worst-case elapsed time, in
// milliseconds, of a region, derived from the timeouts declared on
// its nodes and regions. Sequential stages sum, parallel and race
// alternatives take the maximum, scatter fan-out does not multiply
// time (its items run concurrently in batches of the concurrency
// bound, when one is declared), and loop bodies multiply by their bound because iterations run
// sequentially. A region timeout caps the computed value, or stands
// in for it when nothing inside declares a timeout.
func regionCriticalPath(r *eusocia.Region) int64 {
	return regionCriticalPathAt(r, 0)
}

func regionCriticalPathAt(r *eusocia.Region, depth int) int64 {
	if r == nil || depth > maxExplainDepth {
		return 0
	}
	local := localCriticalPath(r)

	childRegion := func(i int) int64 { return regionCriticalPathAt(&r.Children[i], depth+1) }

	var combined int64
	switch r.Kind {
	case eusocia.RegionParallel, eusocia.RegionRace:
		combined = local
		for i := range r.Children {
			combined = maxInt64(combined, childRegion(i))
		}
	case eusocia.RegionScatter, eusocia.RegionMatrix:
		body := local
		for i := range r.Children {
			body = satAdd(body, childRegion(i))
		}
		combined = body
		if r.Controls.Concurrency != nil && *r.Controls.Concurrency > 0 {
			if mult, ok := multiplier(r); ok && mult > 0 {
				batches := (mult + int64(*r.Controls.Concurrency) - 1) / int64(*r.Controls.Concurrency)
				combined = satMul(body, batches)
			}
		}
	case eusocia.RegionLoop:
		body := local
		for i := range r.Children {
			body = satAdd(body, childRegion(i))
		}
		mult := int64(1)
		if m, ok := multiplier(r); ok {
			mult = m
		}
		combined = satMul(body, mult)
	default:
		combined = local
		for i := range r.Children {
			combined = satAdd(combined, childRegion(i))
		}
	}

	if r.Controls.Timeout != nil && *r.Controls.Timeout > 0 {
		tms := r.Controls.Timeout.Milliseconds()
		if combined == 0 {
			combined = tms
		} else if tms > 0 && tms < combined {
			combined = tms
		}
	}
	return combined
}

// localCriticalPath is the longest timeout-weighted path through the
// direct nodes of r, following r's edges between those nodes. Nodes
// with no declared timeout weigh 0.
func localCriticalPath(r *eusocia.Region) int64 {
	if len(r.Nodes) == 0 {
		return 0
	}
	weight := map[string]int64{}
	direct := map[string]bool{}
	succ := map[string]map[string]bool{}
	for _, n := range r.Nodes {
		direct[n.ID] = true
		w := nodeTimeoutMS(n)
		if w > weight[n.ID] {
			weight[n.ID] = w
		}
	}
	for _, e := range r.Edges {
		if direct[e.From.Node] && direct[e.To.Node] && e.From.Node != e.To.Node {
			if succ[e.From.Node] == nil {
				succ[e.From.Node] = map[string]bool{}
			}
			succ[e.From.Node][e.To.Node] = true
		}
	}
	indeg := map[string]int{}
	for id := range direct {
		indeg[id] = 0
	}
	for _, tos := range succ {
		for to := range tos {
			indeg[to]++
		}
	}
	dist := map[string]int64{}
	for id, w := range weight {
		dist[id] = w
	}
	var queue []string
	for id, d := range indeg {
		if d == 0 {
			queue = append(queue, id)
		}
	}
	sort.Strings(queue)
	processed := map[string]bool{}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		processed[cur] = true
		tos := make([]string, 0, len(succ[cur]))
		for to := range succ[cur] {
			tos = append(tos, to)
		}
		sort.Strings(tos)
		for _, to := range tos {
			if cand := satAdd(dist[cur], weight[to]); cand > dist[to] {
				dist[to] = cand
			}
			indeg[to]--
			if indeg[to] == 0 {
				queue = append(queue, to)
			}
		}
	}
	var best int64
	for id, d := range dist {
		v := d
		if !processed[id] {
			// Part of a cycle: count its weight once on top of the
			// best acyclic path as a conservative bound.
			v = satAdd(v, best)
		}
		if v > best {
			best = v
		}
	}
	return best
}

// --- cost -------------------------------------------------------------

func costSummary(ir *eusocia.IR) CostSummary {
	derived, derivedKnown, derivedHas := regionCost(&ir.Root, false)

	if hard, ok := moneyUSDMicros(ir.Root.Controls.Budget); ok {
		out := CostSummary{
			Kind:           CostKindHardCeiling,
			HardCeilingUSD: eusocia.Money{Micros: hard, Currency: "USD"}.String(),
			MaxMicrosUSD:   hard,
		}
		if derivedKnown && derivedHas {
			out.DerivedUpperUSD = eusocia.Money{Micros: derived, Currency: "USD"}.String()
		}
		return out
	}
	if derivedKnown && derivedHas {
		return CostSummary{
			Kind:            CostKindDerivedUpperBound,
			DerivedUpperUSD: eusocia.Money{Micros: derived, Currency: "USD"}.String(),
			MaxMicrosUSD:    derived,
		}
	}
	return CostSummary{Kind: CostKindUnknown}
}

// regionCost computes a worst-case cost bound, in micro-USD, for a
// region subtree. known is false when some part of the subtree
// declares no budget and is not capped by an ancestor region budget,
// so no valid upper bound exists; hasBudget reports whether any
// budget was declared at all. When applyOwn is set and the region
// declares a budget, that budget caps (is the hard ceiling of) the
// region: the bound is the smaller of the declared budget and the
// derived bound of its contents.
//
// Composition mirrors execution: costs of sequential, parallel and
// race contents sum (for a race every alternative may start and be
// charged before a winner is chosen, so worst-case cost sums the
// alternatives), while scatter, matrix and loop bodies multiply by
// their bound.
func regionCost(r *eusocia.Region, applyOwn bool) (micros int64, known bool, hasBudget bool) {
	return regionCostAt(r, applyOwn, 0)
}

func regionCostAt(r *eusocia.Region, applyOwn bool, depth int) (micros int64, known bool, hasBudget bool) {
	if r == nil || depth > maxExplainDepth {
		return 0, false, false
	}
	known = true
	var sum int64
	for _, n := range r.Nodes {
		bound, ok := nodeCost(n)
		if !ok {
			known = false
			continue
		}
		hasBudget = true
		sum = satAdd(sum, bound)
	}
	for i := range r.Children {
		cm, ck, ch := regionCostAt(&r.Children[i], true, depth+1)
		hasBudget = hasBudget || ch
		if !ck {
			known = false
			continue
		}
		sum = satAdd(sum, cm)
	}

	bodyKnown := known
	body := sum
	if isMultiplicative(r.Kind) {
		if mult, ok := multiplier(r); ok {
			if bodyKnown {
				body = satMul(body, mult)
			}
		} else {
			bodyKnown = false
		}
	}

	if applyOwn {
		if own, ok := moneyUSDMicros(r.Controls.Budget); ok {
			hasBudget = true
			if bodyKnown && body < own {
				return body, true, true
			}
			return own, true, true
		}
	}
	if !bodyKnown {
		return 0, false, hasBudget
	}
	return body, true, hasBudget
}

func isMultiplicative(kind eusocia.RegionKind) bool {
	switch kind {
	case eusocia.RegionScatter, eusocia.RegionLoop, eusocia.RegionMatrix:
		return true
	}
	return false
}

// multiplier returns the worst-case number of times a scatter, loop
// or matrix body executes: MaxBound when declared, otherwise the
// length of a statically known collection.
func multiplier(r *eusocia.Region) (int64, bool) {
	if r.MaxBound > 0 {
		return int64(r.MaxBound), true
	}
	if n := collectionSize(r.Collection); n > 0 {
		return int64(n), true
	}
	return 0, false
}

func collectionSize(e *eusocia.Expr) int {
	if e == nil {
		return 0
	}
	if len(e.List) > 0 {
		return len(e.List)
	}
	if e.Literal != nil && len(e.Literal.List) > 0 {
		return len(e.Literal.List)
	}
	return 0
}

// nodeTimeoutMS returns the declared timeout of one node in
// milliseconds: its timeout control when set, otherwise a literal
// duration "timeout" config attribute.
func nodeTimeoutMS(n eusocia.Node) int64 {
	if n.Controls.Timeout != nil && *n.Controls.Timeout > 0 {
		return n.Controls.Timeout.Milliseconds()
	}
	for _, a := range n.Config {
		if !strings.EqualFold(a.Name, "timeout") {
			continue
		}
		if lit := a.Value.Literal; lit != nil && lit.Duration > 0 {
			return lit.Duration.Milliseconds()
		}
	}
	return 0
}

// nodeCost returns the declared budget of a single node, in
// micro-USD: its budget control when set, otherwise a literal money
// "budget" config attribute.
func nodeCost(n eusocia.Node) (int64, bool) {
	if micros, ok := moneyUSDMicros(n.Controls.Budget); ok {
		return micros, true
	}
	for _, a := range n.Config {
		if !strings.EqualFold(a.Name, "budget") {
			continue
		}
		lit := a.Value.Literal
		if lit == nil {
			continue
		}
		if micros, ok := moneyUSDMicros(&lit.Money); ok && (lit.Kind == eusocia.ValueMoney || lit.Money != (eusocia.Money{})) {
			return micros, true
		}
		if lit.Decimal != "" {
			if m, err := eusocia.ParseMoneyUSD(lit.Decimal); err == nil {
				return m.Micros, true
			}
		}
	}
	return 0, false
}

// moneyUSDMicros extracts micro-USD from a Money pointer. A missing
// currency is treated as USD; other currencies and negative amounts
// do not yield a usable USD bound.
func moneyUSDMicros(m *eusocia.Money) (int64, bool) {
	if m == nil || m.Micros < 0 {
		return 0, false
	}
	if m.Currency != "" && !strings.EqualFold(m.Currency, "USD") {
		return 0, false
	}
	return m.Micros, true
}

// --- small helpers ----------------------------------------------------

func sortedKeys(set map[string]bool) []string {
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func orUnnamed(s string) string {
	if s == "" {
		return "(unnamed pipeline)"
	}
	return s
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func satAdd(a, b int64) int64 {
	if a >= 0 && b >= 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	if a < 0 && b < 0 && a < math.MinInt64-b {
		return math.MinInt64
	}
	return a + b
}

func satMul(a, b int64) int64 {
	if a == 0 || b == 0 {
		return 0
	}
	if a > 0 && b > 0 && a > math.MaxInt64/b {
		return math.MaxInt64
	}
	if a < 0 && b < 0 && a < math.MinInt64/b {
		return math.MaxInt64
	}
	if (a < 0) != (b < 0) && a < math.MinInt64/b {
		return math.MinInt64
	}
	return a * b
}
