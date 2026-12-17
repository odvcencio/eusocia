// Package compiler implements the static Eusocia compiler: binding
// (dialect/schema resolution), graph lowering (AST to IR), and checking
// (semantic validation of the IR). Compilation never executes user code.
package compiler

import (
	"fmt"
	"maps"
	"sort"
	"strconv"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/dialect/core"
	"github.com/odvcencio/eusocia/internal/ast"
)

// Options controls compilation.
type Options struct {
	Dialects    []eusocia.Dialect
	Target      eusocia.Target
	AllowSunset bool
	MaxExpand   int
	Params      map[string]eusocia.Value
}

// Resolve unit-bearing overrides only after binding the declarations. A
// string parameter like a branch named "1h" must stay a string. Both the
// static controls and the IR inputs need the same typed value.
func (b *binder) resolveUnits(params map[string]eusocia.Value) map[string]eusocia.Value {
	if len(params) == 0 {
		return params
	}
	resolved := maps.Clone(params)
	for _, p := range b.params {
		v, ok := params[p.Name]
		if !ok {
			continue
		}
		want := typeFromAST(p.Type).Kind
		if want != eusocia.TypeDuration && want != eusocia.TypeBytes && want != eusocia.TypeMoney {
			continue
		}
		if eusocia.TypeKind(v.Kind) == want {
			continue
		}
		var raw string
		switch v.Kind {
		case eusocia.ValueString:
			raw = v.String
		case eusocia.ValueInt:
			raw = strconv.FormatInt(v.Int, 10)
		case eusocia.ValueDecimal:
			raw = v.Decimal
		}
		var err error
		var typed eusocia.Value
		switch want {
		case eusocia.TypeDuration:
			typed.Kind = eusocia.ValueDuration
			typed.Duration, err = ast.DecodeDuration(raw)
		case eusocia.TypeBytes:
			typed.Kind = eusocia.ValueBytes
			typed.Bytes, err = ast.DecodeByteSize(raw)
		case eusocia.TypeMoney:
			typed.Kind = eusocia.ValueMoney
			typed.Money.Currency = "USD"
			typed.Money.Micros, err = ast.DecodeMoneyUSD("$" + strings.TrimPrefix(raw, "$"))
		}
		if err != nil {
			b.diags = append(b.diags, eusocia.Diagnostic{
				Code: "EUS1201", Severity: eusocia.SeverityError, Primary: p.Span,
				Message: fmt.Sprintf("parameter %q expects %s: %v", p.Name, want, err),
			})
			continue
		}
		resolved[p.Name] = typed
	}
	return resolved
}

const defaultMaxExpand = 256

// normalizeOptions applies defaults: core.Dialect() is always registered
// (in addition to any caller-supplied dialects) and MaxExpand defaults
// to 256.
func normalizeOptions(opts Options) Options {
	out := opts
	if out.MaxExpand <= 0 {
		out.MaxExpand = defaultMaxExpand
	}
	hasCore := false
	for _, d := range out.Dialects {
		if d != nil && d.ID().Name == "core" {
			hasCore = true
			break
		}
	}
	if !hasCore {
		ds := make([]eusocia.Dialect, 0, len(out.Dialects)+1)
		ds = append(ds, out.Dialects...)
		ds = append(ds, core.Dialect())
		out.Dialects = ds
	}
	return out
}

// attrPair is one named attribute (from a block body attribute statement
// or a named argument) together with its source span.
type attrPair struct {
	name  string
	value ast.Expr
	span  eusocia.Span
}

// defaultsScope is a lexical `defaults` block: attributes applying to
// every kind (kind == "") or to one kind within its scope.
type defaultsScope struct {
	kind  string
	attrs []attrPair
	retry *ast.RetryClause
}

// bodyParts is a partitioned block body.
type bodyParts struct {
	attrs      []attrPair
	positional []ast.Expr
	children   []ast.Item
	after      []string
	retry      *ast.RetryClause
	yield      ast.Expr
}

func partitionBlock(be *ast.BlockExpr) bodyParts {
	var p bodyParts
	for _, a := range be.Args {
		if a.Name != "" {
			p.attrs = append(p.attrs, attrPair{name: a.Name, value: a.Value, span: a.Span})
		} else {
			p.positional = append(p.positional, a.Value)
		}
	}
	partitionItems(be.Body, &p)
	return p
}

func partitionLoop(le *ast.LoopExpr) bodyParts {
	var p bodyParts
	for _, a := range le.Args {
		if a.Name != "" {
			p.attrs = append(p.attrs, attrPair{name: a.Name, value: a.Value, span: a.Span})
		} else {
			p.positional = append(p.positional, a.Value)
		}
	}
	partitionItems(le.Body, &p)
	return p
}

func partitionItems(items []ast.Item, p *bodyParts) {
	for _, it := range items {
		switch v := it.(type) {
		case *ast.Attribute:
			if v.Name == "yield" {
				p.yield = v.Value
			} else {
				p.attrs = append(p.attrs, attrPair{name: v.Name, value: v.Value, span: v.Span})
			}
		case *ast.YieldStmt:
			p.yield = v.Value
		case *ast.AfterClause:
			p.after = append(p.after, v.Deps...)
		case *ast.RetryClause:
			p.retry = v
		default:
			p.children = append(p.children, it)
		}
	}
}

func attrPairsFromItems(items []ast.Item) []attrPair {
	var out []attrPair
	for _, it := range items {
		if a, ok := it.(*ast.Attribute); ok && a.Name != "yield" {
			out = append(out, attrPair{name: a.Name, value: a.Value, span: a.Span})
		}
	}
	return out
}

func retryFromItems(items []ast.Item) *ast.RetryClause {
	var r *ast.RetryClause
	for _, it := range items {
		if rc, ok := it.(*ast.RetryClause); ok {
			r = rc
		}
	}
	return r
}

func scopeFromDefaults(dd *ast.DefaultsDecl) defaultsScope {
	return defaultsScope{kind: dd.Kind, attrs: attrPairsFromItems(dd.Body), retry: retryFromItems(dd.Body)}
}

func cloneDefaults(in []defaultsScope) []defaultsScope {
	if in == nil {
		return nil
	}
	out := make([]defaultsScope, len(in))
	copy(out, in)
	return out
}

// scopeApplies reports whether a defaults scope applies to res.
func scopeApplies(scope defaultsScope, res resolvedKind, aliases map[string]string) bool {
	k := strings.TrimSpace(scope.kind)
	if k == "" {
		return true
	}
	if strings.Contains(k, ".") {
		parts := strings.Split(k, ".")
		prefix, name := parts[0], strings.Join(parts[1:], ".")
		dname := prefix
		if target, ok := aliases[prefix]; ok {
			dname = target
		}
		return name == res.Name && dname == res.Dialect
	}
	return k == res.Name
}

// genericAttrNames are attribute names accepted on any kind (generic
// controls and common process attributes). They also serve as spelling
// suggestion candidates.
var genericAttrNames = []string{
	"after", "argv", "axes", "backoff", "budget", "cache", "collection",
	"command", "condition", "concurrency", "description", "env", "fallback",
	"from", "image", "input", "inputs", "key", "keys", "max", "model",
	"notes", "output", "outputs", "path", "paths", "prompt", "retry",
	"seed", "timeout", "until", "when", "working_dir", "yield",
}

var genericAttrSet = func() map[string]bool {
	m := make(map[string]bool, len(genericAttrNames))
	for _, n := range genericAttrNames {
		m[n] = true
	}
	return m
}()

// builtinExprFuncs are call names evaluated as expressions rather than
// resolved as dialect kinds.
var builtinExprFuncs = map[string]bool{
	"secret": true, "artifact": true, "env": true, "getenv": true,
	"manifest": true, "file_pairs": true, "glob": true, "group_by": true, "batches": true,
}

// resolvedKind is the result of dialect/kind resolution.
type resolvedKind struct {
	Dialect    string
	DialectRef eusocia.DialectRef
	Name       string
	Spec       eusocia.KindSpec
	HasSpec    bool
}

func (r resolvedKind) display() string {
	if r.Dialect != "" {
		return r.Dialect + "." + r.Name
	}
	return r.Name
}

// binder holds registration-time state for a compilation.
type binder struct {
	opts       Options
	file       *ast.File
	dialects   map[string]eusocia.Dialect
	schemas    map[string]eusocia.Schema
	aliases    map[string]string
	params     []*ast.ParamDecl
	paramMap   map[string]*ast.ParamDecl
	fns        map[string]*ast.FnDecl
	templates  map[string]*ast.TemplateDecl
	used       map[string]eusocia.DialectRef
	unionAttrs map[string]bool
	diags      []eusocia.Diagnostic
}

func newBinder(file *ast.File, opts Options) *binder {
	b := &binder{
		opts:       opts,
		file:       file,
		dialects:   make(map[string]eusocia.Dialect),
		schemas:    make(map[string]eusocia.Schema),
		aliases:    make(map[string]string),
		paramMap:   make(map[string]*ast.ParamDecl),
		fns:        make(map[string]*ast.FnDecl),
		templates:  make(map[string]*ast.TemplateDecl),
		used:       make(map[string]eusocia.DialectRef),
		unionAttrs: make(map[string]bool),
	}
	for _, d := range opts.Dialects {
		if d == nil {
			continue
		}
		ref := d.ID()
		name := ref.Name
		if name == "" {
			continue
		}
		if _, exists := b.dialects[name]; exists {
			continue
		}
		b.dialects[name] = d
		b.schemas[name] = d.Schema()
		if _, ok := b.aliases[name]; !ok {
			b.aliases[name] = name
		}
	}
	for _, schema := range b.schemas {
		for _, spec := range schema.Kinds {
			for attrName := range spec.Attributes {
				b.unionAttrs[attrName] = true
			}
		}
	}
	for n := range genericAttrSet {
		b.unionAttrs[n] = true
	}
	if file != nil {
		b.collectDecls(file.Items)
	}
	return b
}

func lastSegment(s string) string {
	if idx := strings.LastIndex(s, "."); idx >= 0 {
		return s[idx+1:]
	}
	return s
}

func bareName(name string) string {
	return lastSegment(name)
}

func (b *binder) markUsed(dialectName string) {
	if d, ok := b.dialects[dialectName]; ok {
		b.used[dialectName] = d.ID()
	}
}

func (b *binder) dialectNames() []string {
	names := make([]string, 0, len(b.dialects))
	for n := range b.dialects {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// collectDecls registers use/param/fn/template declarations found
// anywhere in the file (top level in practice).
func (b *binder) collectDecls(items []ast.Item) {
	for _, it := range items {
		switch v := it.(type) {
		case *ast.UseDecl:
			b.registerUse(v)
		case *ast.ParamDecl:
			if _, ok := b.paramMap[v.Name]; !ok {
				b.paramMap[v.Name] = v
				b.params = append(b.params, v)
			}
		case *ast.FnDecl:
			if v.Name != "" {
				if _, ok := b.fns[v.Name]; !ok {
					b.fns[v.Name] = v
				}
			}
			if v.Body != nil {
				b.collectDeclsFromExpr(v.Body)
			}
		case *ast.TemplateDecl:
			if v.Name != "" {
				if _, ok := b.templates[v.Name]; !ok {
					b.templates[v.Name] = v
				}
			}
			b.collectDecls(v.Body)
		case *ast.BlockExpr:
			b.collectDecls(v.Body)
		case *ast.LoopExpr:
			b.collectDecls(v.Body)
		case *ast.ForDecl:
			b.collectDecls(v.Body)
		case *ast.DefaultsDecl:
			b.collectDecls(v.Body)
		case *ast.PipeExpr:
			if v.Head != nil {
				b.collectDecls([]ast.Item{pipeNodeItem(v.Head)})
			}
			for _, step := range v.Steps {
				for _, tgt := range step.Targets {
					b.collectDecls([]ast.Item{pipeNodeItem(tgt)})
				}
			}
		}
	}
}

func (b *binder) collectDeclsFromExpr(e ast.Expr) {
	switch v := e.(type) {
	case *ast.PipeExpr:
		if v.Head != nil {
			b.collectDecls([]ast.Item{pipeNodeItem(v.Head)})
		}
		for _, step := range v.Steps {
			for _, tgt := range step.Targets {
				b.collectDecls([]ast.Item{pipeNodeItem(tgt)})
			}
		}
	case *ast.BlockExpr:
		b.collectDecls(v.Body)
	case *ast.LoopExpr:
		b.collectDecls(v.Body)
	case *ast.CallExpr:
		for _, a := range v.Args {
			b.collectDeclsFromExpr(a.Value)
		}
	case *ast.ListExpr:
		for _, el := range v.Elements {
			b.collectDeclsFromExpr(el)
		}
	case *ast.RecordExpr:
		for _, f := range v.Fields {
			b.collectDeclsFromExpr(f.Value)
		}
	case *ast.BinaryExpr:
		b.collectDeclsFromExpr(v.Left)
		b.collectDeclsFromExpr(v.Right)
	case *ast.UnaryExpr:
		b.collectDeclsFromExpr(v.Right)
	}
}

func (b *binder) registerUse(u *ast.UseDecl) {
	provider := strings.TrimSpace(u.Provider)
	if provider == "" {
		return
	}
	alias := strings.TrimSpace(u.Alias)
	if alias == "" {
		alias = lastSegment(provider)
	}
	target := provider
	if _, ok := b.dialects[target]; !ok {
		if _, ok := b.dialects[lastSegment(provider)]; ok {
			target = lastSegment(provider)
		}
	}
	b.aliases[alias] = target
	if _, ok := b.dialects[target]; ok {
		b.markUsed(target)
		return
	}
	b.diags = append(b.diags, eusocia.Diagnostic{
		Code:     "EUS1101",
		Severity: eusocia.SeverityError,
		Message:  fmt.Sprintf("unknown dialect %q in use declaration", provider),
		Primary:  u.Span,
	})
}

// resolveKind resolves a (possibly qualified) kind name. When emit is
// true it reports EUS1101 (unknown dialect) / EUS1102 (unknown or
// ambiguous kind) diagnostics.
func (b *binder) resolveKind(name string, span eusocia.Span, emit bool) (resolvedKind, bool) {
	parts := strings.Split(name, ".")
	if len(parts) >= 2 {
		prefix := parts[0]
		kindName := strings.Join(parts[1:], ".")
		dname, ok := b.aliases[prefix]
		if !ok {
			if emit {
				b.diags = append(b.diags, eusocia.Diagnostic{
					Code:     "EUS1101",
					Severity: eusocia.SeverityError,
					Message:  fmt.Sprintf("unknown dialect %q", prefix),
					Primary:  span,
				})
			}
			return resolvedKind{Dialect: prefix, Name: kindName}, false
		}
		dialect, ok := b.dialects[dname]
		if !ok {
			if emit {
				b.diags = append(b.diags, eusocia.Diagnostic{
					Code:     "EUS1101",
					Severity: eusocia.SeverityError,
					Message:  fmt.Sprintf("unknown dialect %q", prefix),
					Primary:  span,
				})
			}
			return resolvedKind{Dialect: dname, Name: kindName}, false
		}
		spec, ok := b.schemas[dname].Kinds[kindName]
		if !ok {
			if emit {
				b.diags = append(b.diags, eusocia.Diagnostic{
					Code:     "EUS1102",
					Severity: eusocia.SeverityError,
					Message:  fmt.Sprintf("unknown kind %q in dialect %q", kindName, dname),
					Primary:  span,
				})
			}
			return resolvedKind{Dialect: dname, DialectRef: dialect.ID(), Name: kindName}, false
		}
		b.markUsed(dname)
		return resolvedKind{Dialect: dname, DialectRef: dialect.ID(), Name: kindName, Spec: spec, HasSpec: true}, true
	}

	// Unqualified: must match exactly one registered dialect.
	var matches []resolvedKind
	for _, dname := range b.dialectNames() {
		if spec, ok := b.schemas[dname].Kinds[name]; ok {
			matches = append(matches, resolvedKind{
				Dialect:    dname,
				DialectRef: b.dialects[dname].ID(),
				Name:       name,
				Spec:       spec,
				HasSpec:    true,
			})
		}
	}
	if len(matches) == 0 {
		if emit {
			b.diags = append(b.diags, eusocia.Diagnostic{
				Code:     "EUS1102",
				Severity: eusocia.SeverityError,
				Message:  fmt.Sprintf("unknown kind %q", name),
				Primary:  span,
			})
		}
		return resolvedKind{Dialect: "core", Name: name}, false
	}
	if len(matches) > 1 {
		var nonCore []resolvedKind
		for _, m := range matches {
			if m.Dialect != "core" {
				nonCore = append(nonCore, m)
			}
		}
		if len(nonCore) > 0 {
			matches = nonCore
		}
	}
	if len(matches) > 1 {
		if emit {
			names := make([]string, len(matches))
			for i, m := range matches {
				names[i] = m.Dialect
			}
			b.diags = append(b.diags, eusocia.Diagnostic{
				Code:     "EUS1102",
				Severity: eusocia.SeverityError,
				Message:  fmt.Sprintf("ambiguous kind %q: defined by dialects %s", name, strings.Join(names, ", ")),
				Primary:  span,
			})
		}
		return matches[0], false
	}
	b.markUsed(matches[0].Dialect)
	return matches[0], true
}

func (b *binder) isTemplate(name string) bool {
	_, ok := b.templates[name]
	return ok && !strings.Contains(name, ".")
}

func (b *binder) isFn(name string) bool {
	_, ok := b.fns[name]
	return ok && !strings.Contains(name, ".")
}

// bind walks the whole file validating kinds and attributes.
func (b *binder) bind() []eusocia.Diagnostic {
	if b.file != nil {
		b.walkItems(b.file.Items, nil)
		b.checkRecursiveDecls()
	}
	return b.diags
}

func (b *binder) walkItems(items []ast.Item, stack []defaultsScope) {
	cur := cloneDefaults(stack)
	for _, it := range items {
		switch v := it.(type) {
		case *ast.DefaultsDecl:
			b.validateDefaults(v)
			cur = append(cur, scopeFromDefaults(v))
			// Validate any nested non-attribute items under the new scope.
			var nested []ast.Item
			for _, child := range v.Body {
				switch child.(type) {
				case *ast.Attribute, *ast.RetryClause, *ast.YieldStmt:
				default:
					nested = append(nested, child)
				}
			}
			if len(nested) > 0 {
				b.walkItems(nested, cur)
			}
		case *ast.BlockExpr:
			b.walkBlock(v, cur)
		case *ast.LoopExpr:
			b.walkLoop(v, cur)
		case *ast.PipeExpr:
			b.walkPipeNode(v.Head, cur)
			for _, step := range v.Steps {
				for _, tgt := range step.Targets {
					b.walkPipeNode(tgt, cur)
				}
			}
		case *ast.CallExpr:
			b.walkCallItem(v, cur)
		case *ast.ForDecl:
			for _, a := range []ast.Expr{v.Collection} {
				b.walkExpr(a)
			}
			b.walkItems(v.Body, cur)
		case *ast.TemplateDecl:
			b.walkItems(v.Body, nil)
		case *ast.FnDecl:
			b.walkExpr(v.Body)
		case *ast.LetDecl:
			b.walkExpr(v.Value)
		case *ast.ParamDecl:
			b.walkExpr(v.Default)
		default:
			// IdentExpr, Attribute, AfterClause, RetryClause, YieldStmt,
			// UseDecl, TargetDecl: nothing to bind at this level.
		}
	}
}

func (b *binder) walkPipeNode(pn ast.PipeNode, stack []defaultsScope) {
	switch v := pn.(type) {
	case *ast.BlockExpr:
		b.walkBlock(v, stack)
	case *ast.CallExpr:
		b.walkCallItem(v, stack)
	case *ast.LoopExpr:
		b.walkLoop(v, stack)
	case *ast.IdentExpr:
		// Bare pipe target: a kind reference or an existing label.
		name := strings.Join(v.Parts, ".")
		if len(v.Parts) == 1 {
			if _, isLabel := b.templates[name]; isLabel {
				return
			}
		}
		if _, ok := b.resolveKind(name, v.Span, false); ok {
			// Resolved kind without body/args: nothing to validate, and
			// missing-required checks do not apply to bare references
			// that may denote existing sibling labels.
			return
		}
	}
}

func (b *binder) walkBlock(be *ast.BlockExpr, stack []defaultsScope) {
	name := be.Kind
	parts := partitionBlock(be)
	if b.isTemplate(name) {
		for _, p := range parts.attrs {
			b.walkExpr(p.value)
		}
		b.walkItems(parts.children, stack)
		return
	}
	if name == "cache" {
		b.validateCacheAttrs(parts.attrs, be.Span)
		return
	}
	res, ok := b.resolveKind(name, be.Span, true)
	b.validateAttrs(res, ok, parts.attrs, stack, be.Span, name, true)
	for _, p := range parts.attrs {
		b.walkExpr(p.value)
	}
	b.walkItems(parts.children, stack)
}

func (b *binder) walkLoop(le *ast.LoopExpr, stack []defaultsScope) {
	parts := partitionLoop(le)
	res, ok := b.resolveKind("loop", le.Span, true)
	b.validateAttrs(res, ok, parts.attrs, stack, le.Span, "loop", true)
	for _, p := range parts.attrs {
		b.walkExpr(p.value)
	}
	b.walkExpr(le.Condition)
	b.walkItems(parts.children, stack)
}

func (b *binder) walkCallItem(ce *ast.CallExpr, stack []defaultsScope) {
	callee := ce.Callee
	if builtinExprFuncs[callee] || b.isFn(callee) || b.isTemplate(callee) {
		for _, a := range ce.Args {
			b.walkExpr(a.Value)
		}
		return
	}
	res, ok := b.resolveKind(callee, ce.Span, true)
	var pairs []attrPair
	for _, a := range ce.Args {
		if a.Name != "" {
			pairs = append(pairs, attrPair{name: a.Name, value: a.Value, span: a.Span})
		}
	}
	b.validateAttrs(res, ok, pairs, stack, ce.Span, callee, true)
	for _, a := range ce.Args {
		b.walkExpr(a.Value)
	}
}

func (b *binder) walkExpr(e ast.Expr) {
	switch v := e.(type) {
	case *ast.CallExpr:
		for _, a := range v.Args {
			b.walkExpr(a.Value)
		}
	case *ast.ListExpr:
		for _, el := range v.Elements {
			b.walkExpr(el)
		}
	case *ast.RecordExpr:
		for _, f := range v.Fields {
			b.walkExpr(f.Value)
		}
	case *ast.BinaryExpr:
		b.walkExpr(v.Left)
		b.walkExpr(v.Right)
	case *ast.UnaryExpr:
		b.walkExpr(v.Right)
	case *ast.PipeExpr:
		b.walkPipeNode(v.Head, nil)
		for _, step := range v.Steps {
			for _, tgt := range step.Targets {
				b.walkPipeNode(tgt, nil)
			}
		}
	case *ast.BlockExpr:
		b.walkBlock(v, nil)
	case *ast.LoopExpr:
		b.walkLoop(v, nil)
	}
}

func (b *binder) validateCacheAttrs(pairs []attrPair, span eusocia.Span) {
	seen := map[string]bool{}
	for _, p := range pairs {
		if seen[p.name] {
			b.diags = append(b.diags, eusocia.Diagnostic{
				Code:     "EUS1104",
				Severity: eusocia.SeverityError,
				Message:  fmt.Sprintf("duplicate attribute %q for kind %q", p.name, "cache"),
				Primary:  p.span,
			})
			continue
		}
		seen[p.name] = true
		switch p.name {
		case "key", "keys", "paths", "path":
		default:
			b.diags = append(b.diags, b.unknownAttrDiag(p.name, "cache", nil, p.span))
		}
	}
	_ = span
}

func (b *binder) validateDefaults(dd *ast.DefaultsDecl) {
	pairs := attrPairsFromItems(dd.Body)
	seen := map[string]bool{}
	for _, p := range pairs {
		if seen[p.name] {
			b.diags = append(b.diags, eusocia.Diagnostic{
				Code:     "EUS1104",
				Severity: eusocia.SeverityError,
				Message:  fmt.Sprintf("duplicate attribute %q in defaults", p.name),
				Primary:  p.span,
			})
			continue
		}
		seen[p.name] = true
		if dd.Kind == "" {
			if !b.unionAttrs[p.name] {
				b.diags = append(b.diags, b.unknownAttrDiag(p.name, "defaults", nil, p.span))
			}
			continue
		}
	}
	if dd.Kind != "" {
		res, ok := b.resolveKind(dd.Kind, dd.Span, true)
		if ok {
			for _, p := range pairs {
				if !b.attrKnown(res, p.name) {
					b.diags = append(b.diags, b.unknownAttrDiag(p.name, res.display(), &res, p.span))
				}
			}
		}
	}
}

// attrKnown reports whether name is declared by res or is a widely known
// generic attribute (union of all dialect attributes plus generic
// control names). Matrix axes are always known.
func (b *binder) attrKnown(res resolvedKind, name string) bool {
	if res.HasSpec {
		if _, ok := res.Spec.Attributes[name]; ok {
			return true
		}
	}
	if res.Name == "matrix" {
		return true
	}
	if genericAttrSet[name] {
		return true
	}
	return b.unionAttrs[name]
}

func (b *binder) unknownAttrDiag(name, display string, res *resolvedKind, span eusocia.Span) eusocia.Diagnostic {
	msg := fmt.Sprintf("unknown attribute %q for kind %q", name, display)
	candidates := append([]string(nil), genericAttrNames...)
	if res != nil && res.HasSpec {
		for attrName := range res.Spec.Attributes {
			candidates = append(candidates, attrName)
		}
	}
	if suggestion, ok := suggestName(name, candidates); ok {
		msg += fmt.Sprintf("; Did you mean %q?", suggestion)
	}
	return eusocia.Diagnostic{
		Code:     "EUS1103",
		Severity: eusocia.SeverityError,
		Message:  msg,
		Primary:  span,
	}
}

func (b *binder) validateAttrs(res resolvedKind, ok bool, pairs []attrPair, stack []defaultsScope, span eusocia.Span, display string, checkRequired bool) {
	seen := map[string]bool{}
	provided := map[string]bool{}
	for _, p := range pairs {
		provided[p.name] = true
		if seen[p.name] {
			b.diags = append(b.diags, eusocia.Diagnostic{
				Code:     "EUS1104",
				Severity: eusocia.SeverityError,
				Message:  fmt.Sprintf("duplicate attribute %q for kind %q", p.name, display),
				Primary:  p.span,
			})
			continue
		}
		seen[p.name] = true
		if !ok {
			continue
		}
		if !b.attrKnown(res, p.name) {
			b.diags = append(b.diags, b.unknownAttrDiag(p.name, display, &res, p.span))
		}
	}
	if !ok || !checkRequired || !res.HasSpec {
		return
	}
	// Deterministic required-attribute order.
	var required []string
	for name, spec := range res.Spec.Attributes {
		if spec.Required {
			required = append(required, name)
		}
	}
	sort.Strings(required)
	for _, name := range required {
		if provided[name] {
			continue
		}
		satisfied := false
		for _, scope := range stack {
			if !scopeApplies(scope, res, b.aliases) {
				continue
			}
			for _, dp := range scope.attrs {
				if dp.name == name {
					satisfied = true
					break
				}
			}
			if satisfied {
				break
			}
		}
		if !satisfied {
			b.diags = append(b.diags, eusocia.Diagnostic{
				Code:     "EUS1105",
				Severity: eusocia.SeverityError,
				Message:  fmt.Sprintf("missing required attribute %q for kind %q", name, display),
				Primary:  span,
			})
		}
	}
}

// suggestName returns the unique closest candidate within a bounded
// Levenshtein distance, if unambiguous.
func suggestName(name string, candidates []string) (string, bool) {
	threshold := 2
	if len([]rune(name)) >= 8 {
		threshold = 3
	}
	seen := map[string]bool{}
	best := ""
	bestDist := -1
	ambiguous := false
	for _, cand := range candidates {
		if seen[cand] {
			continue
		}
		seen[cand] = true
		d := levenshtein(name, cand)
		if bestDist == -1 || d < bestDist {
			best, bestDist, ambiguous = cand, d, false
		} else if d == bestDist && cand != best {
			ambiguous = true
		}
	}
	if ambiguous || bestDist < 0 || bestDist > threshold {
		return "", false
	}
	return best, true
}

func levenshtein(a, b string) int {
	na, nb := 0, 0
	for range a {
		na++
	}
	for range b {
		nb++
	}
	if na == 0 {
		return nb
	}
	if nb == 0 {
		return na
	}
	if nb > na {
		a, b = b, a
		na, nb = nb, na
	}
	row := make([]int, nb+1)
	for j := range row {
		row[j] = j
	}
	i := 0
	for _, ca := range a {
		i++
		diagonal := row[0]
		row[0] = i
		j := 0
		for _, cb := range b {
			j++
			above := row[j]
			cost := 1
			if ca == cb {
				cost = 0
			}
			deletion := above + 1
			insertion := row[j-1] + 1
			substitution := diagonal + cost
			if insertion < deletion {
				deletion = insertion
			}
			if substitution < deletion {
				deletion = substitution
			}
			row[j] = deletion
			diagonal = above
		}
	}
	return row[nb]
}

// checkRecursiveDecls statically detects recursive template/fn call
// graphs (EUS1401), even for declarations that are never invoked.
func (b *binder) checkRecursiveDecls() {
	names := map[string]bool{}
	for n := range b.templates {
		names[n] = true
	}
	for n := range b.fns {
		names[n] = true
	}
	if len(names) == 0 {
		return
	}
	edges := map[string][]string{}
	addEdge := func(from, to string) {
		if !names[to] {
			return
		}
		for _, existing := range edges[from] {
			if existing == to {
				return
			}
		}
		edges[from] = append(edges[from], to)
	}
	var collectExpr func(ast.Expr, string)
	var collectItems func([]ast.Item, string)
	collectExpr = func(e ast.Expr, from string) {
		switch v := e.(type) {
		case *ast.CallExpr:
			addEdge(from, bareName(v.Callee))
			if !strings.Contains(v.Callee, ".") {
				addEdge(from, v.Callee)
			}
			for _, a := range v.Args {
				collectExpr(a.Value, from)
			}
		case *ast.ListExpr:
			for _, el := range v.Elements {
				collectExpr(el, from)
			}
		case *ast.RecordExpr:
			for _, f := range v.Fields {
				collectExpr(f.Value, from)
			}
		case *ast.BinaryExpr:
			collectExpr(v.Left, from)
			collectExpr(v.Right, from)
		case *ast.UnaryExpr:
			collectExpr(v.Right, from)
		case *ast.PipeExpr:
			collectExpr(v.Head, from)
			for _, step := range v.Steps {
				for _, tgt := range step.Targets {
					collectExpr(tgt, from)
				}
			}
		case *ast.BlockExpr:
			collectItems([]ast.Item{v}, from)
		case *ast.LoopExpr:
			collectItems([]ast.Item{v}, from)
		case *ast.IdentExpr:
			if len(v.Parts) == 1 {
				addEdge(from, v.Parts[0])
			}
		}
	}
	collectItems = func(items []ast.Item, from string) {
		for _, it := range items {
			switch v := it.(type) {
			case *ast.BlockExpr:
				if !strings.Contains(v.Kind, ".") {
					addEdge(from, v.Kind)
				}
				for _, a := range v.Args {
					collectExpr(a.Value, from)
				}
				collectItems(v.Body, from)
			case *ast.LoopExpr:
				for _, a := range v.Args {
					collectExpr(a.Value, from)
				}
				collectItems(v.Body, from)
				collectExpr(v.Condition, from)
			case *ast.CallExpr:
				collectExpr(v, from)
			case *ast.PipeExpr:
				collectExpr(v, from)
			case *ast.ForDecl:
				collectExpr(v.Collection, from)
				collectItems(v.Body, from)
			case *ast.LetDecl:
				collectExpr(v.Value, from)
			case *ast.Attribute:
				collectExpr(v.Value, from)
			case *ast.YieldStmt:
				collectExpr(v.Value, from)
			case *ast.RetryClause:
				if v.Fallback != nil {
					collectExpr(v.Fallback, from)
				}
			case *ast.DefaultsDecl:
				collectItems(v.Body, from)
			case *ast.TemplateDecl:
				collectItems(v.Body, from)
			}
		}
	}
	for name, decl := range b.templates {
		collectItems(decl.Body, name)
	}
	for name, decl := range b.fns {
		collectExpr(decl.Body, name)
	}
	for k := range edges {
		sort.Strings(edges[k])
	}

	const (
		white = 0
		gray  = 1
		black = 2
	)
	color := map[string]int{}
	var stack []string
	reported := map[string]bool{}
	var visit func(string)
	visit = func(n string) {
		color[n] = gray
		stack = append(stack, n)
		for _, m := range edges[n] {
			switch color[m] {
			case gray:
				idx := 0
				for i, s := range stack {
					if s == m {
						idx = i
						break
					}
				}
				path := append(append([]string(nil), stack[idx:]...), m)
				key := strings.Join(path, "->")
				if !reported[key] {
					reported[key] = true
					span := eusocia.Span{}
					if decl, ok := b.templates[n]; ok {
						span = decl.Span
					} else if decl, ok := b.fns[n]; ok {
						span = decl.Span
					}
					b.diags = append(b.diags, eusocia.Diagnostic{
						Code:     "EUS1401",
						Severity: eusocia.SeverityError,
						Message:  fmt.Sprintf("recursive expansion: %s", strings.Join(path, " -> ")),
						Primary:  span,
					})
				}
			case white:
				visit(m)
			}
		}
		stack = stack[:len(stack)-1]
		color[n] = black
	}
	sortedNames := make([]string, 0, len(names))
	for n := range names {
		sortedNames = append(sortedNames, n)
	}
	sort.Strings(sortedNames)
	for _, n := range sortedNames {
		if color[n] == white {
			visit(n)
		}
	}
}
