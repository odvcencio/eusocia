// Package barrier defines the implicit order shared by the planner and runner.
package barrier

import (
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
	ids := make(map[string]int, n+m)
	for i := range r.Nodes {
		ids[r.Nodes[i].ID] = i
	}
	for i := range r.Children {
		ids[r.Children[i].ID] = n + i
	}
	// A reference to a descendant crosses its whole child region here.
	index := func(id string) int {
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
