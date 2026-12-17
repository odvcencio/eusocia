package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"strconv"
	"strings"
)

func scalar(fields *ast.FieldList) []string {
	if fields == nil {
		return nil
	}
	var result []string
	for _, f := range fields.List {
		id, ok := f.Type.(*ast.Ident)
		if !ok {
			return nil
		}
		switch id.Name {
		case "int", "int64", "string", "bool", "error":
		default:
			return nil
		}
		for range max(1, len(f.Names)) {
			result = append(result, id.Name)
		}
	}
	return result
}

func isSimpleElement(expr ast.Expr) bool {
	id, ok := expr.(*ast.Ident)
	return ok && (id.Name == "int" || id.Name == "rune" || id.Name == "byte")
}

// Only select standalone computations. No imported method can gain access
// to a process, network, file or credential through a proposed test input.
func safeBody(file *ast.File, fn *ast.FuncDecl) bool {
	packages := map[string]bool{}
	for _, imp := range file.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil || imp.Name != nil {
			continue
		}
		switch p {
		case "time", "strings", "bytes", "unicode", "unicode/utf8", "math", "strconv", "encoding/hex", "errors", "fmt":
			packages[filepath.Base(p)] = true
		}
	}
	safe := true
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.GoStmt, *ast.FuncLit, *ast.DeferStmt, *ast.ChanType, *ast.SendStmt, *ast.SelectStmt, *ast.StarExpr, *ast.LabeledStmt:
			safe = false
		case *ast.SelectorExpr:
			base, ok := x.X.(*ast.Ident)
			if !ok || !packages[base.Name] || base.Obj != nil {
				safe = false
				break
			}
			if base.Name == "time" && x.Sel.Name != "Second" && x.Sel.Name != "Duration" {
				safe = false
			}
			if base.Name == "fmt" && x.Sel.Name != "Sprintf" && x.Sel.Name != "Errorf" {
				safe = false
			}
			return false
		case *ast.CallExpr:
			switch called := x.Fun.(type) {
			case *ast.Ident:
				switch called.Name {
				case "make":
					if len(x.Args) == 0 {
						safe = false
						break
					}
					a, ok := x.Args[0].(*ast.ArrayType)
					if !ok || a.Len != nil || !isSimpleElement(a.Elt) {
						safe = false
					}
				case "len", "cap", "append", "max", "min", "string", "int", "int64", "rune", "byte":
				default:
					safe = false
				}
			case *ast.ArrayType:
				if called.Len != nil || !isSimpleElement(called.Elt) {
					safe = false
				}
			case *ast.SelectorExpr:
			default:
				safe = false
			}
		case *ast.Ident:
			if x.Obj != nil && file.Scope.Lookup(x.Name) == x.Obj {
				// The parser also resolves variables in this source file.
				// Do not let a replacement read or mutate package state.
				safe = false
			} else if x.Obj == nil && x.Name != "_" && types.Universe.Lookup(x.Name) == nil {
				safe = false
			}
		}
		return safe
	})
	return safe
}

func (g *goal) eligible(file *ast.File, fn *ast.FuncDecl) bool {
	args := scalar(fn.Type.Params)
	returns := scalar(fn.Type.Results)
	if len(args) < 1 || (len(args) > 3 && (g.Probe == "" || len(args) > 5)) || len(returns) < 1 || len(returns) > 2 || returns[0] == "error" || len(returns) == 2 && returns[1] != "error" {
		return false
	}
	for _, t := range args {
		if t == "error" {
			return false
		}
	}
	g.Args = args
	g.Result = returns[0]
	g.HasError = len(returns) > 1
	// Tagged tests explicitly opt a trusted original into measurement.
	// render still checks the entire proposed body before any execution.
	return g.Probe != "" || safeBody(file, fn)
}

func (g goal) prompt(source []byte) string {
	if g.innovative() {
		return g.designPrompt()
	}
	code := string(source[g.Start:g.End])
	if g.File == target {
		return task + "\nFailing check: " + g.Failure + "\nCurrent implementation:\n" + code
	}
	if g.Signal.Kind == "allocation" {
		return fmt.Sprintf("Reduce the measured heap allocations of this Eusocia helper (%d across a fixed corpus). Keep its exact signature and behavior including Unicode, invalid bytes and empty strings. No special-casing examples, increased asymptotic costs, large stack buffers, external effects, methods, directives, imports or helpers. Return ONLY the complete Go function.\n%s", g.Baseline.Allocations, code)
	}
	if g.Probe != "" {
		return fmt.Sprintf("Improve this Eusocia %s function. A local independent test found this issue: %s\nPreserve the exact signature and all other behavior. Return ONLY the complete Go function. No imports, helpers, directives, external effects or method calls. Use only builtins and existing pure package functions. For time use only time.Second and time.Duration.\n%s", g.Signal.Kind, g.Failure, code)
	}
	if g.Signal.Kind == "go-test" {
		return fmt.Sprintf("Correct just this Go function to fix %s in package %s. Preserve the exact signature. No imports, additional functions, directives or external effects. Return only the complete Go function.\n%s", g.Failure, g.Package, code)
	}
	return fmt.Sprintf(`Design a small, high-quality table test for %s.%s. Return ONLY a JSON array of 1-6 cases. Each object has "name" (short description), "args" (positional JSON values), "want" (expected JSON value), and optionally "error":true if a non-nil error is expected instead. Use ordinary strings, booleans and base-10 JSON integers matching the signature. Avoid random inputs, vague names and duplicated behavior. Reason about intended semantics independently. Cover the missed statement lines %v, numbered from the func declaration at 1.
%s`, g.Package, g.Name, g.Gaps, code)
}

func literal(raw json.RawMessage, typ string) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", errors.New("missing expected value or argument")
	}
	switch typ {
	case "string":
		var s string
		if json.Unmarshal(raw, &s) != nil || len(s) > 384 {
			return "", errors.New("expected a short string")
		}
		return strconv.Quote(s), nil
	case "int", "int64":
		width := 64
		if typ == "int" {
			width = 32
		}
		n, err := strconv.ParseInt(string(raw), 10, width)
		if err == nil {
			return strconv.FormatInt(n, 10), nil
		}
	case "bool":
		if string(raw) == "true" || string(raw) == "false" {
			return string(raw), nil
		}
	}
	return "", fmt.Errorf("expected %s", typ)
}

func unfence(s string) string {
	s = strings.TrimSpace(s)
	const ticks = "\x60\x60\x60"
	if strings.HasPrefix(s, ticks) && strings.HasSuffix(s, ticks) {
		_, s, _ = strings.Cut(s, "\n")
		s = strings.TrimSpace(strings.TrimSuffix(s, ticks))
	}
	return s
}

// Generate the assertions ourselves. Worker answers in coverage mode are
// JSON values, never Go test code or shell snippets.
func (g goal) table(answer string) ([]byte, error) {
	var rows []struct {
		Name  string
		Args  []json.RawMessage
		Want  json.RawMessage
		Error bool
	}
	if json.Unmarshal([]byte(unfence(answer)), &rows) != nil || len(rows) < 1 || len(rows) > 6 {
		return nil, errors.New("expected 1-6 JSON test cases")
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "package %s\n\nimport \"testing\"\n\nfunc Test%s%sBoundaries(t *testing.T) {\n", g.Package, strings.ToUpper(g.Name[:1]), g.Name[1:])
	b.WriteString("tests := []struct { name string\n")
	var args []string
	for j, typ := range g.Args {
		name := fmt.Sprintf("arg%d", j+1)
		fmt.Fprintf(&b, "%s %s\n", name, typ)
		args = append(args, "tc."+name)
	}
	fmt.Fprintf(&b, "want %s\n", g.Result)
	if g.HasError {
		b.WriteString("wantErr bool\n")
	}
	b.WriteString("}{\n")
	seen := map[string]bool{}
	for _, r := range rows {
		if len(r.Args) != len(g.Args) || len(r.Name) > 90 || strings.TrimSpace(r.Name) == "" || seen[r.Name] || r.Error && !g.HasError {
			return nil, errors.New("check case name, argument count and error flag")
		}
		seen[r.Name] = true
		fmt.Fprintf(&b, "{name:%s,", strconv.Quote(r.Name))
		for j, typ := range g.Args {
			v, err := literal(r.Args[j], typ)
			if err != nil {
				return nil, err
			}
			fmt.Fprintf(&b, "arg%d:%s,", j+1, v)
		}
		if r.Error {
			b.WriteString("wantErr:true,")
		} else {
			v, err := literal(r.Want, g.Result)
			if err != nil {
				return nil, err
			}
			fmt.Fprintf(&b, "want:%s,", v)
		}
		b.WriteString("},\n")
	}
	b.WriteString("}\nfor _,tc:=range tests{ t.Run(tc.name,func(t *testing.T){\n")
	call := g.Name + "(" + strings.Join(args, ",") + ")"
	if g.HasError {
		b.WriteString("got,err:=" + call + "\nif (err!=nil)!=tc.wantErr { t.Fatalf(\"error = %v, want error %v\",err,tc.wantErr) }; if tc.wantErr{return}\n")
	} else {
		b.WriteString("got:=" + call + "\n")
	}
	b.WriteString("if got!=tc.want {t.Errorf(\"got %#v, want %#v\",got,tc.want)}\n})}\n}\n")
	return format.Source(b.Bytes())
}

func (g goal) render(answer string, original []byte) ([]byte, error) {
	if g.innovative() {
		return g.implement(answer, original)
	}
	if g.Signal.Kind == "go-coverage" {
		return g.table(answer)
	}
	if g.File == target {
		return candidate(answer)
	}
	text := unfence(answer)
	if len(text) > 8192 || strings.Contains(text, "//go:") || strings.Contains(text, "//line") || strings.Contains(text, "/*line") {
		return nil, errors.New("expected one plain function")
	}
	src := append(bytes.Clone(original[:g.Start]), text...)
	src = append(src, original[g.End:]...)
	fs := token.NewFileSet()
	tree, err := parser.ParseFile(fs, g.File, src, 0)
	if err != nil {
		return nil, errors.New("invalid Go function")
	}
	isolated, err := parser.ParseFile(token.NewFileSet(), "", "package check\n"+text, 0)
	if err != nil || len(isolated.Decls) != 1 {
		return nil, errors.New("return exactly one function")
	}
	for _, d := range tree.Decls {
		f, ok := d.(*ast.FuncDecl)
		if !ok || f.Name.Name != g.Name || fs.Position(f.Pos()).Offset != g.Start || f.Body == nil {
			continue
		}
		originalBody := original[g.Start:g.End]
		before, _, _ := bytes.Cut(originalBody, []byte("{"))
		if !bytes.Equal(bytes.TrimSpace(before), bytes.TrimSpace(src[g.Start:fs.Position(f.Body.Pos()).Offset])) || !safeBody(tree, f) {
			return nil, errors.New("signature or effect changed")
		}
		formatted, err := format.Source([]byte(text))
		if err != nil {
			return nil, err
		}
		return append(append(bytes.Clone(original[:g.Start]), bytes.TrimSpace(formatted)...), original[g.End:]...), nil
	}
	return nil, errors.New("missing selected function")
}
