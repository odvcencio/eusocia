package explain_test

import (
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/internal/explain"
)

func TestExplain_ExplicitSelfEdgeIsCycle(t *testing.T) {
	ir := &eusocia.IR{
		Version: eusocia.IRVersion,
		Root: eusocia.Region{
			ID:   "root",
			Kind: eusocia.RegionSeq,
			Nodes: []eusocia.Node{
				{ID: "a", Kind: eusocia.KindRef{Dialect: "core", Name: "run", Version: "v1"}},
			},
			Edges: []eusocia.Edge{
				{From: eusocia.Endpoint{Node: "a"}, To: eusocia.Endpoint{Node: "a"}},
			},
		},
	}

	_, err := explain.Explain(ir)
	if err == nil {
		t.Fatal("expected cycle error for explicit self-edge a -> a, got nil")
	}
	if !strings.Contains(err.Error(), "cycle detected") {
		t.Fatalf("expected cycle error, got: %v", err)
	}
}

func TestExplain_ScatterEnclosingRegionBindingEdgeSingleChild(t *testing.T) {
	ir := &eusocia.IR{
		Version: eusocia.IRVersion,
		Root: eusocia.Region{
			ID:   "root",
			Kind: eusocia.RegionSeq,
			Children: []eusocia.Region{
				{
					ID:       "root.package_sweep.for_target",
					Kind:     eusocia.RegionScatter,
					MaxBound: 8,
					Nodes: []eusocia.Node{
						{ID: "root.package_sweep.for_target.${target.id}", Kind: eusocia.KindRef{Dialect: "buckley", Name: "worker", Version: "v1"}},
					},
					Edges: []eusocia.Edge{
						{
							From: eusocia.Endpoint{Node: "root.package_sweep.for_target"},
							To:   eusocia.Endpoint{Node: "root.package_sweep.for_target.${target.id}"},
						},
					},
				},
			},
		},
	}

	rep, err := explain.Explain(ir)
	if err != nil {
		t.Fatalf("Explain failed on scatter enclosing-region binding edge: %v", err)
	}
	if len(rep.Waves) != 1 || len(rep.Waves[0].Nodes) != 1 || rep.Waves[0].Nodes[0] != "root.package_sweep.for_target.${target.id}" {
		t.Fatalf("unexpected waves: %+v", rep.Waves)
	}
}

func TestExplain_ScatterEnclosingRegionBindingEdgesTwoChildren(t *testing.T) {
	ir := &eusocia.IR{
		Version: eusocia.IRVersion,
		Root: eusocia.Region{
			ID:   "root",
			Kind: eusocia.RegionSeq,
			Children: []eusocia.Region{
				{
					ID:       "root.for_item",
					Kind:     eusocia.RegionScatter,
					MaxBound: 4,
					Nodes: []eusocia.Node{
						{ID: "w1", Kind: eusocia.KindRef{Dialect: "buckley", Name: "worker", Version: "v1"}},
						{ID: "w2", Kind: eusocia.KindRef{Dialect: "buckley", Name: "worker", Version: "v1"}},
					},
					Edges: []eusocia.Edge{
						{From: eusocia.Endpoint{Node: "root.for_item"}, To: eusocia.Endpoint{Node: "w1"}},
						{From: eusocia.Endpoint{Node: "root.for_item"}, To: eusocia.Endpoint{Node: "w2"}},
						{From: eusocia.Endpoint{Node: "w1"}, To: eusocia.Endpoint{Node: "w2"}},
					},
				},
			},
		},
	}

	rep, err := explain.Explain(ir)
	if err != nil {
		t.Fatalf("Explain failed on scatter enclosing-region binding edges: %v", err)
	}
	if len(rep.Waves) != 2 {
		t.Fatalf("got %d waves, want 2: %+v", len(rep.Waves), rep.Waves)
	}
	if len(rep.Waves[0].Nodes) != 1 || rep.Waves[0].Nodes[0] != "w1" {
		t.Fatalf("wave 0 = %v, want [w1]", rep.Waves[0].Nodes)
	}
	if len(rep.Waves[1].Nodes) != 1 || rep.Waves[1].Nodes[0] != "w2" {
		t.Fatalf("wave 1 = %v, want [w2]", rep.Waves[1].Nodes)
	}
}
