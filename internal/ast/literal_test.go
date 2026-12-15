package ast

import (
	"math"
	"testing"
	"time"
)

func TestDecodeDuration(t *testing.T) {
	valid := []struct {
		name string
		raw  string
		want time.Duration
	}{
		{name: "zero with unit", raw: "0s", want: 0},
		{name: "bare zero", raw: "0", want: 0},
		{name: "nanoseconds", raw: "1ns", want: time.Nanosecond},
		{name: "microseconds ascii", raw: "100us", want: 100 * time.Microsecond},
		{name: "microseconds micro sign", raw: "100µs", want: 100 * time.Microsecond},
		{name: "microseconds greek mu", raw: "100μs", want: 100 * time.Microsecond},
		{name: "milliseconds", raw: "250ms", want: 250 * time.Millisecond},
		{name: "seconds", raw: "5s", want: 5 * time.Second},
		{name: "minutes", raw: "2m", want: 2 * time.Minute},
		{name: "hours", raw: "1h", want: time.Hour},
		{name: "days", raw: "7d", want: 7 * 24 * time.Hour},
		{name: "fractional seconds", raw: "1.5s", want: 1500 * time.Millisecond},
		{name: "fractional minutes", raw: "2.5m", want: 150 * time.Second},
		{name: "fractional below one", raw: "0.5s", want: 500 * time.Millisecond},
		{name: "compound", raw: "1h30m", want: 90 * time.Minute},
		{name: "compound with days", raw: "1d12h", want: 36 * time.Hour},
		{name: "leading plus", raw: "+5s", want: 5 * time.Second},
		{name: "large days", raw: "106751d", want: 106751 * 24 * time.Hour},
		{name: "max nanoseconds", raw: "9223372036854775807ns", want: time.Duration(math.MaxInt64)},
	}
	for _, tc := range valid {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			got, err := DecodeDuration(tc.raw)
			if err != nil {
				t.Fatalf("DecodeDuration(%q) error = %v, want %v", tc.raw, err, tc.want)
			}
			if got != tc.want {
				t.Errorf("DecodeDuration(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}

	invalid := []struct {
		name string
		raw  string
	}{
		{name: "empty", raw: ""},
		{name: "negative seconds", raw: "-5s"},
		{name: "negative days", raw: "-1d"},
		{name: "unknown suffix mx", raw: "5mx"},
		{name: "unknown unit x", raw: "5x"},
		{name: "bare nonzero", raw: "5"},
		{name: "unit only", raw: "s"},
		{name: "double fraction", raw: "1.5.2s"},
		{name: "missing fraction digits", raw: "5.s"},
		{name: "trailing unit letters", raw: "5ss"},
		{name: "inner space", raw: "5 s"},
		{name: "leading space", raw: " 5s"},
		{name: "trailing space", raw: "5s "},
		{name: "just plus", raw: "+"},
		{name: "double negative", raw: "--5s"},
		{name: "uppercase unit", raw: "5S"},
		{name: "number overflow", raw: "999999999999999999999h"},
		{name: "nanosecond overflow", raw: "9223372036854775808ns"},
		{name: "day overflow", raw: "106752d"},
		{name: "compound overflow", raw: "9223372036854775807ns1ns"},
	}
	for _, tc := range invalid {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if got, err := DecodeDuration(tc.raw); err == nil {
				t.Errorf("DecodeDuration(%q) = %v, want error", tc.raw, got)
			}
		})
	}
}

func TestDecodeByteSize(t *testing.T) {
	valid := []struct {
		name string
		raw  string
		want int64
	}{
		{name: "zero", raw: "0", want: 0},
		{name: "bare bytes", raw: "1024", want: 1024},
		{name: "kibibytes", raw: "1Ki", want: 1024},
		{name: "mebibytes", raw: "1Mi", want: 1024 * 1024},
		{name: "gibibytes", raw: "2Gi", want: 2 * 1024 * 1024 * 1024},
		{name: "tebibytes", raw: "1Ti", want: 1_099_511_627_776},
		{name: "kilobytes decimal", raw: "1KB", want: 1000},
		{name: "kilobytes 512", raw: "512KB", want: 512_000},
		{name: "megabytes decimal", raw: "1MB", want: 1_000_000},
		{name: "gigabytes decimal", raw: "2GB", want: 2_000_000_000},
		{name: "terabytes decimal", raw: "1TB", want: 1_000_000_000_000},
		{name: "leading zeros", raw: "001Ki", want: 1024},
		{name: "max bare", raw: "9223372036854775807", want: math.MaxInt64},
	}
	for _, tc := range valid {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			got, err := DecodeByteSize(tc.raw)
			if err != nil {
				t.Fatalf("DecodeByteSize(%q) error = %v, want %v", tc.raw, err, tc.want)
			}
			if got != tc.want {
				t.Errorf("DecodeByteSize(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}

	invalid := []struct {
		name string
		raw  string
	}{
		{name: "empty", raw: ""},
		{name: "negative", raw: "-1Ki"},
		{name: "fractional", raw: "1.5Ki"},
		{name: "suffix only", raw: "Ki"},
		{name: "unknown suffix", raw: "1XB"},
		{name: "kib suffix not accepted", raw: "1KiB"},
		{name: "lowercase suffix", raw: "1kb"},
		{name: "single letter suffix", raw: "1K"},
		{name: "inner space", raw: "1 KB"},
		{name: "leading plus", raw: "+1Ki"},
		{name: "trailing junk", raw: "1MBx"},
		{name: "unsupported exbi", raw: "1Ei"},
		{name: "multiplication overflow", raw: "9223372036854775807Ti"},
		{name: "number overflow", raw: "99999999999999999999KB"},
	}
	for _, tc := range invalid {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if got, err := DecodeByteSize(tc.raw); err == nil {
				t.Errorf("DecodeByteSize(%q) = %v, want error", tc.raw, got)
			}
		})
	}
}

func TestDecodeMoneyUSD(t *testing.T) {
	valid := []struct {
		name string
		raw  string
		want int64 // micro-USD
	}{
		{name: "zero", raw: "$0", want: 0},
		{name: "zero cents", raw: "$0.00", want: 0},
		{name: "fifty cents", raw: "$0.50", want: 500_000},
		{name: "whole dollars", raw: "$12", want: 12_000_000},
		{name: "one micro", raw: "$0.000001", want: 1},
		{name: "half cent", raw: "$0.005", want: 5_000},
		{name: "one dollar twenty", raw: "$1.20", want: 1_200_000},
		{name: "six fractional digits", raw: "$12.345678", want: 12_345_678},
		{name: "leading zeros", raw: "$00012.3400", want: 12_340_000},
		{name: "one fractional digit", raw: "$3.4", want: 3_400_000},
		{name: "max micro usd", raw: "$9223372036854.775807", want: math.MaxInt64},
	}
	for _, tc := range valid {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			got, err := DecodeMoneyUSD(tc.raw)
			if err != nil {
				t.Fatalf("DecodeMoneyUSD(%q) error = %v, want %v", tc.raw, err, tc.want)
			}
			if got != tc.want {
				t.Errorf("DecodeMoneyUSD(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}

	invalid := []struct {
		name string
		raw  string
	}{
		{name: "empty", raw: ""},
		{name: "dollar only", raw: "$"},
		{name: "missing dollar sign", raw: "0.50"},
		{name: "negative before dollar", raw: "-$1.00"},
		{name: "negative after dollar", raw: "$-1.00"},
		{name: "seven fractional digits", raw: "$1.2345678"},
		{name: "sub micro precision", raw: "$0.0000001"},
		{name: "grouping comma", raw: "$1,000"},
		{name: "missing integer digits", raw: "$.50"},
		{name: "missing fraction digits", raw: "$12."},
		{name: "letters", raw: "$abc"},
		{name: "second decimal point", raw: "$1.2.3"},
		{name: "inner space", raw: "$ 1"},
		{name: "trailing space", raw: "$1 "},
		{name: "suffix dollar", raw: "12$"},
		{name: "double dollar", raw: "$$1"},
		{name: "overflow dollars", raw: "$9223372036854775808"},
		{name: "one micro over max", raw: "$9223372036854.775808"},
	}
	for _, tc := range invalid {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if got, err := DecodeMoneyUSD(tc.raw); err == nil {
				t.Errorf("DecodeMoneyUSD(%q) = %v, want error", tc.raw, got)
			}
		})
	}
}

func TestDecodeInt(t *testing.T) {
	valid := []struct {
		name string
		raw  string
		want int64
	}{
		{name: "zero", raw: "0", want: 0},
		{name: "positive", raw: "42", want: 42},
		{name: "negative", raw: "-7", want: -7},
		{name: "leading plus", raw: "+8", want: 8},
		{name: "leading zeros", raw: "00042", want: 42},
		{name: "max", raw: "9223372036854775807", want: math.MaxInt64},
		{name: "min", raw: "-9223372036854775808", want: math.MinInt64},
	}
	for _, tc := range valid {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			got, err := DecodeInt(tc.raw)
			if err != nil {
				t.Fatalf("DecodeInt(%q) error = %v, want %v", tc.raw, err, tc.want)
			}
			if got != tc.want {
				t.Errorf("DecodeInt(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}

	invalid := []struct {
		name string
		raw  string
	}{
		{name: "empty", raw: ""},
		{name: "letters", raw: "12a"},
		{name: "fractional", raw: "1.5"},
		{name: "above max", raw: "9223372036854775808"},
		{name: "below min", raw: "-9223372036854775809"},
		{name: "leading space", raw: " 1"},
		{name: "trailing space", raw: "1 "},
		{name: "underscore", raw: "1_000"},
		{name: "hex", raw: "0x10"},
		{name: "sign only", raw: "-"},
	}
	for _, tc := range invalid {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if got, err := DecodeInt(tc.raw); err == nil {
				t.Errorf("DecodeInt(%q) = %v, want error", tc.raw, got)
			}
		})
	}
}

func TestDecodeDecimal(t *testing.T) {
	valid := []struct {
		name string
		raw  string
		want string
	}{
		{name: "zero", raw: "0", want: "0"},
		{name: "integer", raw: "12", want: "12"},
		{name: "plain fraction", raw: "12.34", want: "12.34"},
		{name: "half", raw: "0.5", want: "0.5"},
		{name: "negative", raw: "-2.75", want: "-2.75"},
		{name: "leading plus dropped", raw: "+3.14", want: "3.14"},
		{name: "leading and trailing zeros trimmed", raw: "001.500", want: "1.5"},
		{name: "trailing zeros trimmed", raw: "0.500", want: "0.5"},
		{name: "whole fraction dropped", raw: "100.0", want: "100"},
		{name: "negative zero normalized", raw: "-0.00", want: "0"},
		{name: "all zeros", raw: "000.000", want: "0"},
		{name: "negative fraction below one", raw: "-0.05", want: "-0.05"},
		{name: "exact long decimal", raw: "12345678901234567890.1234567890", want: "12345678901234567890.123456789"},
	}
	for _, tc := range valid {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			got, err := DecodeDecimal(tc.raw)
			if err != nil {
				t.Fatalf("DecodeDecimal(%q) error = %v, want %q", tc.raw, err, tc.want)
			}
			if got != tc.want {
				t.Errorf("DecodeDecimal(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}

	invalid := []struct {
		name string
		raw  string
	}{
		{name: "empty", raw: ""},
		{name: "dot only", raw: "."},
		{name: "minus only", raw: "-"},
		{name: "plus only", raw: "+"},
		{name: "missing integer digits", raw: ".5"},
		{name: "missing fraction digits", raw: "5."},
		{name: "second decimal point", raw: "1.2.3"},
		{name: "exponent", raw: "1e3"},
		{name: "grouping comma", raw: "1,000.5"},
		{name: "letters", raw: "abc"},
		{name: "trailing letter", raw: "12a"},
		{name: "leading space", raw: " 1.5"},
		{name: "trailing space", raw: "1.5 "},
		{name: "double sign", raw: "--1.5"},
		{name: "empty fraction between dots", raw: "1..5"},
	}
	for _, tc := range invalid {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if got, err := DecodeDecimal(tc.raw); err == nil {
				t.Errorf("DecodeDecimal(%q) = %q, want error", tc.raw, got)
			}
		})
	}
}

func TestDecodeQuotedString(t *testing.T) {
	valid := []struct {
		name string
		raw  string
		want string
	}{
		{name: "empty", raw: "\"\"", want: ""},
		{name: "plain", raw: "\"hello\"", want: "hello"},
		{name: "escaped quote", raw: "\"a\\\"b\"", want: "a\"b"},
		{name: "escaped backslash", raw: "\"a\\\\b\"", want: "a\\b"},
		{name: "escaped slash", raw: "\"a\\/b\"", want: "a/b"},
		{name: "newline escape", raw: "\"a\\nb\"", want: "a\nb"},
		{name: "carriage return escape", raw: "\"a\\rb\"", want: "a\rb"},
		{name: "tab escape", raw: "\"a\\tb\"", want: "a\tb"},
		{name: "backspace escape", raw: "\"a\\bb\"", want: "a\bb"},
		{name: "form feed escape", raw: "\"a\\fb\"", want: "a\fb"},
		{name: "unicode escape", raw: "\"\\u0041\"", want: "A"},
		{name: "unicode escape accented", raw: "\"\\u00e9\"", want: "é"},
		{name: "unicode escape uppercase hex", raw: "\"\\u00E9\"", want: "é"},
		{name: "surrogate pair", raw: "\"\\uD83D\\uDE00\"", want: "\U0001F600"},
		{name: "surrogate pair with suffix", raw: "\"\\uD83D\\uDE00x\"", want: "\U0001F600x"},
		{name: "escaped nul", raw: "\"\\u0000\"", want: "\x00"},
		{name: "literal unicode", raw: "\"héllo \U0001F600\"", want: "héllo \U0001F600"},
		{name: "trailing escaped backslash", raw: "\"a\\\\\"", want: "a\\"},
	}
	for _, tc := range valid {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			got, err := DecodeQuotedString(tc.raw)
			if err != nil {
				t.Fatalf("DecodeQuotedString(%q) error = %v, want %q", tc.raw, err, tc.want)
			}
			if got != tc.want {
				t.Errorf("DecodeQuotedString(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}

	invalid := []struct {
		name string
		raw  string
	}{
		{name: "empty input", raw: ""},
		{name: "single quote char", raw: "\""},
		{name: "no quotes", raw: "abc"},
		{name: "missing closing quote", raw: "\"abc"},
		{name: "missing opening quote", raw: "abc\""},
		{name: "escaped quote is not closing", raw: "\"a\\\""},
		{name: "unknown escape q", raw: "\"a\\qb\""},
		{name: "unknown escape single quote", raw: "\"a\\'b\""},
		{name: "unknown escape zero", raw: "\"a\\0b\""},
		{name: "short unicode escape", raw: "\"\\u12\""},
		{name: "non hex unicode escape", raw: "\"\\u12G4\""},
		{name: "lone high surrogate", raw: "\"\\uD800\""},
		{name: "lone low surrogate", raw: "\"\\uDC00\""},
		{name: "high surrogate then non low", raw: "\"\\uD800\\u0041\""},
		{name: "high surrogate then plain char", raw: "\"\\uD800x\""},
		{name: "unescaped interior quote", raw: "\"a\"b\""},
		{name: "characters after closing quote", raw: "\"a\" b"},
		{name: "literal newline", raw: "\"a\nb\""},
		{name: "literal tab", raw: "\"a\tb\""},
		{name: "trailing backslash", raw: "\"abc\\"},
		{name: "invalid utf8", raw: "\"\xff\""},
	}
	for _, tc := range invalid {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if got, err := DecodeQuotedString(tc.raw); err == nil {
				t.Errorf("DecodeQuotedString(%q) = %q, want error", tc.raw, got)
			}
		})
	}
}

func TestDecodeRawCommand(t *testing.T) {
	valid := []struct {
		name string
		raw  string
		want string
	}{
		{name: "empty", raw: "``", want: ""},
		{name: "simple", raw: "`ls -la`", want: "ls -la"},
		{name: "dollar variable not interpolated", raw: "`echo $HOME`", want: "echo $HOME"},
		{name: "dollar brace not interpolated", raw: "`echo ${USER}`", want: "echo ${USER}"},
		{name: "quotes and backslash preserved", raw: "`echo \"hi\" \\n`", want: "echo \"hi\" \\n"},
		{name: "pipe preserved", raw: "`cat file | grep x`", want: "cat file | grep x"},
		{name: "multiline body preserved", raw: "`echo one\necho two`", want: "echo one\necho two"},
	}
	for _, tc := range valid {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			got, err := DecodeRawCommand(tc.raw)
			if err != nil {
				t.Fatalf("DecodeRawCommand(%q) error = %v, want %q", tc.raw, err, tc.want)
			}
			if got != tc.want {
				t.Errorf("DecodeRawCommand(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}

	invalid := []struct {
		name string
		raw  string
	}{
		{name: "empty input", raw: ""},
		{name: "single backtick", raw: "`"},
		{name: "missing closing backtick", raw: "`abc"},
		{name: "missing opening backtick", raw: "abc`"},
		{name: "no backticks", raw: "abc"},
		{name: "interior backtick", raw: "`a`b`"},
		{name: "characters after closing backtick", raw: "`a` "},
		{name: "prefix before opening backtick", raw: "x`a`"},
	}
	for _, tc := range invalid {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if got, err := DecodeRawCommand(tc.raw); err == nil {
				t.Errorf("DecodeRawCommand(%q) = %q, want error", tc.raw, got)
			}
		})
	}
}

func TestDecodeMultilineString(t *testing.T) {
	valid := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "empty",
			raw:  "\"\"\"\"\"\"",
			want: "",
		},
		{
			name: "single line no opening newline",
			raw:  "\"\"\"hello\"\"\"",
			want: "hello",
		},
		{
			name: "opening newline closing on last content line",
			raw:  "\"\"\"\nhello\"\"\"",
			want: "hello",
		},
		{
			name: "basic spaces dedent",
			raw:  "\"\"\"\n  hello\n  world\n\"\"\"",
			want: "hello\nworld",
		},
		{
			name: "closing delimiter indented",
			raw:  "\"\"\"\n    hello\n      world\n    \"\"\"",
			want: "hello\n  world",
		},
		{
			name: "closing delimiter at column zero",
			raw:  "\"\"\"\n  hello\n\"\"\"",
			want: "hello",
		},
		{
			name: "empty line preserved",
			raw:  "\"\"\"\n  hello\n\n  world\n\"\"\"",
			want: "hello\n\nworld",
		},
		{
			name: "blank line with common indentation becomes empty",
			raw:  "\"\"\"\n  hello\n  \n  world\n\"\"\"",
			want: "hello\n\nworld",
		},
		{
			name: "blank line with less indentation becomes empty",
			raw:  "\"\"\"\n  hello\n \n  world\n\"\"\"",
			want: "hello\n\nworld",
		},
		{
			name: "tab dedent",
			raw:  "\"\"\"\n\thello\n\t\tworld\n\t\"\"\"",
			want: "hello\n\tworld",
		},
		{
			name: "least indented line sets dedent",
			raw:  "\"\"\"\n    hello\n  world\n    again\n\"\"\"",
			want: "  hello\nworld\n  again",
		},
		{
			name: "interior whitespace preserved",
			raw:  "\"\"\"\n  hello   world  \n  indented  line\n\"\"\"",
			want: "hello   world  \nindented  line",
		},
		{
			name: "crlf line endings normalized",
			raw:  "\"\"\"\r\n  hello\r\n  world\r\n\"\"\"",
			want: "hello\nworld",
		},
		{
			name: "crlf closing indentation",
			raw:  "\"\"\"\r\n  hello\r\n  \"\"\"",
			want: "hello",
		},
		{
			name: "no indentation",
			raw:  "\"\"\"\nhello\nworld\n\"\"\"",
			want: "hello\nworld",
		},
		{
			name: "trailing blank line preserved",
			raw:  "\"\"\"\nhello\n\n\"\"\"",
			want: "hello\n",
		},
		{
			name: "only opening newline and closing indent",
			raw:  "\"\"\"\n   \"\"\"",
			want: "",
		},
	}
	for _, tc := range valid {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			got, err := DecodeMultilineString(tc.raw)
			if err != nil {
				t.Fatalf("DecodeMultilineString(%q) error = %v, want %q", tc.raw, err, tc.want)
			}
			if got != tc.want {
				t.Errorf("DecodeMultilineString(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}

	invalid := []struct {
		name string
		raw  string
	}{
		{name: "empty input", raw: ""},
		{name: "two quotes", raw: "\"\""},
		{name: "three quotes", raw: "\"\"\""},
		{name: "four quotes", raw: "\"\"\"\""},
		{name: "five quotes", raw: "\"\"\"\"\""},
		{name: "regular quoted string", raw: "\"hello\""},
		{name: "missing closing delimiter", raw: "\"\"\"abc"},
		{name: "missing opening delimiter", raw: "abc\"\"\""},
		{name: "only two closing quotes", raw: "\"\"\"abc\"\""},
		{name: "trailing character", raw: "\"\"\"abc\"\"\"x"},
		{name: "leading character", raw: "x\"\"\"abc\"\"\""},
	}
	for _, tc := range invalid {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if got, err := DecodeMultilineString(tc.raw); err == nil {
				t.Errorf("DecodeMultilineString(%q) = %q, want error", tc.raw, got)
			}
		})
	}
}

func TestIdentExprString(t *testing.T) {
	tests := []struct {
		name  string
		parts []string
		want  string
	}{
		{name: "empty", parts: nil, want: ""},
		{name: "single", parts: []string{"stage"}, want: "stage"},
		{name: "dotted", parts: []string{"a", "b", "c"}, want: "a.b.c"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := (IdentExpr{Parts: tc.parts}).String(); got != tc.want {
				t.Errorf("IdentExpr{%v}.String() = %q, want %q", tc.parts, got, tc.want)
			}
			// Pointer form must expose String as well.
			if got := (&IdentExpr{Parts: tc.parts}).String(); got != tc.want {
				t.Errorf("(&IdentExpr{%v}).String() = %q, want %q", tc.parts, got, tc.want)
			}
		})
	}
}

func TestDurationLiteralDuration(t *testing.T) {
	tests := []struct {
		name    string
		literal DurationLiteral
		want    time.Duration
		wantErr bool
	}{
		{name: "decodes raw", literal: DurationLiteral{Kind: LitDuration, Raw: "250ms"}, want: 250 * time.Millisecond},
		{name: "decodes raw days", literal: DurationLiteral{Raw: "7d"}, want: 7 * 24 * time.Hour},
		{name: "falls back to value", literal: DurationLiteral{Value: 2 * time.Second}, want: 2 * time.Second},
		{name: "raw takes precedence", literal: DurationLiteral{Raw: "1s", Value: 9 * time.Second}, want: time.Second},
		{name: "invalid raw", literal: DurationLiteral{Raw: "5mx"}, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.literal.Duration()
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Duration() = %v, want error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("Duration() error = %v, want %v", err, tc.want)
			}
			if got != tc.want {
				t.Errorf("Duration() = %v, want %v", got, tc.want)
			}
			if tc.literal.Raw != "" && tc.literal.String() != tc.literal.Raw {
				t.Errorf("String() = %q, want raw %q", tc.literal.String(), tc.literal.Raw)
			}
		})
	}
}

func TestASTNodesCompose(t *testing.T) {
	retry := &RetryClause{
		Count:    3,
		Backoff:  &DurationLiteral{Kind: LitDuration, Raw: "250ms"},
		Fallback: &CallExpr{Callee: "fallback"},
	}
	pipe := &PipeExpr{
		Head: &IdentExpr{Parts: []string{"build"}},
		Steps: []PipeStep{
			{Targets: []PipeNode{&CallExpr{Callee: "join"}}},
			{Targets: []PipeNode{
				&CallExpr{Callee: "test"},
				&BlockExpr{Kind: "parallel", Label: "checks"},
			}},
		},
	}
	file := &File{
		Path: "pipeline.eus",
		Items: []Item{
			&UseDecl{Provider: "aws", Alias: "aws"},
			&TargetDecl{Target: "eusocia-ir-json"},
			&ParamDecl{Name: "region", Type: TypeExpr{Name: "string"}},
			&LetDecl{Name: "x", Value: &LiteralExpr{Kind: LitInt, Raw: "42"}},
			&Attribute{Name: "yield", Value: &IdentExpr{Parts: []string{"result"}}},
			&YieldStmt{Value: &LiteralExpr{Kind: LitBool, Raw: "true"}},
			retry,
			&FnDecl{Name: "check", Body: &BlockExpr{Kind: "stage", Label: "check"}},
			&TemplateDecl{Name: "deploy", Params: []ParamSpec{{Name: "env", Type: TypeExpr{Name: "string"}}}},
			&ForDecl{Binding: "item", Collection: &ListExpr{Elements: []Expr{&LiteralExpr{Kind: LitInt, Raw: "1"}}}},
			&DefaultsDecl{Kind: "retry"},
			&AfterClause{Deps: []string{"build"}},
			pipe,
			&LoopExpr{Label: "poll", Condition: &LiteralExpr{Kind: LitBool, Raw: "true"}},
		},
	}

	if file.Path != "pipeline.eus" {
		t.Errorf("File.Path = %q, want %q", file.Path, "pipeline.eus")
	}
	if len(file.Items) != 14 {
		t.Fatalf("len(File.Items) = %d, want 14", len(file.Items))
	}
	if retry.Count != 3 || retry.Backoff == nil || retry.Fallback == nil {
		t.Fatalf("unexpected RetryClause: %+v", retry)
	}
	if d, err := retry.Backoff.Duration(); err != nil || d != 250*time.Millisecond {
		t.Errorf("RetryClause.Backoff.Duration() = %v, %v; want 250ms, nil", d, err)
	}
	if len(pipe.Steps) != 2 {
		t.Fatalf("len(PipeExpr.Steps) = %d, want 2", len(pipe.Steps))
	}
	if got := len(pipe.Steps[0].Targets); got != 1 {
		t.Errorf("single-target step has %d targets, want 1", got)
	}
	if got := len(pipe.Steps[1].Targets); got != 2 {
		t.Errorf("fan-out step has %d targets, want 2", got)
	}
	head, ok := pipe.Head.(*IdentExpr)
	if !ok {
		t.Fatalf("PipeExpr.Head has type %T, want *IdentExpr", pipe.Head)
	}
	if got := head.String(); got != "build" {
		t.Errorf("PipeExpr.Head.String() = %q, want %q", got, "build")
	}
	// Step-like nodes are usable as both items and expressions.
	var asItem Item = pipe
	var asExpr Expr = pipe
	if asItem == nil || asExpr == nil {
		t.Error("PipeExpr must implement both Item and Expr")
	}
}

func TestLiteralKindString(t *testing.T) {
	kinds := []LiteralKind{
		LitBool, LitNull, LitInt, LitDecimal, LitDuration,
		LitByteSize, LitMoney, LitString, LitMultilineString, LitRawMultilineString, LitHeredoc, LitRawCommand,
	}
	seen := make(map[string]LiteralKind, len(kinds))
	for _, kind := range kinds {
		name := kind.String()
		if name == "" {
			t.Errorf("LiteralKind(%d).String() is empty", int(kind))
			continue
		}
		if prev, dup := seen[name]; dup {
			t.Errorf("LiteralKind %v and %v both stringify to %q", prev, kind, name)
		}
		seen[name] = kind
	}
	if got := LiteralKind(999).String(); got != "unknown" {
		t.Errorf("LiteralKind(999).String() = %q, want %q", got, "unknown")
	}
}

func TestDecodeRawMultilineAndHeredoc(t *testing.T) {
	rawTriple := "r\"\"\"\n    first \\n line\n      second \\t line\n    \"\"\""
	gotTriple, err := DecodeRawMultilineString(rawTriple)
	if err != nil {
		t.Fatalf("DecodeRawMultilineString: %v", err)
	}
	wantTriple := "first \\n line\n  second \\t line"
	if gotTriple != wantTriple {
		t.Fatalf("DecodeRawMultilineString = %q, want %q", gotTriple, wantTriple)
	}

	dedentedHeredoc := "<<-EOF\n    hello 'world'\n      indented \\n line\n  EOF"
	gotHeredoc, err := DecodeHeredoc(dedentedHeredoc)
	if err != nil {
		t.Fatalf("DecodeHeredoc(<<-EOF): %v", err)
	}
	wantHeredoc := "hello 'world'\n  indented \\n line"
	if gotHeredoc != wantHeredoc {
		t.Fatalf("DecodeHeredoc(<<-EOF) = %q, want %q", gotHeredoc, wantHeredoc)
	}

	rawHeredoc := "<<MARKER\r\n  keep indent\r\nMARKER"
	gotRaw, err := DecodeHeredoc(rawHeredoc)
	if err != nil {
		t.Fatalf("DecodeHeredoc(<<MARKER): %v", err)
	}
	if gotRaw != "  keep indent" {
		t.Fatalf("DecodeHeredoc(<<MARKER) = %q, want %q", gotRaw, "  keep indent")
	}

	if _, err := DecodeHeredoc("'single quoted'"); err == nil {
		t.Fatal("expected DecodeHeredoc to reject literal single-quoted strings")
	}
}
