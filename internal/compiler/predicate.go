package compiler

import (
	"strconv"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/internal/ast"
)

// A predicate compares a string with a small set of literal values. Positive
// membership uses OR, negative membership uses AND.
type predicate struct {
	Match  bool
	Values []string
}

func (p predicate) expand(call *ast.CallExpr) ast.Expr {
	if len(call.Args) != 1 || call.Args[0].Name != "" {
		return nil
	}
	x := call.Args[0].Value
	switch v := x.(type) {
	case *ast.IdentExpr:
	case *ast.LiteralExpr:
		if v.Kind != ast.LitString {
			return nil
		}
	default:
		return nil
	}
	op, join := "!=", "&&"
	if p.Match {
		op, join = "==", "||"
	}
	var body ast.Expr
	for _, value := range p.Values {
		part := &ast.BinaryExpr{Left: x, Op: op, Right: &ast.LiteralExpr{Kind: ast.LitString, Raw: strconv.Quote(value), Span: call.Span}, Span: call.Span}
		if body == nil {
			body = part
		} else {
			body = &ast.BinaryExpr{Left: body, Op: join, Right: part, Span: call.Span}
		}
	}
	return body
}

func (c *compiler) lowerPredicate(p predicate, call *ast.CallExpr, env map[string]ast.Expr, depth int) eusocia.Expr {
	body := p.expand(call)
	if body == nil {
		c.diag("EUS1500", eusocia.SeverityError, call.Callee+" expects one quoted string or reference", call.Span)
		return literalExpr(eusocia.Value{Kind: eusocia.ValueBool})
	}
	return c.lowerExprDepth(body, env, depth+1)
}
