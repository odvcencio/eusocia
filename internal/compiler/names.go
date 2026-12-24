package compiler

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/internal/ast"
	"github.com/odvcencio/eusocia/internal/barrier"
)

// scope holds the names of what is written in one place: the body of a block,
// one item of a list, or one use of a template. A name means the nearest step
// from the inside out: what the place itself holds, then what the blocks in it
// hold, then the same for the place around it.
type scope struct {
	outer *scope
	inner []*scope
	block bool // the body of a block, which is a region of its own
	list  int  // the number of the list that this is an item of, or 0
	// group is the name that the items of a list share, or that of a use of a
	// template. It means everything in them.
	group string
	// bound is the variable of a list that is read during the run. It hides
	// steps of that name. boundID is the region of the list.
	bound, boundID string

	labels map[string]string
	ids    []string                            // the steps and blocks written here, in order
	known  [everything + 1]map[string][]string // filled by names
}

// meaning says what a name can stand for where it is used.
type meaning int

const (
	aStep      meaning = iota
	orBlock            // a step or a block
	everything         // these, or all that is in a list or a use of a template
)

func newScope(outer *scope, block bool) *scope {
	s := &scope{outer: outer, block: block, labels: map[string]string{}}
	if outer != nil {
		outer.inner = append(outer.inner, s)
	}
	return s
}

func (s *scope) add(id, segment, label string) {
	s.ids = append(s.ids, id)
	if label != "" {
		s.labels[label] = id
	}
	// A label with a space or a dot can only be named as it is in the ID.
	for _, name := range []string{segment, shortName(id)} {
		if _, ok := s.labels[name]; !ok && name != "" {
			s.labels[name] = id
		}
	}
}

// sibling looks a name up among the steps of the region under construction.
func (s *scope) sibling(name string) (string, bool) {
	for in := s; in != nil; in = in.outer {
		if id, ok := in.direct(name); ok {
			return id, true
		}
		if in.block {
			break
		}
	}
	return "", false
}

func (s *scope) direct(name string) (string, bool) {
	if id, ok := s.labels[name]; ok {
		return id, true
	}
	for _, part := range s.parts() {
		for _, in := range slices.Backward(part) {
			if in.block {
				continue
			}
			if id, ok := in.direct(name); ok {
				return id, true
			}
		}
	}
	return "", false
}

// parts returns the blocks, lists and uses of templates in s in the order they
// are written. Only a list has several scopes, one for each item.
func (s *scope) parts() [][]*scope {
	var parts [][]*scope
	for i, in := range s.inner {
		if i > 0 && in.list != 0 && in.list == s.inner[i-1].list {
			parts[len(parts)-1] = append(parts[len(parts)-1], in)
		} else {
			parts = append(parts, []*scope{in})
		}
	}
	return parts
}

// contents returns the steps and blocks of an item or a use of a template.
func (s *scope) contents() []string {
	ids := slices.Clone(s.ids)
	for _, in := range s.inner {
		if !in.block {
			ids = append(ids, in.contents()...)
		}
	}
	return ids
}

// names returns what each name means in s, not looking further out. If a name
// can only stand for a step, the first one counts, and the others that are as
// near follow. It must not be called before the whole file is lowered.
func (c *compiler) names(s *scope, m meaning) map[string][]string {
	if s.known[m] != nil {
		return s.known[m]
	}
	out := map[string][]string{}
	for _, part := range s.parts() {
		// Of the items of a list, the last one counts.
		held := map[string][]string{}
		for _, in := range part {
			maps.Copy(held, c.names(in, m))
		}
		if group := part[0].group; group != "" && m == everything {
			held[group] = nil
			for _, in := range part {
				held[group] = append(held[group], in.contents()...)
			}
		}
		// Of several blocks, lists and templates, the first one counts.
		for name, ids := range held {
			if _, taken := out[name]; !taken || m == aStep {
				out[name] = append(out[name], ids...)
			}
		}
	}
	for name, id := range s.labels {
		switch {
		case m != aStep:
			out[name] = []string{id}
		case c.places[id].step:
			out[name] = append([]string{id}, out[name]...)
		}
	}
	s.known[m] = out
	return out
}

// lookup finds what a name means in s.
func (c *compiler) lookup(s *scope, name string, m meaning) []string {
	for in := s; in != nil; in = in.outer {
		if in.bound != "" && in.bound == name {
			return []string{in.boundID}
		}
		if ids, ok := c.names(in, m)[name]; ok {
			return ids
		}
	}
	if _, ok := c.idSeen[name]; ok && (m != aStep || c.places[name].step) {
		return []string{name}
	}
	return nil
}

// lookupStep finds the step that has a value, or else a block of that name.
func (c *compiler) lookupStep(s *scope, name string) string {
	for _, m := range []meaning{aStep, orBlock} {
		if ids := c.lookup(s, name, m); len(ids) > 0 {
			return ids[0]
		}
	}
	return ""
}

// nameUse is a name that something waits for.
type nameUse struct {
	in   *scope
	name string
	port string // the output that is used, or "" for an after clause
	to   string // the step or block that waits
	span eusocia.Span
	// forList means that to is a list that is read from this value.
	forList bool
}

// link is a dependency that a use of a name asks for.
type link struct {
	nameUse
	eusocia.Edge
	in    *eusocia.Region // the region of the step or block that waits
	holds bool
}

// captured is a value that uses a name and is written in one place, but read
// in another one, where the name may mean something else.
type captured struct {
	nameUse
	readIn *scope
	via    string
}

// regionNames holds the names used in a region, by how they are used. They are
// resolved when the whole file is lowered, because a step may name a later one.
type regionNames struct {
	regionID string
	after    []nameUse // after clauses
	values   []nameUse // step.port
	loose    []nameUse // in strings and gates, where it may be something else
	end      []nameUse // where the region ends, which waits for all of it
	captured []captured
}

// place says where a step or block is in the plan.
type place struct {
	in   *eusocia.Region
	step bool
	when bool // it only runs under a condition
	// written is where a step stands in the file.
	written eusocia.Origin
}

// graph is the plan while its names are resolved.
type graph struct {
	c *compiler
	// order caches the position of the steps and blocks of a region that run
	// in the order of its blocks.
	order map[string]blockOrder
	held  []*link // the links that hold
	edges map[*eusocia.Region]map[edgeKey]bool
}

type edgeKey struct {
	from, to eusocia.Endpoint
	kind     eusocia.EdgeKind
}

func keyOf(e eusocia.Edge) edgeKey { return edgeKey{e.From, e.To, e.Kind} }

// addEdge adds e to r unless it is there already.
func (g *graph) addEdge(r *eusocia.Region, e eusocia.Edge) {
	has := g.edges[r]
	if has == nil {
		has = map[edgeKey]bool{}
		for _, e := range r.Edges {
			has[keyOf(e)] = true
		}
		g.edges[r] = has
	}
	if !has[keyOf(e)] {
		has[keyOf(e)] = true
		r.Edges = append(r.Edges, e)
	}
}

// undo takes back all edges of r after the first n.
func (g *graph) undo(r *eusocia.Region, n int) {
	for _, e := range r.Edges[n:] {
		delete(g.edges[r], keyOf(e))
	}
	r.Edges = r.Edges[:n]
	delete(g.order, r.ID)
}

type blockOrder struct {
	edges int // the number of edges that it was computed for
	at    map[string]int
}

func (c *compiler) resolveNames(root *eusocia.Region) {
	c.places = map[string]place{}
	regions := map[string]*eusocia.Region{}
	var walk func(r *eusocia.Region)
	walk = func(r *eusocia.Region) {
		regions[r.ID] = r
		for i := range r.Nodes {
			c.places[r.Nodes[i].ID] = place{r, true, r.Nodes[i].Controls.Condition != nil, r.Nodes[i].Origin}
		}
		for i := range r.Children {
			in := &r.Children[i]
			// The condition of a loop ends it.
			c.places[in.ID] = place{in: r, when: in.Controls.Condition != nil && in.Kind != eusocia.RegionLoop}
			walk(in)
		}
	}
	walk(root)

	g := &graph{c: c, order: map[string]blockOrder{}, edges: map[*eusocia.Region]map[edgeKey]bool{}}
	newLink := func(names *regionNames, kind eusocia.EdgeKind, u nameUse, target string) *link {
		port := u.port
		if port == "" {
			port = "result"
		}
		return &link{nameUse: u, in: regions[names.regionID], Edge: eusocia.Edge{
			From: eusocia.Endpoint{Node: target, Port: port}, To: eusocia.Endpoint{Node: u.to},
			Kind: kind, Origin: originFromSpan(u.span),
		}}
	}
	// The strict links have to hold. The loose ones are left out if they cannot.
	var strict, loose []*link
	// values holds, for each value that is used, a link to the step it comes
	// from, and to those that take its place if it is skipped.
	var values [][]*link
	// own finds the same for the steps that have their own name in a string,
	// when the order of all steps is known.
	var own []func() []*link
	alternatives := func(names *regionNames, first *link, ids []string) {
		links := []*link{first}
		for i := 1; i < len(ids) && g.canBeSkipped(ids[i-1], first.to); i++ {
			links = append(links, newLink(names, first.Kind, first.nameUse, ids[i]))
		}
		loose = append(loose, links[1:]...)
		values = append(values, links)
	}
	for _, names := range c.unresolved {
		for _, u := range names.after {
			targets := c.lookup(u.in, u.name, everything)
			if targets == nil {
				msg := fmt.Sprintf("after %q: no step or block has this name", u.name)
				if suggestion, ok := suggestName(u.name, slices.Collect(maps.Keys(c.names(c.root, everything)))); ok {
					msg += fmt.Sprintf("; Did you mean %q?", suggestion)
				}
				c.diag("EUS1305", eusocia.SeverityError, msg, u.span)
			}
			for _, target := range targets {
				strict = append(strict, newLink(names, eusocia.EdgeRequiresSuccess, u, target))
				if _, contradiction := c.pipePairs[u.to+"\x00"+target]; contradiction {
					c.diag("EUS1303", eusocia.SeverityError, contradictoryMsg(u.to, target), u.span)
				}
			}
		}
		for _, u := range names.values {
			target := c.lookupStep(u.in, u.name)
			if target == "" || u.forList && !c.places[target].step {
				continue
			}
			l := newLink(names, eusocia.EdgeData, u, target)
			strict = append(strict, l)
			alternatives(names, l, c.lookup(u.in, u.name, aStep))
		}
		for _, u := range names.loose {
			ids := c.lookup(u.in, u.name, aStep)
			if len(ids) > 0 && ids[0] == u.to {
				own = append(own, func() []*link {
					return g.ownName(u, func(id string) *link { return newLink(names, eusocia.EdgeMention, u, id) })
				})
			} else if len(ids) > 0 && c.places[ids[0]].step {
				l := newLink(names, eusocia.EdgeMention, u, ids[0])
				loose = append(loose, l)
				alternatives(names, l, ids)
			}
		}
		for _, u := range names.end {
			var links []*link
			for _, id := range c.lookup(u.in, u.name, aStep) {
				links = append(links, newLink(names, eusocia.EdgeData, u, id))
			}
			if len(links) > 1 {
				values = append(values, links)
			}
		}
		for _, v := range names.captured {
			if here := c.lookupStep(v.readIn, v.name); here != "" && here != c.lookupStep(v.in, v.name) {
				c.diag("EUS1305", eusocia.SeverityError,
					fmt.Sprintf("%s uses the step %q from where it is written, but another step has that name here: rename one of them", v.via, v.name), v.span)
			}
		}
	}
	c.unresolved = nil

	for _, l := range strict {
		g.addEdge(l.in, l.Edge)
	}
	for _, l := range strict {
		if g.cross(l, true) {
			g.hold(l)
		} else if common, _, _ := g.meet(l.From.Node, l.To.Node); common == nil {
			l.holds = true // left to the check for cycles
		} else if l.Kind == eusocia.EdgeData {
			l.in.Edges = slices.DeleteFunc(l.in.Edges, func(e eusocia.Edge) bool { return keyOf(e) == keyOf(l.Edge) })
			delete(g.edges, l.in)
			delete(g.order, l.in.ID)
		}
	}
	g.addAll(loose)
	for _, find := range own {
		// Without a read, the name means the step itself.
		if links := find(); len(links) > 1 || links[0].From.Node != links[0].To.Node {
			values = append(values, links)
		}
	}
	read := map[edgeKey]bool{}
	for _, links := range values {
		if !slices.ContainsFunc(links, func(l *link) bool { return !l.holds }) {
			continue
		}
		for _, l := range links {
			if key := (edgeKey{from: l.From, to: l.To}); !read[key] {
				read[key] = true
				l.in.Reads = append(l.in.Reads, l.Edge)
			}
		}
	}
}

func (g *graph) hold(links ...*link) {
	for _, l := range links {
		l.holds = true
	}
	g.held = append(g.held, links...)
}

// addAll adds the links that can hold together with all that hold already.
func (g *graph) addAll(links []*link) {
	if len(links) == 0 || g.add(links) || len(links) == 1 {
		return
	}
	half := len(links) / 2
	g.addAll(links[:half])
	g.addAll(links[half:])
}

// add adds all of the links, or none if one of them cannot hold or keeps
// another one from holding.
func (g *graph) add(links []*link) bool {
	before := map[*eusocia.Region]int{}
	for _, l := range links {
		common, _, _ := g.meet(l.From.Node, l.To.Node)
		if common == nil {
			return false
		}
		before[l.in], before[common] = len(l.in.Edges), len(common.Edges)
	}
	holds := func() bool {
		for _, l := range links {
			g.addEdge(l.in, l.Edge)
		}
		for _, l := range links {
			if !g.cross(l, false) {
				return false
			}
		}
		for r := range before {
			if barrier.Cycle(r) != nil {
				return false
			}
		}
		// A step that waits for more can start later than a block that needs it.
		for _, l := range g.held {
			common, _, _ := g.meet(l.From.Node, l.To.Node)
			if _, changed := before[common]; changed && common.Kind != eusocia.RegionParallel && !g.cross(l, false) {
				return false
			}
		}
		return true
	}
	if holds() {
		g.hold(links...)
		return true
	}
	for r, n := range before {
		g.undo(r, n)
	}
	return false
}

// ownName finds the steps that a step can mean with its own name in a string:
// first one of that name that stands directly in a block around it, then those
// in other blocks if they run before it anyway, and at last the step itself in
// the round before. The same step in another item or another use of the template
// does not count.
func (g *graph) ownName(u nameUse, newLink func(id string) *link) []*link {
	var links []*link
	runsBefore := g.before(u.to)
	// use adds the step id, and reports whether it is sure to have a value.
	use := func(id string, wait bool) bool {
		p := g.c.places[id]
		if !p.step || p.written == g.c.places[u.to].written || slices.ContainsFunc(links, func(l *link) bool { return l.From.Node == id }) {
			return false
		}
		l := newLink(id)
		if common, _, _ := g.meet(id, u.to); !runsBefore(id) && (!wait || common.Kind == eusocia.RegionRace || !g.add([]*link{l})) {
			return false
		}
		links = append(links, l)
		return !g.canBeSkipped(id, u.to)
	}
	for s := u.in; s != nil; s = s.outer {
		if id, ok := s.labels[u.name]; ok && use(id, true) {
			return links
		}
	}
	for s := u.in; s != nil; s = s.outer {
		for _, id := range g.c.names(s, aStep)[u.name] {
			if use(id, false) {
				return links
			}
		}
	}
	return append(links, newLink(u.to))
}

// before returns a function that reports whether a step has to be done before
// the step to starts, given the edges and the order of the blocks.
func (g *graph) before(to string) func(id string) bool {
	waitsFor := map[*eusocia.Region]map[string]bool{}
	return func(id string) bool {
		common, from, at := g.meet(id, to)
		if common == nil || common.Kind == eusocia.RegionRace {
			return false
		}
		if common.Kind != eusocia.RegionParallel && g.position(common, from) < g.position(common, at) {
			return true
		}
		if waitsFor[common] == nil {
			sources := map[string][]string{}
			for _, e := range common.Edges {
				part := g.part(common, e.To.Node)
				sources[part] = append(sources[part], g.part(common, e.From.Node))
			}
			seen := map[string]bool{}
			for next := []string{at}; len(next) > 0; next = next[1:] {
				for _, source := range sources[next[0]] {
					if !seen[source] {
						seen[source] = true
						next = append(next, source)
					}
				}
			}
			waitsFor[common] = seen
		}
		return waitsFor[common][from]
	}
}

// part returns the step or block of r that id is or belongs to.
func (g *graph) part(r *eusocia.Region, id string) string {
	for {
		p, ok := g.c.places[id]
		if !ok || p.in == r {
			return id
		}
		id = p.in.ID
	}
}

// canBeSkipped reports whether the step id may not run although the step or
// block to, which uses its value, does.
func (g *graph) canBeSkipped(id, to string) bool {
	common, _, _ := g.meet(id, to)
	for common != nil {
		p := g.c.places[id]
		if p.when {
			return true
		}
		if p.in == common {
			break
		}
		id = p.in.ID
	}
	return false
}

// meet returns the innermost region around both a and b, and the steps or
// blocks of it that hold them. If one holds the other, it returns nil.
func (g *graph) meet(a, b string) (common *eusocia.Region, inA, inB string) {
	holds := map[string]string{} // region ID to the part of it that holds a
	for id := a; ; {
		p, ok := g.c.places[id]
		if !ok {
			break
		}
		holds[p.in.ID] = id
		id = p.in.ID
	}
	for id := b; ; {
		p, ok := g.c.places[id]
		if !ok {
			return nil, "", ""
		}
		if part, ok := holds[p.in.ID]; ok {
			if part == id {
				return nil, "", ""
			}
			return p.in, part, id
		}
		id = p.in.ID
	}
}

// cross makes a dependency hold that leads from one block into another. The
// edge between the steps alone would not: a block only knows its own parts, so
// the block around the step has to wait. It returns false, and says why if
// asked to, when the dependency cannot hold.
func (g *graph) cross(l *link, report bool) bool {
	e := l.Edge
	severity := eusocia.SeverityWarning
	if e.Kind == eusocia.EdgeRequiresSuccess {
		severity = eusocia.SeverityError
	}
	refuse := func(why string) {
		if report {
			g.c.diag("EUS1302", severity, fmt.Sprintf("%q cannot wait for %q: %s", shortName(e.To.Node), l.name, why), l.span)
		}
	}
	common, from, to := g.meet(e.From.Node, e.To.Node)
	switch {
	case common == nil:
		if severity == eusocia.SeverityError && e.From.Node != e.To.Node {
			refuse("one is inside the other")
		}
		return false
	case common.Kind == eusocia.RegionRace:
		refuse("the parts of a race start together")
		return true
	case to == e.To.Node:
		return true
	case common.Kind == eusocia.RegionParallel:
		e.To.Node = to
		g.addEdge(common, e)
		return true
	case g.position(common, from) < g.position(common, to):
		return true
	}
	// Within a loop, a value is the one from the round before.
	if severity == eusocia.SeverityError || !g.inLoop(common) {
		refuse(fmt.Sprintf("%q runs before %q, because blocks next to each other run in the order they are written", shortName(to), shortName(from)))
	}
	return false
}

func (g *graph) inLoop(r *eusocia.Region) bool {
	for {
		if r.Kind == eusocia.RegionLoop {
			return true
		}
		p, ok := g.c.places[r.ID]
		if !ok {
			return false
		}
		r = p.in
	}
}

func (g *graph) position(r *eusocia.Region, id string) int {
	order, ok := g.order[r.ID]
	if !ok || order.edges != len(r.Edges) {
		order = blockOrder{len(r.Edges), map[string]int{}}
		for i, group := range barrier.Groups(r) {
			for _, id := range group {
				order.at[id] = i
			}
		}
		g.order[r.ID] = order
	}
	return order.at[id]
}

func shortName(id string) string { return id[strings.LastIndexByte(id, '.')+1:] }

var stepOutputInString = regexp.MustCompile(`\$\{\s*([A-Za-z_][A-Za-z0-9_-]*)\.([A-Za-z_][A-Za-z0-9_.-]*)\s*\}`)

// collectNames notes what the settings of a step or block refer to.
func (c *compiler) collectNames(bctx *bodyCtx, lowered []loweredPair, toID string, isGate bool) {
	for _, lp := range lowered {
		c.collectValues(bctx, lp.expr, toID, lp.pair.span)
		if isGate && strings.HasPrefix(lp.pair.name, "require") {
			for _, name := range stringNamesFromAST(lp.pair.value) {
				base, port, _ := strings.Cut(name, ".")
				bctx.names.loose = append(bctx.names.loose, nameUse{in: bctx.scope, name: base, port: port, to: toID, span: lp.pair.span})
			}
		}
		c.collectCaptured(bctx, lp.pair.value, bctx.scope, "", toID, lp.pair.span, 0)
	}
}

// collectListSource notes the values that the list listID is read from.
func (c *compiler) collectListSource(bctx *bodyCtx, expr eusocia.Expr, listID string, span eusocia.Span) {
	n := len(bctx.names.values)
	c.collectValues(bctx, expr, listID, span)
	for i := n; i < len(bctx.names.values); i++ {
		bctx.names.values[i].forList = true
	}
}

// collectEnds notes the values that decide how the region of bctx ends.
func (c *compiler) collectEnds(bctx *bodyCtx, span eusocia.Span) {
	for _, expr := range []*eusocia.Expr{bctx.reg.ExitCond, bctx.reg.Yield} {
		if expr != nil {
			c.collectEnd(bctx, *expr, span)
		}
	}
}

// collectEnd notes the values used where the region of bctx ends.
func (c *compiler) collectEnd(bctx *bodyCtx, expr eusocia.Expr, span eusocia.Span) {
	end := *bctx
	end.names = &regionNames{}
	c.collectValues(&end, expr, barrier.End(bctx.reg.ID), span)
	bctx.names.end = append(append(bctx.names.end, end.names.values...), end.names.loose...)
}

// collectValues notes every `label.port` in expr, also in its strings.
func (c *compiler) collectValues(bctx *bodyCtx, expr eusocia.Expr, toID string, span eusocia.Span) {
	if expr.Kind == eusocia.ExprPort {
		base, _, _ := strings.Cut(expr.Ident, ".")
		if base != "" {
			bctx.names.values = append(bctx.names.values, nameUse{in: bctx.scope, name: base, port: expr.Port, to: toID, span: span})
		}
	}
	if expr.Literal != nil {
		for _, m := range stepOutputInString.FindAllStringSubmatch(expr.Literal.String, -1) {
			if _, param := c.b.paramMap[m[1]]; !param {
				port, _, _ := strings.Cut(m[2], ".")
				bctx.names.loose = append(bctx.names.loose, nameUse{in: bctx.scope, name: m[1], port: port, to: toID, span: span})
			}
		}
	}
	if expr.Left != nil {
		c.collectValues(bctx, *expr.Left, toID, span)
	}
	if expr.Right != nil {
		c.collectValues(bctx, *expr.Right, toID, span)
	}
	for _, a := range expr.Args {
		c.collectValues(bctx, a, toID, span)
	}
	for _, el := range expr.List {
		c.collectValues(bctx, el, toID, span)
	}
	for _, k := range slices.Sorted(maps.Keys(expr.Record)) {
		c.collectValues(bctx, expr.Record[k], toID, span)
	}
}

// collectCaptured notes the step names in values that come from a let or a
// template argument. written is where the value stands.
func (c *compiler) collectCaptured(bctx *bodyCtx, e ast.Expr, written *scope, via, toID string, span eusocia.Span, depth int) {
	if depth > 64 {
		return
	}
	note := func(name string) {
		if written != bctx.scope {
			bctx.names.captured = append(bctx.names.captured, captured{nameUse{in: written, name: name, to: toID, span: span}, bctx.scope, via})
		}
	}
	visit := func(e ast.Expr) { c.collectCaptured(bctx, e, written, via, toID, span, depth+1) }
	// follow looks into the value that a name has here.
	follow := func(path []string) (found bool) {
		value, from := bctx.env[path[0]], bctx.definedIn[path[0]]
		if len(path) > 1 {
			value = knownField(path, bctx.env)
		}
		if value != nil && from != nil {
			c.collectCaptured(bctx, value, from, path[0], toID, span, depth+1)
		}
		return value != nil
	}
	switch v := e.(type) {
	case *ast.IdentExpr:
		if _, settled := c.settled[v]; (settled || !follow(v.Parts)) && len(v.Parts) > 1 {
			note(v.Parts[0])
		}
	case *ast.LiteralExpr:
		text := v.Raw
		val, settled := c.settled[v]
		if settled {
			text = val.String + val.Command
		}
		for _, m := range nameInString.FindAllStringSubmatch(text, -1) {
			if path := strings.Split(m[1], "."); (settled || !follow(path)) && len(path) > 1 {
				note(path[0])
			}
		}
	case *ast.CallExpr:
		for _, a := range v.Args {
			visit(a.Value)
		}
	case *ast.ListExpr:
		for _, el := range v.Elements {
			visit(el)
		}
	case *ast.RecordExpr:
		for _, f := range v.Fields {
			visit(f.Value)
		}
	case *ast.UnaryExpr:
		visit(v.Right)
	case *ast.BinaryExpr:
		visit(v.Left)
		visit(v.Right)
	}
}
