package local

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	eusocia "github.com/odvcencio/eusocia"
)

// results holds what steps have produced. Every item of a for_each has results
// of its own, so that items running side by side never see each other's values.
// What an item does not have is looked up in the results around it.
type results struct {
	parent *results
	// region is the list that the item belongs to. The steps in it have no
	// results but those in here: what is further out comes from other items.
	region string

	mu sync.Mutex
	// ports holds the outputs of each step by node ID. The inner maps are
	// replaced, never changed.
	ports  map[string]map[string]eusocia.Value
	status map[string]string
	// values holds the same outputs as "node" and "node.port", and the exports
	// of regions by name.
	values map[string]eusocia.Value
	cells  map[string]cellInUse
}

type cellInUse struct {
	eusocia.CellInstance
	image string
}

func newResults(parent *results, region string) *results {
	return &results{
		parent: parent,
		region: region,
		ports:  map[string]map[string]eusocia.Value{},
		status: map[string]string{},
		values: map[string]eusocia.Value{},
		cells:  map[string]cellInUse{},
	}
}

type resultsKey struct{}

// ownResults gives an item of a region results of its own.
func (st *execState) ownResults(ctx context.Context, region string) (context.Context, *results) {
	own := newResults(st.results(ctx), region)
	return context.WithValue(ctx, resultsKey{}, own), own
}

// results returns the innermost results that cover ctx.
func (st *execState) results(ctx context.Context) *results {
	if ctx != nil {
		if r, ok := ctx.Value(resultsKey{}).(*results); ok {
			return r
		}
	}
	return st.rootResults
}

func (ec evalCtx) results() *results { return ec.st.results(ec.ctx) }

func (r *results) setStatus(nodeID, status string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status[nodeID] = status
}

func (r *results) store(nodeID string, ports map[string]eusocia.Value, status string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	own := make(map[string]eusocia.Value, len(ports))
	maps.Copy(own, ports)
	r.ports[nodeID] = own
	r.status[nodeID] = status
	r.values[nodeID] = eusocia.Value{Kind: eusocia.ValueMap, Map: maps.Clone(own)}
	for port, v := range own {
		r.values[nodeID+"."+port] = v
	}
}

func (r *results) setValue(name string, v eusocia.Value) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.values[name] = v
}

// forget drops the results of steps that do not count.
func (r *results) forget(nodeIDs []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, id := range nodeIDs {
		r.drop(id)
		r.status[id] = statusCanceled
	}
}

func (r *results) drop(id string) {
	for port := range r.ports[id] {
		delete(r.values, id+"."+port)
	}
	delete(r.values, id)
	delete(r.ports, id)
}

// add takes over the results of an item that has ended, replacing those of
// earlier items.
func (r *results) add(item *results) {
	item.mu.Lock()
	defer item.mu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	for id := range item.status {
		if _, ok := item.ports[id]; !ok {
			r.drop(id) // skipped in this item
		}
	}
	maps.Copy(r.ports, item.ports)
	maps.Copy(r.status, item.status)
	maps.Copy(r.values, item.values)
}

// lookup asks get for something about a step in the innermost results first.
func lookup[V any](r *results, id string, get func(*results) (V, bool)) (V, bool) {
	for ; r != nil; r = r.parent {
		r.mu.Lock()
		v, ok := get(r)
		r.mu.Unlock()
		if ok {
			return v, true
		}
		if r.region != "" && strings.HasPrefix(id, r.region+".") {
			break
		}
	}
	var none V
	return none, false
}

func (r *results) statusOf(nodeID string) (string, bool) {
	return lookup(r, nodeID, func(r *results) (string, bool) { s, ok := r.status[nodeID]; return s, ok })
}

func (r *results) value(name string) (eusocia.Value, bool) {
	return lookup(r, name, func(r *results) (eusocia.Value, bool) { v, ok := r.values[name]; return v, ok })
}

func (r *results) portsOf(nodeID string) (map[string]eusocia.Value, bool) {
	ports, ok := lookup(r, nodeID, func(r *results) (map[string]eusocia.Value, bool) { p, ok := r.ports[nodeID]; return p, ok })
	if !ok {
		return nil, false
	}
	out := make(map[string]eusocia.Value, len(ports))
	maps.Copy(out, ports)
	return out, true
}

func (r *results) port(nodeID, port string) (eusocia.Value, bool) {
	ports, _ := lookup(r, nodeID, func(r *results) (map[string]eusocia.Value, bool) { p, ok := r.ports[nodeID]; return p, ok })
	v, ok := ports[port]
	return v, ok
}

// each calls visit with the outputs of every step, innermost results first. The
// maps must not be changed.
func (r *results) each(visit func(id string, ports map[string]eusocia.Value)) {
	seen := map[string]bool{}
	var owned []string
	for ; r != nil; r = r.parent {
		r.mu.Lock()
		steps := maps.Clone(r.ports)
		r.mu.Unlock()
		for id, ports := range steps {
			if seen[id] || slices.ContainsFunc(owned, func(prefix string) bool { return strings.HasPrefix(id, prefix) }) {
				continue
			}
			seen[id] = true
			visit(id, ports)
		}
		if r.region != "" {
			owned = append(owned, r.region+".")
		}
	}
}

// anyPort returns the named port of the first step, by ID, that has one.
func (r *results) anyPort(port string) (eusocia.Value, bool) {
	first, value := "", eusocia.Value{}
	r.each(func(id string, ports map[string]eusocia.Value) {
		if v, ok := ports[port]; ok && (first == "" || id < first) {
			first, value = id, v
		}
	})
	return value, first != ""
}

// all returns a copy of every step's outputs.
func (r *results) all() map[string]map[string]eusocia.Value {
	out := map[string]map[string]eusocia.Value{}
	r.each(func(id string, ports map[string]eusocia.Value) { out[id] = maps.Clone(ports) })
	return out
}

func (r *results) snapshot() map[string]eusocia.Value {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]eusocia.Value, len(r.values))
	maps.Copy(out, r.values)
	return out
}

// reported reports whether some step has the named output as true, and none has
// it as false.
func (r *results) reported(port string) bool {
	yes, no := false, false
	r.each(func(_ string, ports map[string]eusocia.Value) {
		if v, ok := ports[port]; ok {
			yes = yes || truthy(v)
			no = no || v.Kind == eusocia.ValueBool && !v.Bool
		}
	})
	return yes && !no
}

// --- cells ------------------------------------------------------------------

// useCell makes inst the cell of a node and of the steps nested in it. The cell
// it replaces, from an earlier round or attempt, is destroyed.
func (st *execState) useCell(ctx context.Context, nodeID, image string, inst eusocia.CellInstance) {
	r := st.results(ctx)
	r.mu.Lock()
	old := r.cells[nodeID]
	r.cells[nodeID] = cellInUse{CellInstance: inst, image: image}
	r.mu.Unlock()
	if image != "" {
		st.mu.Lock()
		if st.cellImage == "" {
			st.cellImage = image
		}
		st.mu.Unlock()
	}
	st.destroyCells(old)
}

// cellFor returns the cell of a node: its own, or that of the closest node
// around it.
func (r *results) cellFor(nodeID string) cellInUse {
	var best cellInUse
	longest := -1
	for ; r != nil; r = r.parent {
		r.mu.Lock()
		for id, cell := range r.cells {
			if len(id) > longest && (nodeID == id || strings.HasPrefix(nodeID, id+".")) {
				longest, best = len(id), cell
			}
		}
		r.mu.Unlock()
	}
	return best
}

// closeCells destroys the cells that belong to r. Nothing may still use them.
func (st *execState) closeCells(r *results) {
	r.mu.Lock()
	cells := slices.Collect(maps.Values(r.cells))
	clear(r.cells)
	r.mu.Unlock()
	st.destroyCells(cells...)
}

func (st *execState) destroyCells(cells ...cellInUse) {
	var errs []error
	for _, cell := range cells {
		if cell.CellInstance != nil {
			errs = append(errs, cell.Destroy(context.Background()))
		}
	}
	if err := errors.Join(errs...); err != nil {
		st.noteInfra(fmt.Errorf("local-shell: cell destroy: %w", err))
	}
}
