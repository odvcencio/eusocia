package eusocia

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// SelectOptions narrows a compiled IR statically to the upstream/downstream
// subgraph connecting From and Targets.
type SelectOptions struct {
	Targets []string
	From    []string
}

// SelectSubgraph returns a deep-copied IR pruned to only the nodes, regions, and
// edges required by opts (Targets and/or From), without modifying ir or
// executing any user code.
//
// - Targets only: keeps Targets and all transitive upstream dependencies.
// - From only: keeps From and all transitive downstream dependents.
// - Both Targets and From: keeps the intersection (causal paths from From to Targets).
// - Neither set: returns a deep copy of ir.
func SelectSubgraph(ir *IR, opts SelectOptions) (*IR, error) {
	if ir == nil {
		return nil, fmt.Errorf("eusocia: select subgraph: nil IR")
	}
	if len(opts.Targets) == 0 && len(opts.From) == 0 {
		out := cloneFullIR(ir)
		return &out, nil
	}

	idx := indexIR(&ir.Root)
	targetIDs, err := idx.resolveNames("target", opts.Targets)
	if err != nil {
		return nil, err
	}
	fromIDs, err := idx.resolveNames("from", opts.From)
	if err != nil {
		return nil, err
	}

	var upSet map[string]bool
	if len(targetIDs) > 0 {
		upSet = bfsNodes(targetIDs, idx.up)
	}
	var downSet map[string]bool
	if len(fromIDs) > 0 {
		downSet = bfsNodes(fromIDs, idx.down)
	}

	keep := make(map[string]bool)
	switch {
	case len(targetIDs) > 0 && len(fromIDs) > 0:
		for id := range upSet {
			if downSet[id] {
				keep[id] = true
			}
		}
		if len(keep) == 0 {
			return nil, fmt.Errorf("eusocia: select subgraph: no dependency path connecting --from-node %v to --target-node %v", opts.From, opts.Targets)
		}
	case len(targetIDs) > 0:
		keep = upSet
	default:
		keep = downSet
	}

	cloned := IR{Version: ir.Version, Metadata: ir.Metadata, Dialects: cloneDialects(ir.Dialects), Lifecycle: cloneSemanticLifecycle(ir.Lifecycle), Telemetry: cloneSemanticTelemetry(ir.Telemetry)}
	if len(ir.Metadata.Labels) > 0 {
		cloned.Metadata.Labels = make(map[string]string, len(ir.Metadata.Labels))
		for k, v := range ir.Metadata.Labels { cloned.Metadata.Labels[k] = v }
	}
	if len(ir.Inputs) > 0 {
		cloned.Inputs = make([]Parameter, len(ir.Inputs))
		for i, p := range ir.Inputs { cloned.Inputs[i] = cloneSemanticParameter(p); cloned.Inputs[i].Origin = p.Origin }
	}
	idx.keep = keep
	idx.markBlocks(&ir.Root)
	prunedRoot, nonEmpty := idx.pruneRegion(ir.Root)
	if !nonEmpty {
		return nil, fmt.Errorf("eusocia: select subgraph: selection produced empty IR")
	}
	cloned.Root = prunedRoot
	return &cloned, nil
}

type subgraphIndex struct {
	byID       map[string]Node
	idsByLabel map[string][]string
	up         map[string][]string // node -> direct upstream deps
	down       map[string][]string // node -> direct downstream dependents

	keep   map[string]bool // the selected nodes
	blocks map[string]bool // region ID -> whether it holds a selected node
}

func indexIR(root *Region) *subgraphIndex {
	idx := &subgraphIndex{
		byID:       make(map[string]Node),
		idsByLabel: make(map[string][]string),
		up:         make(map[string][]string),
		down:       make(map[string][]string),
	}
	idx.collectNodes(root)
	idx.collectDeps(root)
	return idx
}

func (idx *subgraphIndex) collectNodes(r *Region) {
	if r == nil {
		return
	}
	for _, n := range r.Nodes {
		idx.byID[n.ID] = n
		if n.Label != "" {
			idx.idsByLabel[n.Label] = append(idx.idsByLabel[n.Label], n.ID)
		}
	}
	for i := range r.Children {
		idx.collectNodes(&r.Children[i])
	}
}

func (idx *subgraphIndex) resolveTokenToID(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	if _, ok := idx.byID[ref]; ok {
		return ref
	}
	if ids := idx.idsByLabel[ref]; len(ids) == 1 {
		return ids[0]
	}
	return ""
}

func (idx *subgraphIndex) resolveNames(role string, raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, tok := range raw {
		name := strings.TrimSpace(tok)
		if name == "" {
			continue
		}
		var resolved string
		if _, ok := idx.byID[name]; ok {
			resolved = name
		} else {
			ids := idx.idsByLabel[name]
			switch len(ids) {
			case 0:
				return nil, fmt.Errorf("eusocia: select subgraph: unknown %s node %q", role, name)
			case 1:
				resolved = ids[0]
			default:
				sorted := append([]string(nil), ids...)
				sort.Strings(sorted)
				return nil, fmt.Errorf("eusocia: select subgraph: %s label %q is ambiguous across node IDs %v (pass exact node ID)", role, name, sorted)
			}
		}
		if !seen[resolved] {
			seen[resolved] = true
			out = append(out, resolved)
		}
	}
	return out, nil
}

func (idx *subgraphIndex) addEdge(from, to string) {
	if from == "" || to == "" || from == to {
		return
	}
	idx.up[to] = append(idx.up[to], from)
	idx.down[from] = append(idx.down[from], to)
}

func (idx *subgraphIndex) collectDeps(r *Region) []string {
	if r == nil {
		return nil
	}
	allInSubtree := make([]string, 0, len(r.Nodes))

	for _, e := range slices.Concat(r.Edges, r.Reads) {
		to := idx.resolveTokenToID(e.To.Node)
		idx.addEdge(idx.resolveTokenToID(e.From.Node), to)
		idx.collectExprDeps(e.Guard, to)
	}
	for _, n := range r.Nodes {
		allInSubtree = append(allInSubtree, n.ID)
	idx.collectNodeExprDeps(n)
	}
	idx.collectExprDeps(r.Controls.Condition, "")
	idx.collectExprDeps(r.Collection, "")
	idx.collectExprDeps(r.Seed, "")
	idx.collectExprDeps(r.Yield, "")
	idx.collectExprDeps(r.ExitCond, "")
	for i := range r.Config { idx.collectExprDeps(&r.Config[i].Value, "") }
	for i := range r.Exports { idx.collectExprDeps(r.Exports[i].Value, "") }

	childGroups := make([][]string, len(r.Children))
	for i := range r.Children {
		childIDs := idx.collectDeps(&r.Children[i])
		childGroups[i] = childIDs
		allInSubtree = append(allInSubtree, childIDs...)
	}

	// Sequential / stage regions impose wave ordering between consecutive nodes and child stages.
	if r.Kind == RegionSeq || r.Kind == RegionStage {
		for i := 1; i < len(r.Nodes); i++ {
			idx.addEdge(r.Nodes[i-1].ID, r.Nodes[i].ID)
		}
		for i := 1; i < len(childGroups); i++ {
			for _, prevID := range childGroups[i-1] {
				for _, nextID := range childGroups[i] {
					idx.addEdge(prevID, nextID)
				}
			}
		}
	}
	return allInSubtree
}

func (idx *subgraphIndex) collectNodeExprDeps(n Node) {
	for i := range n.Inputs {
		idx.collectExprDeps(&n.Inputs[i].Value, n.ID)
	}
	for i := range n.Config {
		idx.collectExprDeps(&n.Config[i].Value, n.ID)
	}
	for i := range n.Outputs {
		idx.collectExprDeps(n.Outputs[i].Value, n.ID)
	}
	idx.collectExprDeps(n.Controls.Condition, n.ID)
}

func (idx *subgraphIndex) collectExprDeps(root *Expr, dependent string) {
	var walk func(ex *Expr)
	walk = func(ex *Expr) {
		if ex == nil {
			return
		}
		if ex.Kind == ExprPort || ex.Kind == ExprIdent {
			if ex.Ident != "" && dependent != "" {
				if depID := idx.resolveTokenToID(strings.SplitN(ex.Ident, ".", 2)[0]); depID != "" {
					idx.addEdge(depID, dependent)
				}
			}
		}
		for i := range ex.Args { walk(&ex.Args[i]) }
		for _, a := range ex.NamedArgs { v := a; walk(&v) }
		walk(ex.Left)
		walk(ex.Right)
		for i := range ex.List { walk(&ex.List[i]) }
		for _, r := range ex.Record { v := r; walk(&v) }
	}
	walk(root)
}

func bfsNodes(seeds []string, adj map[string][]string) map[string]bool {
	visited := make(map[string]bool, len(seeds))
	queue := append([]string(nil), seeds...)
	for _, s := range queue {
		visited[s] = true
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range adj[cur] {
			if !visited[next] {
				visited[next] = true
				queue = append(queue, next)
			}
		}
	}
	return visited
}

// markBlocks notes which regions stay, and reports whether r does.
func (idx *subgraphIndex) markBlocks(r *Region) bool {
	if idx.blocks == nil {
		idx.blocks = make(map[string]bool)
	}
	stays := slices.ContainsFunc(r.Nodes, func(n Node) bool { return idx.keep[n.ID] })
	for i := range r.Children {
		stays = idx.markBlocks(&r.Children[i]) || stays
	}
	idx.blocks[r.ID] = stays
	return stays
}

// gone reports whether the node or region at an end of an edge is left out.
func (idx *subgraphIndex) gone(ref string) bool {
	if id := idx.resolveTokenToID(ref); id != "" {
		return !idx.keep[id]
	}
	stays, isBlock := idx.blocks[ref]
	return isBlock && !stays
}

// pruneEdges leaves out the edges and reads of r that lost an end. A value that
// came from a step that is left out stays a read, so that no other step of the
// same name takes its place.
func (idx *subgraphIndex) pruneEdges(r *Region) {
	edges, reads := r.Edges, r.Reads
	r.Edges, r.Reads = make([]Edge, 0, len(edges)), nil
	lost := make(map[string]bool)
	isValue := func(e Edge) bool { return e.Kind == EdgeData || e.Kind == EdgeMention }
	for _, e := range edges {
		switch {
		case idx.gone(e.To.Node):
		case !idx.gone(e.From.Node):
			r.Edges = append(r.Edges, cloneEdge(e))
		case isValue(e):
			lost[e.To.Node] = true
		}
	}
	read := make(map[[2]Endpoint]bool)
	add := func(e Edge) {
		if ends := [2]Endpoint{e.From, e.To}; !idx.gone(e.To.Node) && !read[ends] {
			read[ends] = true
			r.Reads = append(r.Reads, cloneEdge(e))
		}
	}
	for _, e := range reads {
		add(e)
	}
	// The first of several steps counts, so all of them are needed in order.
	for _, e := range edges {
		if lost[e.To.Node] && isValue(e) {
			add(e)
		}
	}
}

func (idx *subgraphIndex) pruneRegion(r Region) (Region, bool) {
	// Clone region-owned mutable data while traversing only retained descendants.
	r.Controls = cloneSemanticControls(r.Controls)
	r.Collection = cloneSemanticExprPtr(r.Collection)
	r.Seed = cloneSemanticExprPtr(r.Seed)
	r.Yield = cloneSemanticExprPtr(r.Yield)
	r.ExitCond = cloneSemanticExprPtr(r.ExitCond)
	config := r.Config
	r.Config = make([]Attribute, len(config))
	for i, a := range config { r.Config[i] = cloneSemanticAttribute(a) }
	exports := r.Exports
	r.Exports = make([]Output, len(exports))
	for i, o := range exports { r.Exports[i] = cloneSemanticOutput(o) }
	keptNodes := make([]Node, 0, len(r.Nodes))
	for _, n := range r.Nodes {
		if idx.keep[n.ID] {
			cloned := cloneSemanticNode(n)
			cloned.Origin = n.Origin
			keptNodes = append(keptNodes, cloned)
		}
	}
	r.Nodes = keptNodes

	keptChildren := make([]Region, 0, len(r.Children))
	for _, ch := range r.Children {
		if prunedChild, ok := idx.pruneRegion(ch); ok {
			keptChildren = append(keptChildren, prunedChild)
		}
	}
	r.Children = keptChildren
	idx.pruneEdges(&r)

	if len(r.Exports) > 0 {
		localKept := make(map[string]bool)
		markSubtreeNodes(&r, localKept)
		keptExports := make([]Output, 0, len(r.Exports))
		for _, exp := range r.Exports {
			if exp.Value == nil || !exprReferencesMissingNode(exp.Value, localKept) {
				keptExports = append(keptExports, exp)
			}
		}
		r.Exports = keptExports
	}

	return r, len(r.Nodes) > 0 || len(r.Children) > 0
}

func markSubtreeNodes(r *Region, out map[string]bool) {
	for _, n := range r.Nodes {
		out[n.ID] = true
		if n.Label != "" {
			out[n.Label] = true
		}
	}
	for i := range r.Children {
		markSubtreeNodes(&r.Children[i], out)
	}
}

func exprReferencesMissingNode(ex *Expr, kept map[string]bool) bool {
	if ex == nil {
		return false
	}
	if ex.Kind == ExprPort || ex.Kind == ExprIdent {
		if id := strings.SplitN(ex.Ident, ".", 2)[0]; id != "" && !kept[id] {
			// Labels are also valid references; their presence is represented in kept.
			if !kept[ex.Ident] { return true }
		}
	}
	for i := range ex.Args {
		if exprReferencesMissingNode(&ex.Args[i], kept) {
			return true
		}
	}
	for _, a := range ex.NamedArgs {
		v := a
		if exprReferencesMissingNode(&v, kept) {
			return true
		}
	}
	if exprReferencesMissingNode(ex.Left, kept) || exprReferencesMissingNode(ex.Right, kept) {
		return true
	}
	for i := range ex.List {
		if exprReferencesMissingNode(&ex.List[i], kept) {
			return true
		}
	}
	for _, r := range ex.Record {
		v := r
		if exprReferencesMissingNode(&v, kept) {
			return true
		}
	}
	return false
}

func cloneFullIR(ir *IR) IR {
	out := IR{
		Version:   ir.Version,
		Dialects:  cloneDialects(ir.Dialects),
		Root:      cloneFullRegion(ir.Root),
		Lifecycle: cloneSemanticLifecycle(ir.Lifecycle),
		Telemetry: cloneSemanticTelemetry(ir.Telemetry),
		Metadata:  ir.Metadata,
	}
	if len(ir.Inputs) > 0 {
		out.Inputs = make([]Parameter, len(ir.Inputs))
		for i, p := range ir.Inputs {
			out.Inputs[i] = cloneSemanticParameter(p)
			out.Inputs[i].Origin = p.Origin
		}
	}
	if len(ir.Metadata.Labels) > 0 {
		out.Metadata.Labels = make(map[string]string, len(ir.Metadata.Labels))
		for k, v := range ir.Metadata.Labels {
			out.Metadata.Labels[k] = v
		}
	}
	return out
}

func cloneEdge(e Edge) Edge {
	out := cloneSemanticEdge(e)
	out.Origin = e.Origin
	return out
}

func cloneFullRegion(r Region) Region {
	out := Region{
		ID:         r.ID,
		Kind:       r.Kind,
		Label:      r.Label,
		BindVar:    r.BindVar,
		Controls:   cloneSemanticControls(r.Controls),
		Collection: cloneSemanticExprPtr(r.Collection),
		MaxBound:   r.MaxBound,
		Seed:       cloneSemanticExprPtr(r.Seed),
		Yield:      cloneSemanticExprPtr(r.Yield),
		ExitCond:   cloneSemanticExprPtr(r.ExitCond),
	}
	if len(r.Nodes) > 0 {
		out.Nodes = make([]Node, len(r.Nodes))
		for i, n := range r.Nodes {
			out.Nodes[i] = cloneSemanticNode(n)
			out.Nodes[i].Origin = n.Origin
		}
	}
	if len(r.Edges) > 0 {
		out.Edges = make([]Edge, len(r.Edges))
		for i, e := range r.Edges {
			out.Edges[i] = cloneEdge(e)
		}
	}
	for _, e := range r.Reads {
		out.Reads = append(out.Reads, cloneEdge(e))
	}
	if len(r.Children) > 0 {
		out.Children = make([]Region, len(r.Children))
		for i, ch := range r.Children {
			out.Children[i] = cloneFullRegion(ch)
		}
	}
	if len(r.Exports) > 0 {
		out.Exports = make([]Output, len(r.Exports))
		for i, o := range r.Exports {
			out.Exports[i] = cloneSemanticOutput(o)
		}
	}
	if len(r.Config) > 0 {
		out.Config = make([]Attribute, len(r.Config))
		for i, a := range r.Config {
			out.Config[i] = cloneSemanticAttribute(a)
		}
	}
	return out
}
