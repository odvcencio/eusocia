package local

import (
	"slices"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
)

// nameIndex finds the step that a name means in the plan. The compiler has
// settled that already wherever there is more than one answer, and left it in
// the edges and reads.
type nameIndex struct {
	steps map[string][]string // step IDs by their last segment
	order map[string]int      // the order of the steps in the plan
	uses  map[string][]string // the steps that a place takes values from
	after map[string][]string // the steps that a place only waits for
}

func newNameIndex(ir *eusocia.IR) nameIndex {
	x := nameIndex{steps: map[string][]string{}, order: map[string]int{}, uses: map[string][]string{}, after: map[string][]string{}}
	if ir == nil {
		return x
	}
	var reads, edges []eusocia.Edge
	blocks := map[string]bool{}
	var walk func(r *eusocia.Region)
	walk = func(r *eusocia.Region) {
		blocks[r.ID] = true
		for i := range r.Nodes {
			id := r.Nodes[i].ID
			x.steps[lastSegment(id)] = append(x.steps[lastSegment(id)], id)
			x.order[id] = len(x.order)
		}
		reads = append(reads, r.Reads...)
		edges = append(edges, r.Edges...)
		for i := range r.Children {
			walk(&r.Children[i])
		}
	}
	walk(&ir.Root)
	for _, e := range slices.Concat(reads, edges) {
		to := x.after
		if e.Kind == eusocia.EdgeData || e.Kind == eusocia.EdgeMention {
			to = x.uses
		}
		if !blocks[e.From.Node] {
			to[e.To.Node] = append(to[e.To.Node], e.From.Node)
		}
	}
	return x
}

func lastSegment(id string) string { return id[strings.LastIndexByte(id, '.')+1:] }

func hasName(id, name string) bool { return id == name || strings.HasSuffix(id, "."+name) }

// find returns the step that name means at a place in the plan, and after it
// those that take its place if it is skipped. If the plan does not say, they are
// the nearest ones.
func (x nameIndex) find(name, place string) []string {
	var found []string
	for _, id := range x.uses[place] {
		if hasName(id, name) && !slices.Contains(found, id) {
			found = append(found, id)
		}
	}
	if len(found) > 0 {
		// Some may be missing if only a part of the plan runs. If all are, there
		// is no value.
		if here := slices.DeleteFunc(slices.Clone(found), x.missing); len(here) > 0 {
			return here
		}
		return found
	}
	for _, id := range x.after[place] {
		if !hasName(id, name) {
			continue
		}
		// A place that waits for a whole list means its last item.
		i := slices.IndexFunc(found, func(other string) bool { return id == other || sameList(id, other) })
		if i < 0 {
			found = append(found, id)
		} else if x.order[id] > x.order[found[i]] {
			found[i] = id
		}
	}
	if len(found) > 0 {
		return found
	}
	most := -1
	for _, id := range x.steps[lastSegment(name)] {
		if !hasName(id, name) || strings.HasPrefix(id, place+".") {
			continue
		}
		shared := sharedSegments(id, place)
		if shared > most {
			found, most = nil, shared
		}
		if shared == most {
			found = append(found, id)
		}
	}
	if len(found) == 0 {
		return nil
	}
	first := found[0]
	for _, id := range found[1:] {
		if x.before(id, first) {
			first = id
		}
	}
	return append([]string{first}, slices.DeleteFunc(found, func(id string) bool { return id == first || sameList(id, first) })...)
}

func (x nameIndex) missing(id string) bool {
	_, ok := x.order[id]
	return !ok
}

// before reports whether a name means a rather than b, both equally near: the
// one that is less deep in blocks, the last item of a list, or the first step
// in the plan.
func (x nameIndex) before(a, b string) bool {
	if x, y := strings.Count(a, "."), strings.Count(b, "."); x != y {
		return x < y
	}
	if sameList(a, b) {
		return x.order[a] > x.order[b]
	}
	return x.order[a] < x.order[b]
}

// sameList reports whether a and b belong to different items of one list.
func sameList(a, b string) bool {
	for a != "" && b != "" {
		var x, y string
		x, a, _ = strings.Cut(a, ".")
		y, b, _ = strings.Cut(b, ".")
		if x != y {
			listX, _, itemX := strings.Cut(x, "[")
			listY, _, itemY := strings.Cut(y, "[")
			return itemX && itemY && listX == listY
		}
	}
	return false
}

func sharedSegments(a, b string) int {
	n := 0
	for a != "" && b != "" {
		var x, y string
		x, a, _ = strings.Cut(a, ".")
		y, b, _ = strings.Cut(b, ".")
		if x != y {
			break
		}
		n++
	}
	return n
}

// step returns the step that name means here, or "" if there is none.
func (ec evalCtx) step(name string) string {
	ids := ec.st.names.find(name, ec.nodeID)
	for _, id := range ids {
		if status, _ := ec.results().statusOf(id); status != statusSkipped {
			return id
		}
	}
	if len(ids) == 0 {
		return ""
	}
	return ids[0]
}

// findPort returns the named output of the step that label means here.
func (ec evalCtx) findPort(label, port string) (eusocia.Value, bool) {
	return ec.results().port(ec.step(label), port)
}

// satisfied reports whether a requirement of a gate is met. A step has to have
// succeeded, and "step.output" has to be true. Any other name is an output that
// some step has to report as true, and none as false.
func (ec evalCtx) satisfied(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	r := ec.results()
	step, port, isOutput := strings.Cut(name, ".")
	if isOutput {
		if v, ok := r.value(name); ok {
			return truthy(v)
		}
	}
	if id := ec.step(step); id != "" {
		if !isOutput {
			if status, _ := r.statusOf(id); status != statusOK {
				return false
			}
			port = "ok"
		}
		v, ok := r.port(id, port)
		return truthy(v) || !ok && !isOutput
	}
	if isOutput {
		name = port
	}
	if v, ok := r.value(name); ok {
		return truthy(v)
	}
	return r.reported(name)
}
