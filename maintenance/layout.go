package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Build the graph from the source itself. Model output can name a new
// location for a declaration but cannot supply executable Go.
type unitFile struct {
	source  []byte
	imports map[string]string
	header  span
}
type function struct {
	file    string
	code    span
	calls   []string
	imports map[string]string
}
type layout struct {
	files map[string]unitFile
	funcs map[string]function
}

func selectors(n ast.Node) map[string]bool {
	names := map[string]bool{}
	ast.Inspect(n, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && id.Obj == nil {
				names[id.Name] = true
			}
		}
		return true
	})
	return names
}

var platformFile = regexp.MustCompile(`_(aix|android|darwin|dragonfly|freebsd|illumos|ios|js|linux|netbsd|openbsd|plan9|solaris|wasip1|windows|386|amd64|arm|arm64|loong64|mips.*|ppc64.*|riscv64|s390x|wasm)\.go$`)

func (l *layout) add(path string, src []byte) error {
	fs := token.NewFileSet()
	f, err := parser.ParseFile(fs, path, src, parser.ParseComments)
	if err != nil {
		return err
	}
	if strings.Contains(string(src), "// +build") || platformFile.MatchString(filepath.Base(path)) || ast.IsGenerated(f) || bytes.Contains(src, []byte("//go:")) || bytes.Contains(src, []byte("//line ")) || bytes.Contains(src, []byte("/*line")) {
		return nil
	}
	off := func(p token.Pos) int { return fs.Position(p).Offset }
	u := unitFile{source: src, imports: map[string]string{}, header: span{off(f.Name.End()), off(f.Name.End())}}
	for _, d := range f.Decls {
		if group, ok := d.(*ast.GenDecl); ok && group.Tok == token.IMPORT {
			if len(u.imports) != 0 || group.Doc != nil {
				return nil
			}
			u.header = span{off(group.Pos()), off(group.End())}
			for _, x := range f.Imports {
				p, e := strconv.Unquote(x.Path.Value)
				if e != nil {
					return e
				}
				name := filepath.Base(p)
				if x.Name != nil {
					name = x.Name.Name
				}
				if !token.IsIdentifier(name) || name == "_" || p == "C" || x.Doc != nil || x.Comment != nil {
					return nil
				}
				u.imports[name] = string(src[off(x.Pos()):off(x.End())])
			}
		}
	}
	l.files[path] = u
	for _, d := range f.Decls {
		decl, ok := d.(*ast.FuncDecl)
		if !ok || decl.Body == nil || decl.Name.Name == "init" || decl.Name.Name == "main" || decl.Name.Name == "_" {
			continue
		}
		name := decl.Name.Name
		if decl.Recv != nil {
			t := decl.Recv.List[0].Type
			if ptr, ok := t.(*ast.StarExpr); ok {
				t = ptr.X
			}
			id, ok := t.(*ast.Ident)
			if !ok {
				continue
			}
			name = id.Name + "." + name
		}
		key := filepath.Dir(path) + ":" + name
		start := decl.Pos()
		if decl.Doc != nil {
			start = decl.Doc.Pos()
		}
		fn := function{file: path, code: span{off(start), off(decl.End())}, imports: map[string]string{}}
		for id := range selectors(decl) {
			if spec := u.imports[id]; spec != "" {
				fn.imports[id] = spec
			}
		}
		seen := map[string]bool{}
		ast.Inspect(decl.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && (id.Obj == nil || id.Obj.Kind == ast.Fun) && !seen[id.Name] {
					seen[id.Name] = true
					fn.calls = append(fn.calls, filepath.Dir(path)+":"+id.Name)
				}
			}
			return true
		})
		if _, dup := l.funcs[key]; dup {
			return fmt.Errorf("ambiguous function %s", key)
		}
		l.funcs[key] = fn
	}
	return nil
}

func inspectLayout() (*layout, error) {
	files, err := trackedGo()
	if err != nil {
		return nil, err
	}
	l := &layout{map[string]unitFile{}, map[string]function{}}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") || strings.HasPrefix(path, "maintenance/") || strings.HasPrefix(path, "cmd/") || strings.HasPrefix(path, "grammar/") {
			continue
		}
		if info, e := os.Lstat(path); e != nil || !info.Mode().IsRegular() {
			continue
		}
		b, e := os.ReadFile(path)
		if e != nil {
			return nil, e
		}
		if e = l.add(path, b); e != nil {
			return nil, e
		}
	}
	return l, nil
}

func (l *layout) cuts(moves map[string]string) int {
	location := func(k string) string {
		if next := moves[k]; next != "" {
			return next
		}
		return l.funcs[k].file
	}
	total := 0
	for key, fn := range l.funcs {
		for _, callee := range fn.calls {
			if _, ok := l.funcs[callee]; ok && location(key) != location(callee) {
				total++
			}
		}
	}
	return total
}

func (l *layout) inventory(limit int) (string, int) {
	// Count both incoming and outgoing edges. Moving a function also
	// separates it from neighbors in its original file.
	links := map[string]map[string]int{}
	link := func(k, file string) {
		if links[k] == nil {
			links[k] = map[string]int{}
		}
		links[k][file]++
	}
	for k, f := range l.funcs {
		for _, to := range f.calls {
			if x, ok := l.funcs[to]; ok && to != k {
				link(k, x.file)
				link(to, f.file)
			}
		}
	}
	type option struct {
		gain int
		line string
	}
	var options []option
	for k, files := range links {
		f := l.funcs[k]
		for dest, n := range files {
			gain := n - files[f.file]
			if gain <= 0 || len(l.files[dest].source)+f.code.End-f.code.Start > len(l.files[f.file].source) {
				continue
			}
			options = append(options, option{gain, fmt.Sprintf("%q: %q (from %s, -%d)\n", k, dest, filepath.Base(f.file), gain)})
		}
	}
	sort.Slice(options, func(i, j int) bool {
		if options[i].gain != options[j].gain {
			return options[i].gain > options[j].gain
		}
		return options[i].line < options[j].line
	})
	var b strings.Builder
	gain := 0
	for _, o := range options {
		if b.Len()+len(o.line) <= limit {
			b.WriteString(o.line)
			gain += o.gain
		}
	}
	return b.String(), gain
}

func (l *layout) relocate(moves map[string]string) (map[string][]byte, int, error) {
	if len(moves) == 0 || len(moves) > 24 {
		return nil, 0, errors.New("expected 1-24 moves")
	}
	touched := map[string]bool{}
	for key, to := range moves {
		f, ok := l.funcs[key]
		if _, exists := l.files[to]; !ok || !exists || to == f.file || filepath.Dir(to) != filepath.Dir(f.file) {
			return nil, 0, fmt.Errorf("unknown or cross-package move %q to %q", key, to)
		}
		touched[f.file] = true
		touched[to] = true
	}
	gain := l.cuts(nil) - l.cuts(moves)
	if gain < 2 {
		return nil, 0, errors.New("need at least two fewer cross-file call edges")
	}
	updates := map[string][]byte{}
	peak := 0
	for path := range touched {
		peak = max(peak, len(l.files[path].source))
	}
	for path := range touched {
		u := l.files[path]
		var omit []span
		var incoming []string
		for k, to := range moves {
			f := l.funcs[k]
			if f.file == path {
				omit = append(omit, f.code)
			}
			if to == path {
				incoming = append(incoming, k)
			}
		}
		sort.Slice(omit, func(i, j int) bool { return omit[i].Start < omit[j].Start })
		sort.Strings(incoming)
		var b bytes.Buffer
		last := 0
		for _, r := range omit {
			b.Write(u.source[last:r.Start])
			last = r.End
		}
		b.Write(u.source[last:])
		imports := map[string]string{}
		for k, v := range u.imports {
			imports[k] = v
		}
		for _, k := range incoming {
			f := l.funcs[k]
			for id, spec := range f.imports {
				if old, ok := imports[id]; ok && old != spec {
					return nil, 0, errors.New("import collision")
				}
				imports[id] = spec
			}
			b.WriteString("\n\n")
			b.Write(l.files[f.file].source[f.code.Start:f.code.End])
		}
		tree, err := parser.ParseFile(token.NewFileSet(), path, b.Bytes(), 0)
		if err != nil {
			return nil, 0, err
		}
		var specs []string
		for id := range selectors(tree) {
			if v := imports[id]; v != "" {
				specs = append(specs, v)
			}
		}
		sort.Strings(specs)
		header := ""
		if len(specs) > 0 {
			header = "\nimport (\n" + strings.Join(specs, "\n") + "\n)\n"
		}
		raw := b.String()
		result, err := format.Source([]byte(raw[:u.header.Start] + header + raw[u.header.End:]))
		if err != nil {
			return nil, 0, err
		}
		if len(result) > peak {
			return nil, 0, errors.New("largest affected file grew")
		}
		updates[path] = result
	}
	return updates, gain, nil
}
