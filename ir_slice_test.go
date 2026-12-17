package eusocia

import (
	"testing"
)

func testDiamondIR() *IR {
	return &IR{
		Version: IRVersion,
		Metadata: Metadata{
			Name: "diamond",
		},
		Root: Region{
			ID:   "root",
			Kind: RegionGraph,
			Nodes: []Node{
				{ID: "ingest", Label: "ingest", Kind: KindRef{Dialect: "core", Name: "exec"}},
				{ID: "left", Label: "left", Kind: KindRef{Dialect: "core", Name: "exec"}},
				{ID: "right", Label: "right", Kind: KindRef{Dialect: "core", Name: "exec"}},
				{ID: "publish", Label: "publish", Kind: KindRef{Dialect: "core", Name: "exec"}},
			},
			Edges: []Edge{
				{From: Endpoint{Node: "ingest"}, To: Endpoint{Node: "left"}, Kind: EdgeRequiresSuccess},
				{From: Endpoint{Node: "ingest"}, To: Endpoint{Node: "right"}, Kind: EdgeRequiresSuccess},
				{From: Endpoint{Node: "left"}, To: Endpoint{Node: "publish"}, Kind: EdgeRequiresSuccess},
				{From: Endpoint{Node: "right"}, To: Endpoint{Node: "publish"}, Kind: EdgeRequiresSuccess},
			},
		},
	}
}

func TestSelectSubgraphTargetsFromAndIntersection(t *testing.T) {
	ir := testDiamondIR()

	// Target "left" keeps only ingest + left, pruning right & publish.
	sliced, err := SelectSubgraph(ir, SelectOptions{Targets: []string{"left"}})
	if err != nil {
		t.Fatalf("SelectSubgraph target=left: %v", err)
	}
	if len(sliced.Root.Nodes) != 2 {
		t.Fatalf("got %d nodes, want 2 (ingest, left): %+v", len(sliced.Root.Nodes), sliced.Root.Nodes)
	}
	if len(ir.Root.Nodes) != 4 {
		t.Fatalf("input IR mutated: got %d nodes", len(ir.Root.Nodes))
	}

	// From "right" keeps right + publish, pruning ingest & left.
	down, err := SelectSubgraph(ir, SelectOptions{From: []string{"right"}})
	if err != nil {
		t.Fatalf("SelectSubgraph from=right: %v", err)
	}
	if len(down.Root.Nodes) != 2 || down.Root.Nodes[0].ID != "right" || down.Root.Nodes[1].ID != "publish" {
		t.Fatalf("unexpected from=right nodes: %+v", down.Root.Nodes)
	}

	// Both From="ingest" and Target="left" returns causal chain ingest -> left.
	chain, err := SelectSubgraph(ir, SelectOptions{From: []string{"ingest"}, Targets: []string{"left"}})
	if err != nil {
		t.Fatalf("SelectSubgraph intersection: %v", err)
	}
	if len(chain.Root.Nodes) != 2 || chain.Root.Nodes[0].ID != "ingest" || chain.Root.Nodes[1].ID != "left" {
		t.Fatalf("unexpected intersection nodes: %+v", chain.Root.Nodes)
	}

	// Disjoint From/Target fails closed.
	if _, err := SelectSubgraph(ir, SelectOptions{From: []string{"right"}, Targets: []string{"left"}}); err == nil {
		t.Fatal("expected disconnected from/target to fail closed")
	}

	// Unknown node fails closed.
	if _, err := SelectSubgraph(ir, SelectOptions{Targets: []string{"does_not_exist"}}); err == nil {
		t.Fatal("expected unknown target to fail closed")
	}
}

func TestSelectSubgraphAmbiguousLabelAndStageSeq(t *testing.T) {
	ir := &IR{
		Version: IRVersion,
		Root: Region{
			ID:   "root",
			Kind: RegionSeq,
			Children: []Region{
				{
					ID:    "stage1",
					Kind:  RegionStage,
					Nodes: []Node{{ID: "s1_a", Label: "check"}},
				},
				{
					ID:    "stage2",
					Kind:  RegionStage,
					Nodes: []Node{{ID: "s2_b", Label: "check"}},
				},
			},
		},
	}

	if _, err := SelectSubgraph(ir, SelectOptions{Targets: []string{"check"}}); err == nil {
		t.Fatal("expected ambiguous label 'check' to fail closed")
	}

	sliced, err := SelectSubgraph(ir, SelectOptions{Targets: []string{"s2_b"}})
	if err != nil {
		t.Fatalf("SelectSubgraph by exact ID across stages: %v", err)
	}
	if len(sliced.Root.Children) != 2 || sliced.Root.Children[0].Nodes[0].ID != "s1_a" || sliced.Root.Children[1].Nodes[0].ID != "s2_b" {
		t.Fatalf("expected sequential stage ancestor s1_a preserved, got %+v", sliced.Root.Children)
	}
}
