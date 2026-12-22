package grammar_test

import (
	"testing"

	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/grammar"
	"github.com/odvcencio/gotreesitter"
)

func TestContextualKeywordsInAttrAndRecordPosition(t *testing.T) {
	lang, _, err := grammar.Compile()
	if err != nil {
		t.Fatalf("grammar.Compile (expected GLR=0): %v", err)
	}
	parser := gotreesitter.NewParser(lang)
	src := []byte(`
target local-shell
pipeline "kw" {
  exec "step" {
    target = "go"
    param = "x"
    fn = "y"
    after = "z"
    meta = { target = "wgsl", fn = "main", let = "v" }
  }
}
`)
	tree, err := parser.Parse(src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	defer tree.Release()
	if tree.RootNode().HasError() {
		t.Fatalf("unexpected parse error: %s", tree.RootNode().SExpr(lang))
	}

	// Ensure top-level target declaration still compiles normally.
	if _, diags, err := compile.Source("kw.eus", []byte("target local-shell\nexec \"a\" { argv = [\"true\"] }\n"), compile.Options{}); err != nil {
		t.Fatalf("compile.Source: %v", err)
	} else {
		for _, d := range diags {
			if d.Severity == "error" {
				t.Fatalf("unexpected error diagnostic: %s", d.Format())
			}
		}
	}
}
