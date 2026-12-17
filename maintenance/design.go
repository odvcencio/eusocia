package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type span struct{ Start, End int }
type design struct {
	Evidence                       string
	Sites                          []span
	Marker, Operator, Result, Body string
}

func (g goal) innovative() bool { return g.Design != nil }

// Count only simple, public status guards. Do not send recipe content,
// arbitrary literals or execution history to the model.
var guard = regexp.MustCompile(`(?m)^[ \t]*when[ \t]*=[ \t]*[a-zA-Z_][a-zA-Z0-9_.]*\.stdout[ \t]*(==|!=)[ \t]*"(null|true|false|ok|ready|success|)"[ \t]*$`)

const registry = "internal/compiler/predicates.go"

func features() ([]goal, error) {
	counts := map[string]int{}
	for _, root := range []string{"examples", "testdata/examples", "maintenance"} {
		files, _ := filepath.Glob(root + "/*.eus")
		for _, path := range files {
			info, err := os.Lstat(path)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			for _, m := range guard.FindAllSubmatch(b, -1) {
				counts[string(m[1])+string(m[2])]++
			}
		}
	}
	src, err := os.ReadFile(registry)
	if err != nil {
		return nil, err
	}
	var out []goal
	for key, n := range counts {
		if n < 3 {
			continue
		}
		d := &design{Evidence: digest([]byte("guard:" + key)), Operator: key[:2], Marker: key[2:]}
		if bytes.Contains(src, []byte(d.Evidence)) {
			continue
		}
		out = append(out, goal{Design: d, Signal: signal{Kind: "feature", Target: "std#guard-" + d.Evidence[:12], Occurrences: n}, File: registry, Destination: registry, Package: "compiler", End: len(src), SourceHash: digest(src)})
	}
	return out, nil
}

// Look for the same local initialization and loop in multiple blocks.
// Only extract code that already exists, preserving its statements verbatim.
func architecture(file string, src []byte, tree *ast.File, fs *token.FileSet) []goal {
	if !strings.HasPrefix(file, "internal/compiler/") && !strings.HasPrefix(file, "target/local/") {
		return nil
	}
	groups := map[string][]span{}
	names := map[string]string{}
	ast.Inspect(tree, func(node ast.Node) bool {
		block, ok := node.(*ast.BlockStmt)
		if !ok {
			return true
		}
		for i, stmt := range block.List {
			decl, ok := stmt.(*ast.AssignStmt)
			if !ok || decl.Tok != token.DEFINE || len(decl.Lhs) != 1 {
				continue
			}
			id, ok := decl.Lhs[0].(*ast.Ident)
			if !ok || id.Name == "_" {
				continue
			}
			for j := i + 1; j < len(block.List) && j <= i+6; j++ {
				if _, ok := block.List[j].(*ast.RangeStmt); !ok {
					continue
				}
				a, z := fs.Position(stmt.Pos()).Offset, fs.Position(block.List[j].End()).Offset
				if z-a < 200 || z-a > 1500 || !localExtraction(block.List[i:j+1]) {
					continue
				}
				raw := src[a:z]
				if bytes.Contains(raw, []byte("//")) || bytes.Contains(raw, []byte("/*")) {
					continue
				}
				formatted, err := format.Source(raw)
				if err != nil {
					continue
				}
				body := string(bytes.TrimSpace(formatted))
				if strings.Contains(body, "return ") || strings.Contains(body, "defer ") || strings.Contains(body, "go ") {
					continue
				}
				groups[body] = append(groups[body], span{a, z})
				names[body] = id.Name
			}
		}
		return true
	})
	var out []goal
	for body, sites := range groups {
		if len(sites) < 2 {
			continue
		}
		key := digest([]byte(body))
		d := &design{Body: body, Sites: sites, Result: names[body], Evidence: key}
		out = append(out, goal{Design: d, File: file, Destination: file, Package: tree.Name.Name, Start: sites[0].Start, End: sites[0].End, SourceHash: digest(src), Signal: signal{Kind: "architecture", Target: file + "#extract-" + key[:12], Occurrences: len(sites)}})
	}
	return out
}

func (g goal) designPrompt() string {
	if g.Signal.Kind == "explore" {
		return g.Design.Body
	}
	d := g.Design
	if g.Signal.Kind == "feature" {
		return fmt.Sprintf(`Across public Eusocia recipes %d guards repeat step.stdout %s %q. Invent a useful new reusable std predicate over a string, going beyond an alias for this comparison. Decide its semantics and name. Return ONLY JSON {"name":"snake_case","match":false,"values":["..."],"why":"short user benefit"}. True match means equality to ANY listed string; false means different from ALL. Preserve the observed comparison for its marker and ordinary nonempty text. Include the marker and at least one other independently useful related sentinel from ["","null","true","false","ok","ready","success"]. Use 2-4 unique values. Return null if no coherent improvement.`, g.Signal.Occurrences, d.Operator, d.Marker)
	}
	return fmt.Sprintf(`This exact block is duplicated %d times in Eusocia %s. Design a single shared private Go helper. The controller moves this block unchanged and returns %s. Infer a minimal parameter interface from the free variables. Return ONLY JSON {"name":"lowerCamelCase","params":["name GoType"],"result":"GoType","why":"benefit"}. Each parameter MUST have the identical name used inside the block. No parameters for imported packages. Compiler types: env is map[string]ast.Expr, decl is *ast.FnDecl, v is *ast.CallExpr. Return null if unsafe.
%s`, len(d.Sites), g.File, d.Result, d.Body)
}

type idea struct {
	Name, Why, Result string
	Match             *bool
	Values, Params    []string
}

var featureName = regexp.MustCompile(`^[a-z][a-z0-9_]{2,38}$`)
var helperName = regexp.MustCompile(`^[a-z][a-zA-Z0-9]{3,48}$`)
var safeType = regexp.MustCompile(`^(?:\[\]|map\[string\]|\*)?(?:ast\.[A-Z][a-zA-Z0-9]*|string|int|bool)$`)

func (g goal) implement(answer string, src []byte) ([]byte, error) {
	var i idea
	if json.Unmarshal([]byte(unfence(answer)), &i) != nil || len(i.Why) < 8 || len(i.Why) > 400 {
		return nil, errors.New("no supported proposal")
	}
	d := g.Design
	if g.Signal.Kind == "feature" {
		if !featureName.MatchString(i.Name) || i.Match == nil || *i.Match != (d.Operator == "==") || len(i.Values) < 2 || len(i.Values) > 4 {
			return nil, errors.New("invalid predicate contract")
		}
		seen := map[string]bool{}
		for _, v := range i.Values {
			switch v {
			case "", "null", "true", "false", "ok", "ready", "success":
			default:
				return nil, errors.New("unsupported sentinel")
			}
			if seen[v] {
				return nil, errors.New("duplicate sentinel")
			}
			seen[v] = true
		}
		if !seen[d.Marker] || bytes.Contains(src, []byte(strconv.Quote("std."+i.Name))) {
			return nil, errors.New("unrelated or duplicate predicate")
		}
		sort.Strings(i.Values)
		end := bytes.LastIndexByte(src, '}')
		if end < 0 {
			return nil, errors.New("invalid registry")
		}
		entry := fmt.Sprintf("\n// Evidence %s\n%q: {Match:%t,Values:%#v},\n", d.Evidence, "std."+i.Name, *i.Match, i.Values)
		return format.Source([]byte(string(src[:end]) + entry + string(src[end:])))
	}
	if !helperName.MatchString(i.Name) || token.Lookup(i.Name) != token.IDENT || i.Name == "init" || !safeType.MatchString(i.Result) || len(i.Params) < 1 || len(i.Params) > 6 {
		return nil, errors.New("invalid helper")
	}
	var args []string
	for _, p := range i.Params {
		name, typ, ok := strings.Cut(p, " ")
		if !ok || !token.IsIdentifier(name) || name == "_" || !safeType.MatchString(typ) || !strings.Contains(d.Body, name) {
			return nil, errors.New("invalid helper interface")
		}
		args = append(args, name)
	}
	call := d.Result + " := " + i.Name + "(" + strings.Join(args, ", ") + ")"
	var b bytes.Buffer
	prev := 0
	for _, s := range d.Sites {
		if s.Start < prev || s.End > len(src) {
			return nil, errors.New("overlapping extraction")
		}
		b.Write(src[prev:s.Start])
		b.WriteString(call)
		prev = s.End
	}
	b.Write(src[prev:])
	fmt.Fprintf(&b, "\nfunc %s(%s) %s {\n%s\nreturn %s\n}\n", i.Name, strings.Join(i.Params, ", "), i.Result, d.Body, d.Result)
	result, err := format.Source(b.Bytes())
	if err != nil {
		return nil, err
	}
	if len(result) >= len(src) {
		return nil, errors.New("extraction does not reduce duplication cost")
	}
	return result, nil
}

// A helper can return one new local. Writes to enclosing state cannot be
// preserved by passing that state by value. Reject them before spending.
func localExtraction(stmts []ast.Stmt) bool {
	start, end := stmts[0].Pos(), stmts[len(stmts)-1].End()
	local := func(e ast.Expr) bool {
		if idx, ok := e.(*ast.IndexExpr); ok {
			e = idx.X
		}
		id, ok := e.(*ast.Ident)
		return ok && (id.Name == "_" || id.Obj != nil && id.Obj.Pos() >= start && id.Obj.Pos() < end)
	}
	safe := true
	for _, s := range stmts {
		ast.Inspect(s, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.ReturnStmt, *ast.DeferStmt, *ast.GoStmt, *ast.FuncLit, *ast.BranchStmt, *ast.SendStmt, *ast.LabeledStmt:
				safe = false
			case *ast.AssignStmt:
				for _, lhs := range x.Lhs {
					if !local(lhs) {
						safe = false
					}
				}
			case *ast.IncDecStmt:
				safe = local(x.X)
			case *ast.RangeStmt:
				if x.Tok == token.ASSIGN {
					safe = false
				}
			case *ast.CallExpr:
				switch fn := x.Fun.(type) {
				case *ast.Ident:
					switch fn.Name {
					case "make", "len", "cap", "min", "max", "append":
					default:
						safe = false
					}
				case *ast.SelectorExpr:
					pkg, ok := fn.X.(*ast.Ident)
					safe = ok && pkg.Obj == nil && pkg.Name == "maps" && fn.Sel.Name == "Clone"
				default:
					safe = false
				}
			}
			return safe
		})
		if !safe {
			return false
		}
	}
	return true
}
