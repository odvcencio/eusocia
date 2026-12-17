package grammar

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/odvcencio/gotreesitter/grammargen"
)

// EBNF returns a deterministic Extended BNF rendering of the embedded grammar.
func EBNF() ([]byte, error) {
	g, err := Load()
	if err != nil {
		return nil, err
	}

	var out strings.Builder
	out.WriteString("(* Lexical rules are marked [lexical]; regex terminals use /.../ notation.\n")
	out.WriteString("   token and token.immediate boundaries are represented by their contents.\n")
	out.WriteString("   Fields, aliases, precedence, and reserved-context annotations are ignored. *)\n")

	extras := make([]string, 0, len(g.Extras))
	for i, extra := range g.Extras {
		text, _, err := renderEBNF(extra)
		if err != nil {
			return nil, fmt.Errorf("grammar: render extra %d: %w", i, err)
		}
		extras = append(extras, text)
	}
	if len(extras) == 0 {
		out.WriteString("(* extras: none *)\n")
	} else {
		out.WriteString("(* extras: ")
		out.WriteString(safeEBNFComment(strings.Join(extras, ", ")))
		out.WriteString(" *)\n")
	}

	for _, name := range g.RuleOrder {
		rule, ok := g.Rules[name]
		if !ok {
			return nil, fmt.Errorf("grammar: rule %q is missing from rule map", name)
		}
		text, _, err := renderEBNF(rule)
		if err != nil {
			return nil, fmt.Errorf("grammar: render rule %q: %w", name, err)
		}
		out.WriteString(name)
		if hasLexicalMarker(rule) {
			out.WriteString(" [lexical]")
		}
		out.WriteString(" = ")
		out.WriteString(text)
		out.WriteString(";\n")
	}

	return []byte(out.String()), nil
}

func renderEBNF(rule *grammargen.Rule) (string, int, error) {
	if rule == nil {
		return "", 0, fmt.Errorf("nil rule")
	}

	switch rule.Kind {
	case grammargen.RuleString:
		return strconv.Quote(rule.Value), 4, nil
	case grammargen.RulePattern:
		return "/" + rule.Value + "/", 4, nil
	case grammargen.RuleSymbol:
		return rule.Value, 4, nil
	case grammargen.RuleBlank:
		return "ε", 4, nil
	case grammargen.RuleSeq:
		if len(rule.Children) == 0 {
			return "ε", 4, nil
		}
		parts, err := renderEBNFChildren(rule.Children, 2)
		if err != nil {
			return "", 0, err
		}
		return strings.Join(parts, ", "), 2, nil
	case grammargen.RuleChoice:
		if len(rule.Children) == 0 {
			return "", 0, fmt.Errorf("choice has no alternatives")
		}
		parts, err := renderEBNFChildren(rule.Children, 1)
		if err != nil {
			return "", 0, err
		}
		return strings.Join(parts, " | "), 1, nil
	case grammargen.RuleRepeat, grammargen.RuleRepeat1, grammargen.RuleOptional:
		child, err := ebnfUnaryChild(rule)
		if err != nil {
			return "", 0, err
		}
		text, precedence, err := renderEBNF(child)
		if err != nil {
			return "", 0, err
		}
		if precedence < 2 {
			text = "(" + text + ")"
		}
		switch rule.Kind {
		case grammargen.RuleRepeat:
			return "{ " + text + " }", 3, nil
		case grammargen.RuleRepeat1:
			return text + ", { " + text + " }", 2, nil
		default:
			return "[ " + text + " ]", 3, nil
		}
	case grammargen.RuleToken, grammargen.RuleImmToken,
		grammargen.RuleField, grammargen.RulePrec, grammargen.RulePrecLeft,
		grammargen.RulePrecRight, grammargen.RulePrecDynamic,
		grammargen.RuleAlias, grammargen.RuleReserved:
		child, err := ebnfUnaryChild(rule)
		if err != nil {
			return "", 0, err
		}
		return renderEBNF(child)
	default:
		return "", 0, fmt.Errorf("unsupported rule kind %d", rule.Kind)
	}
}

func renderEBNFChildren(children []*grammargen.Rule, requiredPrecedence int) ([]string, error) {
	parts := make([]string, 0, len(children))
	for i, child := range children {
		text, precedence, err := renderEBNF(child)
		if err != nil {
			return nil, fmt.Errorf("child %d: %w", i, err)
		}
		if precedence < requiredPrecedence {
			text = "(" + text + ")"
		}
		parts = append(parts, text)
	}
	return parts, nil
}

func ebnfUnaryChild(rule *grammargen.Rule) (*grammargen.Rule, error) {
	if len(rule.Children) != 1 {
		return nil, fmt.Errorf("rule kind %d requires exactly one child, got %d", rule.Kind, len(rule.Children))
	}
	if rule.Children[0] == nil {
		return nil, fmt.Errorf("rule kind %d has a nil child", rule.Kind)
	}
	return rule.Children[0], nil
}

func hasLexicalMarker(rule *grammargen.Rule) bool {
	if rule == nil {
		return false
	}
	if rule.Kind == grammargen.RulePattern ||
		rule.Kind == grammargen.RuleToken ||
		rule.Kind == grammargen.RuleImmToken {
		return true
	}
	for _, child := range rule.Children {
		if hasLexicalMarker(child) {
			return true
		}
	}
	return false
}

func safeEBNFComment(text string) string {
	return strings.ReplaceAll(text, "*)", "* )")
}
