package parser

import (
	"fmt"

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

// maxDiagnostics bounds the number of diagnostics collected from a
// single parse so adversarial inputs cannot produce unbounded output.
const maxDiagnostics = 256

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
// reported as diagnostics (EUS1001/EUS1002) on the returned Result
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

	tree, err := pool.Parse(source)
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
	result.Diagnostics = collectDiagnostics(filename, tree)
	return result, nil
}

// collectDiagnostics walks the concrete syntax tree iteratively (in
// document order) and converts ERROR nodes to EUS1001 diagnostics and
// MISSING nodes to EUS1002 diagnostics. The walk is iterative and the
// number of diagnostics is capped so deeply nested or adversarial
// inputs cannot exhaust the stack or produce unbounded output.
func collectDiagnostics(filename string, tree *gotreesitter.Tree) []eusocia.Diagnostic {
	root := tree.RootNode()
	if root == nil {
		return nil
	}

	var diagnostics []eusocia.Diagnostic
	stack := []*gotreesitter.Node{root}
	for len(stack) > 0 {
		node := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if node == nil {
			continue
		}

		if len(diagnostics) < maxDiagnostics {
			if node.IsError() {
				diagnostics = append(diagnostics, diagnosticForNode(filename, node, CodeErrorNode, "syntax error"))
			}
			if node.IsMissing() {
				diagnostics = append(diagnostics, diagnosticForNode(filename, node, CodeMissingNode, "missing syntax"))
			}
		}

		// Push children in reverse order so they are visited in
		// document order.
		count := node.ChildCount()
		for i := count - 1; i >= 0; i-- {
			if child := node.Child(i); child != nil {
				stack = append(stack, child)
			}
		}
	}
	return diagnostics
}

func diagnosticForNode(filename string, node *gotreesitter.Node, code, message string) eusocia.Diagnostic {
	start := node.StartPoint()
	end := node.EndPoint()
	return eusocia.Diagnostic{
		Code:     code,
		Severity: eusocia.SeverityError,
		Message:  message,
		Primary: eusocia.Span{
			File:      filename,
			StartByte: uint32(node.StartByte()),
			EndByte:   uint32(node.EndByte()),
			StartLine: uint32(start.Row + 1),
			StartCol:  uint32(start.Column + 1),
			EndLine:   uint32(end.Row + 1),
			EndCol:    uint32(end.Column + 1),
		},
	}
}
