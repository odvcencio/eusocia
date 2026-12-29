package ledger

import (
	"slices"
	"testing"
)

func TestRefund(t *testing.T) {
	got := Refund(100, []int{300, 100})
	if !slices.Equal(got, []int{75, 25}) {
		t.Errorf("got %v", got)
	}
}
