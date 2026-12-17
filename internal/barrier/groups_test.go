package barrier

import (
	"math/rand"
	"slices"
	"testing"
)

// The slow relaxation is an independent oracle for small graphs. Even a
// cycle can be assigned lower bounds. The scheduler must still reject it.
func TestAssignments(t *testing.T) {
	check := func(n, m int, edges [][2]int) {
		t.Helper()
		want := make([]int, n)
		for pass := 0; pass < n; pass++ {
			for _, e := range edges {
				src, dst := e[0], e[1]
				k := src - n + 1
				if src < n {
					k = want[src]
				}
				want[dst] = max(want[dst], k)
			}
		}
		got := assign(n, m, slices.Clone(edges))
		if !slices.Equal(got, want) {
			t.Fatalf("slots n=%d m=%d edges=%v: got %v, want %v", n, m, edges, got, want)
		}
	}
	check(0, 1, nil)
	check(1, 1, [][2]int{{1, 0}})
	check(4, 2, [][2]int{{1, 2}, {4, 1}, {5, 1}, {2, 1}})
	rng := rand.New(rand.NewSource(42))
	for range 500 {
		n, m := 1+rng.Intn(12), rng.Intn(5)
		edges := make([][2]int, rng.Intn(3*n))
		for j := range edges {
			edges[j] = [2]int{rng.Intn(n + m), rng.Intn(n)}
		}
		check(n, m, edges)
	}
}

func TestReverseChain(t *testing.T) {
	const n = 25000
	edges := make([][2]int, n)
	for i := range edges {
		edges[i] = [2]int{i + 1, i}
	}
	got := assign(n, 1, edges)
	if len(got) != n || got[0] != 1 || got[n-1] != 1 {
		t.Error("incomplete propagation down long chain")
	}
}
