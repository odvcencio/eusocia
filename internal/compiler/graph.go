package compiler

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/internal/ast"
)

// compiler holds graph-lowering state.
type compiler struct {
	opts           Options
	b              *binder
	file           *ast.File
	diags          []eusocia.Diagnostic
	expand         int
	expandReported bool
	stack          []string
	lifecycle      *eusocia.LifecycleConfig
	telemetry      *eusocia.TelemetryConfig
	idSeen         map[string]eusocia.Span
	root           *scope
	unresolved     []*regionNames
	places         map[string]place
	pipePairs      map[string]eusocia.Span
	lists          int // the number of lists that were written out item by item
	// settled holds the names and strings that settle is done with. For a
	// string it has the text.
	settled map[ast.Expr]eusocia.Value
}

// bodyCtx is the lowering context for the direct items of one region.
type bodyCtx struct {
	reg      *eusocia.Region
	idScope  string
	env      map[string]ast.Expr
	defaults []defaultsScope
	scope    *scope
	// definedIn says where the values of let, of template arguments and of list
	// items stand.
	definedIn map[string]*scope
	names     *regionNames
	owner     bool
	lastID    string
}

type loweredPair struct {
	pair attrPair
	expr eusocia.Expr
}

func (c *compiler) diag(code string, sev eusocia.Severity, msg string, span eusocia.Span) {
	c.diags = append(c.diags, eusocia.Diagnostic{Code: code, Severity: sev, Message: msg, Primary: span})
}

func contradictoryMsg(pipeFrom, pipeTo string) string {
	return fmt.Sprintf("contradictory ordering: pipe orders %q before %q but after clause requires the reverse", pipeFrom, pipeTo)
}

func originFromSpan(sp eusocia.Span) eusocia.Origin {
	return eusocia.Origin{
		File:      sp.File,
		StartLine: sp.StartLine,
		StartCol:  sp.StartCol,
		EndLine:   sp.EndLine,
		EndCol:    sp.EndCol,
	}
}

func itemSpan(it ast.Item) eusocia.Span {
	switch v := it.(type) {
	case *ast.UseDecl:
		return v.Span
	case *ast.TargetDecl:
		return v.Span
	case *ast.ParamDecl:
		return v.Span
	case *ast.LetDecl:
		return v.Span
	case *ast.DefaultsDecl:
		return v.Span
	case *ast.TemplateDecl:
		return v.Span
	case *ast.FnDecl:
		return v.Span
	case *ast.ForDecl:
		return v.Span
	case *ast.AfterClause:
		return v.Span
	case *ast.RetryClause:
		return v.Span
	case *ast.Attribute:
		return v.Span
	case *ast.YieldStmt:
		return v.Span
	case *ast.IdentExpr:
		return v.Span
	case *ast.CallExpr:
		return v.Span
	case *ast.PipeExpr:
		return v.Span
	case *ast.BlockExpr:
		return v.Span
	case *ast.LoopExpr:
		return v.Span
	}
	return eusocia.Span{}
}

func exprSpan(e ast.Expr) eusocia.Span {
	switch v := e.(type) {
	case *ast.LiteralExpr:
		return v.Span
	case *ast.DurationLiteral:
		return v.Span
	case *ast.IdentExpr:
		return v.Span
	case *ast.CallExpr:
		return v.Span
	case *ast.ListExpr:
		return v.Span
	case *ast.RecordExpr:
		return v.Span
	case *ast.UnaryExpr:
		return v.Span
	case *ast.BinaryExpr:
		return v.Span
	case *ast.PipeExpr:
		return v.Span
	case *ast.BlockExpr:
		return v.Span
	case *ast.LoopExpr:
		return v.Span
	}
	return eusocia.Span{}
}

func sanitizeSegment(s string) string {
	if !strings.ContainsAny(s, " /\\") {
		return s
	}
	s = strings.ReplaceAll(s, " ", "_")
	s = strings.ReplaceAll(s, "/", "_")
	return strings.ReplaceAll(s, "\\", "_")
}

// lower builds the IR from the bound file.
func lower(file *ast.File, opts Options, b *binder) (*eusocia.IR, *compiler) {
	c := &compiler{
		opts:      opts,
		b:         b,
		file:      file,
		idSeen:    make(map[string]eusocia.Span),
		pipePairs: make(map[string]eusocia.Span),
		settled:   make(map[ast.Expr]eusocia.Value),
	}
	root := eusocia.Region{ID: "root", Kind: eusocia.RegionGraph}
	c.root = newScope(nil, true)
	bctx := &bodyCtx{
		reg:     &root,
		idScope: "root",
		env:     make(map[string]ast.Expr),
		scope:   c.root,
		names:   &regionNames{regionID: "root"},
		owner:   true,
	}
	if file != nil {
		c.processItems(file.Items, bctx)
	}
	c.resolveNames(&root)
	ir := &eusocia.IR{
		Version:   eusocia.IRVersion,
		Root:      root,
		Lifecycle: c.lifecycle,
		Telemetry: c.telemetry,
	}
	name := "main"
	if file != nil && file.Path != "" {
		name = strings.TrimSuffix(filepath.Base(file.Path), filepath.Ext(file.Path))
		if name == "" || name == "." {
			name = "main"
		}
	}
	ir.Metadata = eusocia.Metadata{Name: name}
	// Inputs from param declarations, in declaration order.
	for _, p := range b.params {
		param := eusocia.Parameter{
			Name:   p.Name,
			Type:   typeFromAST(p.Type),
			Origin: originFromSpan(p.Span),
		}
		if override, ok := opts.Params[p.Name]; ok {
			v := override
			param.Default = &v
		} else if p.Default != nil {
			if val, ok := c.evalStatic(p.Default, make(map[string]ast.Expr)); ok {
				v := val
				param.Default = &v
			}
		}
		ir.Inputs = append(ir.Inputs, param)
	}
	// Dialects actually used, deterministically sorted.
	if len(b.used) > 0 {
		refs := make([]eusocia.DialectRef, 0, len(b.used))
		for _, ref := range b.used {
			refs = append(refs, ref)
		}
		sort.Slice(refs, func(i, j int) bool {
			if refs[i].Name != refs[j].Name {
				return refs[i].Name < refs[j].Name
			}
			return refs[i].Version < refs[j].Version
		})
		ir.Dialects = refs
	}
	return ir, c
}

// graphDiagnostics returns diagnostics emitted during lowering. Compile
// stitches these together with binder and validation diagnostics.
func (c *compiler) addExpand(n int, span eusocia.Span, what string) {
	c.expand += n
	if c.expand > c.opts.MaxExpand && !c.expandReported {
		c.expandReported = true
		c.diag("EUS1403", eusocia.SeverityError,
			fmt.Sprintf("static expansion of %s exceeds maximum of %d expansions", what, c.opts.MaxExpand), span)
	}
}

func (c *compiler) derive(bctx *bodyCtx, delta map[string]ast.Expr, idScope string) *bodyCtx {
	nb := *bctx
	nb.env = maps.Clone(bctx.env)
	if nb.env == nil {
		nb.env = make(map[string]ast.Expr)
	}
	for k, v := range delta {
		nb.env[k] = v
	}
	nb.definedIn = maps.Clone(bctx.definedIn)
	if nb.definedIn == nil {
		nb.definedIn = make(map[string]*scope)
	}
	for k := range delta {
		nb.definedIn[k] = bctx.scope
	}
	nb.defaults = cloneDefaults(bctx.defaults)
	nb.owner = false
	if idScope != "" {
		// An item of a list or a use of a template. Its steps go into the same
		// region as everything else, but it has names of its own.
		nb.idScope = idScope
		nb.lastID = ""
		nb.scope = newScope(bctx.scope, false)
	}
	return &nb
}

func (c *compiler) childCtx(parent *bodyCtx, reg *eusocia.Region, env map[string]ast.Expr, defaults []defaultsScope) *bodyCtx {
	return &bodyCtx{
		reg:       reg,
		idScope:   reg.ID,
		env:       env,
		defaults:  cloneDefaults(defaults),
		scope:     newScope(parent.scope, true),
		definedIn: maps.Clone(parent.definedIn),
		names:     &regionNames{regionID: reg.ID},
		owner:     true,
	}
}

// processItems lowers a sequence of items into bctx.reg, returning the
// ID of the last created node/region (or "").
func (c *compiler) processItems(items []ast.Item, bctx *bodyCtx) string {
	last := ""
	for _, it := range items {
		var created string
		switch v := it.(type) {
		case *ast.DefaultsDecl:
			bctx.defaults = append(cloneDefaults(bctx.defaults), scopeFromDefaults(v))
		case *ast.LetDecl:
			c.define(bctx, v)
		case *ast.Attribute:
			if v.Name == "yield" {
				c.addYield(bctx, v.Value, v.Span)
			} else {
				c.diag("EUS1102", eusocia.SeverityError, fmt.Sprintf("the setting %q has no effect here: give it to a step or a stage", v.Name), v.Span)
			}
		case *ast.YieldStmt:
			c.addYield(bctx, v.Value, v.Span)
		case *ast.AfterClause:
			c.applyAfterToLast(bctx, v)
		case *ast.RetryClause:
			c.applyRetryToLast(bctx, v)
		default:
			created = c.processItem(it, bctx)
		}
		if created != "" {
			last = created
			bctx.lastID = created
		}
	}
	if bctx.owner {
		c.unresolved = append(c.unresolved, bctx.names)
	}
	return last
}

func (c *compiler) addYield(bctx *bodyCtx, value ast.Expr, span eusocia.Span) {
	if value == nil {
		return
	}
	expr := c.lowerExpr(value, bctx.env)
	bctx.reg.Yield = &expr
	c.collectEnd(bctx, expr, span)
}

func (c *compiler) define(bctx *bodyCtx, v *ast.LetDecl) {
	if v.Value == nil {
		return
	}
	bctx.env[v.Name] = c.settle(v.Value, bctx.env)
	if bctx.definedIn == nil {
		bctx.definedIn = map[string]*scope{}
	}
	bctx.definedIn[v.Name] = bctx.scope
}

func (bctx *bodyCtx) waitFor(names []string, to string, span eusocia.Span) {
	for _, name := range names {
		bctx.names.after = append(bctx.names.after, nameUse{in: bctx.scope, name: name, to: to, span: span})
	}
}

func (c *compiler) applyAfterToLast(bctx *bodyCtx, v *ast.AfterClause) {
	if bctx.lastID == "" {
		c.diag("EUS1102", eusocia.SeverityError, "after belongs to the step before it, and there is none here: write it inside the step", v.Span)
		return
	}
	bctx.waitFor(v.Deps, bctx.lastID, v.Span)
}

func (c *compiler) applyRetryToLast(bctx *bodyCtx, rc *ast.RetryClause) {
	if bctx.lastID == "" {
		c.diag("EUS1102", eusocia.SeverityError, "retry belongs to the step before it, and there is none here: write it inside the step", rc.Span)
		return
	}
	pol := c.retryPolicy(rc, bctx.env)
	for i := range bctx.reg.Nodes {
		if bctx.reg.Nodes[i].ID == bctx.lastID {
			bctx.reg.Nodes[i].Controls.Retry = pol
			return
		}
	}
	for i := range bctx.reg.Children {
		if bctx.reg.Children[i].ID == bctx.lastID {
			bctx.reg.Children[i].Controls.Retry = pol
			return
		}
	}
}

func (c *compiler) processItem(it ast.Item, bctx *bodyCtx) string {
	switch v := it.(type) {
	case *ast.BlockExpr:
		return c.processBlock(v, bctx)
	case *ast.LoopExpr:
		return c.processLoop(v, bctx)
	case *ast.PipeExpr:
		return c.processPipe(v, bctx)
	case *ast.CallExpr:
		return c.processCallItem(v, bctx)
	case *ast.IdentExpr:
		return c.processIdentItem(v, bctx)
	case *ast.ForDecl:
		return c.processFor(v, bctx)
	case *ast.LetDecl:
		c.define(bctx, v)
	case *ast.DefaultsDecl:
		bctx.defaults = append(cloneDefaults(bctx.defaults), scopeFromDefaults(v))
	case *ast.AfterClause:
		c.applyAfterToLast(bctx, v)
	case *ast.RetryClause:
		c.applyRetryToLast(bctx, v)
	case *ast.Attribute:
		if v.Name == "yield" {
			c.addYield(bctx, v.Value, v.Span)
		}
	case *ast.YieldStmt:
		c.addYield(bctx, v.Value, v.Span)
	default:
		// UseDecl, TargetDecl, ParamDecl, FnDecl, TemplateDecl: handled
		// by the binder; they produce no IR nodes themselves.
	}
	return ""
}

func (c *compiler) registerID(bctx *bodyCtx, id, segment, label string, span eusocia.Span) {
	if _, exists := c.idSeen[id]; exists {
		c.diag("EUS1301", eusocia.SeverityError, fmt.Sprintf("duplicate node identity %q", id), span)
	} else {
		c.idSeen[id] = span
	}
	bctx.scope.add(id, segment, label)
	bctx.lastID = id
}

func addEdge(reg *eusocia.Region, e eusocia.Edge) {
	for _, existing := range reg.Edges {
		if existing.From == e.From && existing.To == e.To && existing.Kind == e.Kind {
			return
		}
	}
	reg.Edges = append(reg.Edges, e)
}

// effectiveAttrs merges applicable defaults (in scope order) under the
// invocation's own attributes, returning the merged pairs (last wins
// per name, first position retained) and any retry clause inherited
// from defaults.
func (c *compiler) effectiveAttrs(own []attrPair, res resolvedKind, bctx *bodyCtx) ([]attrPair, *ast.RetryClause) {
	var out []attrPair
	index := map[string]int{}
	apply := func(pairs []attrPair) {
		for _, p := range pairs {
			if idx, ok := index[p.name]; ok {
				out[idx] = p
			} else {
				index[p.name] = len(out)
				out = append(out, p)
			}
		}
	}
	var inheritedRetry *ast.RetryClause
	for _, scope := range bctx.defaults {
		if !scopeApplies(scope, res, c.b.aliases) {
			continue
		}
		apply(scope.attrs)
		if scope.retry != nil {
			inheritedRetry = scope.retry
		}
	}
	apply(own)
	return out, inheritedRetry
}

func lowerPairs(c *compiler, pairs []attrPair, env map[string]ast.Expr) []loweredPair {
	out := make([]loweredPair, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, loweredPair{pair: p, expr: c.lowerExpr(p.value, env)})
	}
	return out
}

func findPair(pairs []attrPair, name string) (attrPair, bool) {
	for _, p := range pairs {
		if p.name == name {
			return p, true
		}
	}
	return attrPair{}, false
}

func afterDepsFromPairs(pairs []attrPair) []string {
	var deps []string
	for _, p := range pairs {
		if p.name != "after" {
			continue
		}
		deps = append(deps, stringNamesFromAST(p.value)...)
	}
	return deps
}

func stringNamesFromAST(e ast.Expr) []string {
	switch v := e.(type) {
	case *ast.LiteralExpr:
		if v.Kind == ast.LitString {
			if s, err := ast.DecodeQuotedString(v.Raw); err == nil {
				return []string{s}
			}
		}
	case *ast.IdentExpr:
		return []string{strings.Join(v.Parts, ".")}
	case *ast.ListExpr:
		var out []string
		for _, el := range v.Elements {
			out = append(out, stringNamesFromAST(el)...)
		}
		return out
	}
	return nil
}

func regionKindFor(res resolvedKind) (eusocia.RegionKind, bool) {
	if res.Dialect != "core" {
		return "", false
	}
	switch res.Name {
	case "pipeline", "swarm":
		return eusocia.RegionGraph, true
	case "stage":
		return eusocia.RegionStage, true
	case "parallel":
		return eusocia.RegionParallel, true
	case "group":
		return eusocia.RegionGroup, true
	case "matrix":
		return eusocia.RegionMatrix, true
	case "scatter":
		return eusocia.RegionScatter, true
	case "race":
		return eusocia.RegionRace, true
	case "loop":
		return eusocia.RegionLoop, true
	}
	return "", false
}

func (c *compiler) processBlock(be *ast.BlockExpr, bctx *bodyCtx) string {
	parts := partitionBlock(be)
	name := be.Kind
	if c.b.isTemplate(name) {
		return c.expandTemplate(name, be.Label, parts, be.Span, bctx)
	}
	if name == "cache" {
		pol := c.cachePolicy(parts, bctx.env)
		bctx.reg.Controls.Cache = mergeCache(bctx.reg.Controls.Cache, pol)
		return ""
	}
	res, ok := c.b.resolveKind(name, be.Span, false)
	if !ok {
		res = fallbackResolved(name)
	}
	bare := res.Name
	if ok && res.Dialect == "core" {
		switch bare {
		case "lifecycle":
			c.extractLifecycle(parts, bctx)
			return ""
		case "telemetry":
			c.extractTelemetry(parts, bctx)
			return ""
		case "retention":
			c.extractRetentionStandalone(parts, bctx)
			return ""
		}
	}
	effective, inheritedRetry := c.effectiveAttrs(parts.attrs, res, bctx)
	lowered := lowerPairs(c, effective, bctx.env)
	retry := parts.retry
	if retry == nil {
		retry = inheritedRetry
	}
	afterDeps := append(append([]string(nil), parts.after...), afterDepsFromPairs(effective)...)
	if rkind, isRegion := regionKindFor(res); isRegion {
		return c.processRegion(be.Label, be.Span, res, rkind, parts, effective, lowered, retry, afterDeps, bctx)
	}
	return c.processLeaf(be.Label, be.Span, res, parts, effective, lowered, retry, afterDeps, bctx)
}

func fallbackResolved(name string) resolvedKind {
	if strings.Contains(name, ".") {
		parts := strings.Split(name, ".")
		return resolvedKind{Dialect: parts[0], Name: strings.Join(parts[1:], ".")}
	}
	return resolvedKind{Dialect: "core", Name: name}
}

func (c *compiler) processRegion(label string, span eusocia.Span, res resolvedKind, rkind eusocia.RegionKind, parts bodyParts, effective []attrPair, lowered []loweredPair, retry *ast.RetryClause, afterDeps []string, bctx *bodyCtx) string {
	bare := res.Name
	segment := label
	if segment == "" {
		segment = bare
	}
	id := bctx.idScope + "." + sanitizeSegment(segment)
	region := eusocia.Region{ID: id, Kind: rkind, Label: label}
	c.checkAttrTypes(res, lowered)
	controls := eusocia.Controls{}
	c.applyControls(&controls, lowered, retry, bctx.env)
	c.checkRegionControls(controls, lowered, bctx.env)
	if p, ok := findPair(parts.attrs, "concurrency"); ok && rkind == eusocia.RegionRace {
		c.diag("EUS1102", eusocia.SeverityError, "a race starts all its steps at once, so it takes no concurrency", p.span)
	}
	region.Controls = controls
	for _, lp := range lowered {
		region.Config = append(region.Config, eusocia.Attribute{Name: lp.pair.name, Value: lp.expr})
	}
	c.fillRegionStructural(&region, bare, parts, effective, lowered, bctx, span)
	c.registerID(bctx, id, segment, label, span)
	bctx.waitFor(afterDeps, id, span)
	c.collectNames(bctx, lowered, id, false)
	bctx.reg.Children = append(bctx.reg.Children, region)
	childReg := &bctx.reg.Children[len(bctx.reg.Children)-1]
	childEnv := maps.Clone(bctx.env)
	childCtx := c.childCtx(bctx, childReg, childEnv, bctx.defaults)
	c.collectEnds(childCtx, span)
	c.processItems(parts.children, childCtx)
	return id
}

func (c *compiler) fillRegionStructural(region *eusocia.Region, bare string, parts bodyParts, effective []attrPair, lowered []loweredPair, bctx *bodyCtx, span eusocia.Span) {
	loweredByName := func(name string) (eusocia.Expr, bool) {
		for _, lp := range lowered {
			if lp.pair.name == name {
				return lp.expr, true
			}
		}
		return eusocia.Expr{}, false
	}
	if parts.yield != nil {
		expr := c.lowerExpr(parts.yield, bctx.env)
		region.Yield = &expr
	} else if y, ok := loweredByName("yield"); ok {
		region.Yield = &y
	}
	switch bare {
	case "scatter":
		if p, ok := findPair(effective, "max"); ok {
			if n, ok2 := c.staticInt(p.value, bctx.env); ok2 {
				region.MaxBound = int(n)
			}
		}
		if ex, ok := loweredByName("from"); ok {
			e := ex
			region.Collection = &e
		}
	case "loop":
		if p, ok := findPair(effective, "max"); ok {
			if n, ok2 := c.staticInt(p.value, bctx.env); ok2 {
				region.MaxBound = int(n)
			}
		}
		if ex, ok := loweredByName("seed"); ok {
			e := ex
			region.Seed = &e
		}
		if ex, ok := loweredByName("until"); ok {
			e := ex
			region.ExitCond = &e
		} else if ex, ok := loweredByName("condition"); ok {
			e := ex
			region.ExitCond = &e
		}
	case "matrix":
		c.fillMatrix(region, effective, lowered, bctx, span)
	case "race":
		// Race alternatives are the region's children/nodes.
	}
}

func (c *compiler) fillMatrix(region *eusocia.Region, effective []attrPair, lowered []loweredPair, bctx *bodyCtx, span eusocia.Span) {
	nonAxis := map[string]bool{
		"after": true, "description": true, "timeout": true, "budget": true, "condition": true,
		"when": true, "concurrency": true, "yield": true, "cache": true, "retry": true,
	}
	count := 0
	computable := true
	if p, ok := findPair(effective, "collection"); ok {
		for _, lp := range lowered {
			if lp.pair.name == "collection" {
				expr := lp.expr
				region.Collection = &expr
			}
		}
		if val, ok2 := c.evalStatic(p.value, bctx.env); ok2 && val.Kind == eusocia.ValueList {
			count = len(val.List)
		} else {
			computable = false
		}
	} else if p, ok := findPair(effective, "axes"); ok {
		for _, lp := range lowered {
			if lp.pair.name == "axes" {
				expr := lp.expr
				region.Collection = &expr
			}
		}
		if val, ok2 := c.evalStatic(p.value, bctx.env); ok2 && val.Kind == eusocia.ValueMap {
			count = 1
			axisNames := make([]string, 0, len(val.Map))
			for name := range val.Map {
				axisNames = append(axisNames, name)
			}
			sort.Strings(axisNames)
			for _, name := range axisNames {
				axis := val.Map[name]
				if axis.Kind != eusocia.ValueList {
					computable = false
					break
				}
				axisLen := len(axis.List)
				if axisLen == 0 {
					count = 0
					break
				}
				if count > c.opts.MaxExpand/axisLen {
					count = c.opts.MaxExpand + 1
					break
				}
				count *= axisLen
			}
		} else {
			computable = false
		}
	} else {
		record := map[string]eusocia.Expr{}
		count = 1
		hasAxis := false
		for _, p := range effective {
			if nonAxis[p.name] {
				continue
			}
			hasAxis = true
			for _, lp := range lowered {
				if lp.pair.name == p.name {
					record[p.name] = lp.expr
				}
			}
			if val, ok := c.evalStatic(p.value, bctx.env); ok && val.Kind == eusocia.ValueList {
				count *= len(val.List)
			} else {
				computable = false
			}
			if count > c.opts.MaxExpand {
				break
			}
		}
		if hasAxis {
			expr := eusocia.Expr{Kind: eusocia.ExprRecord, Record: record}
			region.Collection = &expr
		} else {
			computable = false
		}
	}
	if !computable {
		c.diag("EUS1402", eusocia.SeverityError, "matrix expansion requires a static collection", span)
		return
	}
	region.MaxBound = count
	c.addExpand(count, span, "matrix")
}

func (c *compiler) checkAttrTypes(res resolvedKind, lowered []loweredPair) {
	if !res.HasSpec || len(res.Spec.Attributes) == 0 {
		return
	}
	display := res.display()
	for _, lp := range lowered {
		spec, ok := res.Spec.Attributes[lp.pair.name]
		if !ok {
			continue
		}
		if errMsg, hint := checkExprMatchesType(lp.expr, spec.Type); errMsg != "" {
			c.diags = append(c.diags, eusocia.Diagnostic{
				Code:     "EUS1201",
				Severity: eusocia.SeverityError,
				Message:  fmt.Sprintf("attribute %q on kind %q %s", lp.pair.name, display, errMsg),
				Hint:     hint,
				Primary:  lp.pair.span,
			})
			continue
		}
		if len(spec.Enum) > 0 && lp.expr.Kind == eusocia.ExprLiteral && lp.expr.Literal != nil && lp.expr.Literal.Kind == eusocia.ValueString {
			got := lp.expr.Literal.String
			matched := false
			for _, allowed := range spec.Enum {
				if got == allowed {
					matched = true
					break
				}
			}
			if !matched {
				c.diags = append(c.diags, eusocia.Diagnostic{
					Code:     "EUS1202",
					Severity: eusocia.SeverityError,
					Message:  fmt.Sprintf("attribute %q on kind %q has invalid value %q", lp.pair.name, display, got),
					Hint:     fmt.Sprintf("allowed values: %s", strings.Join(spec.Enum, ", ")),
					Primary:  lp.pair.span,
				})
			}
		}
	}
}

func checkExprMatchesType(expr eusocia.Expr, want eusocia.Type) (string, string) {
	if want.Kind == "" || want.Kind == "any" {
		return "", ""
	}
	switch expr.Kind {
	case eusocia.ExprList:
		if want.Kind == eusocia.TypeEvidence {
			return "", ""
		}
		if want.Kind != eusocia.TypeList {
			return fmt.Sprintf("expects %s, got list", formatExpectedType(want)), ""
		}
		if want.Elem != nil {
			for idx, el := range expr.List {
				if msg, hint := checkExprMatchesType(el, *want.Elem); msg != "" {
					return fmt.Sprintf("element[%d] %s", idx, msg), hint
				}
			}
		}
		return "", ""
	case eusocia.ExprRecord:
		if want.Kind != eusocia.TypeMap && want.Kind != eusocia.TypeRecord {
			return fmt.Sprintf("expects %s, got map", formatExpectedType(want)), ""
		}
		return "", ""
	case eusocia.ExprLiteral:
		if expr.Literal == nil || expr.Literal.Kind == eusocia.ValueNull {
			return "", ""
		}
		return checkValueMatchesType(*expr.Literal, want)
	default:
		return "", ""
	}
}

func checkValueMatchesType(val eusocia.Value, want eusocia.Type) (string, string) {
	if want.Kind == "" || want.Kind == "any" || val.Kind == eusocia.ValueNull {
		return "", ""
	}
	switch want.Kind {
	case eusocia.TypeString:
		switch val.Kind {
		case eusocia.ValueString, eusocia.ValuePath, eusocia.ValueCommand, eusocia.ValueSecretRef, eusocia.ValueEnvRef, eusocia.ValueArtifactRef:
			return "", ""
		}
	case eusocia.TypePath:
		if val.Kind == eusocia.ValuePath || val.Kind == eusocia.ValueString {
			return "", ""
		}
	case eusocia.TypeCommand:
		if val.Kind == eusocia.ValueCommand || val.Kind == eusocia.ValueString {
			return "", ""
		}
	case eusocia.TypeInt:
		if val.Kind == eusocia.ValueInt {
			return "", ""
		}
	case eusocia.TypeDecimal:
		if val.Kind == eusocia.ValueDecimal || val.Kind == eusocia.ValueInt {
			return "", ""
		}
	case eusocia.TypeBool:
		if val.Kind == eusocia.ValueBool {
			return "", ""
		}
	case eusocia.TypeDuration:
		if val.Kind == eusocia.ValueDuration {
			return "", ""
		}
	case eusocia.TypeMoney:
		if val.Kind == eusocia.ValueMoney || val.Kind == eusocia.ValueDecimal || val.Kind == eusocia.ValueInt {
			return "", ""
		}
	case eusocia.TypeBytes:
		if val.Kind == eusocia.ValueBytes || val.Kind == eusocia.ValueInt {
			return "", ""
		}
	case eusocia.TypeArtifact:
		if val.Kind == eusocia.ValueArtifactRef || val.Kind == eusocia.ValueString || val.Kind == eusocia.ValuePath {
			return "", ""
		}
	case eusocia.TypeEvidence:
		if val.Kind == eusocia.ValueString || val.Kind == eusocia.ValueList || val.Kind == eusocia.ValueArtifactRef {
			return "", ""
		}
	case eusocia.TypeSecret:
		if val.Kind == eusocia.ValueSecretRef || val.Kind == eusocia.ValueString {
			return "", ""
		}
	case eusocia.TypeEnv:
		if val.Kind == eusocia.ValueEnvRef || val.Kind == eusocia.ValueString {
			return "", ""
		}
	case eusocia.TypeList:
		if val.Kind == eusocia.ValueList {
			if want.Elem != nil {
				for idx, el := range val.List {
					if msg, hint := checkValueMatchesType(el, *want.Elem); msg != "" {
						return fmt.Sprintf("element[%d] %s", idx, msg), hint
					}
				}
			}
			return "", ""
		}
	case eusocia.TypeMap, eusocia.TypeRecord:
		if val.Kind == eusocia.ValueMap {
			return "", ""
		}
	default:
		return "", ""
	}
	return fmt.Sprintf("expects %s, got %s", formatExpectedType(want), val.Kind), ""
}

func formatExpectedType(t eusocia.Type) string {
	if t.Kind == eusocia.TypeList && t.Elem != nil && t.Elem.Kind != "" {
		return fmt.Sprintf("list<%s>", formatExpectedType(*t.Elem))
	}
	return string(t.Kind)
}

func (c *compiler) processLeaf(label string, span eusocia.Span, res resolvedKind, parts bodyParts, effective []attrPair, lowered []loweredPair, retry *ast.RetryClause, afterDeps []string, bctx *bodyCtx) string {
	bare := res.Name
	segment := label
	if segment == "" {
		segment = bare
	}
	id := bctx.idScope + "." + sanitizeSegment(segment)
	node := eusocia.Node{
		ID:       id,
		Kind:     eusocia.KindRef{Dialect: res.Dialect, Name: res.Name, Version: res.DialectRef.Version},
		Label:    label,
		RegionID: bctx.reg.ID,
		Origin:   originFromSpan(span),
	}
	if res.HasSpec {
		if res.Dialect != "core" {
			if data, err := json.Marshal(res.Spec); err == nil {
				node.SchemaDigest = fmt.Sprintf("sha256:%x", sha256.Sum256(data))
			}
		}
		for _, out := range res.Spec.Outputs {
			node.Outputs = append(node.Outputs, eusocia.Output{Name: out.Name, Type: out.Type})
		}
		node.Effects = append(node.Effects, res.Spec.Effects...)
	}
	inputPorts := map[string]bool{}
	if res.HasSpec {
		for _, in := range res.Spec.Inputs {
			inputPorts[in.Name] = true
		}
	}
	for _, lp := range lowered {
		node.Config = append(node.Config, eusocia.Attribute{Name: lp.pair.name, Value: lp.expr})
		if inputPorts[lp.pair.name] {
			node.Inputs = append(node.Inputs, eusocia.Binding{Port: lp.pair.name, Value: lp.expr})
		}
	}
	c.checkAttrTypes(res, lowered)
	controls := eusocia.Controls{}
	c.applyControls(&controls, lowered, retry, bctx.env)
	if p, ok := findPair(effective, "budget"); ok && controls.Budget == nil {
		c.unusableSetting(p, bctx.env)
	}
	if p, ok := findPair(parts.attrs, "concurrency"); ok && res.HasSpec {
		if _, own := res.Spec.Attributes[p.name]; !own {
			c.diag("EUS1102", eusocia.SeverityError,
				fmt.Sprintf("a single step (%s) has no concurrency: set it on the stage, parallel or for_each around it", res.display()), p.span)
		}
	}
	node.Controls = controls
	// Cache blocks nested in a leaf body become the node's cache control.
	var remainingChildren []ast.Item
	for _, child := range parts.children {
		if be, isBlock := child.(*ast.BlockExpr); isBlock && be.Kind == "cache" {
			pol := c.cachePolicy(partitionBlock(be), bctx.env)
			node.Controls.Cache = mergeCache(node.Controls.Cache, pol)
			continue
		}
		remainingChildren = append(remainingChildren, child)
	}
	c.registerID(bctx, id, segment, label, span)
	bctx.waitFor(afterDeps, id, span)
	c.collectNames(bctx, lowered, id, bare == "gate")
	bctx.reg.Nodes = append(bctx.reg.Nodes, node)
	if len(remainingChildren) > 0 {
		derived := c.derive(bctx, nil, id)
		derived.scope.block = true
		derived.names = &regionNames{regionID: bctx.reg.ID}
		derived.owner = true
		c.processItems(remainingChildren, derived)
	}
	return id
}

func (c *compiler) processLoop(le *ast.LoopExpr, bctx *bodyCtx) string {
	parts := partitionLoop(le)
	res, ok := c.b.resolveKind("loop", le.Span, false)
	if !ok {
		res, _ = c.b.resolveKind("core.loop", le.Span, false)
		if res.Name == "" {
			res = resolvedKind{Dialect: "core", Name: "loop"}
		}
	}
	effective, inheritedRetry := c.effectiveAttrs(parts.attrs, res, bctx)
	lowered := lowerPairs(c, effective, bctx.env)
	retry := parts.retry
	if retry == nil {
		retry = inheritedRetry
	}
	afterDeps := append(append([]string(nil), parts.after...), afterDepsFromPairs(effective)...)
	segment := le.Label
	if segment == "" {
		segment = "loop"
	}
	id := bctx.idScope + "." + sanitizeSegment(segment)
	region := eusocia.Region{ID: id, Kind: eusocia.RegionLoop, Label: le.Label}
	controls := eusocia.Controls{}
	c.applyControls(&controls, lowered, retry, bctx.env)
	c.checkRegionControls(controls, lowered, bctx.env)
	region.Controls = controls
	for _, lp := range lowered {
		region.Config = append(region.Config, eusocia.Attribute{Name: lp.pair.name, Value: lp.expr})
	}
	c.fillRegionStructural(&region, "loop", parts, effective, lowered, bctx, le.Span)
	if le.Condition != nil {
		expr := c.lowerExpr(le.Condition, bctx.env)
		region.ExitCond = &expr
	}
	c.registerID(bctx, id, segment, le.Label, le.Span)
	bctx.waitFor(afterDeps, id, le.Span)
	c.collectNames(bctx, lowered, id, false)
	bctx.reg.Children = append(bctx.reg.Children, region)
	childReg := &bctx.reg.Children[len(bctx.reg.Children)-1]
	childCtx := c.childCtx(bctx, childReg, maps.Clone(bctx.env), bctx.defaults)
	c.collectEnds(childCtx, le.Span)
	c.processItems(parts.children, childCtx)
	return id
}

func pipeNodeItem(pn ast.PipeNode) ast.Item {
	switch v := pn.(type) {
	case *ast.BlockExpr:
		return v
	case *ast.CallExpr:
		return v
	case *ast.IdentExpr:
		return v
	case *ast.LoopExpr:
		return v
	}
	return nil
}

func (c *compiler) processPipeNode(pn ast.PipeNode, bctx *bodyCtx) string {
	if it := pipeNodeItem(pn); it != nil {
		return c.processItem(it, bctx)
	}
	return ""
}

func (c *compiler) processPipe(pe *ast.PipeExpr, bctx *bodyCtx) string {
	var prev []string
	if pe.Head != nil {
		if id := c.processPipeNode(pe.Head, bctx); id != "" {
			prev = []string{id}
		}
	}
	for _, step := range pe.Steps {
		var cur []string
		for _, tgt := range step.Targets {
			tid := c.processPipeNode(tgt, bctx)
			if tid == "" {
				continue
			}
			for _, pid := range prev {
				addEdge(bctx.reg, eusocia.Edge{
					From:   eusocia.Endpoint{Node: pid, Port: "result"},
					To:     eusocia.Endpoint{Node: tid, Port: ""},
					Kind:   eusocia.EdgePipe,
					Origin: originFromSpan(step.Span),
				})
				c.pipePairs[pid+"\x00"+tid] = step.Span
			}
			cur = append(cur, tid)
		}
		if len(cur) > 0 {
			prev = cur
		}
	}
	if len(prev) == 0 {
		return ""
	}
	return prev[len(prev)-1]
}

func (c *compiler) processCallItem(ce *ast.CallExpr, bctx *bodyCtx) string {
	callee := ce.Callee
	if c.b.isTemplate(callee) {
		return c.expandTemplate(callee, "", callParts(ce), ce.Span, bctx)
	}
	if builtinExprFuncs[callee] || c.b.isFn(callee) {
		_ = c.lowerExpr(ce, bctx.env)
		return ""
	}
	res, ok := c.b.resolveKind(callee, ce.Span, false)
	if !ok {
		res = fallbackResolved(callee)
	}
	parts := callParts(ce)
	label := ""
	if len(parts.positional) > 0 {
		if s, ok2 := c.staticString(parts.positional[0], bctx.env); ok2 {
			label = s
		}
		// Drop the label positional from non-label positionals.
		parts.positional = parts.positional[1:]
	}
	effective, inheritedRetry := c.effectiveAttrs(parts.attrs, res, bctx)
	lowered := lowerPairs(c, effective, bctx.env)
	retry := parts.retry
	if retry == nil {
		retry = inheritedRetry
	}
	afterDeps := append(append([]string(nil), parts.after...), afterDepsFromPairs(effective)...)
	if rkind, isRegion := regionKindFor(res); isRegion {
		return c.processRegion(label, ce.Span, res, rkind, parts, effective, lowered, retry, afterDeps, bctx)
	}
	return c.processLeaf(label, ce.Span, res, parts, effective, lowered, retry, afterDeps, bctx)
}

func callParts(ce *ast.CallExpr) bodyParts {
	var p bodyParts
	for _, a := range ce.Args {
		if a.Name != "" {
			p.attrs = append(p.attrs, attrPair{name: a.Name, value: a.Value, span: a.Span})
		} else {
			p.positional = append(p.positional, a.Value)
		}
	}
	return p
}

func (c *compiler) processIdentItem(ie *ast.IdentExpr, bctx *bodyCtx) string {
	name := strings.Join(ie.Parts, ".")
	if len(ie.Parts) == 1 {
		if id, ok := bctx.scope.sibling(name); ok {
			return id
		}
		if c.b.isTemplate(name) {
			return c.expandTemplate(name, "", bodyParts{}, ie.Span, bctx)
		}
		if c.b.isFn(name) {
			return ""
		}
	}
	if len(ie.Parts) >= 2 {
		if id, ok := bctx.scope.sibling(ie.Parts[0]); ok {
			return id
		}
	}
	res, ok := c.b.resolveKind(name, ie.Span, false)
	if !ok {
		msg := fmt.Sprintf("%q is not a step, template or kind, so it has no effect here", name)
		if name == "fallback" {
			msg += "; a retry needs a backoff before its fallback, as in: retry 2 backoff 1s fallback ..."
		}
		c.diag("EUS1102", eusocia.SeverityError, msg, ie.Span)
		return ""
	}
	parts := bodyParts{}
	effective, inheritedRetry := c.effectiveAttrs(nil, res, bctx)
	lowered := lowerPairs(c, effective, bctx.env)
	_ = inheritedRetry
	if rkind, isRegion := regionKindFor(res); isRegion {
		return c.processRegion("", ie.Span, res, rkind, parts, effective, lowered, nil, nil, bctx)
	}
	return c.processLeaf("", ie.Span, res, parts, effective, lowered, nil, nil, bctx)
}

func (c *compiler) processFor(fd *ast.ForDecl, bctx *bodyCtx) string {
	limit, body := c.forSettings(fd, bctx.env)
	val, ok := c.evalStatic(fd.Collection, bctx.env)
	if !ok || val.Kind != eusocia.ValueList {
		if c.canLowerDynamicFor(fd, bctx.env) {
			return c.processDynamicFor(fd, body, limit, bctx)
		}
		c.diag("EUS1402", eusocia.SeverityError,
			fmt.Sprintf("for loop over %q requires a static collection", fd.Binding), fd.Span)
		derived := c.derive(bctx, nil, "")
		return c.processItems(body, derived)
	}
	items := val.List
	c.addExpand(len(items), fd.Span, "for loop")
	if limit != nil {
		// Unrolled items are separate steps of the enclosing region. A limit
		// needs a region of its own to count them in.
		return c.processDynamicFor(fd, body, limit, bctx)
	}
	count := len(items)
	if c.opts.MaxExpand > 0 && count > c.opts.MaxExpand {
		count = c.opts.MaxExpand
	}
	last := ""
	c.lists++
	list := c.lists
	for i := 0; i < count; i++ {
		delta := map[string]ast.Expr{fd.Binding: c.settle(valueToAST(items[i]), bctx.env)}
		scope := fmt.Sprintf("%s.%s[%d]", bctx.idScope, fd.Binding, i)
		derived := c.derive(bctx, delta, scope)
		derived.scope.group, derived.scope.list = fd.Binding, list
		if created := c.processItems(body, derived); created != "" {
			last = created
		}
	}
	return last
}

// forSettings separates the settings of the loop itself from the steps in its
// body. The only one is concurrency, the number of items that run at once.
func (c *compiler) forSettings(fd *ast.ForDecl, env map[string]ast.Expr) (limit *int, body []ast.Item) {
	for _, it := range fd.Body {
		attr, ok := it.(*ast.Attribute)
		switch {
		case !ok || attr.Name == "yield":
			body = append(body, it)
		case attr.Name != "concurrency":
			c.diag("EUS1102", eusocia.SeverityError,
				fmt.Sprintf("%q is not a setting of %s, which takes only concurrency: give it to the steps, or to a stage around them", attr.Name, fd.Keyword), attr.Span)
		default:
			n, ok := c.staticInt(attr.Value, env)
			if !ok {
				c.unusableSetting(attrPair{name: attr.Name, value: attr.Value, span: attr.Span}, env)
				continue
			}
			v := int(n)
			limit = &v
		}
	}
	return limit, body
}

func (c *compiler) canLowerDynamicFor(fd *ast.ForDecl, env map[string]ast.Expr) bool {
	if fd == nil || fd.Collection == nil {
		return false
	}
	// Resolve single identifier aliases via env first.
	expr := fd.Collection
	if id, isID := expr.(*ast.IdentExpr); isID && len(id.Parts) == 1 {
		if bound, ok := env[id.Parts[0]]; ok && bound != nil {
			expr = bound
		}
	}
	if fd.Keyword == "for_each" {
		switch expr.(type) {
		case *ast.LiteralExpr, *ast.DurationLiteral, *ast.RecordExpr:
			return false
		}
		return true
	}
	switch v := expr.(type) {
	case *ast.CallExpr, *ast.PipeExpr:
		return true
	case *ast.IdentExpr:
		return len(v.Parts) > 1
	}
	return false
}

func (c *compiler) processDynamicFor(fd *ast.ForDecl, body []ast.Item, limit *int, bctx *bodyCtx) string {
	collExpr := c.lowerExpr(fd.Collection, bctx.env)
	maxBound := c.opts.MaxExpand
	if maxBound <= 0 {
		maxBound = defaultMaxExpand
	}
	baseID := bctx.idScope + ".for_" + sanitizeSegment(fd.Binding)
	id := baseID
	for suffix := 2; ; suffix++ {
		if _, exists := c.idSeen[id]; !exists {
			break
		}
		id = fmt.Sprintf("%s_%d", baseID, suffix)
	}
	region := eusocia.Region{
		ID:         id,
		Kind:       eusocia.RegionScatter,
		Label:      fd.Binding,
		BindVar:    fd.Binding,
		Collection: &collExpr,
		MaxBound:   maxBound,
		Controls:   eusocia.Controls{Concurrency: limit},
	}
	c.registerID(bctx, id, fd.Binding, fd.Binding, fd.Span)
	c.collectListSource(bctx, collExpr, id, fd.Span)
	bctx.reg.Children = append(bctx.reg.Children, region)
	childReg := &bctx.reg.Children[len(bctx.reg.Children)-1]
	childEnv := maps.Clone(bctx.env)
	childCtx := c.childCtx(bctx, childReg, childEnv, bctx.defaults)
	childCtx.scope.bound, childCtx.scope.boundID = fd.Binding, id
	c.processItems(body, childCtx)
	return id
}

func (c *compiler) expandTemplate(name, label string, parts bodyParts, span eusocia.Span, bctx *bodyCtx) string {
	for _, active := range c.stack {
		if active == name {
			path := append(append([]string(nil), c.stack...), name)
			c.diag("EUS1401", eusocia.SeverityError,
				fmt.Sprintf("recursive expansion: %s", strings.Join(path, " -> ")), span)
			return ""
		}
	}
	decl := c.b.templates[name]
	if decl == nil {
		return ""
	}
	c.addExpand(1, span, "template invocation")
	delta := make(map[string]ast.Expr)
	pos := 0
	for _, p := range decl.Params {
		if pos < len(parts.positional) {
			delta[p.Name] = c.settle(parts.positional[pos], bctx.env)
			pos++
		}
	}
	for _, p := range parts.attrs {
		if !slices.ContainsFunc(decl.Params, func(q ast.ParamSpec) bool { return q.Name == p.name }) {
			c.diag("EUS1103", eusocia.SeverityError,
				fmt.Sprintf("%q is not a parameter of template %q: give settings to its steps, or to a stage around them", p.name, name), p.span)
		}
		delta[p.name] = c.settle(p.value, bctx.env)
	}
	if parts.retry != nil {
		c.diag("EUS1102", eusocia.SeverityError,
			fmt.Sprintf("retry has no effect on template %q: give it to its steps, or to a stage around them", name), parts.retry.Span)
	}
	segment := label
	if segment == "" {
		segment = name
	}
	idScope := bctx.idScope + "." + sanitizeSegment(segment)
	derived := c.derive(bctx, delta, idScope)
	derived.scope.group = segment
	c.stack = append(c.stack, name)
	last := c.processItems(decl.Body, derived)
	if len(parts.children) > 0 {
		if created := c.processItems(parts.children, derived); created != "" {
			last = created
		}
	}
	c.stack = c.stack[:len(c.stack)-1]
	for _, id := range derived.scope.contents() {
		bctx.waitFor(parts.after, id, span)
	}
	return last
}

// --- lifecycle / telemetry extraction -----------------------------------

func (c *compiler) extractLifecycle(parts bodyParts, bctx *bodyCtx) {
	cfg := &eusocia.LifecycleConfig{}
	for _, p := range parts.attrs {
		switch p.name {
		case "version":
			if s, ok := c.staticString(p.value, bctx.env); ok {
				cfg.Version = s
			}
		case "status":
			if s, ok := c.staticString(p.value, bctx.env); ok {
				cfg.Status = eusocia.LifecycleStatus(s)
			}
		case "sunset_after":
			if d, ok := c.staticDuration(p.value, bctx.env); ok {
				v := d
				cfg.SunsetAfter = &v
			}
		case "sunset_at":
			if s, ok := c.staticString(p.value, bctx.env); ok {
				cfg.SunsetAt = s
			}
		case "replaced_by":
			if s, ok := c.staticString(p.value, bctx.env); ok {
				cfg.ReplacedBy = s
			}
		case "reason":
			if s, ok := c.staticString(p.value, bctx.env); ok {
				cfg.Reason = s
			}
		}
	}
	for _, child := range parts.children {
		if be, isBlock := child.(*ast.BlockExpr); isBlock && bareName(be.Kind) == "retention" {
			cfg.Retention = c.parseRetention(partitionBlock(be), bctx)
		}
	}
	if cfg.Status == "" {
		cfg.Status = eusocia.LifecycleActive
	}
	c.lifecycle = cfg
}

func (c *compiler) parseRetention(parts bodyParts, bctx *bodyCtx) *eusocia.RetentionPolicy {
	ret := &eusocia.RetentionPolicy{}
	for _, p := range parts.attrs {
		switch p.name {
		case "keep_detailed_runs":
			if n, ok := c.staticInt(p.value, bctx.env); ok {
				ret.KeepDetailedRuns = int(n)
			}
		case "keep_detailed_for":
			if d, ok := c.staticDuration(p.value, bctx.env); ok {
				ret.KeepDetailedFor = d
			}
		case "rollup_by":
			if s, ok := c.staticString(p.value, bctx.env); ok {
				ret.RollupBy = s
			}
		case "archive_source":
			if s, ok := c.staticString(p.value, bctx.env); ok {
				ret.ArchiveSource = eusocia.ArchiveSourceMode(s)
			}
		}
	}
	return ret
}

func (c *compiler) extractRetentionStandalone(parts bodyParts, bctx *bodyCtx) {
	ret := c.parseRetention(parts, bctx)
	if c.lifecycle == nil {
		c.lifecycle = &eusocia.LifecycleConfig{Status: eusocia.LifecycleActive, Retention: ret}
		return
	}
	c.lifecycle.Retention = ret
}

func (c *compiler) extractTelemetry(parts bodyParts, bctx *bodyCtx) {
	cfg := &eusocia.TelemetryConfig{}
	for _, p := range parts.attrs {
		switch p.name {
		case "capture_environment":
			if v, ok := c.staticBool(p.value, bctx.env); ok {
				cfg.CaptureEnvironment = v
			}
		case "capture_step_timings":
			if v, ok := c.staticBool(p.value, bctx.env); ok {
				cfg.CaptureStepTimings = v
			}
		case "capture_costs":
			if v, ok := c.staticBool(p.value, bctx.env); ok {
				cfg.CaptureCosts = v
			}
		case "slow_step_warn":
			if d, ok := c.staticDuration(p.value, bctx.env); ok {
				v := d
				cfg.SlowStepWarn = &v
			}
		case "tags":
			expr := c.lowerExpr(p.value, bctx.env)
			if expr.Kind == eusocia.ExprRecord {
				if cfg.Tags == nil {
					cfg.Tags = make(map[string]string)
				}
				keys := make([]string, 0, len(expr.Record))
				for k := range expr.Record {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					cfg.Tags[k] = tagStringValue(expr.Record[k])
				}
			} else if val, ok := c.evalStatic(p.value, bctx.env); ok && val.Kind == eusocia.ValueMap {
				if cfg.Tags == nil {
					cfg.Tags = make(map[string]string)
				}
				for k, v := range val.Map {
					if v.Kind == eusocia.ValueSecretRef {
						cfg.Tags[k] = "secret:" + v.SecretRef
					} else if v.Kind == eusocia.ValueString {
						cfg.Tags[k] = v.String
					}
				}
			}
		}
	}
	c.telemetry = cfg
}

// tagStringValue renders a lowered telemetry tag value. Secret values
// keep a "secret:" marker so Validate can report the taint (EUS1204).
func tagStringValue(expr eusocia.Expr) string {
	if expr.Kind == eusocia.ExprLiteral && expr.Literal != nil {
		switch expr.Literal.Kind {
		case eusocia.ValueString:
			return expr.Literal.String
		case eusocia.ValueSecretRef:
			return "secret:" + expr.Literal.SecretRef
		}
	}
	if expr.Callee == "secret" {
		name := ""
		if len(expr.Args) > 0 && expr.Args[0].Kind == eusocia.ExprLiteral && expr.Args[0].Literal != nil {
			name = expr.Args[0].Literal.String
		}
		return "secret:" + name
	}
	switch expr.Kind {
	case eusocia.ExprIdent:
		return expr.Ident
	case eusocia.ExprPort:
		return expr.Ident + "." + expr.Port
	}
	return ""
}

// --- controls ------------------------------------------------------------

func (c *compiler) applyControls(controls *eusocia.Controls, lowered []loweredPair, retry *ast.RetryClause, env map[string]ast.Expr) {
	for _, lp := range lowered {
		switch lp.pair.name {
		case "timeout":
			if d, ok := c.staticDuration(lp.pair.value, env); ok {
				v := d
				controls.Timeout = &v
			}
		case "budget":
			if m, ok := c.staticMoney(lp.pair.value, env); ok {
				v := m
				controls.Budget = &v
			}
		case "condition", "when":
			expr := lp.expr
			controls.Condition = &expr
		case "concurrency":
			if n, ok := c.staticInt(lp.pair.value, env); ok {
				v := int(n)
				controls.Concurrency = &v
			}
		case "cache":
			c.applyCacheAttr(controls, lp, env)
		case "retry":
			c.applyRetryAttr(controls, lp, env)
		}
	}
	if retry != nil {
		controls.Retry = c.retryPolicy(retry, env)
	}
}

// checkRegionControls reports the settings that applyControls could not use.
// They are fixed when the workflow is compiled, unlike the timeout of a step,
// which may come from an earlier result.
func (c *compiler) checkRegionControls(controls eusocia.Controls, lowered []loweredPair, env map[string]ast.Expr) {
	for _, lp := range lowered {
		switch name := lp.pair.name; {
		case name == "timeout" && controls.Timeout == nil,
			name == "budget" && controls.Budget == nil,
			name == "concurrency" && controls.Concurrency == nil:
			c.unusableSetting(lp.pair, env)
		}
	}
}

func (c *compiler) unusableSetting(p attrPair, env map[string]ast.Expr) {
	for _, d := range c.diags {
		if d.Severity == eusocia.SeverityError && d.Primary == p.span {
			return // its type was already refused
		}
	}
	if param := c.paramWithoutValue(p.value, env, 0); param != "" {
		c.diag("EUS1102", eusocia.SeverityWarning,
			fmt.Sprintf("%s has no effect until parameter %q has a value", p.name, param), p.span)
		return
	}
	want := map[string]string{
		"timeout": "a duration such as 30s", "budget": "an amount of money such as $1.50", "concurrency": "a whole number",
	}[p.name]
	c.diag("EUS1102", eusocia.SeverityError, fmt.Sprintf("%s must be %s that is known before the run starts", p.name, want), p.span)
}

// paramWithoutValue names a parameter used by e that has neither a value nor a
// default, or returns "".
func (c *compiler) paramWithoutValue(e ast.Expr, env map[string]ast.Expr, depth int) string {
	if depth > 64 {
		return ""
	}
	var parts []ast.Expr
	switch v := e.(type) {
	case *ast.IdentExpr:
		name := v.Parts[0]
		if _, ok := c.opts.Params[name]; ok {
			return ""
		}
		if _, ok := c.settled[v]; ok {
			env = nil
		}
		if bound := env[name]; bound != nil {
			return c.paramWithoutValue(bound, env, depth+1)
		}
		if param, ok := c.b.paramMap[name]; ok {
			if param.Default == nil {
				return name
			}
			parts = []ast.Expr{param.Default}
		}
	case *ast.CallExpr:
		for _, a := range v.Args {
			parts = append(parts, a.Value)
		}
		if fn := c.b.fns[v.Callee]; fn != nil {
			parts = append(parts, fn.Body)
		}
	case *ast.UnaryExpr:
		parts = []ast.Expr{v.Right}
	case *ast.BinaryExpr:
		parts = []ast.Expr{v.Left, v.Right}
	}
	for _, part := range parts {
		if name := c.paramWithoutValue(part, env, depth+1); name != "" {
			return name
		}
	}
	return ""
}

func (c *compiler) applyCacheAttr(controls *eusocia.Controls, lp loweredPair, env map[string]ast.Expr) {
	expr := lp.expr
	if expr.Kind == eusocia.ExprRecord {
		pol := &eusocia.CachePolicy{}
		for key, val := range expr.Record {
			switch key {
			case "key", "keys":
				if val.Kind == eusocia.ExprList {
					pol.Key = append(pol.Key, val.List...)
				} else {
					pol.Key = append(pol.Key, val)
				}
			case "paths", "path":
				pol.Paths = append(pol.Paths, exprStringList(val)...)
			}
		}
		controls.Cache = mergeCache(controls.Cache, pol)
		return
	}
	if expr.Kind == eusocia.ExprLiteral && expr.Literal != nil && expr.Literal.Kind == eusocia.ValueBool && expr.Literal.Bool {
		if controls.Cache == nil {
			controls.Cache = &eusocia.CachePolicy{}
		}
	}
}

func exprStringList(expr eusocia.Expr) []string {
	if expr.Kind == eusocia.ExprLiteral && expr.Literal != nil && expr.Literal.Kind == eusocia.ValueString {
		return []string{expr.Literal.String}
	}
	if expr.Kind == eusocia.ExprList {
		var out []string
		for _, el := range expr.List {
			if el.Kind == eusocia.ExprLiteral && el.Literal != nil && el.Literal.Kind == eusocia.ValueString {
				out = append(out, el.Literal.String)
			}
		}
		return out
	}
	return nil
}

func (c *compiler) applyRetryAttr(controls *eusocia.Controls, lp loweredPair, env map[string]ast.Expr) {
	if n, ok := c.staticInt(lp.pair.value, env); ok {
		controls.Retry = &eusocia.RetryPolicy{AdditionalAttempts: uint32(max(n, 0))}
		return
	}
	if lp.expr.Kind == eusocia.ExprRecord {
		pol := &eusocia.RetryPolicy{}
		for key, val := range lp.expr.Record {
			switch key {
			case "attempts", "count", "additional_attempts":
				if val.Kind == eusocia.ExprLiteral && val.Literal != nil && val.Literal.Kind == eusocia.ValueInt {
					pol.AdditionalAttempts = uint32(max(val.Literal.Int, 0))
				}
			case "backoff", "initial_backoff":
				if val.Kind == eusocia.ExprLiteral && val.Literal != nil && val.Literal.Kind == eusocia.ValueDuration {
					pol.InitialBackoff = val.Literal.Duration
				}
			}
		}
		controls.Retry = pol
	}
}

func (c *compiler) retryPolicy(rc *ast.RetryClause, env map[string]ast.Expr) *eusocia.RetryPolicy {
	pol := &eusocia.RetryPolicy{AdditionalAttempts: rc.Count}
	if rc.Backoff != nil {
		if d, err := rc.Backoff.Duration(); err == nil {
			pol.InitialBackoff = d
		}
	}
	if rc.Fallback != nil {
		pol.Fallback = c.invocationFromCall(rc.Fallback, env)
	}
	return pol
}

func (c *compiler) invocationFromCall(ce *ast.CallExpr, env map[string]ast.Expr) *eusocia.Invocation {
	name := ce.Callee
	res, ok := c.b.resolveKind(name, ce.Span, false)
	var callee eusocia.KindRef
	if ok {
		callee = eusocia.KindRef{Dialect: res.Dialect, Name: res.Name, Version: res.DialectRef.Version}
	} else if strings.Contains(name, ".") {
		parts := strings.Split(name, ".")
		callee = eusocia.KindRef{Dialect: parts[0], Name: strings.Join(parts[1:], ".")}
	} else {
		callee = eusocia.KindRef{Dialect: "core", Name: name}
	}
	inv := &eusocia.Invocation{Callee: callee}
	pos := 0
	for _, a := range ce.Args {
		attrName := a.Name
		if attrName == "" {
			attrName = fmt.Sprintf("arg%d", pos)
			pos++
		}
		inv.Config = append(inv.Config, eusocia.Attribute{Name: attrName, Value: c.lowerExpr(a.Value, env)})
	}
	return inv
}

func mergeCache(dst, src *eusocia.CachePolicy) *eusocia.CachePolicy {
	if src == nil {
		return dst
	}
	if dst == nil {
		return src
	}
	dst.Key = append(dst.Key, src.Key...)
	dst.Paths = append(dst.Paths, src.Paths...)
	return dst
}

func (c *compiler) cachePolicy(parts bodyParts, env map[string]ast.Expr) *eusocia.CachePolicy {
	pol := &eusocia.CachePolicy{}
	for _, p := range parts.attrs {
		switch p.name {
		case "key", "keys":
			if list, isList := p.value.(*ast.ListExpr); isList {
				for _, el := range list.Elements {
					pol.Key = append(pol.Key, c.lowerExpr(el, env))
				}
			} else {
				pol.Key = append(pol.Key, c.lowerExpr(p.value, env))
			}
		case "paths", "path":
			if strs, ok := c.staticStringList(p.value, env); ok {
				pol.Paths = append(pol.Paths, strs...)
			}
		}
	}
	return pol
}

// --- expression lowering -------------------------------------------------

func literalExpr(v eusocia.Value) eusocia.Expr {
	val := v
	return eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &val}
}

func (c *compiler) lowerExpr(e ast.Expr, env map[string]ast.Expr) eusocia.Expr {
	return c.lowerExprDepth(e, env, 0)
}

func (c *compiler) lowerExprDepth(e ast.Expr, env map[string]ast.Expr, depth int) eusocia.Expr {
	if e == nil {
		return literalExpr(eusocia.Value{Kind: eusocia.ValueNull})
	}
	if depth > 64 {
		return eusocia.Expr{Kind: eusocia.ExprIdent, Ident: "?"}
	}
	switch v := e.(type) {
	case *ast.LiteralExpr:
		if val, ok := c.settled[v]; ok {
			return literalExpr(val)
		}
		if val, ok := decodeLiteralValue(v); ok {
			val.String = c.fillKnown(val.String, env, depth)
			val.Command = c.fillKnown(val.Command, env, depth)
			return literalExpr(val)
		}
		return literalExpr(eusocia.Value{Kind: eusocia.ValueString, String: strings.Trim(v.Raw, "\"`")})
	case *ast.DurationLiteral:
		d, err := v.Duration()
		if err != nil {
			d = v.Value
		}
		return literalExpr(eusocia.Value{Kind: eusocia.ValueDuration, Duration: d})
	case *ast.ListExpr:
		out := eusocia.Expr{Kind: eusocia.ExprList}
		for _, el := range v.Elements {
			out.List = append(out.List, c.lowerExprDepth(el, env, depth+1))
		}
		return out
	case *ast.RecordExpr:
		out := eusocia.Expr{Kind: eusocia.ExprRecord, Record: make(map[string]eusocia.Expr)}
		for _, f := range v.Fields {
			out.Record[f.Key] = c.lowerExprDepth(f.Value, env, depth+1)
		}
		return out
	case *ast.IdentExpr:
		if _, ok := c.settled[v]; ok {
			env = nil
		}
		if len(v.Parts) == 1 {
			name := v.Parts[0]
			if sub, ok := env[name]; ok && sub != nil {
				return c.lowerExprDepth(sub, env, depth+1)
			}
			return eusocia.Expr{Kind: eusocia.ExprIdent, Ident: name}
		}
		if field := knownField(v.Parts, env); field != nil {
			return c.lowerExprDepth(field, env, depth+1)
		}
		if len(v.Parts) >= 2 {
			return eusocia.Expr{
				Kind:  eusocia.ExprPort,
				Ident: strings.Join(v.Parts[:len(v.Parts)-1], "."),
				Port:  v.Parts[len(v.Parts)-1],
			}
		}
		return eusocia.Expr{Kind: eusocia.ExprIdent}
	case *ast.CallExpr:
		return c.lowerCall(v, env, depth)
	case *ast.UnaryExpr:
		right := c.lowerExprDepth(v.Right, env, depth+1)
		return eusocia.Expr{Kind: eusocia.ExprBinary, Op: v.Op, Left: &right}
	case *ast.BinaryExpr:
		left := c.lowerExprDepth(v.Left, env, depth+1)
		right := c.lowerExprDepth(v.Right, env, depth+1)
		return eusocia.Expr{Kind: eusocia.ExprBinary, Op: v.Op, Left: &left, Right: &right}
	case *ast.PipeExpr:
		var prev eusocia.Expr
		if v.Head != nil {
			prev = c.lowerExprDepth(v.Head, env, depth+1)
		} else {
			prev = eusocia.Expr{Kind: eusocia.ExprIdent}
		}
		for _, step := range v.Steps {
			for _, tgt := range step.Targets {
				texpr := c.lowerExprDepth(tgt, env, depth+1)
				left := prev
				prev = eusocia.Expr{Kind: eusocia.ExprBinary, Op: "|>", Left: &left, Right: &texpr}
			}
		}
		return prev
	case *ast.BlockExpr:
		name := v.Label
		if name == "" {
			name = bareName(v.Kind)
		}
		return eusocia.Expr{Kind: eusocia.ExprIdent, Ident: name}
	case *ast.LoopExpr:
		name := v.Label
		if name == "" {
			name = "loop"
		}
		return eusocia.Expr{Kind: eusocia.ExprIdent, Ident: name}
	}
	return eusocia.Expr{Kind: eusocia.ExprIdent}
}

var nameInString = regexp.MustCompile(`\$\{\s*([A-Za-z_][A-Za-z0-9_.-]*)\s*\}`)

// fillKnown puts values that are known now into a string: items of a list in
// the workflow, let values and template arguments. The run fills in the rest.
func (c *compiler) fillKnown(s string, env map[string]ast.Expr, depth int) string {
	if !strings.Contains(s, "${") {
		return s
	}
	return nameInString.ReplaceAllStringFunc(s, func(m string) string {
		path := strings.Split(nameInString.FindStringSubmatch(m)[1], ".")
		known := env[path[0]]
		if len(path) > 1 {
			known = knownField(path, env)
		}
		if known == nil {
			return m
		}
		e := c.lowerExprDepth(known, env, depth+1)
		switch {
		case e.Kind == eusocia.ExprPort:
			return "${" + e.Ident + "." + e.Port + "}"
		case e.Kind == eusocia.ExprIdent && e.Ident != "":
			return "${" + e.Ident + "}"
		case e.Kind != eusocia.ExprLiteral || e.Literal == nil:
			return m
		}
		switch v := *e.Literal; v.Kind {
		case eusocia.ValueString:
			return v.String
		case eusocia.ValuePath:
			return v.Path
		case eusocia.ValueInt:
			return strconv.FormatInt(v.Int, 10)
		case eusocia.ValueBool:
			return strconv.FormatBool(v.Bool)
		case eusocia.ValueDecimal:
			return v.Decimal
		case eusocia.ValueDuration:
			return v.Duration.String()
		}
		return m
	})
}

// settle looks up the names in the value of a let, an argument or a list item
// where that is written. The same names can mean something else, or the value
// itself, where it is read.
func (c *compiler) settle(e ast.Expr, env map[string]ast.Expr) ast.Expr {
	switch v := e.(type) {
	case *ast.LiteralExpr:
		if _, done := c.settled[v]; done || !strings.Contains(v.Raw, "${") {
			return e
		}
		val, ok := decodeLiteralValue(v)
		if !ok {
			return e
		}
		val.String = c.fillKnown(val.String, env, 0)
		val.Command = c.fillKnown(val.Command, env, 0)
		out := *v
		c.settled[&out] = val
		return &out
	case *ast.IdentExpr:
		if _, done := c.settled[v]; done || len(v.Parts) == 0 {
			return e
		}
		known := env[v.Parts[0]]
		if len(v.Parts) > 1 {
			known = knownField(v.Parts, env)
		}
		if known != nil {
			return known
		}
		out := *v
		c.settled[&out] = eusocia.Value{}
		return &out
	case *ast.ListExpr:
		out := *v
		out.Elements = slices.Clone(v.Elements)
		for i := range out.Elements {
			out.Elements[i] = c.settle(out.Elements[i], env)
		}
		return &out
	case *ast.RecordExpr:
		out := *v
		out.Fields = slices.Clone(v.Fields)
		for i := range out.Fields {
			out.Fields[i].Value = c.settle(out.Fields[i].Value, env)
		}
		return &out
	case *ast.CallExpr:
		out := *v
		out.Args = slices.Clone(v.Args)
		for i := range out.Args {
			out.Args[i].Value = c.settle(out.Args[i].Value, env)
		}
		return &out
	case *ast.UnaryExpr:
		out := *v
		out.Right = c.settle(v.Right, env)
		return &out
	case *ast.BinaryExpr:
		out := *v
		out.Left, out.Right = c.settle(v.Left, env), c.settle(v.Right, env)
		return &out
	}
	return e
}

// knownField returns a field of a record that is known now, or nil.
func knownField(path []string, env map[string]ast.Expr) ast.Expr {
	if len(path) < 2 {
		return nil
	}
	e := env[path[0]]
	for _, name := range path[1:] {
		rec, ok := e.(*ast.RecordExpr)
		if !ok {
			return nil
		}
		e = nil
		for _, f := range rec.Fields {
			if f.Key == name {
				e = f.Value
			}
		}
	}
	return e
}

func (c *compiler) lowerCall(v *ast.CallExpr, env map[string]ast.Expr, depth int) eusocia.Expr {
	callee := v.Callee
	if p, ok := predicates[callee]; ok {
		return c.lowerPredicate(p, v, env, depth)
	}
	switch callee {
	case "secret":
		name := c.staticRefArg(v, env)
		return literalExpr(eusocia.Value{Kind: eusocia.ValueSecretRef, SecretRef: name})
	case "artifact":
		name := c.staticRefArg(v, env)
		return literalExpr(eusocia.Value{Kind: eusocia.ValueArtifactRef, ArtifactRef: name})
	case "env", "getenv":
		name := c.staticRefArg(v, env)
		return literalExpr(eusocia.Value{Kind: eusocia.ValueEnvRef, EnvRef: name})
	}
	if decl, isFn := c.b.fns[callee]; isFn && !strings.Contains(callee, ".") {
		for _, active := range c.stack {
			if active == callee {
				path := append(append([]string(nil), c.stack...), callee)
				c.diag("EUS1401", eusocia.SeverityError,
					fmt.Sprintf("recursive expansion: %s", strings.Join(path, " -> ")), v.Span)
				return eusocia.Expr{Kind: eusocia.ExprCall, Callee: callee}
			}
		}
		env2 := c.callEnv(env, decl, v)
		c.stack = append(c.stack, callee)
		result := c.lowerExprDepth(decl.Body, env2, depth+1)
		c.stack = c.stack[:len(c.stack)-1]
		return result
	}
	out := eusocia.Expr{Kind: eusocia.ExprCall, Callee: callee}
	for _, a := range v.Args {
		lowered := c.lowerExprDepth(a.Value, env, depth+1)
		out.Args = append(out.Args, lowered)
		if a.Name != "" {
			if out.NamedArgs == nil {
				out.NamedArgs = make(map[string]eusocia.Expr)
			}
			out.NamedArgs[a.Name] = lowered
		}
	}
	return out
}

func (c *compiler) staticRefArg(ce *ast.CallExpr, env map[string]ast.Expr) string {
	if len(ce.Args) == 0 {
		return ""
	}
	arg := ce.Args[0].Value
	if s, ok := c.staticString(arg, env); ok {
		return s
	}
	if ident, isIdent := arg.(*ast.IdentExpr); isIdent {
		return strings.Join(ident.Parts, ".")
	}
	return ""
}

func decodeLiteralValue(lit *ast.LiteralExpr) (eusocia.Value, bool) {
	switch lit.Kind {
	case ast.LitBool:
		switch strings.TrimSpace(lit.Raw) {
		case "true":
			return eusocia.Value{Kind: eusocia.ValueBool, Bool: true}, true
		case "false":
			return eusocia.Value{Kind: eusocia.ValueBool, Bool: false}, true
		}
		if b, err := strconv.ParseBool(strings.TrimSpace(lit.Raw)); err == nil {
			return eusocia.Value{Kind: eusocia.ValueBool, Bool: b}, true
		}
		return eusocia.Value{}, false
	case ast.LitNull:
		return eusocia.Value{Kind: eusocia.ValueNull}, true
	case ast.LitInt:
		if n, err := ast.DecodeInt(lit.Raw); err == nil {
			return eusocia.Value{Kind: eusocia.ValueInt, Int: n}, true
		}
	case ast.LitDecimal:
		if s, err := ast.DecodeDecimal(lit.Raw); err == nil {
			return eusocia.Value{Kind: eusocia.ValueDecimal, Decimal: s}, true
		}
	case ast.LitDuration:
		if d, err := ast.DecodeDuration(lit.Raw); err == nil {
			return eusocia.Value{Kind: eusocia.ValueDuration, Duration: d}, true
		}
	case ast.LitByteSize:
		if n, err := ast.DecodeByteSize(lit.Raw); err == nil {
			return eusocia.Value{Kind: eusocia.ValueBytes, Bytes: n}, true
		}
	case ast.LitMoney:
		if micros, err := ast.DecodeMoneyUSD(lit.Raw); err == nil {
			return eusocia.Value{Kind: eusocia.ValueMoney, Money: eusocia.Money{Micros: micros, Currency: "USD"}}, true
		}
	case ast.LitString:
		if s, err := ast.DecodeQuotedString(lit.Raw); err == nil {
			return eusocia.Value{Kind: eusocia.ValueString, String: s}, true
		}
	case ast.LitMultilineString:
		if s, err := ast.DecodeMultilineString(lit.Raw); err == nil {
			return eusocia.Value{Kind: eusocia.ValueString, String: s}, true
		}
	case ast.LitRawMultilineString:
		if s, err := ast.DecodeRawMultilineString(lit.Raw); err == nil {
			return eusocia.Value{Kind: eusocia.ValueString, String: s}, true
		}
	case ast.LitHeredoc:
		if s, err := ast.DecodeHeredoc(lit.Raw); err == nil {
			return eusocia.Value{Kind: eusocia.ValueString, String: s}, true
		}
	case ast.LitRawCommand:
		if s, err := ast.DecodeRawCommand(lit.Raw); err == nil {
			return eusocia.Value{Kind: eusocia.ValueCommand, Command: s}, true
		}
	}
	return eusocia.Value{}, false
}

// --- static evaluation ---------------------------------------------------

func (c *compiler) evalStatic(e ast.Expr, env map[string]ast.Expr) (eusocia.Value, bool) {
	return c.evalStaticDepth(e, env, 0, map[string]bool{})
}

func (c *compiler) evalStaticDepth(e ast.Expr, env map[string]ast.Expr, depth int, fnSeen map[string]bool) (eusocia.Value, bool) {
	if e == nil || depth > 64 {
		return eusocia.Value{}, false
	}
	switch v := e.(type) {
	case *ast.LiteralExpr:
		if val, ok := c.settled[v]; ok {
			return val, true
		}
		return decodeLiteralValue(v)
	case *ast.DurationLiteral:
		d, err := v.Duration()
		if err != nil {
			return eusocia.Value{}, false
		}
		return eusocia.Value{Kind: eusocia.ValueDuration, Duration: d}, true
	case *ast.ListExpr:
		val := eusocia.Value{Kind: eusocia.ValueList}
		for _, el := range v.Elements {
			item, ok := c.evalStaticDepth(el, env, depth+1, fnSeen)
			if !ok {
				return eusocia.Value{}, false
			}
			val.List = append(val.List, item)
		}
		return val, true
	case *ast.RecordExpr:
		val := eusocia.Value{Kind: eusocia.ValueMap, Map: make(map[string]eusocia.Value)}
		for _, f := range v.Fields {
			item, ok := c.evalStaticDepth(f.Value, env, depth+1, fnSeen)
			if !ok {
				return eusocia.Value{}, false
			}
			val.Map[f.Key] = item
		}
		return val, true
	case *ast.IdentExpr:
		if _, ok := c.settled[v]; ok {
			env = nil
		}
		if len(v.Parts) != 1 {
			if field := knownField(v.Parts, env); field != nil {
				return c.evalStaticDepth(field, env, depth+1, fnSeen)
			}
			return eusocia.Value{}, false
		}
		name := v.Parts[0]
		if override, ok := c.opts.Params[name]; ok {
			return override, true
		}
		if sub := env[name]; sub != nil {
			return c.evalStaticDepth(sub, env, depth+1, fnSeen)
		}
		if param, ok := c.b.paramMap[name]; ok && param.Default != nil {
			return c.evalStaticDepth(param.Default, env, depth+1, fnSeen)
		}
		return eusocia.Value{}, false
	case *ast.CallExpr:
		if p, ok := predicates[v.Callee]; ok {
			return c.evalStaticDepth(p.expand(v), env, depth+1, fnSeen)
		}
		switch v.Callee {
		case "secret":
			return eusocia.Value{Kind: eusocia.ValueSecretRef, SecretRef: c.staticRefArgE(v, env, depth, fnSeen)}, true
		case "artifact":
			return eusocia.Value{Kind: eusocia.ValueArtifactRef, ArtifactRef: c.staticRefArgE(v, env, depth, fnSeen)}, true
		case "env", "getenv":
			return eusocia.Value{Kind: eusocia.ValueEnvRef, EnvRef: c.staticRefArgE(v, env, depth, fnSeen)}, true
		}
		if decl, isFn := c.b.fns[v.Callee]; isFn && !strings.Contains(v.Callee, ".") {
			if fnSeen[v.Callee] {
				return eusocia.Value{}, false
			}
			env2 := c.callEnv(env, decl, v)
			seen2 := maps.Clone(fnSeen)
			seen2[v.Callee] = true
			return c.evalStaticDepth(decl.Body, env2, depth+1, seen2)
		}
		return eusocia.Value{}, false
	case *ast.UnaryExpr:
		right, ok := c.evalStaticDepth(v.Right, env, depth+1, fnSeen)
		if !ok {
			return eusocia.Value{}, false
		}
		switch v.Op {
		case "-":
			if right.Kind == eusocia.ValueInt {
				return eusocia.Value{Kind: eusocia.ValueInt, Int: -right.Int}, true
			}
		case "!":
			if right.Kind == eusocia.ValueBool {
				return eusocia.Value{Kind: eusocia.ValueBool, Bool: !right.Bool}, true
			}
		case "+":
			return right, true
		}
		return eusocia.Value{}, false
	case *ast.BinaryExpr:
		return c.evalBinary(v, env, depth, fnSeen)
	}
	return eusocia.Value{}, false
}

func (c *compiler) staticRefArgE(ce *ast.CallExpr, env map[string]ast.Expr, depth int, fnSeen map[string]bool) string {
	if len(ce.Args) == 0 {
		return ""
	}
	arg := ce.Args[0].Value
	if val, ok := c.evalStaticDepth(arg, env, depth+1, fnSeen); ok && val.Kind == eusocia.ValueString {
		return val.String
	}
	if ident, isIdent := arg.(*ast.IdentExpr); isIdent {
		return strings.Join(ident.Parts, ".")
	}
	return ""
}

func (c *compiler) evalBinary(v *ast.BinaryExpr, env map[string]ast.Expr, depth int, fnSeen map[string]bool) (eusocia.Value, bool) {
	if v.Op == "&&" || v.Op == "||" {
		left, ok := c.evalStaticDepth(v.Left, env, depth+1, fnSeen)
		if !ok || left.Kind != eusocia.ValueBool {
			return eusocia.Value{}, false
		}
		if v.Op == "&&" && !left.Bool {
			return eusocia.Value{Kind: eusocia.ValueBool, Bool: false}, true
		}
		if v.Op == "||" && left.Bool {
			return eusocia.Value{Kind: eusocia.ValueBool, Bool: true}, true
		}
		right, ok := c.evalStaticDepth(v.Right, env, depth+1, fnSeen)
		if !ok || right.Kind != eusocia.ValueBool {
			return eusocia.Value{}, false
		}
		return right, true
	}
	left, lok := c.evalStaticDepth(v.Left, env, depth+1, fnSeen)
	right, rok := c.evalStaticDepth(v.Right, env, depth+1, fnSeen)
	if !lok || !rok {
		return eusocia.Value{}, false
	}
	switch v.Op {
	case "==", "!=":
		eq := valuesEqual(left, right)
		if v.Op == "!=" {
			eq = !eq
		}
		return eusocia.Value{Kind: eusocia.ValueBool, Bool: eq}, true
	case "<", "<=", ">", ">=":
		cmp, ok := compareValues(left, right)
		if !ok {
			return eusocia.Value{}, false
		}
		var result bool
		switch v.Op {
		case "<":
			result = cmp < 0
		case "<=":
			result = cmp <= 0
		case ">":
			result = cmp > 0
		case ">=":
			result = cmp >= 0
		}
		return eusocia.Value{Kind: eusocia.ValueBool, Bool: result}, true
	case "+":
		if left.Kind == eusocia.ValueInt && right.Kind == eusocia.ValueInt {
			return eusocia.Value{Kind: eusocia.ValueInt, Int: left.Int + right.Int}, true
		}
		if left.Kind == eusocia.ValueString && right.Kind == eusocia.ValueString {
			return eusocia.Value{Kind: eusocia.ValueString, String: left.String + right.String}, true
		}
	case "-":
		if left.Kind == eusocia.ValueInt && right.Kind == eusocia.ValueInt {
			return eusocia.Value{Kind: eusocia.ValueInt, Int: left.Int - right.Int}, true
		}
	case "*":
		if left.Kind == eusocia.ValueInt && right.Kind == eusocia.ValueInt {
			return eusocia.Value{Kind: eusocia.ValueInt, Int: left.Int * right.Int}, true
		}
	case "/":
		if left.Kind == eusocia.ValueInt && right.Kind == eusocia.ValueInt && right.Int != 0 {
			return eusocia.Value{Kind: eusocia.ValueInt, Int: left.Int / right.Int}, true
		}
	case "%":
		if left.Kind == eusocia.ValueInt && right.Kind == eusocia.ValueInt && right.Int != 0 {
			return eusocia.Value{Kind: eusocia.ValueInt, Int: left.Int % right.Int}, true
		}
	}
	return eusocia.Value{}, false
}

func valuesEqual(a, b eusocia.Value) bool {
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case eusocia.ValueBool:
		return a.Bool == b.Bool
	case eusocia.ValueInt:
		return a.Int == b.Int
	case eusocia.ValueString, eusocia.ValueDecimal, eusocia.ValuePath, eusocia.ValueCommand, eusocia.ValueSecretRef, eusocia.ValueEnvRef, eusocia.ValueArtifactRef:
		return valueStringField(a) == valueStringField(b)
	case eusocia.ValueDuration:
		return a.Duration == b.Duration
	case eusocia.ValueMoney:
		return a.Money == b.Money
	case eusocia.ValueBytes:
		return a.Bytes == b.Bytes
	case eusocia.ValueNull:
		return true
	case eusocia.ValueList:
		if len(a.List) != len(b.List) {
			return false
		}
		for i := range a.List {
			if !valuesEqual(a.List[i], b.List[i]) {
				return false
			}
		}
		return true
	case eusocia.ValueMap:
		if len(a.Map) != len(b.Map) {
			return false
		}
		for k, av := range a.Map {
			bv, ok := b.Map[k]
			if !ok || !valuesEqual(av, bv) {
				return false
			}
		}
		return true
	}
	return false
}

func valueStringField(v eusocia.Value) string {
	switch v.Kind {
	case eusocia.ValueString:
		return v.String
	case eusocia.ValueDecimal:
		return v.Decimal
	case eusocia.ValuePath:
		return v.Path
	case eusocia.ValueCommand:
		return v.Command
	case eusocia.ValueSecretRef:
		return v.SecretRef
	case eusocia.ValueEnvRef:
		return v.EnvRef
	case eusocia.ValueArtifactRef:
		return v.ArtifactRef
	}
	return ""
}

func compareValues(a, b eusocia.Value) (int, bool) {
	if a.Kind == eusocia.ValueInt && b.Kind == eusocia.ValueInt {
		switch {
		case a.Int < b.Int:
			return -1, true
		case a.Int > b.Int:
			return 1, true
		}
		return 0, true
	}
	if a.Kind == eusocia.ValueString && b.Kind == eusocia.ValueString {
		return strings.Compare(a.String, b.String), true
	}
	return 0, false
}

func (c *compiler) staticInt(e ast.Expr, env map[string]ast.Expr) (int64, bool) {
	val, ok := c.evalStatic(e, env)
	if ok && val.Kind == eusocia.ValueInt {
		return val.Int, true
	}
	return 0, false
}

func (c *compiler) staticString(e ast.Expr, env map[string]ast.Expr) (string, bool) {
	val, ok := c.evalStatic(e, env)
	if ok && val.Kind == eusocia.ValueString {
		return val.String, true
	}
	return "", false
}

func (c *compiler) staticBool(e ast.Expr, env map[string]ast.Expr) (bool, bool) {
	val, ok := c.evalStatic(e, env)
	if ok && val.Kind == eusocia.ValueBool {
		return val.Bool, true
	}
	return false, false
}

func (c *compiler) staticDuration(e ast.Expr, env map[string]ast.Expr) (time.Duration, bool) {
	val, ok := c.evalStatic(e, env)
	if ok && val.Kind == eusocia.ValueDuration {
		return val.Duration, true
	}
	return 0, false
}

func (c *compiler) staticMoney(e ast.Expr, env map[string]ast.Expr) (eusocia.Money, bool) {
	val, ok := c.evalStatic(e, env)
	if ok && val.Kind == eusocia.ValueMoney {
		return val.Money, true
	}
	return eusocia.Money{}, false
}

func (c *compiler) staticStringList(e ast.Expr, env map[string]ast.Expr) ([]string, bool) {
	val, ok := c.evalStatic(e, env)
	if !ok {
		return nil, false
	}
	if val.Kind == eusocia.ValueString {
		return []string{val.String}, true
	}
	if val.Kind != eusocia.ValueList {
		return nil, false
	}
	out := make([]string, 0, len(val.List))
	for _, item := range val.List {
		if item.Kind != eusocia.ValueString {
			return nil, false
		}
		out = append(out, item.String)
	}
	return out, true
}

// valueToAST synthesizes an AST expression denoting a static value,
// used to bind for-loop variables during expansion.
func valueToAST(v eusocia.Value) ast.Expr {
	switch v.Kind {
	case eusocia.ValueString:
		return &ast.LiteralExpr{Kind: ast.LitString, Raw: strconv.Quote(v.String)}
	case eusocia.ValueInt:
		return &ast.LiteralExpr{Kind: ast.LitInt, Raw: strconv.FormatInt(v.Int, 10)}
	case eusocia.ValueBool:
		raw := "false"
		if v.Bool {
			raw = "true"
		}
		return &ast.LiteralExpr{Kind: ast.LitBool, Raw: raw}
	case eusocia.ValueDecimal:
		return &ast.LiteralExpr{Kind: ast.LitDecimal, Raw: v.Decimal}
	case eusocia.ValueDuration:
		return &ast.DurationLiteral{Kind: ast.LitDuration, Raw: v.Duration.String(), Value: v.Duration}
	case eusocia.ValueBytes:
		return &ast.LiteralExpr{Kind: ast.LitByteSize, Raw: strconv.FormatInt(v.Bytes, 10)}
	case eusocia.ValueMoney:
		return &ast.LiteralExpr{Kind: ast.LitMoney, Raw: v.Money.String()}
	case eusocia.ValuePath:
		return &ast.LiteralExpr{Kind: ast.LitString, Raw: strconv.Quote(v.Path)}
	case eusocia.ValueCommand:
		return &ast.LiteralExpr{Kind: ast.LitRawCommand, Raw: "`" + v.Command + "`"}
	case eusocia.ValueNull:
		return &ast.LiteralExpr{Kind: ast.LitNull, Raw: "null"}
	case eusocia.ValueSecretRef:
		return refCall("secret", v.SecretRef)
	case eusocia.ValueEnvRef:
		return refCall("env", v.EnvRef)
	case eusocia.ValueArtifactRef:
		return refCall("artifact", v.ArtifactRef)
	case eusocia.ValueList:
		expr := &ast.ListExpr{}
		for _, item := range v.List {
			expr.Elements = append(expr.Elements, valueToAST(item))
		}
		return expr
	case eusocia.ValueMap:
		expr := &ast.RecordExpr{}
		keys := make([]string, 0, len(v.Map))
		for k := range v.Map {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			expr.Fields = append(expr.Fields, ast.RecordField{Key: k, Value: valueToAST(v.Map[k])})
		}
		return expr
	}
	return &ast.LiteralExpr{Kind: ast.LitString, Raw: strconv.Quote(valueStringField(v))}
}

func refCall(callee, ref string) ast.Expr {
	return &ast.CallExpr{Callee: callee, Args: []ast.Argument{{Value: &ast.LiteralExpr{Kind: ast.LitString, Raw: strconv.Quote(ref)}}}}
}

// typeFromAST converts an AST type expression to an IR type.
func typeFromAST(te ast.TypeExpr) eusocia.Type {
	name := te.Name
	if name == "" {
		return eusocia.Type{Kind: eusocia.TypeString}
	}
	lower := strings.ToLower(lastSegment(name))
	argType := func(i int) *eusocia.Type {
		if i < len(te.Args) {
			t := typeFromAST(te.Args[i])
			return &t
		}
		return nil
	}
	switch lower {
	case "bool", "boolean":
		return eusocia.Type{Kind: eusocia.TypeBool}
	case "int", "integer":
		return eusocia.Type{Kind: eusocia.TypeInt}
	case "decimal":
		return eusocia.Type{Kind: eusocia.TypeDecimal}
	case "string", "str":
		return eusocia.Type{Kind: eusocia.TypeString}
	case "bytes", "byte_size", "bytesize":
		return eusocia.Type{Kind: eusocia.TypeBytes}
	case "duration":
		return eusocia.Type{Kind: eusocia.TypeDuration}
	case "money":
		return eusocia.Type{Kind: eusocia.TypeMoney}
	case "path":
		return eusocia.Type{Kind: eusocia.TypePath}
	case "command":
		return eusocia.Type{Kind: eusocia.TypeCommand}
	case "list":
		return eusocia.Type{Kind: eusocia.TypeList, Elem: argType(0)}
	case "map":
		elem := argType(1)
		if elem == nil {
			elem = argType(0)
		}
		return eusocia.Type{Kind: eusocia.TypeMap, Elem: elem}
	case "record":
		return eusocia.Type{Kind: eusocia.TypeRecord}
	case "option":
		return eusocia.Type{Kind: eusocia.TypeOption, Elem: argType(0)}
	case "result":
		return eusocia.Type{Kind: eusocia.TypeResult, Elem: argType(0), Error: argType(1)}
	case "artifact":
		return eusocia.Type{Kind: eusocia.TypeArtifact, Elem: argType(0)}
	case "evidence":
		return eusocia.Type{Kind: eusocia.TypeEvidence, Elem: argType(0)}
	case "secret":
		return eusocia.Type{Kind: eusocia.TypeSecret, Elem: argType(0)}
	case "env":
		return eusocia.Type{Kind: eusocia.TypeEnv, Elem: argType(0)}
	case "snapshot":
		return eusocia.Type{Kind: eusocia.TypeSnapshot}
	}
	return eusocia.Type{Kind: eusocia.TypeNominal, Name: name, Elem: argType(0)}
}

func (c *compiler) callEnv(env map[string]ast.Expr, decl *ast.FnDecl, v *ast.CallExpr) map[string]ast.Expr {
	env2 := maps.Clone(env)
	if env2 == nil {
		env2 = make(map[string]ast.Expr)
	}
	pos := 0
	for _, a := range v.Args {
		if a.Name == "" {
			if pos < len(decl.Params) {
				env2[decl.Params[pos].Name] = c.settle(a.Value, env)
			}
			pos++
		} else {
			env2[a.Name] = c.settle(a.Value, env)
		}
	}
	return env2
}
