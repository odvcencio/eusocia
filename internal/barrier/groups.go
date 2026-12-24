// Package barrier defines the implicit order shared by the planner and runner.
package barrier

import (
	"slices"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
)

// Groups returns ordered sets of direct node and child region IDs. Nodes
// with no child prerequisites keep their original position before the first
// child. A node after a child belongs in the gap immediately following it.
// Explicit edges within and between groups still apply, including cycles.
func Groups(r *eusocia.Region) [][]string {
	if r.Kind == eusocia.RegionParallel || r.Kind == eusocia.RegionRace || len(r.Children) == 0 {
		return nil
	}
	n := len(r.Nodes)
	m := len(r.Children)
	index := parts(r)
	var edges [][2]int
	for _, e := range r.Edges {
		from, to := index(e.From.Node), index(e.To.Node)
		if from >= 0 && to >= 0 && to < n {
			edges = append(edges, [2]int{from, to})
		}
	}
	slots := assign(n, m, edges)
	groups := make([][]string, 2*m+1)
	for i, k := range slots {
		groups[2*k] = append(groups[2*k], r.Nodes[i].ID)
	}
	for i := range r.Children {
		groups[2*i+1] = []string{r.Children[i].ID}
	}
	return groups
}

// End is the place in a region where its steps are done: there it is decided
// whether a loop goes on, and what the region yields.
func End(regionID string) string { return regionID + ".<end>" }

// parts returns a function that finds the direct node or child region that an
// ID belongs to, counting the nodes first. A reference to a descendant means
// its whole child region.
func parts(r *eusocia.Region) func(id string) int {
	n := len(r.Nodes)
	ids := make(map[string]int, n+len(r.Children))
	for i := range r.Nodes {
		ids[r.Nodes[i].ID] = i
	}
	for i := range r.Children {
		ids[r.Children[i].ID] = n + i
	}
	return func(id string) int {
		for id != "" {
			if i, ok := ids[id]; ok {
				return i
			}
			dot := strings.LastIndexByte(id, '.')
			if dot < 0 {
				break
			}
			id = id[:dot]
		}
		return -1
	}
}

// Cycle returns the IDs of nodes and child regions of r that wait for each
// other, given its edges and the order of its groups, or nil if there are none.
func Cycle(r *eusocia.Region) []string {
	index := parts(r)
	groups := Groups(r)
	// A joint after each group stands for "all of this group are done".
	total := len(r.Nodes) + len(r.Children)
	next := make([][]int, total+len(groups))
	waits := make([]int, len(next))
	add := func(from, to int) {
		if from >= 0 && to >= 0 && from != to {
			next[from] = append(next[from], to)
			waits[to]++
		}
	}
	for g, group := range groups {
		for _, id := range group {
			if g > 0 {
				add(total+g-1, index(id))
			}
			add(index(id), total+g)
		}
		if g > 0 {
			add(total+g-1, total+g)
		}
	}
	for _, e := range r.Edges {
		add(index(e.From.Node), index(e.To.Node))
	}
	var done []int
	for i, w := range waits {
		if w == 0 {
			done = append(done, i)
		}
	}
	for i := 0; i < len(done); i++ {
		for _, to := range next[done[i]] {
			if waits[to]--; waits[to] == 0 {
				done = append(done, to)
			}
		}
	}
	if len(done) == len(next) {
		return nil
	}
	// Everything left waits for something left. Walk back until it repeats.
	before := make([]int, len(next))
	for from, tos := range next {
		if waits[from] > 0 {
			for _, to := range tos {
				before[to] = from
			}
		}
	}
	at := 0
	for waits[at] == 0 {
		at++
	}
	for range next {
		at = before[at]
	}
	var ids []string
	for start := at; ; {
		switch {
		case at < len(r.Nodes):
			ids = append(ids, r.Nodes[at].ID)
		case at < total:
			ids = append(ids, r.Children[at-len(r.Nodes)].ID)
		}
		if at = before[at]; at == start {
			break
		}
	}
	slices.Reverse(ids)
	return ids
}
