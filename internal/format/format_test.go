package format

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/internal/parser"
)

// exampleFiles returns every .eus fixture under testdata/examples.
func exampleFiles(t *testing.T) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join("..", "..", "testdata", "examples", "*.eus"))
	if err != nil {
		t.Fatalf("glob examples: %v", err)
	}
	if len(matches) != 7 {
		t.Fatalf("expected 7 example fixtures, glob found %d: %v", len(matches), matches)
	}
	sort.Strings(matches)
	return matches
}

func readExample(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read example %s: %v", path, err)
	}
	return data
}

func formatOrFail(t *testing.T, src string) string {
	t.Helper()
	out, err := Format([]byte(src))
	if err != nil {
		t.Fatalf("Format(%q): %v", src, err)
	}
	return string(out)
}

// assertIdempotent checks Format(Format(x)) == Format(x).
func assertIdempotent(t *testing.T, label, formatted string) {
	t.Helper()
	again, err := Format([]byte(formatted))
	if err != nil {
		t.Fatalf("%s: re-format of formatted output: %v\nformatted:\n%s", label, err, formatted)
	}
	if string(again) != formatted {
		t.Fatalf("%s: not idempotent\nfirst:\n%q\nsecond:\n%q", label, formatted, string(again))
	}
}

// assertReparsesCleanly checks the formatted output parses with zero
// error diagnostics via internal/parser.Parse.
func assertReparsesCleanly(t *testing.T, label, formatted string) {
	t.Helper()
	res, err := parser.Parse("<format>", []byte(formatted))
	if err != nil {
		t.Fatalf("%s: re-parse: %v", label, err)
	}
	defer res.Close()
	if eusocia.HasErrors(res.Diagnostics) {
		parts := make([]string, 0, len(res.Diagnostics))
		for _, d := range res.Diagnostics {
			parts = append(parts, d.Format())
		}
		t.Fatalf("%s: formatted output has parse errors: %s\nformatted:\n%s",
			label, strings.Join(parts, "; "), formatted)
	}
}

func TestFormatCompoundUnitsAndTrailingCommas(t *testing.T) {
	const src = "fn ready(x:list<string,>,)->bool=true\nexec \"check\"{timeout=1m0.5s retry 2 backoff 1.25s}"
	got := formatOrFail(t, src)
	assertIdempotent(t, "durations", got)
	assertReparsesCleanly(t, "durations", got)
	for _, want := range []string{"list<string,>,)", "timeout = 1m0.5s", "backoff 1.25s"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
}

func TestFormatExamplesIdempotent(t *testing.T) {
	for _, path := range exampleFiles(t) {
		path := path
		t.Run(filepath.Base(path), func(t *testing.T) {
			src := readExample(t, path)

			formatted, err := Format(src)
			if err != nil {
				t.Fatalf("Format: %v", err)
			}
			if !bytes.HasSuffix(formatted, []byte("\n")) || bytes.HasSuffix(formatted, []byte("\n\n")) {
				t.Fatalf("formatted output must end with exactly one newline:\n%q", string(formatted))
			}

			// Idempotency: Format(Format(x)) == Format(x).
			again, err := Format(formatted)
			if err != nil {
				t.Fatalf("second Format: %v", err)
			}
			if !bytes.Equal(again, formatted) {
				t.Fatalf("not idempotent\nfirst:\n%s\nsecond:\n%s", formatted, again)
			}

			// Every formatted output must re-parse with zero errors.
			assertReparsesCleanly(t, path, string(formatted))

			// Formatted output must report clean via Check.
			clean, err := Check(formatted)
			if err != nil {
				t.Fatalf("Check(formatted): %v", err)
			}
			if !clean {
				t.Fatalf("Check(formatted) = false, want true\nformatted:\n%s", formatted)
			}
		})
	}
}

func TestFormatCommentPreservation(t *testing.T) {
	src := "# top comment\n" +
		"swarm \"x\" {\n" +
		"  # inside comment\n" +
		"  stage \"y\" {\n" +
		"    model = \"a\" // trailing comment\n" +
		"  }\n" +
		"}\n" +
		"// bottom comment\n"

	formatted := formatOrFail(t, src)

	for _, comment := range []string{
		"# top comment",
		"# inside comment",
		"// trailing comment",
		"// bottom comment",
	} {
		if !strings.Contains(formatted, comment) {
			t.Errorf("formatted output lost comment %q:\n%s", comment, formatted)
		}
	}
	// A trailing comment stays on its statement's line.
	if !strings.Contains(formatted, "model = \"a\" // trailing comment") {
		t.Errorf("trailing comment moved off its line:\n%s", formatted)
	}
	if formatted != src {
		t.Errorf("already-canonical commented source changed:\ngot:\n%s\nwant:\n%s", formatted, src)
	}
	assertIdempotent(t, "comments", formatted)
	assertReparsesCleanly(t, "comments", formatted)

	// Comments in messy positions are preserved too, even when the
	// surrounding spacing/indentation is normalized.
	messy := "# head\nswarm \"x\"{ # after brace\nstage \"y\"{model=\"a\"} // after stage\n# own line\n}\n# tail"
	formatted = formatOrFail(t, messy)
	for _, comment := range []string{"# head", "# after brace", "// after stage", "# own line", "# tail"} {
		if !strings.Contains(formatted, comment) {
			t.Errorf("messy: formatted output lost comment %q:\n%s", comment, formatted)
		}
		if strings.Count(formatted, comment) != 1 {
			t.Errorf("messy: comment %q occurs %d times, want 1:\n%s", comment, strings.Count(formatted, comment), formatted)
		}
	}
	assertIdempotent(t, "messy comments", formatted)
	assertReparsesCleanly(t, "messy comments", formatted)
}

func TestFormatMessySpacingAndIndentation(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "block indentation, equals, comma spacing, blank collapsing",
			src: "swarm    \"x\"{\n" +
				"        stage \"y\"{model=\"a\"\n" +
				"argv=[\"go\",\"test\",    \"./...\"]\n" +
				"}\n" +
				"\n\n\n" +
				"  retry   2\n" +
				"}\n",
			want: "swarm \"x\" {\n" +
				"  stage \"y\" {\n" +
				"    model = \"a\"\n" +
				"    argv = [\"go\", \"test\", \"./...\"]\n" +
				"  }\n" +
				"\n" +
				"  retry 2\n" +
				"}\n",
		},
		{
			name: "colon, arrow and record spacing",
			src:  "param owner:string=\"m31labs\"\nfn ready(repo:string)->bool=repo!=\"\"&&repo!=\"x\"\nlet tags={team=\"platform\",env=\"ci\"}\n",
			want: "param owner: string = \"m31labs\"\nfn ready(repo: string) -> bool = repo != \"\" && repo != \"x\"\nlet tags = { team = \"platform\", env = \"ci\" }\n",
		},
		{
			name: "binary and comparison operators",
			src:  "stage \"x\" {\nvalue=a==b||c!=d&&e<f||g<=h&&i>j||k>=l\n}\n",
			want: "stage \"x\" {\n  value = a == b || c != d && e < f || g <= h && i > j || k >= l\n}\n",
		},
		{
			name: "pipe spacing, fan-out commas, call arguments",
			src:  "let y=foo|>bar(1,2)|>[baz,qux]\n",
			want: "let y = foo |> bar(1, 2) |> [baz, qux]\n",
		},
		{
			name: "after clause comma spacing",
			src:  "after a,b,c\n",
			want: "after a, b, c\n",
		},
		{
			name: "generic type spacing",
			src:  "param p:map<string,list<int>>=x\n",
			want: "param p: map<string, list<int>> = x\n",
		},
		{
			name: "named arguments and qualified names",
			src:  "stage \"x\" {\nscatter \"s\"(max=8,from=scope.slices){}\n}\n",
			want: "stage \"x\" {\n  scatter \"s\"(max = 8, from = scope.slices) {}\n}\n",
		},
		{
			name: "blank line collapsing and trailing newline",
			src:  "use rust\n\n\n\nuse py",
			want: "use rust\n\nuse py\n",
		},
		{
			name: "items crammed on one line get their own lines",
			src:  "swarm \"x\"{stage \"y\"{retry 2}stage \"z\"{retry 3}}",
			want: "swarm \"x\" {\n  stage \"y\" {\n    retry 2\n  }\n  stage \"z\" {\n    retry 3\n  }\n}\n",
		},
		{
			name: "tabs and stray trailing spaces",
			src:  "stage \"x\" {\n\t\tmodel = \"a\"   \n}\n",
			want: "stage \"x\" {\n  model = \"a\"\n}\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := formatOrFail(t, tc.src)
			if got != tc.want {
				t.Fatalf("Format mismatch\n got: %q\nwant: %q", got, tc.want)
			}
			assertIdempotent(t, tc.name, got)
			assertReparsesCleanly(t, tc.name, got)
		})
	}
}

func TestFormatMultilineStringUntouched(t *testing.T) {
	multiline := "\"\"\"first  line\n" +
		"    indented   preserved with   spaces\n" +
		"last line" + string([]rune{34, 34, 34})
	// The multiline_string is the only attribute in its block: the
	// underlying parser rejects a sibling regular string attribute in
	// the same block (a following attribute, or one preceding it).
	src := "stage \"x\" {\n" +
		"  notes = " + multiline + "\n" +
		"}\n"

	formatted := formatOrFail(t, src)
	if !strings.Contains(formatted, multiline) {
		t.Fatalf("multiline_string contents altered:\ngot:  %q\nwant substring: %q", formatted, multiline)
	}
	if formatted != src {
		t.Fatalf("canonical multiline source changed:\n got: %q\nwant: %q", formatted, src)
	}
	assertIdempotent(t, "multiline string", formatted)
	assertReparsesCleanly(t, "multiline string", formatted)
}

func TestFormatRawCommandUntouched(t *testing.T) {
	raw := "`go  test   ./...  -race`"
	src := "stage \"x\" {\n" +
		"  command = " + raw + "\n" +
		"}\n"

	formatted := formatOrFail(t, src)
	if !strings.Contains(formatted, raw) {
		t.Fatalf("raw_command contents altered:\ngot:  %q\nwant substring: %q", formatted, raw)
	}
	if formatted != src {
		t.Fatalf("canonical raw_command source changed:\n got: %q\nwant: %q", formatted, src)
	}
	assertIdempotent(t, "raw command", formatted)
	assertReparsesCleanly(t, "raw command", formatted)

	// A raw command spanning lines keeps its interior byte-for-byte.
	rawMulti := "`echo  a\necho   b`"
	src = "stage \"x\" {\n  command = " + rawMulti + "\n}\n"
	formatted = formatOrFail(t, src)
	if !strings.Contains(formatted, rawMulti) {
		t.Fatalf("multi-line raw_command contents altered:\ngot: %q", formatted)
	}
	if formatted != src {
		t.Fatalf("multi-line raw_command source changed:\n got: %q\nwant: %q", formatted, src)
	}
	assertIdempotent(t, "multi-line raw command", formatted)
	assertReparsesCleanly(t, "multi-line raw command", formatted)
}

func TestFormatCheck(t *testing.T) {
	messy := "let   x={a=1,b=2}"
	formatted := formatOrFail(t, messy)
	if formatted != "let x = { a = 1, b = 2 }\n" {
		t.Fatalf("unexpected formatted output: %q", formatted)
	}

	clean, err := Check([]byte(formatted))
	if err != nil {
		t.Fatalf("Check(formatted): %v", err)
	}
	if !clean {
		t.Fatal("Check(formatted) = false, want true")
	}

	clean, err = Check([]byte(messy))
	if err != nil {
		t.Fatalf("Check(messy): %v", err)
	}
	if clean {
		t.Fatal("Check(messy) = true, want false")
	}

	// Missing trailing newline alone means unformatted.
	clean, err = Check([]byte(strings.TrimSuffix(formatted, "\n")))
	if err != nil {
		t.Fatalf("Check(no trailing newline): %v", err)
	}
	if clean {
		t.Fatal("Check(output without trailing newline) = true, want false")
	}

	// Empty source formats to a single newline.
	if got := formatOrFail(t, ""); got != "\n" {
		t.Fatalf("Format(empty) = %q, want %q", got, "\n")
	}
	if clean, err := Check([]byte("\n")); err != nil || !clean {
		t.Fatalf("Check(newline) = %v, %v; want true, nil", clean, err)
	}
	if clean, err := Check(nil); err != nil || clean {
		t.Fatalf("Check(nil) = %v, %v; want false, nil", clean, err)
	}
}

func TestFormatSyntaxErrorRejection(t *testing.T) {
	cases := map[string]string{
		"double equals":        "stage \"x\" {\n  model = = \n}\n",
		"extra closing":        "stage \"x\" {}\n}\n",
		"stray tokens":         "swarm \"x\" {\n  @@@ \n}\n",
		"missing rhs":          "stage \"x\" {\n  model =\n}\n",
		"unclosed outer":       "swarm \"x\" {\n  stage \"y\" {\n    retry 2\n  }\n",
		"unclosed top":         "lifecycle {\n  version = \"2026.12\"\n",
		"garbage at top level": "@@@\n",
	}
	for label, src := range cases {
		t.Run(label, func(t *testing.T) {
			// Sanity: the parser really does reject this input, so
			// the formatter must too.
			res, err := parser.Parse("<format>", []byte(src))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if !eusocia.HasErrors(res.Diagnostics) {
				res.Close()
				t.Fatalf("test input %q unexpectedly parses cleanly", src)
			}
			res.Close()

			out, err := Format([]byte(src))
			if err == nil {
				t.Fatalf("Format(%q) succeeded with %q, want syntax error", src, string(out))
			}
			if len(out) != 0 {
				t.Fatalf("Format returned %q alongside error, want no output", string(out))
			}
			if !strings.Contains(err.Error(), "<format>") {
				t.Errorf("error %q does not mention the %q source name", err.Error(), "<format>")
			}
			if !strings.Contains(err.Error(), "EUS1001") && !strings.Contains(err.Error(), "EUS1002") {
				t.Errorf("error %q does not carry a syntax diagnostic code", err.Error())
			}

			clean, err := Check([]byte(src))
			if err == nil {
				t.Fatal("Check succeeded on broken syntax, want error")
			}
			if clean {
				t.Fatal("Check(broken syntax) = true, want false")
			}
		})
	}
}

func TestFormatPreservesHeredocsRawStringsAndForEach(t *testing.T) {
	src := `for_each target in canopy.plan(path = "pkg/") {
  stage "x" {
    prompt = <<-EOF
      line one with 'quotes' and \n
    EOF
    raw = r"""
      keep \t raw
    """
  }
}
`
	out, err := Format([]byte(src))
	if err != nil {
		t.Fatalf("Format: %v", err)
	}
	if !strings.Contains(string(out), "<<-EOF\n      line one with 'quotes' and \\n\n    EOF") {
		t.Fatalf("heredoc contents altered:\n%s", string(out))
	}
	if !strings.Contains(string(out), "r\"\"\"\n      keep \\t raw\n    \"\"\"") {
		t.Fatalf("raw multiline string altered:\n%s", string(out))
	}
	assertIdempotent(t, "heredoc and for_each", string(out))
	assertReparsesCleanly(t, "heredoc and for_each", string(out))
}
