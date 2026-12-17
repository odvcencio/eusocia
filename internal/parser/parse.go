package parser

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/odvcencio/gotreesitter"

	"github.com/odvcencio/eusocia"
)

// MaxSourceBytes bounds the size of a single source input accepted by
// Parse. Larger inputs are rejected before parsing.
const MaxSourceBytes = 8 << 20

// Syntax diagnostic codes produced by Parse.
const (
	// CodeErrorNode is reported for ERROR nodes in the concrete syntax tree.
	CodeErrorNode = "EUS1001"
	// CodeMissingNode is reported for MISSING nodes in the concrete syntax tree.
	CodeMissingNode = "EUS1002"
)

// maxDiagnostics bounds syntax diagnostics collected per parse so broken inputs
// surface concise, actionable errors instead of hundreds of cascading nodes.
const maxDiagnostics = 16

// Result is the outcome of a successful Parse call. The caller owns
// Tree and must release it by calling Close.
type Result struct {
	Tree        *gotreesitter.Tree
	Language    *gotreesitter.Language
	Source      []byte
	Diagnostics []eusocia.Diagnostic
}

// Close releases the underlying tree, if any. It is safe to call more
// than once and on a nil Result.
func (r *Result) Close() {
	if r == nil {
		return
	}
	if r.Tree != nil {
		r.Tree.Release()
		r.Tree = nil
	}
}

// Parse parses src as Eusocia source from filename. Syntax errors are
// reported as diagnostics (EUS1001/EUS1002/EUS1004) on the returned Result
// rather than as an error; a non-nil error is returned only for an
// oversize input, a failed language load, or a parser failure. The
// caller must Close the returned Result.
func Parse(filename string, src []byte) (*Result, error) {
	if len(src) > MaxSourceBytes {
		return nil, fmt.Errorf("parser: source of %d bytes exceeds limit of %d bytes", len(src), MaxSourceBytes)
	}
	if err := LanguageLoadError(); err != nil {
		return nil, err
	}
	pool := parserPool()
	lang := Language()
	if pool == nil || lang == nil {
		return nil, fmt.Errorf("parser: language not loaded")
	}

	// Own a copy so later caller mutation of src cannot affect the
	// returned Result (and its spans) and so concurrent callers cannot
	// race on a shared buffer through the tree.
	source := make([]byte, len(src))
	copy(source, src)

	parseInput, heredocDiags := maskHeredocs(filename, source)

	tree, err := pool.Parse(parseInput)
	if err != nil {
		return nil, fmt.Errorf("parser: parse %q: %w", filename, err)
	}
	if tree == nil {
		return nil, fmt.Errorf("parser: parse %q: gotreesitter returned nil tree", filename)
	}

	result := &Result{
		Tree:     tree,
		Language: lang,
		Source:   source,
	}
	var diags []eusocia.Diagnostic
	if len(heredocDiags) > 0 {
		diags = append(diags, heredocDiags...)
	}
	diags = append(diags, collectDiagnostics(filename, source, lang, tree, heredocDiags)...)
	if len(diags) > maxDiagnostics {
		diags = diags[:maxDiagnostics]
	}
	result.Diagnostics = diags
	return result, nil
}

// collectDiagnostics walks the concrete syntax tree iteratively (in document
// order) and converts ERROR nodes to EUS1001 diagnostics and MISSING nodes to
// EUS1002 diagnostics, deduplicated per start line with context hints.
func collectDiagnostics(filename string, src []byte, lang *gotreesitter.Language, tree *gotreesitter.Tree, heredocDiags []eusocia.Diagnostic) []eusocia.Diagnostic {
	root := tree.RootNode()
	if root == nil {
		return nil
	}

	minUncoveredLine := uint32(0)
	if len(heredocDiags) > 0 {
		minUncoveredLine = heredocDiags[0].Primary.StartLine
	}

	type diagKey struct {
		code string
		line uint32
	}
	seenLine := make(map[diagKey]bool)
	lines := bytes.Split(src, []byte{'\n'})

	var diagnostics []eusocia.Diagnostic
	stack := []*gotreesitter.Node{root}
	for len(stack) > 0 {
		node := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if node == nil {
			continue
		}

		if len(diagnostics) < maxDiagnostics {
			startLine := node.StartPoint().Row + 1
			// When an unterminated heredoc broke parsing at minUncoveredLine,
			// suppress cascading parse errors from that line onward.
			if minUncoveredLine == 0 || startLine < minUncoveredLine {
				if node.IsError() {
					key := diagKey{code: CodeErrorNode, line: startLine}
					if !seenLine[key] {
						seenLine[key] = true
						d := buildSyntaxDiag(filename, src, lines, lang, node, CodeErrorNode, false)
						if len(diagnostics) > 0 && isAdjacentDuplicateRecovery(diagnostics[len(diagnostics)-1], d) {
							continue
						}
						diagnostics = append(diagnostics, d)
					}
				} else if node.IsMissing() {
					key := diagKey{code: CodeMissingNode, line: startLine}
					if !seenLine[key] {
						seenLine[key] = true
						d := buildSyntaxDiag(filename, src, lines, lang, node, CodeMissingNode, true)
						if len(diagnostics) > 0 && isAdjacentDuplicateRecovery(diagnostics[len(diagnostics)-1], d) {
							continue
						}
						diagnostics = append(diagnostics, d)
					}
				}
			}
		}

		// Push children in reverse order so they are visited in document order.
		count := node.ChildCount()
		for i := count - 1; i >= 0; i-- {
			if child := node.Child(i); child != nil {
				stack = append(stack, child)
			}
		}
	}
	return diagnostics
}

func buildSyntaxDiag(filename string, src []byte, lines [][]byte, lang *gotreesitter.Language, node *gotreesitter.Node, code string, missing bool) eusocia.Diagnostic {
	start := node.StartPoint()
	end := node.EndPoint()
	startLine := start.Row + 1
	startByte := int(node.StartByte())
	endByte := int(node.EndByte())
	if startByte < 0 {
		startByte = 0
	}
	if endByte < startByte {
		endByte = startByte
	}
	if endByte > len(src) {
		endByte = len(src)
	}
	if startByte > endByte {
		startByte = endByte
	}

	lineText := ""
	if int(start.Row) >= 0 && int(start.Row) < len(lines) {
		lineText = strings.TrimSpace(strings.TrimSuffix(string(lines[start.Row]), "\r"))
		if len(lineText) > 84 {
			lineText = lineText[:81] + "..."
		}
	}

	nearText := strings.TrimSpace(string(src[startByte:endByte]))
	if nl := strings.IndexByte(nearText, '\n'); nl >= 0 {
		nearText = strings.TrimSpace(nearText[:nl])
	}
	if len(nearText) > 32 {
		nearText = nearText[:29] + "..."
	}

	nodeType := ""
	parentType := ""
	if lang != nil {
		nodeType = node.Type(lang)
		if p := node.Parent(); p != nil {
			parentType = p.Type(lang)
		}
	}

	var msg string
	if missing {
		tok := nodeType
		if tok == "" {
			tok = "token"
		}
		if lineText != "" {
			msg = fmt.Sprintf("missing syntax %q on line %d: %s", tok, startLine, lineText)
		} else {
			msg = fmt.Sprintf("missing syntax %q on line %d", tok, startLine)
		}
	} else {
		switch {
		case nearText != "" && lineText != "" && nearText != lineText:
			msg = fmt.Sprintf("syntax error near %q on line %d: %s", nearText, startLine, lineText)
		case lineText != "":
			msg = fmt.Sprintf("syntax error on line %d: %s", startLine, lineText)
		case nearText != "":
			msg = fmt.Sprintf("syntax error near %q on line %d", nearText, startLine)
		default:
			msg = fmt.Sprintf("syntax error on line %d", startLine)
		}
	}

	hint := inferSyntaxHint(lineText, nearText, nodeType, parentType, missing)
	return eusocia.Diagnostic{
		Code:     code,
		Severity: eusocia.SeverityError,
		Message:  msg,
		Hint:     hint,
		Primary: eusocia.Span{
			File:      filename,
			StartByte: uint32(startByte),
			EndByte:   uint32(endByte),
			StartLine: startLine,
			StartCol:  start.Column + 1,
			EndLine:   end.Row + 1,
			EndCol:    end.Column + 1,
		},
	}
}

func inferSyntaxHint(lineText, nearText, nodeType, parentType string, missing bool) string {
	switch {
	case missing && nodeType == "}":
		return "add a matching closing '}' to end the block"
	case missing && nodeType == "]":
		return "add a matching closing ']' to close the list"
	case missing && nodeType == ")":
		return "add a matching closing ')' to close the expression"
	case missing:
		return "check for an unclosed block '{', list '[', or string literal"
	case strings.Contains(lineText, "<<"):
		return `heredocs require <<TAG or <<-TAG at end of line closed by TAG, or use """...""" / r"""..."""`
	case strings.Contains(nearText, "'") || strings.Contains(lineText, "'"):
		return `single-quoted strings are not valid; use "...", """...""", r"""...""", or <<-EOF`
	case strings.Contains(lineText, "= ="):
		return "use single '=' for attribute assignment (key = value)"
	case strings.HasSuffix(strings.TrimSpace(lineText), "="):
		return "expected an expression after '='"
	case strings.Contains(nearText, "}") || strings.TrimSpace(lineText) == "}":
		return "unexpected '}' — check for an extra closing brace"
	case parentType == "block_body":
		return "expected an attribute (key = value), clause (after/retry), or child block"
	default:
		return "expected an attribute assignment, expression, or block declaration"
	}
}

func isAdjacentDuplicateRecovery(prev, cur eusocia.Diagnostic) bool {
	if prev.Code != cur.Code || prev.Hint == "" || prev.Hint != cur.Hint {
		return false
	}
	return cur.Primary.StartLine <= prev.Primary.StartLine+1
}
