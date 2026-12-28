package local

import (
	"context"
	"testing"
)

func TestInstanceID(t *testing.T) {
	bg := context.Background()
	row := iterationScope(bg, "p.for_row", 3)
	for _, tc := range []struct {
		name string
		ctx  context.Context
		id   string
		want string
	}{
		{"outside any repetition", bg, "p.build", "p.build"},
		{"one level", row, "p.for_row.work", "p.for_row[3].work"},
		{"nested", iterationScope(row, "p.for_row.l", 0), "p.for_row.l.body", "p.for_row[3].l[0].body"},
		{"nested region", row, "p.for_row.for_col", "p.for_row[3].for_col"},
		{"first attempt", retryScope(bg, "p.s", 0), "p.s.work", "p.s.work"},
		{"second attempt", retryScope(bg, "p.s", 1), "p.s.work", "p.s~2.work"},
		{"retried loop", iterationScope(retryScope(bg, "p.l", 1), "p.l", 4), "p.l.body", "p.l~2[4].body"},
		{"similar region name", row, "p.for_row_2.work", "p.for_row_2.work@p.for_row[3]"},
		{"foreign ID", iterationScope(row, "inner", 1), "work", "work@p.for_row[3]@inner[1]"},
	} {
		if got := instanceID(tc.ctx, tc.id); got != tc.want {
			t.Errorf("%s: instanceID(%q) = %q, want %q", tc.name, tc.id, got, tc.want)
		}
	}
}
