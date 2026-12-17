package dataset

import (
	eusocia "github.com/odvcencio/eusocia"
	"testing"
)

func TestPartitions(t *testing.T) {
	row := func(v eusocia.Value) eusocia.Value {
		return eusocia.Value{Kind: eusocia.ValueMap, Map: map[string]eusocia.Value{"id": v}}
	}
	a := row(eusocia.Value{Kind: eusocia.ValueString, String: "1"})
	b := row(eusocia.Value{Kind: eusocia.ValueInt, Int: 1})
	rows := []eusocia.Value{a, b, a}
	g, e := GroupBy(rows, "id")
	if e != nil || len(g) != 2 || g[0].Map["count"].Int != 2 || g[1].Map["key"].Kind != eusocia.ValueInt {
		t.Fatalf("%+v %v", g, e)
	}
	for _, n := range []int64{0, -1} {
		if _, e := Batches(nil, n); e == nil {
			t.Fatal(n)
		}
	}
	if _, e := GroupBy(rows, "missing"); e == nil {
		t.Fatal("missing column")
	}
	for _, n := range []int64{1, 2, 3, 1 << 60} {
		batches, err := Batches(rows, n)
		if err != nil || len(batches) != int(1+2/n) {
			t.Fatal(n, err)
		}
		var seen int
		for i, batch := range batches {
			f := batch.Map
			if f["index"].Int != int64(i) || int64(len(f["rows"].List)) != f["count"].Int {
				t.Fatal(f)
			}
			for _, r := range f["rows"].List {
				if r.Map["id"].Kind != rows[seen].Map["id"].Kind {
					t.Fatal("reordered")
				}
				seen++
			}
		}
		if seen != len(rows) {
			t.Fatal("lost rows")
		}
	}
}
