package parser

import (
	"bytes"
	"fmt"

	"github.com/odvcencio/eusocia"
)

// CodeUnterminatedHeredoc is reported when a <<TAG or <<-TAG heredoc reaches
// EOF without its matching closing delimiter line.
const CodeUnterminatedHeredoc = "EUS1004"

// maskHeredocs replaces valid <<TAG / <<-TAG heredoc spans in a parse-only
// copy of src with same-length single-quoted placeholders ('...') while leaving
// every '\n' byte at its exact offset. Result.Source keeps the untouched src so
// AST spans and CST leaf text remain 100% lossless.
func maskHeredocs(filename string, src []byte) ([]byte, []eusocia.Diagnostic) {
	if !bytes.Contains(src, []byte("<<")) {
		return src, nil
	}

	var masked []byte
	var diags []eusocia.Diagnostic
	ensureCopy := func() []byte {
		if masked == nil {
			masked = make([]byte, len(src))
			copy(masked, src)
		}
		return masked
	}

	lineNum := uint32(1)
	lineStart := 0
	n := len(src)

	for i := 0; i < n; {
		c := src[i]
		if c == '\n' {
			lineNum++
			lineStart = i + 1
			i++
			continue
		}

		// Line comments: # or //
		if c == '#' || (c == '/' && i+1 < n && src[i+1] == '/') {
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}

		// Raw command literal: `...`
		if c == '`' {
			i++
			for i < n && src[i] != '`' {
				if src[i] == '\n' {
					lineNum++
					lineStart = i + 1
				}
				i++
			}
			if i < n {
				i++
			}
			continue
		}

		// Raw triple-quoted string: r"""..."""
		if c == 'r' && i+3 < n && src[i+1] == '"' && src[i+2] == '"' && src[i+3] == '"' {
			i += 4
			i, lineNum, lineStart = advanceTripleQuote(src, i, lineNum, lineStart)
			continue
		}

		// Standard triple-quoted string: """..."""
		if c == '"' && i+2 < n && src[i+1] == '"' && src[i+2] == '"' {
			i += 3
			i, lineNum, lineStart = advanceTripleQuote(src, i, lineNum, lineStart)
			continue
		}

		// Quoted string: "..."
		if c == '"' {
			i++
			for i < n {
				if src[i] == '\\' && i+1 < n {
					if src[i+1] == '\n' {
						lineNum++
						lineStart = i + 2
					}
					i += 2
					continue
				}
				if src[i] == '"' {
					i++
					break
				}
				if src[i] == '\n' {
					lineNum++
					lineStart = i + 1
					i++
					break
				}
				i++
			}
			continue
		}

		// Potential heredoc introducer: <<TAG or <<-TAG
		if c == '<' && i+1 < n && src[i+1] == '<' {
			tag, dedent, nlIdx, ok := parseHeredocHeader(src, i)
			if ok {
				closeEnd, endLine, endLineStart, closed := findHeredocClose(src, nlIdx+1, tag, dedent, lineNum+1)
				if !closed {
					col := uint32(i-lineStart) + 1
					diags = append(diags, eusocia.Diagnostic{
						Code:     CodeUnterminatedHeredoc,
						Severity: eusocia.SeverityError,
						Message:  fmt.Sprintf("unterminated heredoc: expected closing delimiter %q", tag),
						Hint:     fmt.Sprintf("add %q on its own line after the heredoc body", tag),
						Primary: eusocia.Span{
							File:      filename,
							StartByte: uint32(i),
							EndByte:   uint32(nlIdx),
							StartLine: lineNum,
							StartCol:  col,
							EndLine:   lineNum,
							EndCol:    uint32(nlIdx-lineStart) + 1,
						},
					})
					break
				}

				buf := ensureCopy()
				buf[i] = '\''
				for k := i + 1; k < closeEnd-1; k++ {
					if src[k] == '\n' {
						buf[k] = '\n'
					} else {
						buf[k] = ' '
					}
				}
				buf[closeEnd-1] = '\''

				lineNum = endLine
				lineStart = endLineStart
				i = closeEnd
				continue
			}
		}

		i++
	}

	if masked == nil {
		return src, diags
	}
	return masked, diags
}

func advanceTripleQuote(src []byte, i int, lineNum uint32, lineStart int) (int, uint32, int) {
	n := len(src)
	for i < n {
		if src[i] == '"' && i+2 < n && src[i+1] == '"' && src[i+2] == '"' {
			return i + 3, lineNum, lineStart
		}
		if src[i] == '\n' {
			lineNum++
			lineStart = i + 1
		}
		i++
	}
	return n, lineNum, lineStart
}

func parseHeredocHeader(src []byte, ltIdx int) (tag string, dedent bool, nlIdx int, ok bool) {
	pos := ltIdx + 2
	n := len(src)
	if pos < n && src[pos] == '-' {
		dedent = true
		pos++
	}
	if pos >= n || !isHeredocIdentStart(src[pos]) {
		return "", false, 0, false
	}
	tagStart := pos
	pos++
	for pos < n && isHeredocIdentPart(src[pos]) {
		pos++
	}
	tag = string(src[tagStart:pos])
	for pos < n && (src[pos] == ' ' || src[pos] == '\t') {
		pos++
	}
	if pos < n && (src[pos] == '#' || (src[pos] == '/' && pos+1 < n && src[pos+1] == '/')) {
		for pos < n && src[pos] != '\n' {
			pos++
		}
		if pos > 0 && src[pos-1] == '\r' {
			pos--
		}
	}
	if pos < n && src[pos] == '\r' && pos+1 < n && src[pos+1] == '\n' {
		return tag, dedent, pos + 1, true
	}
	if pos < n && src[pos] == '\n' {
		return tag, dedent, pos, true
	}
	return "", false, 0, false
}

func findHeredocClose(src []byte, bodyStart int, tag string, dedent bool, startLineNum uint32) (closeEnd int, endLine uint32, endLineStart int, ok bool) {
	n := len(src)
	lineNum := startLineNum
	pos := bodyStart
	for pos <= n {
		lineStart := pos
		nl := bytes.IndexByte(src[pos:], '\n')
		var lineEnd int
		if nl < 0 {
			lineEnd = n
		} else {
			lineEnd = pos + nl
		}
		line := bytes.TrimSuffix(src[lineStart:lineEnd], []byte{'\r'})
		if dedent {
			line = bytes.TrimLeft(line, " \t")
		}
		if len(line) == len(tag) && string(line) == tag {
			// Mask up through the end of the closing tag (before trailing \r\n or \n).
			tagEnd := lineEnd
			if tagEnd > lineStart && src[tagEnd-1] == '\r' {
				tagEnd--
			}
			return tagEnd, lineNum, lineStart, true
		}
		if nl < 0 {
			break
		}
		pos = lineEnd + 1
		lineNum++
	}
	return 0, lineNum, bodyStart, false
}

func isHeredocIdentStart(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || b == '_'
}

func isHeredocIdentPart(b byte) bool {
	return isHeredocIdentStart(b) || (b >= '0' && b <= '9')
}
