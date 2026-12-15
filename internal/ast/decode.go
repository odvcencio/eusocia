// CST-to-AST decoding for Eusocia.
//
// DecodeTree walks a gotreesitter concrete syntax tree produced from
// grammar/eusocia.grammar and builds the typed AST defined in ast.go.
// Every grammar rule name is handled verbatim: source, item, use_decl,
// target_decl, param_decl, typed_param, type_expr, let_decl,
// defaults_decl, template_decl, param_list, fn_decl, for_decl,
// after_clause, retry_clause, call_or_ref, ident_or_attr_stmt,
// attribute_tail, invocation_pipe_tail, loop_stmt, pipe_or_expr,
// pipe_expr, pipe_rhs, fan_out, pipe_atom, invocation_or_ref, loop_expr,
// value_expr, or_expr, and_expr, eq_expr, cmp_expr, unary_expr,
// primary_expr, args_parens, argument, named_argument, list_expr,
// record_expr, record_entry, parenthesized_expr, block_body,
// qualified_name and literal (with boolean, null, identifier, integer,
// decimal, duration, byte_size, money, multiline_string, string and
// raw_command leaves).
package ast

import (
	"fmt"
	"strings"

	"github.com/odvcencio/eusocia"
	"github.com/odvcencio/gotreesitter"
)

// DecodeTree decodes tree (parsed from src) into a File AST rooted at
// the source rule. The returned diagnostics contain one EUS1003 error
// per literal that the exact decoders in literal.go reject; decoding
// otherwise continues so callers still receive a best-effort AST.
func DecodeTree(filename string, src []byte, tree *gotreesitter.Tree, lang *gotreesitter.Language) (*File, []eusocia.Diagnostic) {
	f := &File{Path: filename}
	if tree == nil {
		return f, nil
	}
	root := tree.RootNode()
	if root == nil {
		return f, nil
	}
	d := &decoder{filename: filename, src: src, lang: lang}
	f.Span = d.span(root)
	if d.typ(root) == "source" {
		f.Items = d.decodeItemChildren(root, 0)
	} else if item := d.decodeItem(root, 0); item != nil {
		f.Items = []Item{item}
	} else if expr := d.decodeExpr(root, 0); expr != nil {
		if it, ok := expr.(Item); ok {
			f.Items = []Item{it}
		}
	}
	return f, d.diags
}

// maxDecodeDepth bounds recursion in the CST-to-AST decoder. Inputs
// nested deeper than this are truncated with an EUS1003 diagnostic
// instead of recursing unboundedly (and potentially overflowing the
// stack).
const maxDecodeDepth = 512

// reportDepthExceeded emits the EUS1003 maximum-nesting-depth
// diagnostic for n, at most once per decode.
func (d *decoder) reportDepthExceeded(n *gotreesitter.Node) {
	if d.depthDiagEmitted {
		return
	}
	d.depthDiagEmitted = true
	d.diags = append(d.diags, eusocia.Diagnostic{
		Code:     "EUS1003",
		Severity: eusocia.SeverityError,
		Message:  "maximum nesting depth exceeded",
		Primary:  d.span(n),
	})
}

type decoder struct {
	filename string
	src      []byte
	lang     *gotreesitter.Language
	diags    []eusocia.Diagnostic
	// depthDiagEmitted ensures the maximum-nesting-depth diagnostic is
	// reported at most once per decode, however deep the input is.
	depthDiagEmitted bool
}

func (d *decoder) typ(n *gotreesitter.Node) string {
	if n == nil {
		return ""
	}
	return n.Type(d.lang)
}

func (d *decoder) text(n *gotreesitter.Node) string {
	if n == nil {
		return ""
	}
	return n.Text(d.src)
}

func (d *decoder) span(n *gotreesitter.Node) eusocia.Span {
	if n == nil {
		return eusocia.Span{File: d.filename}
	}
	sp := n.StartPoint()
	ep := n.EndPoint()
	return eusocia.Span{
		File:      d.filename,
		StartByte: n.StartByte(),
		EndByte:   n.EndByte(),
		StartLine: sp.Row + 1,
		StartCol:  sp.Column + 1,
		EndLine:   ep.Row + 1,
		EndCol:    ep.Column + 1,
	}
}

// spanBetween spans from the start of start to the end of end.
func (d *decoder) spanBetween(start, end *gotreesitter.Node) eusocia.Span {
	if start == nil {
		return d.span(end)
	}
	if end == nil {
		return d.span(start)
	}
	sp := start.StartPoint()
	ep := end.EndPoint()
	return eusocia.Span{
		File:      d.filename,
		StartByte: start.StartByte(),
		EndByte:   end.EndByte(),
		StartLine: sp.Row + 1,
		StartCol:  sp.Column + 1,
		EndLine:   ep.Row + 1,
		EndCol:    ep.Column + 1,
	}
}

func (d *decoder) children(n *gotreesitter.Node) []*gotreesitter.Node {
	if n == nil {
		return nil
	}
	var out []*gotreesitter.Node
	for i := 0; i < n.ChildCount(); i++ {
		if c := n.Child(i); c != nil {
			out = append(out, c)
		}
	}
	return out
}

func (d *decoder) namedChildren(n *gotreesitter.Node) []*gotreesitter.Node {
	var out []*gotreesitter.Node
	for _, c := range d.children(n) {
		if c.IsNamed() {
			out = append(out, c)
		}
	}
	return out
}

// fieldChild returns the child of n carrying the given grammar field,
// falling back to the first child of the given type.
func (d *decoder) fieldChild(n *gotreesitter.Node, field, typ string) *gotreesitter.Node {
	if n == nil {
		return nil
	}
	if field != "" {
		if c := n.ChildByFieldName(field, d.lang); c != nil {
			return c
		}
	}
	if typ != "" {
		for _, c := range d.children(n) {
			if d.typ(c) == typ {
				return c
			}
		}
	}
	return nil
}

func (d *decoder) childByType(n *gotreesitter.Node, typ string) *gotreesitter.Node {
	return d.fieldChild(n, "", typ)
}

func (d *decoder) childrenByType(n *gotreesitter.Node, typ string) []*gotreesitter.Node {
	var out []*gotreesitter.Node
	for _, c := range d.children(n) {
		if d.typ(c) == typ {
			out = append(out, c)
		}
	}
	return out
}

// --- literals -----------------------------------------------------------

func (d *decoder) literalDiag(sp eusocia.Span, kind, raw string, err error) {
	d.diags = append(d.diags, eusocia.Diagnostic{
		Code:     "EUS1003",
		Severity: eusocia.SeverityError,
		Message:  fmt.Sprintf("invalid %s literal %q: %v", kind, raw, err),
		Primary:  sp,
	})
}

// extendedRaw returns raw extended with any identifier characters that
// immediately follow the token in the source. The grammar's lexer splits
// a malformed compound such as "5mx" into the duration "5m" and the
// identifier "x"; extending the raw text lets the exact decoders reject
// the intended token ("5mx") rather than silently accepting "5m".
func (d *decoder) extendedRaw(n *gotreesitter.Node, raw string, numeric bool) string {
	if !numeric || n == nil {
		return raw
	}
	end := int(n.EndByte())
	if end < 0 || end >= len(d.src) {
		return raw
	}
	c := d.src[end]
	if !(c == '_' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
		return raw
	}
	i := end
	for i < len(d.src) {
		c = d.src[i]
		if c == '_' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			i++
			continue
		}
		break
	}
	if i == end {
		return raw
	}
	return raw + string(d.src[end:i])
}

// validateLiteral runs the exact decoder for kind over raw and emits an
// EUS1003 diagnostic on failure. It returns the validation error (nil
// when the literal is valid).
func (d *decoder) validateLiteral(kind LiteralKind, raw string, sp eusocia.Span) error {
	var err error
	switch kind {
	case LitInt:
		_, err = DecodeInt(raw)
	case LitDecimal:
		_, err = DecodeDecimal(raw)
	case LitDuration:
		_, err = DecodeDuration(raw)
	case LitByteSize:
		_, err = DecodeByteSize(raw)
	case LitMoney:
		_, err = DecodeMoneyUSD(raw)
	case LitString:
		_, err = DecodeQuotedString(raw)
	case LitMultilineString:
		_, err = DecodeMultilineString(raw)
	case LitRawMultilineString:
		_, err = DecodeRawMultilineString(raw)
	case LitHeredoc:
		_, err = DecodeHeredoc(raw)
	case LitRawCommand:
		_, err = DecodeRawCommand(raw)
	default:
		return nil
	}
	if err != nil {
		d.literalDiag(sp, kind.String(), raw, err)
	}
	return err
}

func isNumericKind(k LiteralKind) bool {
	switch k {
	case LitInt, LitDecimal, LitDuration, LitByteSize, LitMoney:
		return true
	}
	return false
}

// decodeDurationNode builds a DurationLiteral from a duration leaf node,
// validating the raw text with DecodeDuration.
func (d *decoder) decodeDurationNode(n *gotreesitter.Node) *DurationLiteral {
	if n == nil {
		return nil
	}
	raw := d.text(n)
	sp := d.span(n)
	dl := &DurationLiteral{Kind: LitDuration, Raw: raw, Span: sp}
	valRaw := d.extendedRaw(n, raw, true)
	if err := d.validateLiteral(LitDuration, valRaw, sp); err == nil {
		if v, verr := DecodeDuration(raw); verr == nil {
			dl.Value = v
		}
	}
	return dl
}

// decodeLiteral decodes a literal node (or a bare literal leaf such as
// string, integer, duration, byte_size, money, decimal, boolean,
// multiline_string or raw_command, plus the anonymous null token).
func (d *decoder) decodeLiteral(n *gotreesitter.Node) Expr {
	if n == nil {
		return nil
	}
	target := n
	if d.typ(n) == "literal" {
		if ch := d.children(n); len(ch) > 0 {
			target = ch[0]
		}
	}
	raw := d.text(target)
	sp := d.span(n)
	switch d.typ(target) {
	case "duration":
		return d.decodeDurationNode(target)
	case "boolean":
		return &LiteralExpr{Kind: LitBool, Raw: raw, Span: sp}
	case "null":
		return &LiteralExpr{Kind: LitNull, Raw: raw, Span: sp}
	case "integer":
		d.validateLiteral(LitInt, d.extendedRaw(target, raw, true), sp)
		return &LiteralExpr{Kind: LitInt, Raw: raw, Span: sp}
	case "decimal":
		d.validateLiteral(LitDecimal, d.extendedRaw(target, raw, true), sp)
		return &LiteralExpr{Kind: LitDecimal, Raw: raw, Span: sp}
	case "byte_size":
		d.validateLiteral(LitByteSize, d.extendedRaw(target, raw, true), sp)
		return &LiteralExpr{Kind: LitByteSize, Raw: raw, Span: sp}
	case "money":
		d.validateLiteral(LitMoney, d.extendedRaw(target, raw, true), sp)
		return &LiteralExpr{Kind: LitMoney, Raw: raw, Span: sp}
	case "multiline_string":
		d.validateLiteral(LitMultilineString, raw, sp)
		return &LiteralExpr{Kind: LitMultilineString, Raw: raw, Span: sp}
	case "raw_multiline_string":
		d.validateLiteral(LitRawMultilineString, raw, sp)
		return &LiteralExpr{Kind: LitRawMultilineString, Raw: raw, Span: sp}
	case "raw_heredoc":
		d.validateLiteral(LitHeredoc, raw, sp)
		return &LiteralExpr{Kind: LitHeredoc, Raw: raw, Span: sp}
	case "raw_command":
		d.validateLiteral(LitRawCommand, raw, sp)
		return &LiteralExpr{Kind: LitRawCommand, Raw: raw, Span: sp}
	default: // "string" and any other leaf
		d.validateLiteral(LitString, raw, sp)
		return &LiteralExpr{Kind: LitString, Raw: raw, Span: sp}
	}
}

// decodedString returns the decoded value of a string / multiline_string
// node used as a label, target, kind or record key, validating it with
// the exact decoders (EUS1003 on failure, raw text stripped of quotes as
// a fallback).
func (d *decoder) decodedString(n *gotreesitter.Node) string {
	if n == nil {
		return ""
	}
	raw := d.text(n)
	switch d.typ(n) {
	case "string":
		if v, err := DecodeQuotedString(raw); err == nil {
			return v
		} else {
			d.literalDiag(d.span(n), LitString.String(), raw, err)
		}
		return strings.Trim(raw, "\"")
	case "multiline_string":
		if v, err := DecodeMultilineString(raw); err == nil {
			return v
		} else {
			d.literalDiag(d.span(n), LitMultilineString.String(), raw, err)
		}
		return strings.Trim(raw, "\"")
	case "raw_multiline_string":
		if v, err := DecodeRawMultilineString(raw); err == nil {
			return v
		} else {
			d.literalDiag(d.span(n), LitRawMultilineString.String(), raw, err)
		}
		return strings.TrimPrefix(strings.Trim(raw, "\""), "r")
	case "raw_heredoc":
		if v, err := DecodeHeredoc(raw); err == nil {
			return v
		} else {
			d.literalDiag(d.span(n), LitHeredoc.String(), raw, err)
		}
		return raw
	default:
		return raw
	}
}

// --- names --------------------------------------------------------------

func (d *decoder) qualifiedParts(n *gotreesitter.Node) []string {
	if n == nil {
		return nil
	}
	switch d.typ(n) {
	case "qualified_name":
		var parts []string
		for _, c := range d.namedChildren(n) {
			if d.typ(c) == "identifier" {
				parts = append(parts, d.text(c))
			}
		}
		if len(parts) > 0 {
			return parts
		}
	case "identifier":
		return []string{d.text(n)}
	}
	t := strings.TrimSpace(d.text(n))
	if t == "" {
		return nil
	}
	return strings.Split(t, ".")
}

func (d *decoder) qualifiedName(n *gotreesitter.Node) string {
	return strings.Join(d.qualifiedParts(n), ".")
}

// --- types and parameters ----------------------------------------------

func (d *decoder) decodeTypeExpr(n *gotreesitter.Node, depth int) TypeExpr {
	if n == nil {
		return TypeExpr{}
	}
	if depth > maxDecodeDepth {
		d.reportDepthExceeded(n)
		return TypeExpr{Span: d.span(n)}
	}
	te := TypeExpr{Span: d.span(n)}
	te.Name = d.qualifiedName(d.fieldChild(n, "name", "qualified_name"))
	for _, c := range d.childrenByType(n, "type_expr") {
		te.Args = append(te.Args, d.decodeTypeExpr(c, depth+1))
	}
	return te
}

func (d *decoder) decodeTypedParam(n *gotreesitter.Node, depth int) ParamSpec {
	if n == nil {
		return ParamSpec{}
	}
	nameNode := d.fieldChild(n, "name", "identifier")
	typeNode := d.fieldChild(n, "type", "type_expr")
	return ParamSpec{Name: d.text(nameNode), Type: d.decodeTypeExpr(typeNode, depth+1), Span: d.span(n)}
}

func (d *decoder) decodeParamList(n *gotreesitter.Node, depth int) []ParamSpec {
	if n == nil {
		return nil
	}
	var out []ParamSpec
	for _, c := range d.childrenByType(n, "typed_param") {
		out = append(out, d.decodeTypedParam(c, depth+1))
	}
	return out
}

// --- arguments ----------------------------------------------------------

func (d *decoder) decodeArgs(n *gotreesitter.Node, depth int) []Argument {
	// n is an args_parens node.
	if n == nil {
		return nil
	}
	if depth > maxDecodeDepth {
		d.reportDepthExceeded(n)
		return nil
	}
	var out []Argument
	for _, c := range d.namedChildren(n) {
		if d.typ(c) == "argument" {
			out = append(out, d.decodeArgument(c, depth+1))
		}
	}
	return out
}

func (d *decoder) decodeArgument(n *gotreesitter.Node, depth int) Argument {
	if n == nil {
		return Argument{}
	}
	inner := n
	if d.typ(n) == "argument" {
		if ch := d.namedChildren(n); len(ch) > 0 {
			inner = ch[0]
		}
	}
	if d.typ(inner) == "named_argument" {
		nameNode := d.fieldChild(inner, "name", "identifier")
		valNode := d.fieldChild(inner, "value", "value_expr")
		return Argument{Name: d.text(nameNode), Value: d.decodeExpr(valNode, depth+1), Span: d.span(n)}
	}
	return Argument{Value: d.decodeExpr(inner, depth+1), Span: d.span(n)}
}

// --- block bodies and items --------------------------------------------

func (d *decoder) decodeItemChildren(parent *gotreesitter.Node, depth int) []Item {
	if depth > maxDecodeDepth {
		d.reportDepthExceeded(parent)
		return nil
	}
	var items []Item
	for _, ch := range d.namedChildren(parent) {
		items = append(items, d.decodeItemExpanded(ch, depth+1)...)
	}
	return items
}

func (d *decoder) decodeItemExpanded(n *gotreesitter.Node, depth int) []Item {
	if n == nil {
		return nil
	}
	if depth > maxDecodeDepth {
		d.reportDepthExceeded(n)
		return nil
	}
	switch d.typ(n) {
	case "item":
		if ch := d.namedChildren(n); len(ch) > 0 {
			return d.decodeItemExpanded(ch[0], depth+1)
		}
		// Anonymous-only wrapper fallback.
		if ch := d.children(n); len(ch) > 0 {
			return d.decodeItemExpanded(ch[0], depth+1)
		}
		return nil
	case "ERROR":
		var out []Item
		for _, ch := range d.children(n) {
			out = append(out, d.decodeItemExpanded(ch, depth+1)...)
		}
		return out
	}
	if it := d.decodeItem(n, depth); it != nil {
		return []Item{it}
	}
	return nil
}

func (d *decoder) decodeBlockBody(n *gotreesitter.Node, depth int) []Item {
	// n is a block_body node.
	if n == nil {
		return nil
	}
	if depth > maxDecodeDepth {
		d.reportDepthExceeded(n)
		return nil
	}
	return d.decodeItemChildren(n, depth)
}

func (d *decoder) decodeItem(n *gotreesitter.Node, depth int) Item {
	if n == nil {
		return nil
	}
	if depth > maxDecodeDepth {
		d.reportDepthExceeded(n)
		return nil
	}
	switch d.typ(n) {
	case "item":
		if ch := d.namedChildren(n); len(ch) > 0 {
			return d.decodeItem(ch[0], depth+1)
		}
		if ch := d.children(n); len(ch) > 0 {
			return d.decodeItem(ch[0], depth+1)
		}
		return nil
	case "use_decl":
		return &UseDecl{
			Provider: d.qualifiedName(d.fieldChild(n, "source", "qualified_name")),
			Alias:    d.text(d.fieldChild(n, "alias", "identifier")),
			Span:     d.span(n),
		}
	case "target_decl":
		nameNode := d.fieldChild(n, "name", "")
		target := d.text(nameNode)
		if d.typ(nameNode) == "string" {
			target = d.decodedString(nameNode)
		}
		return &TargetDecl{Target: target, Span: d.span(n)}
	case "param_decl":
		spec := d.decodeTypedParam(d.childByType(n, "typed_param"), depth+1)
		decl := &ParamDecl{Name: spec.Name, Type: spec.Type, Span: d.span(n)}
		if v := d.fieldChild(n, "value", "pipe_or_expr"); v != nil {
			decl.Default = d.decodeExpr(v, depth+1)
		}
		return decl
	case "let_decl":
		decl := &LetDecl{Name: d.text(d.fieldChild(n, "name", "identifier")), Span: d.span(n)}
		if v := d.fieldChild(n, "value", "pipe_or_expr"); v != nil {
			decl.Value = d.decodeExpr(v, depth+1)
		}
		return decl
	case "defaults_decl":
		decl := &DefaultsDecl{Span: d.span(n)}
		if k := d.fieldChild(n, "kind", ""); k != nil {
			if d.typ(k) == "string" {
				decl.Kind = d.decodedString(k)
			} else {
				decl.Kind = d.text(k)
			}
		}
		decl.Body = d.decodeBlockBody(d.childByType(n, "block_body"), depth+1)
		return decl
	case "template_decl":
		return &TemplateDecl{
			Name:   d.text(d.fieldChild(n, "name", "identifier")),
			Params: d.decodeParamList(d.childByType(n, "param_list"), depth+1),
			Body:   d.decodeBlockBody(d.childByType(n, "block_body"), depth+1),
			Span:   d.span(n),
		}
	case "fn_decl":
		decl := &FnDecl{
			Name:       d.text(d.fieldChild(n, "name", "identifier")),
			Params:     d.decodeParamList(d.childByType(n, "param_list"), depth+1),
			ReturnType: d.decodeTypeExpr(d.fieldChild(n, "return_type", "type_expr"), depth+1),
			Span:       d.span(n),
		}
		if v := d.fieldChild(n, "value", "pipe_or_expr"); v != nil {
			decl.Body = d.decodeExpr(v, depth+1)
		}
		return decl
	case "for_decl":
		kw := "for"
		if ch := d.children(n); len(ch) > 0 && d.text(ch[0]) == "for_each" {
			kw = "for_each"
		}
		decl := &ForDecl{
			Keyword: kw,
			Binding: d.text(d.fieldChild(n, "item", "identifier")),
			Span:    d.span(n),
		}
		if s := d.fieldChild(n, "source", "value_expr"); s != nil {
			decl.Collection = d.decodeExpr(s, depth+1)
		}
		decl.Body = d.decodeBlockBody(d.childByType(n, "block_body"), depth+1)
		return decl
	case "after_clause":
		decl := &AfterClause{Span: d.span(n)}
		for _, c := range d.namedChildren(n) {
			switch d.typ(c) {
			case "identifier":
				decl.Deps = append(decl.Deps, d.text(c))
			case "qualified_name":
				decl.Deps = append(decl.Deps, d.qualifiedName(c))
			}
		}
		return decl
	case "retry_clause":
		return d.decodeRetryClause(n, depth)
	case "ident_or_attr_stmt":
		return d.decodeIdentOrAttrStmt(n, depth)
	case "loop_stmt":
		return d.decodeLoopStmt(n, depth)
	case "loop_expr":
		return d.decodeLoopExpr(n, depth)
	case "pipe_expr":
		return d.decodePipeExpr(n, depth)
	case "invocation_or_ref":
		if e := d.decodeInvocationOrRef(n, depth); e != nil {
			if it, ok := e.(Item); ok {
				return it
			}
		}
		return nil
	case "call_or_ref":
		if e := d.decodeCallOrRef(n, depth); e != nil {
			if it, ok := e.(Item); ok {
				return it
			}
		}
		return nil
	case "qualified_name":
		return &IdentExpr{Parts: d.qualifiedParts(n), Span: d.span(n)}
	case "ERROR":
		for _, ch := range d.children(n) {
			if it := d.decodeItem(ch, depth+1); it != nil {
				return it
			}
		}
		return nil
	default:
		if e := d.decodeExpr(n, depth); e != nil {
			if it, ok := e.(Item); ok {
				return it
			}
		}
		return nil
	}
}

func (d *decoder) decodeRetryClause(n *gotreesitter.Node, depth int) *RetryClause {
	decl := &RetryClause{Span: d.span(n)}
	if a := d.fieldChild(n, "attempts", "integer"); a != nil {
		raw := d.extendedRaw(a, d.text(a), true)
		sp := d.span(a)
		if v, err := DecodeInt(raw); err != nil {
			d.literalDiag(sp, LitInt.String(), raw, err)
		} else if v < 0 {
			d.literalDiag(sp, LitInt.String(), raw, fmt.Errorf("retry attempts must not be negative"))
		} else {
			decl.Count = uint32(v)
		}
	}
	if b := d.fieldChild(n, "backoff", "duration"); b != nil {
		decl.Backoff = d.decodeDurationNode(b)
	}
	if fb := d.fieldChild(n, "fallback", "call_or_ref"); fb != nil {
		switch v := d.decodeCallOrRef(fb, depth+1).(type) {
		case *CallExpr:
			decl.Fallback = v
		case *IdentExpr:
			decl.Fallback = &CallExpr{Callee: d.qualifiedNameFromParts(v.Parts), Span: v.Span}
		}
	}
	return decl
}

func (d *decoder) qualifiedNameFromParts(parts []string) string {
	return strings.Join(parts, ".")
}

// decodeIdentOrAttrStmt handles ident_or_attr_stmt: an attribute_tail
// yields an Attribute (or YieldStmt for head "yield"), while an
// invocation_pipe_tail yields a BlockExpr / CallExpr / IdentExpr head,
// wrapped in a PipeExpr when |> pipe_rhs steps follow.
func (d *decoder) decodeIdentOrAttrStmt(n *gotreesitter.Node, depth int) Item {
	headNode := d.fieldChild(n, "head", "qualified_name")
	parts := d.qualifiedParts(headNode)
	head := strings.Join(parts, ".")

	var tail *gotreesitter.Node
	for _, c := range d.children(n) {
		if t := d.typ(c); t == "attribute_tail" || t == "invocation_pipe_tail" {
			tail = c
			break
		}
	}
	if tail == nil {
		return &IdentExpr{Parts: parts, Span: d.span(n)}
	}

	if d.typ(tail) == "attribute_tail" {
		var val Expr
		if v := d.fieldChild(tail, "value", "pipe_or_expr"); v != nil {
			val = d.decodeExpr(v, depth+1)
		}
		if head == "yield" {
			return &YieldStmt{Value: val, Span: d.span(n)}
		}
		return &Attribute{Name: head, Value: val, Span: d.span(n)}
	}

	// invocation_pipe_tail
	labelNode := d.fieldChild(tail, "label", "string")
	argsNode := d.fieldChild(tail, "arguments", "args_parens")
	bodyNode := d.fieldChild(tail, "body", "block_body")
	pipes := d.childrenByType(tail, "pipe_rhs")

	headEnd := tail
	if bodyNode != nil {
		headEnd = bodyNode
	} else if argsNode != nil {
		headEnd = argsNode
	} else if labelNode != nil {
		headEnd = labelNode
	} else if headNode != nil {
		headEnd = headNode
	}
	headSpan := d.spanBetween(n, headEnd)
	if len(pipes) == 0 {
		headSpan = d.span(n)
	}
	headExpr := d.makeInvocation(head, parts, labelNode, argsNode, bodyNode, headSpan, depth)
	if len(pipes) == 0 {
		if it, ok := headExpr.(Item); ok {
			return it
		}
		return &IdentExpr{Parts: parts, Span: d.span(n)}
	}
	headPipe, ok := headExpr.(PipeNode)
	if !ok {
		headPipe = &IdentExpr{Parts: parts, Span: headSpan}
	}
	return &PipeExpr{Head: headPipe, Steps: d.decodePipeSteps(pipes, depth+1), Span: d.span(n)}
}

func (d *decoder) decodeLoopStmt(n *gotreesitter.Node, depth int) Item {
	loopNode := d.childByType(n, "loop_expr")
	if loopNode == nil {
		return nil
	}
	loop := d.decodeLoopExpr(loopNode, depth+1)
	pipes := d.childrenByType(n, "pipe_rhs")
	if len(pipes) == 0 {
		return loop
	}
	return &PipeExpr{Head: loop, Steps: d.decodePipeSteps(pipes, depth+1), Span: d.span(n)}
}

// --- pipes --------------------------------------------------------------

func (d *decoder) decodePipeSteps(pipes []*gotreesitter.Node, depth int) []PipeStep {
	var steps []PipeStep
	for _, p := range pipes {
		steps = append(steps, d.decodePipeRhs(p, depth+1))
	}
	return steps
}

// decodePipeRhs decodes one pipe_rhs node: either a fan_out (multiple
// targets) or a single pipe_atom.
func (d *decoder) decodePipeRhs(n *gotreesitter.Node, depth int) PipeStep {
	step := PipeStep{Span: d.span(n)}
	if depth > maxDecodeDepth {
		d.reportDepthExceeded(n)
		return step
	}
	for _, c := range d.children(n) {
		switch d.typ(c) {
		case "fan_out":
			for _, a := range d.namedChildren(c) {
				if pn := d.decodePipeNode(a, depth+1); pn != nil {
					step.Targets = append(step.Targets, pn)
				}
			}
		case "pipe_atom":
			if pn := d.decodePipeNode(c, depth+1); pn != nil {
				step.Targets = append(step.Targets, pn)
			}
		}
	}
	return step
}

func (d *decoder) decodePipeExpr(n *gotreesitter.Node, depth int) *PipeExpr {
	pe := &PipeExpr{Span: d.span(n)}
	if depth > maxDecodeDepth {
		d.reportDepthExceeded(n)
		return pe
	}
	children := d.children(n)
	for i, c := range children {
		_ = i
		switch d.typ(c) {
		case "pipe_atom":
			if pe.Head == nil {
				pe.Head = d.decodePipeNode(c, depth+1)
			}
		case "pipe_rhs":
			pe.Steps = append(pe.Steps, d.decodePipeRhs(c, depth+1))
		default:
			if pe.Head == nil {
				if pn := d.decodePipeNode(c, depth+1); pn != nil {
					pe.Head = pn
				}
			}
		}
	}
	return pe
}

func (d *decoder) decodePipeNode(n *gotreesitter.Node, depth int) PipeNode {
	if n == nil {
		return nil
	}
	if depth > maxDecodeDepth {
		d.reportDepthExceeded(n)
		return nil
	}
	switch d.typ(n) {
	case "pipe_atom":
		if ch := d.namedChildren(n); len(ch) > 0 {
			return d.decodePipeNode(ch[0], depth+1)
		}
		if ch := d.children(n); len(ch) > 0 {
			return d.decodePipeNode(ch[0], depth+1)
		}
		return nil
	case "loop_expr":
		return d.decodeLoopExpr(n, depth)
	case "invocation_or_ref":
		if e := d.decodeInvocationOrRef(n, depth); e != nil {
			if pn, ok := e.(PipeNode); ok {
				return pn
			}
		}
		return nil
	case "call_or_ref":
		if e := d.decodeCallOrRef(n, depth); e != nil {
			if pn, ok := e.(PipeNode); ok {
				return pn
			}
		}
		return nil
	case "qualified_name":
		return &IdentExpr{Parts: d.qualifiedParts(n), Span: d.span(n)}
	default:
		if e := d.decodeExpr(n, depth); e != nil {
			if pn, ok := e.(PipeNode); ok {
				return pn
			}
		}
		return nil
	}
}

// makeInvocation builds the BlockExpr / CallExpr / IdentExpr for an
// invocation from its name and optional label, arguments and body:
// body present -> BlockExpr, arguments present -> CallExpr, otherwise
// IdentExpr (a label without a body still yields a BlockExpr carrying
// the label).
func (d *decoder) makeInvocation(name string, parts []string, labelNode, argsNode, bodyNode *gotreesitter.Node, sp eusocia.Span, depth int) Expr {
	label := ""
	if labelNode != nil {
		label = d.decodedString(labelNode)
	}
	if bodyNode != nil {
		return &BlockExpr{
			Kind:  name,
			Label: label,
			Args:  d.decodeArgs(argsNode, depth+1),
			Body:  d.decodeBlockBody(bodyNode, depth+1),
			Span:  sp,
		}
	}
	if argsNode != nil {
		if label != "" {
			return &BlockExpr{Kind: name, Label: label, Args: d.decodeArgs(argsNode, depth+1), Span: sp}
		}
		return &CallExpr{Callee: name, Args: d.decodeArgs(argsNode, depth+1), Span: sp}
	}
	if labelNode != nil {
		return &BlockExpr{Kind: name, Label: label, Span: sp}
	}
	return &IdentExpr{Parts: parts, Span: sp}
}

func (d *decoder) decodeInvocationOrRef(n *gotreesitter.Node, depth int) Expr {
	nameNode := d.fieldChild(n, "name", "qualified_name")
	parts := d.qualifiedParts(nameNode)
	return d.makeInvocation(
		strings.Join(parts, "."),
		parts,
		d.fieldChild(n, "label", "string"),
		d.fieldChild(n, "arguments", "args_parens"),
		d.fieldChild(n, "body", "block_body"),
		d.span(n),
		depth,
	)
}

func (d *decoder) decodeCallOrRef(n *gotreesitter.Node, depth int) Expr {
	nameNode := d.fieldChild(n, "name", "qualified_name")
	parts := d.qualifiedParts(nameNode)
	if argsNode := d.fieldChild(n, "arguments", "args_parens"); argsNode != nil {
		return &CallExpr{
			Callee: strings.Join(parts, "."),
			Args:   d.decodeArgs(argsNode, depth+1),
			Span:   d.span(n),
		}
	}
	return &IdentExpr{Parts: parts, Span: d.span(n)}
}

func (d *decoder) decodeLoopExpr(n *gotreesitter.Node, depth int) *LoopExpr {
	le := &LoopExpr{Span: d.span(n)}
	if depth > maxDecodeDepth {
		d.reportDepthExceeded(n)
		return le
	}
	if ln := d.fieldChild(n, "label", "string"); ln != nil {
		le.Label = d.decodedString(ln)
	}
	le.Args = d.decodeArgs(d.fieldChild(n, "arguments", "args_parens"), depth+1)
	le.Body = d.decodeBlockBody(d.childByType(n, "block_body"), depth+1)
	if cn := d.fieldChild(n, "condition", "value_expr"); cn != nil {
		le.Condition = d.decodeExpr(cn, depth+1)
	}
	return le
}

// --- expressions --------------------------------------------------------

func (d *decoder) decodeExpr(n *gotreesitter.Node, depth int) Expr {
	if n == nil {
		return nil
	}
	if depth > maxDecodeDepth {
		d.reportDepthExceeded(n)
		return nil
	}
	switch d.typ(n) {
	case "pipe_or_expr", "value_expr", "primary_expr":
		if ch := d.namedChildren(n); len(ch) > 0 {
			return d.decodeExpr(ch[0], depth+1)
		}
		if ch := d.children(n); len(ch) > 0 {
			return d.decodeExpr(ch[0], depth+1)
		}
		return nil
	case "pipe_expr":
		return d.decodePipeExpr(n, depth)
	case "or_expr", "and_expr", "eq_expr", "cmp_expr":
		return d.decodeBinary(n, depth)
	case "unary_expr":
		return d.decodeUnary(n, depth)
	case "parenthesized_expr":
		for _, c := range d.namedChildren(n) {
			return d.decodeExpr(c, depth+1)
		}
		return nil
	case "literal", "string", "multiline_string", "raw_multiline_string", "raw_heredoc", "raw_command", "boolean",
		"integer", "decimal", "duration", "byte_size", "money", "null":
		return d.decodeLiteral(n)
	case "list_expr":
		le := &ListExpr{Span: d.span(n)}
		for _, c := range d.namedChildren(n) {
			if e := d.decodeExpr(c, depth+1); e != nil {
				le.Elements = append(le.Elements, e)
			}
		}
		return le
	case "record_expr":
		re := &RecordExpr{Span: d.span(n)}
		for _, c := range d.namedChildren(n) {
			if d.typ(c) == "record_entry" {
				re.Fields = append(re.Fields, d.decodeRecordEntry(c, depth+1))
			}
		}
		return re
	case "call_or_ref":
		return d.decodeCallOrRef(n, depth)
	case "invocation_or_ref":
		return d.decodeInvocationOrRef(n, depth)
	case "pipe_atom":
		if pn := d.decodePipeNode(n, depth); pn != nil {
			return pn
		}
		return nil
	case "loop_expr":
		return d.decodeLoopExpr(n, depth)
	case "qualified_name":
		return &IdentExpr{Parts: d.qualifiedParts(n), Span: d.span(n)}
	case "item":
		if it := d.decodeItem(n, depth); it != nil {
			if e, ok := it.(Expr); ok {
				return e
			}
		}
		return nil
	case "ERROR":
		for _, c := range d.children(n) {
			if e := d.decodeExpr(c, depth+1); e != nil {
				return e
			}
		}
		return nil
	default:
		// Generic fallback: unwrap a single named child, else try each
		// named child in order.
		if ch := d.namedChildren(n); len(ch) == 1 {
			return d.decodeExpr(ch[0], depth+1)
		}
		return nil
	}
}

func (d *decoder) decodeBinary(n *gotreesitter.Node, depth int) Expr {
	ch := d.children(n)
	if len(ch) == 1 {
		return d.decodeExpr(ch[0], depth+1)
	}
	if len(ch) >= 3 {
		left := d.decodeExpr(ch[0], depth+1)
		right := d.decodeExpr(ch[2], depth+1)
		if left != nil && right != nil {
			return &BinaryExpr{Op: d.text(ch[1]), Left: left, Right: right, Span: d.span(n)}
		}
	}
	if named := d.namedChildren(n); len(named) > 0 {
		return d.decodeExpr(named[0], depth+1)
	}
	return nil
}

func (d *decoder) decodeUnary(n *gotreesitter.Node, depth int) Expr {
	ch := d.children(n)
	if len(ch) >= 2 && !ch[0].IsNamed() {
		if right := d.decodeExpr(ch[1], depth+1); right != nil {
			return &UnaryExpr{Op: d.text(ch[0]), Right: right, Span: d.span(n)}
		}
	}
	if len(ch) > 0 {
		return d.decodeExpr(ch[len(ch)-1], depth+1)
	}
	return nil
}

func (d *decoder) decodeRecordEntry(n *gotreesitter.Node, depth int) RecordField {
	keyNode := d.fieldChild(n, "key", "")
	field := RecordField{Span: d.span(n)}
	if keyNode != nil {
		if d.typ(keyNode) == "string" {
			field.Key = d.decodedString(keyNode)
			field.Quoted = true
		} else {
			field.Key = d.text(keyNode)
		}
	}
	if v := d.fieldChild(n, "value", "value_expr"); v != nil {
		field.Value = d.decodeExpr(v, depth+1)
	}
	return field
}
