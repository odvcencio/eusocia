package compiler

import (
	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/internal/ast"
	"strconv"
	"strings"
	"testing"
)

func TestStandardPredicates(t *testing.T) {
	for name, p := range predicates {
		if !strings.HasPrefix(name, "std.") || len(p.Values) == 0 {
			t.Fatal(name)
		}
		for _, s := range append([]string{"other", "🐝", ""}, p.Values...) {
			hit := false
			for _, v := range p.Values {
				if v == s {
					hit = true
				}
			}
			expr := &ast.CallExpr{Callee: name, Args: []ast.Argument{{Value: &ast.LiteralExpr{Kind: ast.LitString, Raw: strconv.Quote(s)}}}}
			c := &compiler{}
			v, ok := c.evalStaticDepth(expr, nil, 0, map[string]bool{})
			if !ok || v.Kind != eusocia.ValueBool || v.Bool != (hit == p.Match) {
				t.Fatalf("%s(%q): %+v", name, s, v)
			}
		}
		src := "exec \"read\" { argv = [\"echo\",\"ok\"] }\nexec \"act\" { when = " + name + "(read.stdout)\n argv = [\"echo\",\"yes\"] }\n"
		ir, ds := compileSource(t, src, Options{})
		if eusocia.HasErrors(ds) || len(ir.Root.Nodes) != 2 || ir.Root.Nodes[1].Controls.Condition == nil || ir.Root.Nodes[1].Controls.Condition.Kind != eusocia.ExprBinary {
			t.Fatalf("%s: %v", name, ds)
		}
		_, ds = compileSource(t, strings.Replace(src, "read.stdout", "", 1), Options{})
		if !eusocia.HasErrors(ds) {
			t.Fatal("missing argument accepted")
		}
	}
}
