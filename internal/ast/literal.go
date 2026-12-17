package ast

import (
	"errors"
	"fmt"
	"github.com/odvcencio/eusocia"
	"github.com/odvcencio/gotreesitter"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// This file contains exact decoders for Eusocia literal tokens. The
// decoders are pure functions of the raw source text: they never use
// float64 for money, byte sizes, or integer parts, and they report
// malformed input with a contextual error.

func isDigitByte(c byte) bool { return c >= '0' && c <= '9' }

func isSpaceOrTab(c byte) bool { return c == ' ' || c == '\t' }

func allSpaceOrTab(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isSpaceOrTab(s[i]) {
			return false
		}
	}
	return true
}

// DecodeDuration decodes a duration literal such as "250ms", "5s", or
// "7d" into a time.Duration. It accepts the units ns, us, µs, μs, ms,
// s, m, h, and d (one day, 24h), one or more components (for example
// "1h30m"), and an optional fractional part per component (for example
// "1.5s"). A bare "0" is zero, following time.ParseDuration. Negative
// values, unknown units, empty strings, and values that overflow
// time.Duration are rejected.
func DecodeDuration(raw string) (time.Duration, error) {
	if raw == "" {
		return 0, fmt.Errorf("duration: empty string")
	}
	if raw[0] == '-' {
		return 0, fmt.Errorf("duration %q: negative durations are not allowed", raw)
	}
	s := raw
	if s[0] == '+' {
		s = s[1:]
		if s == "" {
			return 0, fmt.Errorf("duration %q: missing duration value", raw)
		}
	}
	if s == "0" {
		return 0, nil
	}

	var total int64
	i := 0
	for i < len(s) {
		// Integer part of one component.
		var intPart uint64
		digits := 0
		for i < len(s) && isDigitByte(s[i]) {
			d := uint64(s[i] - '0')
			if intPart > (uint64(math.MaxInt64)-d)/10 {
				return 0, fmt.Errorf("duration %q: value overflows time.Duration", raw)
			}
			intPart = intPart*10 + d
			i++
			digits++
		}
		if digits == 0 {
			return 0, fmt.Errorf("duration %q: expected a number at offset %d", raw, i)
		}

		// Optional fractional part of the component.
		frac := ""
		if i < len(s) && s[i] == '.' {
			i++
			start := i
			for i < len(s) && isDigitByte(s[i]) {
				i++
			}
			if start == i {
				return 0, fmt.Errorf("duration %q: expected digits after decimal point", raw)
			}
			frac = s[start:i]
		}

		// Unit of the component. Two-rune units must be tried before
		// the one-rune units they start with.
		rest := s[i:]
		var unit int64
		unitLen := 0
		switch {
		case strings.HasPrefix(rest, "ns"):
			unit, unitLen = int64(time.Nanosecond), len("ns")
		case strings.HasPrefix(rest, "us"):
			unit, unitLen = int64(time.Microsecond), len("us")
		case strings.HasPrefix(rest, "µs"):
			unit, unitLen = int64(time.Microsecond), len("µs")
		case strings.HasPrefix(rest, "μs"):
			unit, unitLen = int64(time.Microsecond), len("μs")
		case strings.HasPrefix(rest, "ms"):
			unit, unitLen = int64(time.Millisecond), len("ms")
		case strings.HasPrefix(rest, "s"):
			unit, unitLen = int64(time.Second), len("s")
		case strings.HasPrefix(rest, "m"):
			unit, unitLen = int64(time.Minute), len("m")
		case strings.HasPrefix(rest, "h"):
			unit, unitLen = int64(time.Hour), len("h")
		case strings.HasPrefix(rest, "d"):
			unit, unitLen = int64(24*time.Hour), len("d")
		case rest == "":
			return 0, fmt.Errorf("duration %q: missing unit", raw)
		default:
			return 0, fmt.Errorf("duration %q: unknown unit %q", raw, rest)
		}
		i += unitLen

		if intPart > uint64(math.MaxInt64)/uint64(unit) {
			return 0, fmt.Errorf("duration %q: value overflows time.Duration", raw)
		}
		component := int64(intPart) * unit
		if frac != "" {
			contrib, err := fractionOfUnit(frac, unit)
			if err != nil {
				return 0, fmt.Errorf("duration %q: %w", raw, err)
			}
			if component > math.MaxInt64-contrib {
				return 0, fmt.Errorf("duration %q: value overflows time.Duration", raw)
			}
			component += contrib
		}
		if total > math.MaxInt64-component {
			return 0, fmt.Errorf("duration %q: value overflows time.Duration", raw)
		}
		total += component
	}
	return time.Duration(total), nil
}

// fractionOfUnit returns floor(0.frac * unit) exactly, using big
// integers only on the fractional path so that the integer path stays
// allocation-free.
func fractionOfUnit(frac string, unit int64) (int64, error) {
	num, ok := new(big.Int).SetString(frac, 10)
	if !ok {
		return 0, fmt.Errorf("invalid fractional digits %q", frac)
	}
	num.Mul(num, big.NewInt(unit))
	denom := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(len(frac))), nil)
	num.Quo(num, denom)
	return num.Int64(), nil
}

// DecodeByteSize decodes a byte-size literal into an exact byte count.
// Binary suffixes are Ki (1024), Mi, Gi, and Ti; decimal suffixes are
// KB (1000), MB, GB, and TB. A bare integer is a byte count. Fractional
// values, negative values, unknown suffixes, and values that overflow
// int64 are rejected.
func DecodeByteSize(raw string) (int64, error) {
	if raw == "" {
		return 0, fmt.Errorf("byte size: empty string")
	}
	if raw[0] == '-' {
		return 0, fmt.Errorf("byte size %q: negative values are not allowed", raw)
	}
	var n uint64
	i := 0
	for i < len(raw) && isDigitByte(raw[i]) {
		d := uint64(raw[i] - '0')
		if n > (uint64(math.MaxInt64)-d)/10 {
			return 0, fmt.Errorf("byte size %q: value overflows int64", raw)
		}
		n = n*10 + d
		i++
	}
	if i == 0 {
		return 0, fmt.Errorf("byte size %q: expected a number", raw)
	}
	var mult int64
	switch suffix := raw[i:]; suffix {
	case "":
		mult = 1
	case "Ki":
		mult = 1 << 10
	case "Mi":
		mult = 1 << 20
	case "Gi":
		mult = 1 << 30
	case "Ti":
		mult = 1 << 40
	case "KB":
		mult = 1000
	case "MB":
		mult = 1000 * 1000
	case "GB":
		mult = 1000 * 1000 * 1000
	case "TB":
		mult = 1000 * 1000 * 1000 * 1000
	default:
		return 0, fmt.Errorf("byte size %q: unknown suffix %q", raw, suffix)
	}
	if n > uint64(math.MaxInt64)/uint64(mult) {
		return 0, fmt.Errorf("byte size %q: value overflows int64", raw)
	}
	return int64(n) * mult, nil
}

// microUSDPerDollar is the number of micro-USD in one US dollar.
// Eusocia money values are exact integer micro-USD; no float64 is ever
// involved in decoding them.
const microUSDPerDollar int64 = 1_000_000

// DecodeMoneyUSD decodes a money literal such as "$12", "$0.50", or
// "$0.000001" into exact micro-USD: "$0.50" is 500000, "$12" is
// 12000000, and "$0.000001" is 1. At most six fractional digits are
// accepted; more would lose precision below one micro-USD and are
// rejected. Negative values, a missing "$", and values that overflow
// int64 micro-USD are rejected.
func DecodeMoneyUSD(raw string) (int64, error) {
	if raw == "" {
		return 0, fmt.Errorf("money: empty string")
	}
	if raw[0] == '-' {
		return 0, fmt.Errorf("money %q: negative values are not allowed", raw)
	}
	if raw[0] != '$' {
		return 0, fmt.Errorf("money %q: must start with '$'", raw)
	}
	rest := raw[1:]
	if rest == "" {
		return 0, fmt.Errorf("money %q: missing amount after '$'", raw)
	}
	if rest[0] == '-' {
		return 0, fmt.Errorf("money %q: negative values are not allowed", raw)
	}

	var dollars uint64
	i := 0
	for i < len(rest) && isDigitByte(rest[i]) {
		d := uint64(rest[i] - '0')
		if dollars > (uint64(math.MaxInt64)-d)/10 {
			return 0, fmt.Errorf("money %q: value overflows int64 micro-USD", raw)
		}
		dollars = dollars*10 + d
		i++
	}
	if i == 0 {
		return 0, fmt.Errorf("money %q: expected digits after '$'", raw)
	}

	var micros uint64
	if i < len(rest) && rest[i] == '.' {
		i++
		start := i
		var frac uint64
		for i < len(rest) && isDigitByte(rest[i]) {
			frac = frac*10 + uint64(rest[i]-'0')
			i++
		}
		count := i - start
		if count == 0 {
			return 0, fmt.Errorf("money %q: expected digits after decimal point", raw)
		}
		if count > 6 {
			return 0, fmt.Errorf("money %q: more than 6 fractional digits precision is below one micro-USD", raw)
		}
		micros = frac
		for j := count; j < 6; j++ {
			micros *= 10
		}
	}
	if i != len(rest) {
		return 0, fmt.Errorf("money %q: unexpected character %q", raw, rest[i:])
	}
	if dollars > (uint64(math.MaxInt64)-micros)/uint64(microUSDPerDollar) {
		return 0, fmt.Errorf("money %q: value overflows int64 micro-USD", raw)
	}
	return int64(dollars)*microUSDPerDollar + int64(micros), nil
}

// DecodeInt decodes a decimal integer literal into an int64. An
// optional sign is accepted. Values outside int64 range are rejected.
func DecodeInt(raw string) (int64, error) {
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		if errors.Is(err, strconv.ErrRange) {
			return 0, fmt.Errorf("int %q: value out of range", raw)
		}
		return 0, fmt.Errorf("int %q: %w", raw, err)
	}
	return n, nil
}

// DecodeDecimal validates a decimal literal and returns its canonical
// exact string form: an optional leading '-' (a leading '+' is
// dropped), no leading zeros in the integer part, and no trailing
// zeros in the fractional part. Negative zero normalizes to "0".
// Exponent notation, grouping commas, a missing integer part (".5"),
// and a missing fractional part ("5.") are rejected. No float64 is
// involved, so every digit is preserved exactly.
func DecodeDecimal(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("decimal: empty string")
	}
	i := 0
	negative := false
	if raw[i] == '-' {
		negative = true
		i++
	} else if raw[i] == '+' {
		i++
	}
	if i >= len(raw) {
		return "", fmt.Errorf("decimal %q: missing digits", raw)
	}
	intStart := i
	for i < len(raw) && isDigitByte(raw[i]) {
		i++
	}
	if intStart == i {
		return "", fmt.Errorf("decimal %q: expected digits before decimal point", raw)
	}
	intPart := raw[intStart:i]

	fracPart := ""
	if i < len(raw) && raw[i] == '.' {
		i++
		fracStart := i
		for i < len(raw) && isDigitByte(raw[i]) {
			i++
		}
		if fracStart == i {
			return "", fmt.Errorf("decimal %q: expected digits after decimal point", raw)
		}
		fracPart = raw[fracStart:i]
	}
	if i != len(raw) {
		return "", fmt.Errorf("decimal %q: unexpected character %q", raw, raw[i:])
	}

	intPart = strings.TrimLeft(intPart, "0")
	if intPart == "" {
		intPart = "0"
	}
	fracPart = strings.TrimRight(fracPart, "0")

	var b strings.Builder
	if negative && !(intPart == "0" && fracPart == "") {
		b.WriteByte('-')
	}
	b.WriteString(intPart)
	if fracPart != "" {
		b.WriteByte('.')
		b.WriteString(fracPart)
	}
	return b.String(), nil
}

// DecodeQuotedString decodes a double-quoted string literal, stripping
// the outer quotes and resolving JSON-compatible escapes: \\, \",
// \/, \b, \f, \n, \r, \t, and \uXXXX (including surrogate pairs).
// Unclosed strings, unknown escapes, lone surrogates, unescaped
// control characters, and invalid UTF-8 are rejected.
func DecodeQuotedString(raw string) (string, error) {
	if len(raw) < 2 || raw[0] != '"' {
		return "", fmt.Errorf("string %q: must start and end with double quotes", raw)
	}
	var b strings.Builder
	b.Grow(len(raw))
	i := 1
	for i < len(raw) {
		c := raw[i]
		switch {
		case c == '"':
			if i != len(raw)-1 {
				return "", fmt.Errorf("string %q: unexpected characters after closing quote", raw)
			}
			return b.String(), nil
		case c == '\\':
			if i+1 >= len(raw) {
				return "", fmt.Errorf("string %q: unclosed string (trailing escape)", raw)
			}
			switch esc := raw[i+1]; esc {
			case '"':
				b.WriteByte('"')
				i += 2
			case '\\':
				b.WriteByte('\\')
				i += 2
			case '/':
				b.WriteByte('/')
				i += 2
			case 'b':
				b.WriteByte('\b')
				i += 2
			case 'f':
				b.WriteByte('\f')
				i += 2
			case 'n':
				b.WriteByte('\n')
				i += 2
			case 'r':
				b.WriteByte('\r')
				i += 2
			case 't':
				b.WriteByte('\t')
				i += 2
			case 'u':
				r, consumed, err := decodeUnicodeEscape(raw, i)
				if err != nil {
					return "", fmt.Errorf("string %q: %w", raw, err)
				}
				b.WriteRune(r)
				i += consumed
			default:
				return "", fmt.Errorf("string %q: unknown escape \\%c", raw, esc)
			}
		case c < 0x20:
			return "", fmt.Errorf("string %q: unescaped control character at offset %d", raw, i)
		case c < 0x80:
			b.WriteByte(c)
			i++
		default:
			r, size := utf8.DecodeRuneInString(raw[i:])
			if r == utf8.RuneError && size == 1 {
				return "", fmt.Errorf("string %q: invalid UTF-8 at offset %d", raw, i)
			}
			b.WriteRune(r)
			i += size
		}
	}
	return "", fmt.Errorf("string %q: unclosed string", raw)
}

// decodeUnicodeEscape decodes the \uXXXX escape starting at s[slash]
// (which must point at the backslash) and returns the rune and the
// number of bytes consumed. A high surrogate must be immediately
// followed by a \uXXXX low surrogate; lone surrogates are rejected.
func decodeUnicodeEscape(s string, slash int) (rune, int, error) {
	v, err := hex4At(s, slash+2)
	if err != nil {
		return 0, 0, err
	}
	const consumed = 6 // "\uXXXX"
	switch {
	case v >= 0xD800 && v <= 0xDBFF:
		next := slash + consumed
		if next+1 >= len(s) || s[next] != '\\' || s[next+1] != 'u' {
			return 0, 0, fmt.Errorf("lone high surrogate \\u%04X", v)
		}
		low, err := hex4At(s, next+2)
		if err != nil {
			return 0, 0, fmt.Errorf("invalid low surrogate escape: %w", err)
		}
		if low < 0xDC00 || low > 0xDFFF {
			return 0, 0, fmt.Errorf("high surrogate \\u%04X not followed by a low surrogate", v)
		}
		r := 0x10000 + ((rune(v) - 0xD800) << 10) + (rune(low) - 0xDC00)
		return r, consumed + 6, nil
	case v >= 0xDC00 && v <= 0xDFFF:
		return 0, 0, fmt.Errorf("lone low surrogate \\u%04X", v)
	default:
		return rune(v), consumed, nil
	}
}

func hex4At(s string, offset int) (int, error) {
	if offset < 0 || offset+4 > len(s) {
		return 0, fmt.Errorf("incomplete \\u escape")
	}
	v := 0
	for j := 0; j < 4; j++ {
		d, ok := hexDigitValue(s[offset+j])
		if !ok {
			return 0, fmt.Errorf("invalid hex digit %q in \\u escape", s[offset+j])
		}
		v = v*16 + d
	}
	return v, nil
}

func hexDigitValue(c byte) (int, bool) {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0'), true
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10, true
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10, true
	default:
		return 0, false
	}
}

// DecodeRawCommand decodes a backtick raw command literal, stripping
// the outer backticks. The body is returned exactly as written: no
// escape processing and no $VAR or template interpolation is performed.
// An interior backtick or a missing closing backtick is rejected.
func DecodeRawCommand(raw string) (string, error) {
	if len(raw) < 2 || raw[0] != '`' {
		return "", fmt.Errorf("raw command %q: must start and end with backticks", raw)
	}
	idx := strings.IndexByte(raw[1:], '`')
	if idx < 0 {
		return "", fmt.Errorf("raw command %q: unclosed raw command (missing closing backtick)", raw)
	}
	if idx != len(raw)-2 {
		return "", fmt.Errorf("raw command %q: unexpected characters after closing backtick", raw)
	}
	return raw[1 : len(raw)-1], nil
}

// DecodeMultilineString decodes a """...""" multiline string literal by
// applying the five-step dedent rule:
//
//  1. Verify and strip the leading and trailing """ delimiters.
//  2. Remove the opening newline (\r\n or \n) immediately after the
//     opening delimiter, when present.
//  3. When the closing delimiter sits on its own line (optionally
//     indented, i.e. a newline plus horizontal whitespace precedes it),
//     remove that trailing newline and indentation so the closing line
//     is not part of the content.
//  4. Compute the longest common leading space/tab prefix across all
//     non-blank content lines (blank lines are lines containing only
//     spaces/tabs, or nothing).
//  5. Strip that common prefix from every content line, preserving
//     interior whitespace; whitespace-only lines become empty lines.
//
// Line endings in the result are normalized to "\n".
func DecodeMultilineString(raw string) (string, error) {
	const delim = "\"\"\""
	if len(raw) < 2*len(delim) || !strings.HasPrefix(raw, delim) || !strings.HasSuffix(raw, delim) {
		return "", fmt.Errorf("multiline string %q: must begin and end with %s delimiters", raw, delim)
	}
	return decodeTripleQuotedInner(raw[len(delim) : len(raw)-len(delim)]), nil
}

// DecodeRawMultilineString decodes an r"""...""" raw multiline string literal
// using the same dedent rules without interpreting backslash escapes.
func DecodeRawMultilineString(raw string) (string, error) {
	const prefix = "r\"\"\""
	const suffix = "\"\"\""
	if len(raw) < len(prefix)+len(suffix) || !strings.HasPrefix(raw, prefix) || !strings.HasSuffix(raw, suffix) {
		return "", fmt.Errorf("raw multiline string %q: must begin with %s and end with %s", raw, prefix, suffix)
	}
	return decodeTripleQuotedInner(raw[len(prefix) : len(raw)-len(suffix)]), nil
}

// DecodeHeredoc decodes a <<TAG ... TAG (raw) or <<-TAG ... TAG (dedented)
// heredoc literal preserved verbatim in Result.Source.
func DecodeHeredoc(raw string) (string, error) {
	if !strings.HasPrefix(raw, "<<") {
		return "", fmt.Errorf(`single-quoted string literals are not valid; use "...", r"""...""", or <<-EOF`)
	}
	nl := strings.IndexByte(raw, '\n')
	if nl < 0 {
		return "", fmt.Errorf("heredoc %q: missing header newline", raw)
	}
	header := strings.TrimRight(strings.TrimSuffix(raw[2:nl], "\r"), " \t")
	dedent := strings.HasPrefix(header, "-")
	if dedent {
		header = header[1:]
	}
	if header == "" {
		return "", fmt.Errorf("heredoc %q: empty delimiter tag", raw)
	}
	rest := raw[nl+1:]
	lastNL := strings.LastIndexByte(rest, '\n')
	var body, closeLine string
	if lastNL < 0 {
		body = ""
		closeLine = rest
	} else {
		body = rest[:lastNL]
		body = strings.TrimSuffix(body, "\r")
		closeLine = rest[lastNL+1:]
	}
	closeCheck := strings.TrimSuffix(closeLine, "\r")
	if dedent {
		closeCheck = strings.TrimLeft(closeCheck, " \t")
	}
	if closeCheck != header {
		return "", fmt.Errorf("heredoc: expected closing delimiter %q, got %q", header, closeCheck)
	}
	if lastNL < 0 {
		return "", nil
	}
	if dedent {
		return dedentLines(splitLines(body)), nil
	}
	return strings.ReplaceAll(body, "\r\n", "\n"), nil
}

func decodeTripleQuotedInner(inner string) string {
	// Step 2: opening newline.
	switch {
	case strings.HasPrefix(inner, "\r\n"):
		inner = inner[2:]
	case strings.HasPrefix(inner, "\n"):
		inner = inner[1:]
	}

	// Step 3: closing delimiter on its own line.
	if idx := strings.LastIndexByte(inner, '\n'); idx >= 0 && allSpaceOrTab(inner[idx+1:]) {
		end := idx
		if end > 0 && inner[end-1] == '\r' {
			end--
		}
		inner = inner[:end]
	}

	return dedentLines(splitLines(inner))
}

func dedentLines(lines []string) string {
	// Step 4: common leading space/tab prefix of non-blank lines.
	common := ""
	seen := false
	for _, line := range lines {
		if isBlankLine(line) {
			continue
		}
		prefix := line[:leadingSpaceTabCount(line)]
		if !seen {
			common = prefix
			seen = true
		} else {
			common = commonPrefix(common, prefix)
		}
		if common == "" {
			break
		}
	}

	// Step 5: strip the common prefix from every line; whitespace-only
	// lines become empty lines but are preserved as lines.
	out := make([]string, len(lines))
	for i, line := range lines {
		if isBlankLine(line) {
			out[i] = ""
			continue
		}
		out[i] = strings.TrimPrefix(line, common)
	}
	return strings.Join(out, "\n")
}

// splitLines splits s on "\n", treating a "\r\n" pair as one separator.
// A trailing separator yields a final empty line.
func splitLines(s string) []string {
	lines := make([]string, 0, strings.Count(s, "\n")+1)
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			line := s[start:i]
			if strings.HasSuffix(line, "\r") {
				line = line[:len(line)-1]
			}
			lines = append(lines, line)
			start = i + 1
		}
	}
	lines = append(lines, s[start:])
	return lines
}

func isBlankLine(line string) bool {
	return allSpaceOrTab(line)
}

func leadingSpaceTabCount(line string) int {
	n := 0
	for n < len(line) && isSpaceOrTab(line[n]) {
		n++
	}
	return n
}

func commonPrefix(a, b string) string {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return a[:n]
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
