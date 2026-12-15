// Package ast defines the semantic abstract syntax tree for Eusocia.
//
// The nodes in this package are the typed structures produced by the
// parser. Every node carries the span of source text it was built from.
// The exact decoders for literal nodes live in literal.go.
package ast

import (
	"strings"
	"time"

	"github.com/odvcencio/eusocia"
)

// File is the root of a parsed Eusocia source file.
type File struct {
	Path  string
	Items []Item
	Span  eusocia.Span
}

// Item is a node that may appear as a top-level declaration or as a
// statement inside a block body. The isItem marker is unexported so the
// set of item types is closed within this package.
type Item interface {
	isItem()
}

// Expr is a node that may appear where a value is expected. The isExpr
// marker is unexported so the set of expression types is closed within
// this package.
type Expr interface {
	isExpr()
}

// PipeNode is a node that may be the head of a pipe expression or one of
// the targets of a pipe step. The closed set is BlockExpr, CallExpr,
// IdentExpr, and LoopExpr.
type PipeNode interface {
	Expr
	isPipeNode()
}

// LiteralKind identifies the lexical kind of a LiteralExpr.
type LiteralKind int

const (
	LitBool LiteralKind = iota
	LitNull
	LitInt
	LitDecimal
	LitDuration
	LitByteSize
	LitMoney
	LitString
	LitMultilineString
	LitRawMultilineString
	LitHeredoc
	LitRawCommand
)

// String returns a short name for the literal kind.
func (k LiteralKind) String() string {
	switch k {
	case LitBool:
		return "bool"
	case LitNull:
		return "null"
	case LitInt:
		return "int"
	case LitDecimal:
		return "decimal"
	case LitDuration:
		return "duration"
	case LitByteSize:
		return "bytesize"
	case LitMoney:
		return "money"
	case LitString:
		return "string"
	case LitMultilineString:
		return "multiline_string"
	case LitRawMultilineString:
		return "raw_multiline_string"
	case LitHeredoc:
		return "heredoc"
	case LitRawCommand:
		return "raw_command"
	default:
		return "unknown"
	}
}

// ParamSpec is one formal parameter of a template or function.
type ParamSpec struct {
	Name string
	Type TypeExpr
	Span eusocia.Span
}

// TypeExpr is a (possibly parameterized) type reference such as
// Artifact<Report> or Money<USD>.
type TypeExpr struct {
	Name string
	Args []TypeExpr
	Span eusocia.Span
}

// Argument is one argument in a call or block invocation. Name is empty
// for positional arguments.
type Argument struct {
	Name  string
	Value Expr
	Span  eusocia.Span
}

// RecordField is one key/value field of a RecordExpr.
type RecordField struct {
	Key    string
	Quoted bool
	Value  Expr
	Span   eusocia.Span
}

// UseDecl is a `use provider as alias` declaration.
type UseDecl struct {
	Provider string
	Alias    string
	Span     eusocia.Span
}

func (*UseDecl) isItem() {}

// TargetDecl is a `target ...` declaration selecting an emit target.
type TargetDecl struct {
	Target string
	Span   eusocia.Span
}

func (*TargetDecl) isItem() {}

// ParamDecl is a `param name: Type = default` declaration.
type ParamDecl struct {
	Name    string
	Type    TypeExpr
	Default Expr
	Span    eusocia.Span
}

func (*ParamDecl) isItem() {}

// LetDecl is a `let name = value` binding.
type LetDecl struct {
	Name  string
	Value Expr
	Span  eusocia.Span
}

func (*LetDecl) isItem() {}

// DefaultsDecl groups default settings of Kind for a block or file.
type DefaultsDecl struct {
	Kind string
	Body []Item
	Span eusocia.Span
}

func (*DefaultsDecl) isItem() {}

// TemplateDecl is a reusable `template name(params) { ... }` block.
type TemplateDecl struct {
	Name   string
	Params []ParamSpec
	Body   []Item
	Span   eusocia.Span
}

func (*TemplateDecl) isItem() {}

// FnDecl is a `fn name(params) -> Type = body` declaration. Body is a
// single expression; a BlockExpr may be used for a block body.
type FnDecl struct {
	Name       string
	Params     []ParamSpec
	ReturnType TypeExpr
	Body       Expr
	Span       eusocia.Span
}

func (*FnDecl) isItem() {}

// ForDecl iterates Collection binding each element to Binding.
type ForDecl struct {
	Keyword    string
	Binding    string
	Collection Expr
	Body       []Item
	Span       eusocia.Span
}

func (*ForDecl) isItem() {}

// AfterClause lists steps that must complete before the enclosing step.
type AfterClause struct {
	Deps []string
	Span eusocia.Span
}

func (*AfterClause) isItem() {}

// RetryClause bounds retries of the enclosing step. Backoff is the
// duration literal between attempts; Fallback, when present, is the
// call invoked when retries are exhausted.
type RetryClause struct {
	Count    uint32
	Backoff  *DurationLiteral
	Fallback *CallExpr
	Span     eusocia.Span
}

func (*RetryClause) isItem() {}

// Attribute is a `name = value` assignment inside a block. The yield
// statement `yield = expr` may be represented as an Attribute whose
// Name is "yield".
type Attribute struct {
	Name  string
	Value Expr
	Span  eusocia.Span
}

func (*Attribute) isItem() {}

// YieldStmt is the explicit form of `yield = value`.
type YieldStmt struct {
	Value Expr
	Span  eusocia.Span
}

func (*YieldStmt) isItem() {}

// LiteralExpr is a literal token whose exact value is obtained by
// decoding Raw according to Kind (see literal.go).
type LiteralExpr struct {
	Kind LiteralKind
	Raw  string
	Span eusocia.Span
}

func (*LiteralExpr) isExpr() {}

// DurationLiteral is a duration literal such as `250ms` or `7d`. Kind
// is LitDuration for nodes produced by the parser. Raw preserves the
// source text; Value holds the decoded duration when the parser
// populates it. Consumers should use Duration, which decodes Raw when
// it is present and otherwise returns Value.
type DurationLiteral struct {
	Kind  LiteralKind
	Raw   string
	Value time.Duration
	Span  eusocia.Span
}

func (*DurationLiteral) isExpr() {}

// String returns the raw source text of the literal.
func (d DurationLiteral) String() string { return d.Raw }

// Duration returns the decoded duration of the literal.
func (d DurationLiteral) Duration() (time.Duration, error) {
	if d.Raw != "" {
		return DecodeDuration(d.Raw)
	}
	return d.Value, nil
}

// IdentExpr is a (possibly dotted) identifier reference.
type IdentExpr struct {
	Parts []string
	Span  eusocia.Span
}

func (*IdentExpr) isExpr()     {}
func (*IdentExpr) isItem()     {}
func (*IdentExpr) isPipeNode() {}

// String joins the identifier parts with ".".
func (e IdentExpr) String() string {
	return strings.Join(e.Parts, ".")
}

// CallExpr is a call of Callee (a dotted name) with Arguments.
type CallExpr struct {
	Callee string
	Args   []Argument
	Span   eusocia.Span
}

func (*CallExpr) isExpr()     {}
func (*CallExpr) isItem()     {}
func (*CallExpr) isPipeNode() {}

// ListExpr is a list literal `[a, b, ...]`.
type ListExpr struct {
	Elements []Expr
	Span     eusocia.Span
}

func (*ListExpr) isExpr() {}

// RecordExpr is a record literal `{ key = value, ... }`.
type RecordExpr struct {
	Fields []RecordField
	Span   eusocia.Span
}

func (*RecordExpr) isExpr() {}

// UnaryExpr is a prefix operation such as `-x` or `!flag`.
type UnaryExpr struct {
	Op    string
	Right Expr
	Span  eusocia.Span
}

func (*UnaryExpr) isExpr() {}

// BinaryExpr is an infix operation such as `a + b` or `a == b`.
type BinaryExpr struct {
	Op    string
	Left  Expr
	Right Expr
	Span  eusocia.Span
}

func (*BinaryExpr) isExpr() {}

// PipeStep is one `|>` step of a PipeExpr. A single target is Targets
// of length 1; a fan-out `[a, b]` has length greater than 1.
type PipeStep struct {
	Targets []PipeNode
	Span    eusocia.Span
}

// PipeExpr is a pipeline `head |> step |> step ...`. It may appear both
// as an item in a block body and as an expression value.
type PipeExpr struct {
	Head  PipeNode
	Steps []PipeStep
	Span  eusocia.Span
}

func (*PipeExpr) isItem() {}
func (*PipeExpr) isExpr() {}

// BlockExpr is a labeled block such as `stage build { ... }`. It may
// appear both as an item in a block body and as an expression value,
// including as the head of a pipe.
type BlockExpr struct {
	Kind  string
	Label string
	Args  []Argument
	Body  []Item
	Span  eusocia.Span
}

func (*BlockExpr) isItem()     {}
func (*BlockExpr) isExpr()     {}
func (*BlockExpr) isPipeNode() {}

// LoopExpr is a bounded `loop label ... until condition` construct. It
// may appear both as an item in a block body and as an expression
// value, including as the head of a pipe.
type LoopExpr struct {
	Label     string
	Args      []Argument
	Body      []Item
	Condition Expr
	Span      eusocia.Span
}

func (*LoopExpr) isItem()     {}
func (*LoopExpr) isExpr()     {}
func (*LoopExpr) isPipeNode() {}

// Compile-time checks that the closed node sets above implement the
// marker interfaces declared for them.
var (
	_ Item = (*UseDecl)(nil)
	_ Item = (*TargetDecl)(nil)
	_ Item = (*ParamDecl)(nil)
	_ Item = (*LetDecl)(nil)
	_ Item = (*DefaultsDecl)(nil)
	_ Item = (*TemplateDecl)(nil)
	_ Item = (*FnDecl)(nil)
	_ Item = (*ForDecl)(nil)
	_ Item = (*AfterClause)(nil)
	_ Item = (*RetryClause)(nil)
	_ Item = (*Attribute)(nil)
	_ Item = (*YieldStmt)(nil)
	_ Item = (*PipeExpr)(nil)
	_ Item = (*BlockExpr)(nil)
	_ Item = (*LoopExpr)(nil)
	_ Item = (*CallExpr)(nil)
	_ Item = (*IdentExpr)(nil)

	_ Expr = (*LiteralExpr)(nil)
	_ Expr = (*DurationLiteral)(nil)
	_ Expr = (*IdentExpr)(nil)
	_ Expr = (*CallExpr)(nil)
	_ Expr = (*ListExpr)(nil)
	_ Expr = (*RecordExpr)(nil)
	_ Expr = (*UnaryExpr)(nil)
	_ Expr = (*BinaryExpr)(nil)
	_ Expr = (*PipeExpr)(nil)
	_ Expr = (*BlockExpr)(nil)
	_ Expr = (*LoopExpr)(nil)

	_ PipeNode = (*BlockExpr)(nil)
	_ PipeNode = (*CallExpr)(nil)
	_ PipeNode = (*IdentExpr)(nil)
	_ PipeNode = (*LoopExpr)(nil)
)
