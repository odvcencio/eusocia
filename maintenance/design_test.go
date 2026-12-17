package main

import (
	"bytes"
	"go/format"
	"go/parser"
	"go/token"
	"testing"
)

func TestNewPredicate(t *testing.T) {
	g := goal{Signal: signal{Kind: "feature"}, Design: &design{Marker: "null", Operator: "!=", Evidence: "a"}}
	src := []byte("package compiler\nvar predicates = map[string]predicate{}\n")
	a := `{"name":"present","match":false,"values":["null",""],"why":"skip empty values"}`
	b, err := g.implement(a, src)
	if err != nil || !bytes.Contains(b, []byte("std.present")) {
		t.Fatalf("%s %v", b, err)
	}
	for _, bad := range []string{"null", `{"name":"escape","match":false,"values":["null","file"],"why":"not allowed"}`, `{"name":"x(){}","match":false,"values":["null",""],"why":"malformed"}`} {
		if _, e := g.implement(bad, src); e == nil {
			t.Fatal(bad)
		}
	}
}

func TestExtraction(t *testing.T) {
	path := "internal/compiler/graph.go"
	// Fixed fixture, independent of whether the real duplicate still exists.
	code := `env2 := maps.Clone(env)
 if env2 == nil {env2=make(map[string]ast.Expr)}
 pos:=0
 for _,a:=range v.Args{
 if a.Name==""{if pos<len(decl.Params){env2[decl.Params[pos].Name]=a.Value};pos++}else{env2[a.Name]=a.Value}
 }
 `
	src := []byte("package compiler\nfunc first(){" + code + "}\nfunc second(){" + code + "}\n")
	fs := token.NewFileSet()
	tree, e := parser.ParseFile(fs, path, src, 0)
	if e != nil {
		t.Fatal(e)
	}
	plans := architecture(path, src, tree, fs)
	if len(plans) != 1 {
		t.Fatalf("%d plans", len(plans))
	}
	valid := `{"name":"bindArgs","params":["env map[string]ast.Expr","v *ast.CallExpr","decl *ast.FnDecl"],"result":"map[string]ast.Expr","why":"unify binding rules"}`
	formatted, err := format.Source(src)
	if err != nil {
		t.Fatal(err)
	}
	fs = token.NewFileSet()
	tree, e = parser.ParseFile(fs, path, formatted, 0)
	if e != nil {
		t.Fatal(e)
	}
	plans = architecture(path, formatted, tree, fs)
	if len(plans) == 0 {
		t.Fatal("missing clone")
	}
	out, err := plans[0].implement(valid, formatted)
	if err != nil || bytes.Count(out, []byte("maps.Clone")) != 1 {
		t.Fatalf("%s %v", out, err)
	}
	if _, err = plans[0].implement(`{"name":"init","params":["v *ast.CallExpr"],"result":"bool","why":"not allowed"}`, formatted); err == nil {
		t.Fatal("unsafe helper")
	}
}
