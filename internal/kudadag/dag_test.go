package kudadag

import (
	"slices"
	"testing"
)

func TestCycleWitnesses(t *testing.T) {
	for _, tt := range []struct {
		name                    string
		offsets, targets, paths []uint64
	}{
		{"empty", []uint64{0}, nil, nil},
		{"isolated", []uint64{0, 0, 0}, nil, nil},
		{"diamond", []uint64{0, 2, 3, 4, 4}, []uint64{1, 2, 3, 3}, nil},
		{"self loops", []uint64{0, 1, 2, 3}, []uint64{0, 1, 2}, []uint64{0, 0, 1, 1, 2, 2}},
		{"non-root minimum", []uint64{0, 1, 2, 3, 4}, []uint64{3, 2, 3, 1}, []uint64{1, 2, 3, 1}},
		{"duplicates", []uint64{0, 2, 3, 4, 6}, []uint64{1, 1, 0, 3, 2, 2}, []uint64{0, 1, 0, 2, 3, 2}},
		// Explore node 2 first, return to 1, then find the edge to 0.
		{"backtrack", []uint64{0, 1, 3, 4, 5}, []uint64{1, 2, 3, 1, 0}, []uint64{0, 1, 3, 0}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			n := len(tt.offsets) - 1
			work := make([]Visit, n)
			paths := make([]uint64, 2*n)
			for range 2 {
				got := PureGoCycleWitnesses(tt.offsets, tt.targets, work, paths)
				if got != int64(len(tt.paths)) || !slices.Equal(paths[:got], tt.paths) {
					t.Fatalf("used=%d paths=%v, want %v", got, paths, tt.paths)
				}
			}
		})
	}
}

func TestInvalidCycleInputsLeaveBuffersUntouched(t *testing.T) {
	for _, tt := range []struct {
		name             string
		offsets, targets []uint64
		work, paths      int
	}{
		{"no offsets", nil, nil, 2, 4},
		{"bad start", []uint64{1, 1}, []uint64{0}, 2, 4},
		{"unreachable edge", []uint64{0, 0}, []uint64{0}, 2, 4},
		{"row overflow", []uint64{0, ^uint64(0), 1}, []uint64{0}, 2, 4},
		{"decreasing row", []uint64{0, 2, 1, 2}, []uint64{0, 1}, 3, 6},
		{"unknown target", []uint64{0, 1, 2}, []uint64{1, 2}, 2, 4},
		{"unsorted", []uint64{0, 2, 2}, []uint64{1, 0}, 2, 4},
		{"short work", []uint64{0, 1, 2}, []uint64{1, 0}, 1, 4},
		{"short paths", []uint64{0, 1, 2}, []uint64{1, 0}, 2, 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			work := [3]Visit{{Index: 9}, {Stack: 12}, {Low: 4}}
			paths := [6]uint64{1, 2, 3, 4, 5, 6}
			oldWork, oldPaths := work, paths
			if got := PureGoCycleWitnesses(tt.offsets, tt.targets, work[:tt.work], paths[:tt.paths]); got != -1 || work != oldWork || paths != oldPaths {
				t.Fatalf("got %d, work=%v paths=%v", got, work, paths)
			}
		})
	}
}

func TestCycleWitnessesDeepGraph(t *testing.T) {
	const n = 100000
	offsets := make([]uint64, n+1)
	targets := make([]uint64, n)
	for i := range n {
		offsets[i] = uint64(i)
		targets[i] = uint64(i + 1)
	}
	work := make([]Visit, n)
	paths := make([]uint64, 2*n)
	offsets[n] = n - 1
	if used := PureGoCycleWitnesses(offsets, targets[:n-1], work, paths); used != 0 {
		t.Fatalf("linear chain: used %d", used)
	}
	offsets[n] = n
	targets[n-1] = 0
	if used := PureGoCycleWitnesses(offsets, targets, work, paths); used != n+1 || paths[n] != 0 || !slices.Equal(paths[:n], offsets[:n]) {
		t.Fatalf("closed chain: used %d", used)
	}
}

func TestCycleWitnessesNoAlloc(t *testing.T) {
	offsets := []uint64{0, 1, 2, 3}
	targets := []uint64{1, 2, 0}
	work := make([]Visit, 3)
	paths := make([]uint64, 6)
	if n := testing.AllocsPerRun(100, func() {
		if PureGoCycleWitnesses(offsets, targets, work, paths) != 4 {
			t.Fatal("missing witness")
		}
	}); n != 0 {
		t.Fatalf("allocated %v times per traversal", n)
	}
}
