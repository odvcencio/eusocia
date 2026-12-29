package ledger

import (
	"slices"
	"testing"
)

func TestSplit(t *testing.T) {
	for _, tc := range []struct {
		total, n int
		want     []int
	}{
		{0, 2, []int{0, 0}},
		{1, 3, []int{1, 0, 0}},
		{100, 3, []int{34, 33, 33}},
	} {
		got, err := Split(tc.total, tc.n)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("Split(%d, %d) = %v, %v; want %v", tc.total, tc.n, got, err, tc.want)
		}
	}
	if _, err := Split(100, 0); err == nil {
		t.Error("Split into 0 parts succeeded")
	}
}
