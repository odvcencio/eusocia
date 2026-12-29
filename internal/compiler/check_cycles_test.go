package compiler

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"sort"
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
)

func dependency(from, to string, pos int) eusocia.Edge {
	return eusocia.Edge{
		From:   eusocia.Endpoint{Node: from},
		To:     eusocia.Endpoint{Node: to},
		Kind:   eusocia.EdgeMention,
		Origin: eusocia.Origin{File: "graph.eus", StartLine: uint32(pos), StartCol: 3, EndLine: uint32(pos), EndCol: 11},
	}
}

func TestCycleDiagnosticsMatchReference(t *testing.T) {
	check := func(edges []eusocia.Edge) {
		t.Helper()
		var want []eusocia.Diagnostic
		for _, c := range referenceCycles(edges) {
			want = append(want, eusocia.Diagnostic{
				Code: "EUS1302", Severity: eusocia.SeverityError, Primary: c.span,
				Message: "dependency cycle: " + strings.Join(c.path, " -> "),
			})
		}
		v := validator{edges: edges}
		v.checkCyclesAndOrdering(&eusocia.Region{Kind: eusocia.RegionGraph})
		if !reflect.DeepEqual(v.diags, want) {
			t.Fatalf("edges %v: got %+v, want %+v", edges, v.diags, want)
		}
	}
	check(nil)
	check([]eusocia.Edge{
		dependency("z", "a", 1), dependency("a", "z", 2), dependency("a", "z", 3),
		dependency("a!", "a!", 4), dependency("", "z", 5), dependency("a", "", 6),
		dependency("b", "c", 7), dependency("b", "b", 8), dependency("c", "b", 9),
	})
	// A partial IR can contain names with the path delimiter. Here both
	// joined sort keys are "a->a->b->a->a", so completion order matters.
	check([]eusocia.Edge{
		dependency("a", "a->b->a", 1), dependency("a->b->a", "a", 2),
		dependency("a->a", "b", 3), dependency("b", "a->a", 4), dependency("a", "b", 5),
	})
	// All directed graphs on three vertices, including every self-loop.
	for mask := 0; mask < 1<<9; mask++ {
		var edges []eusocia.Edge
		for i := 0; i < 9; i++ {
			if mask&(1<<i) != 0 {
				edges = append(edges, dependency(string(rune('a'+i/3)), string(rune('a'+i%3)), i+1))
			}
		}
		check(edges)
	}
	r := rand.New(rand.NewPCG(42, 7))
	names := []string{"", "a", "a!", "abc", "b", "c", "q", "d", "é", "h", "i", "k", "Ω", "l", "x"}
	for trial := 0; trial < 1000; trial++ {
		edges := make([]eusocia.Edge, r.IntN(64))
		for i := range edges {
			edges[i] = dependency(names[r.IntN(len(names))], names[r.IntN(len(names))], i+1)
		}
		check(edges)
	}
}

func BenchmarkDependencyCycles(b *testing.B) {
	for _, n := range []int{64, 4096} {
		edges := make([]eusocia.Edge, n)
		for i := range edges {
			edges[i] = dependency(fmt.Sprintf("step_%05d", i), fmt.Sprintf("step_%05d", (i+1)%n), i+1)
		}
		for _, want := range []int{0, 1} {
			graph := edges[:n-1+want]
			label := fmt.Sprintf("nodes=%d/cycles=%d", n, want)
			b.Run(label+"/reference", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if len(referenceCycles(graph)) != want {
						b.Fatal("unexpected cycle count")
					}
				}
			})
			b.Run(label+"/kuda", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					got, ok := findCycles(graph)
					if !ok || len(got) != want {
						b.Fatal("unexpected cycle count")
					}
				}
			})
		}
	}
}

// Retain the former Go traversal as an independent test oracle.
// referenceCycles returns one short witness cycle per cyclic strongly
// connected component of the edge graph.
func referenceCycles(edges []eusocia.Edge) []foundCycle {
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
		path := referenceWitness(sorted[0], inSCC, adjacency)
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

func referenceWitness(start string, inSCC map[string]bool, adjacency map[string][]string) []string {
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
