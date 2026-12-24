package local

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
)

// itemCells hands out numbered cells and notes which commands ran in each.
type itemCells struct {
	fakeCellRuntime
	mu    sync.Mutex
	cells []*itemCell
}

type itemCell struct {
	fakeCellInstance
	owner *itemCells
	ran   []string
	alive bool
}

func (r *itemCells) Instantiate(context.Context, eusocia.CellResolved, string) (eusocia.CellInstance, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := &itemCell{fakeCellInstance: fakeCellInstance{id: fmt.Sprintf("cell-%d", len(r.cells)), rt: &r.fakeCellRuntime}, owner: r, alive: true}
	r.cells = append(r.cells, c)
	return c, nil
}

func (c *itemCell) Exec(_ context.Context, cmd eusocia.CellCommand, _ eusocia.CellStreams) (eusocia.CellExit, error) {
	c.owner.mu.Lock()
	defer c.owner.mu.Unlock()
	if !c.alive {
		return eusocia.CellExit{}, fmt.Errorf("cell %s is gone", c.id)
	}
	c.ran = append(c.ran, strings.Join(cmd.Argv, " "))
	return eusocia.CellExit{}, nil
}

func (c *itemCell) Destroy(context.Context) error {
	c.owner.mu.Lock()
	defer c.owner.mu.Unlock()
	if !c.alive {
		return fmt.Errorf("cell %s was destroyed twice", c.id)
	}
	c.alive = false
	return nil
}

// Every item or round gets a cell of its own, and none is left running.
func TestRepeatedCellsAreSeparateAndCleanedUp(t *testing.T) {
	ident := func(name string) eusocia.Expr { return eusocia.Expr{Kind: eusocia.ExprIdent, Ident: name} }
	list := func(els ...eusocia.Expr) eusocia.Expr { return eusocia.Expr{Kind: eusocia.ExprList, List: els} }
	for _, kind := range []eusocia.RegionKind{eusocia.RegionScatter, eusocia.RegionLoop} {
		t.Run(string(kind), func(t *testing.T) {
			region := eusocia.Region{ID: "root.each", Kind: kind, MaxBound: 3, Nodes: []eusocia.Node{
				mkNode("root.each.box", "container", []eusocia.Attribute{mkAttr("image", litStr("img"))}, eusocia.Controls{}),
				mkNode("root.each.box.first", "exec", []eusocia.Attribute{mkAttr("argv", list(litStr("first"), ident("index")))}, eusocia.Controls{}),
				mkNode("root.each.box.second", "exec", []eusocia.Attribute{mkAttr("argv", list(litStr("second"), ident("index")))}, eusocia.Controls{}),
			}, Edges: []eusocia.Edge{
				{From: eusocia.Endpoint{Node: "root.each.box"}, To: eusocia.Endpoint{Node: "root.each.box.first"}, Kind: eusocia.EdgeRequiresSuccess},
				{From: eusocia.Endpoint{Node: "root.each.box.first"}, To: eusocia.Endpoint{Node: "root.each.box.second"}, Kind: eusocia.EdgeRequiresSuccess},
			}}
			if kind == eusocia.RegionScatter {
				items := list(litStr("a"), litStr("b"), litStr("c"))
				region.Collection = &items
			}
			cells := &itemCells{fakeCellRuntime: fakeCellRuntime{caps: eusocia.CellCapabilities{Backend: "fake", MaxTier: uint8(eusocia.CellTierHardened)}}}
			rt := testRuntime(t.TempDir(), t.TempDir(), nil)
			rt.Cells = cells
			ir := baseIR(eusocia.Region{ID: "root", Kind: eusocia.RegionGraph, Children: []eusocia.Region{region}})
			rec, err := NewExecutor(LocalOptions{HistoryBackend: "json"}).Execute(t.Context(), lowerOrFail(t, ir), rt)
			if err != nil || !rec.Succeeded {
				t.Fatalf("run: %+v, %v", rec, err)
			}
			if len(cells.cells) != 3 {
				t.Fatalf("%d cells for 3 repetitions", len(cells.cells))
			}
			var ran []string
			for _, c := range cells.cells {
				if c.alive {
					t.Errorf("%s is still running after the run", c.id)
				}
				if len(c.ran) != 2 || strings.TrimPrefix(c.ran[0], "first") != strings.TrimPrefix(c.ran[1], "second") {
					t.Errorf("%s ran %q, want both steps of one item", c.id, c.ran)
				}
				ran = append(ran, c.ran...)
			}
			if kind == eusocia.RegionScatter {
				slices.Sort(ran)
				if want := []string{"first 0", "first 1", "first 2", "second 0", "second 1", "second 2"}; !slices.Equal(ran, want) {
					t.Errorf("ran %q, want %q", ran, want)
				}
			}
		})
	}
}
