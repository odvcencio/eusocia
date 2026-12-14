// Package format provides a comment-preserving, deterministic
// formatter for Eusocia source.
//
// Format parses its input with internal/parser and re-emits the CST
// leaf tokens in document order, normalizing indentation and spacing:
//
//   - two-space indentation inside { ... } blocks,
//   - normalized spacing around =, :, ->, |>, binary and comparison
//     operators, and after commas,
//   - at most one consecutive blank line,
//   - exactly one trailing newline.
//
// Comments (line_comment), strings, multiline strings and raw commands
// are leaf tokens and are emitted byte-for-byte, so their contents are
// never altered. Source with syntax errors is rejected with an error
// instead of being mangled.
package format

import (
	"fmt"
	"strings"

	"github.com/odvcencio/gotreesitter"

	"github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/internal/parser"
)

// FormatSourceName is the synthetic file name used when parsing source
// passed to Format, and appears in any error it returns.
const FormatSourceName = "<format>"

const indentUnit = "  "

// Format formats src as Eusocia source. It returns an error, without
// formatting anything, if src does not parse cleanly.
func Format(src []byte) ([]byte, error) {
	res, err := parser.Parse(FormatSourceName, src)
	if err != nil {
		return nil, fmt.Errorf("format: %w", err)
	}
	defer res.Close()

	if eusocia.HasErrors(res.Diagnostics) {
		parts := make([]string, 0, len(res.Diagnostics))
		for _, d := range res.Diagnostics {
			parts = append(parts, d.Format())
		}
		return nil, fmt.Errorf("format: cannot format %q with syntax errors: %s",
			FormatSourceName, strings.Join(parts, "; "))
	}

	tokens, items, err := collectTokens(res)
	if err != nil {
		return nil, err
	}
	if len(tokens) == 0 {
		return []byte("\n"), nil
	}
	if err := pairBrackets(tokens); err != nil {
		return nil, err
	}
	markItemStarts(tokens, items)

	var b strings.Builder
	b.Grow(len(src) + len(tokens))
	openStack := make([]int, 0, 8)
	for i := range tokens {
		tok := &tokens[i]
		if i > 0 {
			writeSeparator(&b, tokens, i, openStack)
		}
		b.WriteString(tok.text)
		// Maintain the stack of enclosing openers for the next token.
		switch {
		case tok.isOpener():
			openStack = append(openStack, i)
		case tok.isCloser():
			if len(openStack) == 0 {
				return nil, fmt.Errorf("format: internal: unmatched %q at byte %d", tok.text, tok.start)
			}
			openStack = openStack[:len(openStack)-1]
		}
	}

	out := b.String()
	if !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return []byte(out), nil
}

// Check reports whether src is already formatted exactly as Format
// would produce it. It returns an error if src cannot be parsed.
func Check(src []byte) (bool, error) {
	formatted, err := Format(src)
	if err != nil {
		return false, err
	}
	return string(src) == string(formatted), nil
}

// token is a single CST leaf: a keyword, punctuation mark, identifier,
// literal, or comment, with its exact source text.
type token struct {
	typ       string
	text      string
	parent    string
	start     int
	end       int
	startLine int
	endLine   int
	isComment bool
	isItem    bool // first token of an item in a source or block body

	kind      openerKind
	match     int  // index of matching bracket token, or -1
	multiline bool // opener whose contents begin/end on another line
}

type openerKind int

const (
	kindNone openerKind = iota
	kindBlock
	kindRecord
	kindList
	kindArgs
	kindParen
)

func (t *token) isOpener() bool {
	switch t.text {
	case "{", "[", "(":
		return true
	}
	return false
}

func (t *token) isCloser() bool {
	switch t.text {
	case "}", "]", ")":
		return true
	}
	return false
}

// itemRange is the byte range of an item node (a top-level or block
// level declaration) in the source.
type itemRange struct {
	start int
	end   int
}

// collectTokens walks the CST in document order collecting every
// non-empty leaf token, plus the ranges of item nodes whose direct
// parent is source or block_body. The walk is iterative so deeply
// nested inputs cannot exhaust the goroutine stack.
func collectTokens(res *parser.Result) ([]token, []itemRange, error) {
	root := res.Tree.RootNode()
	if root == nil {
		return nil, nil, fmt.Errorf("format: internal: parser returned a tree with no root")
	}
	lang := res.Language
	src := res.Source

	type frame struct {
		node   *gotreesitter.Node
		parent string
	}
	var tokens []token
	var items []itemRange
	stack := []frame{{node: root}}
	for len(stack) > 0 {
		f := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		n := f.node
		if n == nil {
			continue
		}
		typ := n.Type(lang)
		if typ == "item" && (f.parent == "source" || f.parent == "block_body") {
			items = append(items, itemRange{start: int(n.StartByte()), end: int(n.EndByte())})
		}
		if n.ChildCount() == 0 {
			start, end := int(n.StartByte()), int(n.EndByte())
			// Skip zero-width placeholder nodes (e.g. an empty
			// invocation_pipe_tail for a bare reference); they carry
			// no source text to emit.
			if end <= start {
				continue
			}
			text := string(src[start:end])
			sp := n.StartPoint()
			ep := n.EndPoint()
			tokens = append(tokens, token{
				typ:       typ,
				text:      text,
				parent:    f.parent,
				start:     start,
				end:       end,
				startLine: int(sp.Row),
				endLine:   int(ep.Row),
				isComment: typ == "line_comment" || strings.HasPrefix(text, "#") || strings.HasPrefix(text, "//"),
				match:     -1,
			})
			continue
		}
		for i := n.ChildCount() - 1; i >= 0; i-- {
			if child := n.Child(i); child != nil {
				stack = append(stack, frame{node: child, parent: typ})
			}
		}
	}
	return tokens, items, nil
}

// pairBrackets matches every opening bracket with its closing bracket,
// classifies the opener, and records whether a non-block opener's
// contents start or end on a different line than the bracket itself
// (used only for indentation, never to move tokens across lines).
func pairBrackets(tokens []token) error {
	var stack []int
	for i := range tokens {
		tok := &tokens[i]
		switch {
		case tok.isOpener():
			tok.kind = classifyOpener(tok)
			stack = append(stack, i)
		case tok.isCloser():
			if len(stack) == 0 {
				return fmt.Errorf("format: internal: unmatched %q at byte %d", tok.text, tok.start)
			}
			open := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if want := closingFor(tokens[open].text); want != tok.text {
				return fmt.Errorf("format: internal: bracket %q at byte %d closed by %q at byte %d",
					tokens[open].text, tokens[open].start, tok.text, tok.start)
			}
			tok.kind = tokens[open].kind
			tok.match = open
			tokens[open].match = i
		}
	}
	if len(stack) > 0 {
		open := &tokens[stack[len(stack)-1]]
		return fmt.Errorf("format: internal: unclosed %q at byte %d", open.text, open.start)
	}
	for i := range tokens {
		tok := &tokens[i]
		if !tok.isOpener() || tok.match < 0 {
			continue
		}
		closeIdx := tok.match
		if i+1 < closeIdx && tokens[i+1].startLine > tok.endLine {
			tok.multiline = true
		}
		if closeIdx-1 > i && tokens[closeIdx].startLine > tokens[closeIdx-1].endLine {
			tok.multiline = true
		}
	}
	return nil
}

func closingFor(open string) string {
	switch open {
	case "{":
		return "}"
	case "[":
		return "]"
	case "(":
		return ")"
	}
	return ""
}

func classifyOpener(tok *token) openerKind {
	switch tok.text {
	case "{":
		if tok.parent == "record_expr" {
			return kindRecord
		}
		return kindBlock
	case "[":
		return kindList
	case "(":
		if tok.parent == "parenthesized_expr" {
			return kindParen
		}
		return kindArgs
	}
	return kindNone
}

// markItemStarts flags the first non-comment token of every item so the
// formatter can start each item on its own line even when the source
// crams several items onto one line.
func markItemStarts(tokens []token, items []itemRange) {
	ti := 0
	for _, it := range items {
		for ti < len(tokens) && tokens[ti].start < it.start {
			ti++
		}
		j := ti
		for j < len(tokens) && tokens[j].start < it.end && tokens[j].isComment {
			j++
		}
		if j < len(tokens) && tokens[j].start >= it.start && tokens[j].start < it.end {
			tokens[j].isItem = true
		}
	}
}

// writeSeparator emits the whitespace between tokens[i-1] and tokens[i]:
// either a newline (with at most one blank line, and block indentation)
// or a single space / nothing, per spacing rules.
//
// openStack holds the opener indices enclosing tokens[i-1]; the
// current token's own closing bracket, if any, is excluded from the
// indentation level.
func writeSeparator(b *strings.Builder, tokens []token, i int, openStack []int) {
	prev := &tokens[i-1]
	curr := &tokens[i]

	// An empty construct ({}, [], ()) never gains internal whitespace.
	if prev.isOpener() && prev.match == i {
		return
	}

	forced := prev.isComment || curr.isItem ||
		(prev.isOpener() && prev.kind == kindBlock) ||
		(curr.isCloser() && curr.kind == kindBlock)
	origBreak := curr.startLine > prev.endLine
	if !forced && !origBreak {
		if spaceBetween(tokens, i) {
			b.WriteByte(' ')
		}
		return
	}

	b.WriteByte('\n')
	blank := curr.startLine > prev.endLine+1
	// Never leave a blank line just inside an opener or just before a
	// closer.
	if prev.isOpener() || curr.isCloser() {
		blank = false
	}
	if blank {
		b.WriteByte('\n')
	}
	b.WriteString(strings.Repeat(indentUnit, indentLevel(tokens, i, openStack)))
}

// indentLevel is the block-nesting depth at token i: one level per
// enclosing block, plus one per enclosing bracket pair whose contents
// began or ended on a different line.
func indentLevel(tokens []token, i int, openStack []int) int {
	stack := openStack
	if tokens[i].isCloser() && len(stack) > 0 {
		stack = stack[:len(stack)-1]
	}
	level := 0
	for _, openIdx := range stack {
		if tokens[openIdx].kind == kindBlock || tokens[openIdx].multiline {
			level++
		}
	}
	return level
}

// spaceBetween reports whether exactly one space belongs between
// tokens[i-1] and tokens[i] on the same line.
func spaceBetween(tokens []token, i int) bool {
	prev := &tokens[i-1]
	curr := &tokens[i]

	if prev.isOpener() && prev.match == i {
		return false
	}
	switch curr.text {
	case ",", ".", ")", "]":
		return false
	case "}":
		// A block closer on the same line only occurs for an empty
		// block (handled above); records take a space: { k = v }.
		return curr.kind == kindRecord
	case ":":
		return false
	case ">", "<":
		// Generic type arguments: list<string>, map<string, int>.
		// (Comparison operators have a cmp_expr parent instead.)
		if curr.parent == "type_expr" {
			return false
		}
	case "(":
		if isOperandEnd(prev) {
			return false
		}
	}
	switch prev.text {
	case ".", "(", "[":
		return false
	case "{":
		return prev.kind == kindRecord
	case "!":
		return false
	case "<":
		if prev.parent == "type_expr" {
			return false
		}
	}
	return true
}

// isOperandEnd reports whether prev can end an operand, in which case a
// following "(" is a call argument list and takes no space:
// secret("TOKEN"), scatter "fanout"(max = 8).
func isOperandEnd(prev *token) bool {
	switch prev.text {
	case ")", "]", "}":
		return true
	case "(", "[", "{", ",", ".", "=", ":", "->", "|>", "||", "&&",
		"==", "!=", "<", "<=", ">", ">=", "!":
		return false
	}
	return true
}
