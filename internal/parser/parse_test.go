package parser

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/odvcencio/eusocia"
)

var exampleFixtures = []string{
	"perf.eus",
	"release.eus",
	"ci.eus",
	"repair.eus",
	"repositories.eus",
	"polyglot.eus",
	"sunset_example.eus",
}

func readExample(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "examples", name))
	if err != nil {
		t.Fatalf("read example %s: %v", name, err)
	}
	return data
}

func hasCode(diags []eusocia.Diagnostic, code string) bool {
	for _, d := range diags {
		if d.Code == code {
			return true
		}
	}
	return false
}

func formatDiags(diags []eusocia.Diagnostic) string {
	if len(diags) == 0 {
		return "<none>"
	}
	parts := make([]string, 0, len(diags))
	for _, d := range diags {
		parts = append(parts, d.Format())
	}
	return strings.Join(parts, "; ")
}

func TestLanguageLoaded(t *testing.T) {
	if err := LanguageLoadError(); err != nil {
		t.Fatalf("LanguageLoadError: %v", err)
	}
	if Language() == nil {
		t.Fatal("Language() returned nil")
	}
	if parserPool() == nil {
		t.Fatal("parserPool() returned nil")
	}
	// Loading is memoized: repeated calls return the same language.
	if Language() != Language() {
		t.Fatal("Language() did not return the same shared language")
	}
}

func TestParseExampleFixturesClean(t *testing.T) {
	if len(exampleFixtures) != 7 {
		t.Fatalf("expected 7 example fixtures, have %d", len(exampleFixtures))
	}
	for _, name := range exampleFixtures {
		t.Run(name, func(t *testing.T) {
			src := readExample(t, name)
			result, err := Parse(name, src)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			defer result.Close()

			if result.Tree == nil {
				t.Fatal("Parse returned result with nil Tree")
			}
			if result.Language == nil {
				t.Fatal("Parse returned result with nil Language")
			}
			if string(result.Source) != string(src) {
				t.Fatal("Result.Source does not match input source")
			}
			if len(result.Diagnostics) != 0 {
				t.Fatalf("expected zero diagnostics, got %d: %s", len(result.Diagnostics), formatDiags(result.Diagnostics))
			}
			if eusocia.HasErrors(result.Diagnostics) {
				t.Fatalf("expected HasErrors == false, got diagnostics: %s", formatDiags(result.Diagnostics))
			}
		})
	}
}

func TestParseBrokenSyntaxReportsError(t *testing.T) {
	cases := map[string]string{
		"garbage tokens":        "stage \"x\" {\n  model = = \n}\n",
		"unexpected closing":    "stage \"x\" {}\n}\n",
		"stray punctuation":     "swarm \"x\" {\n  @@@ \n}\n",
		"missing attribute rhs": "stage \"x\" {\n  model =\n}\n",
	}
	for label, src := range cases {
		t.Run(label, func(t *testing.T) {
			result, err := Parse(label+".eus", []byte(src))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			defer result.Close()

			if !eusocia.HasErrors(result.Diagnostics) {
				t.Fatalf("expected error diagnostics for broken syntax, got: %s\nsource:\n%s", formatDiags(result.Diagnostics), src)
			}
			if !hasCode(result.Diagnostics, CodeErrorNode) && !hasCode(result.Diagnostics, CodeMissingNode) {
				t.Fatalf("expected %s or %s diagnostic, got: %s", CodeErrorNode, CodeMissingNode, formatDiags(result.Diagnostics))
			}
			for _, d := range result.Diagnostics {
				if d.Primary.File != label+".eus" {
					t.Errorf("diagnostic file = %q, want %q", d.Primary.File, label+".eus")
				}
				if d.Primary.StartLine < 1 || d.Primary.StartCol < 1 {
					t.Errorf("diagnostic span not 1-based: %+v", d.Primary)
				}
				if d.Primary.EndLine < d.Primary.StartLine {
					t.Errorf("diagnostic end line before start line: %+v", d.Primary)
				}
				if d.Primary.EndByte < d.Primary.StartByte || int(d.Primary.EndByte) > len(src) {
					t.Errorf("diagnostic byte span out of bounds: %+v (source %d bytes)", d.Primary, len(src))
				}
			}
		})
	}
}

func TestParseMissingNodeDiagnostic(t *testing.T) {
	// Unclosed blocks after a complete inner item force the parser
	// to insert MISSING closing-brace nodes. (Inputs truncated
	// mid-expression instead produce ERROR nodes; those are covered
	// by TestParseErrorNodeDiagnostic.)
	cases := map[string]string{
		"unclosed stage":       "stage \"x\" {\n  retry 2\n",
		"unclosed outer swarm": "swarm \"x\" {\n  stage \"y\" {\n    retry 2\n  }\n",
		"unclosed lifecycle":   "lifecycle {\n  version = \"2026.12\"\n",
	}
	for label, src := range cases {
		t.Run(label, func(t *testing.T) {
			result, err := Parse(label+".eus", []byte(src))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			defer result.Close()
			if !hasCode(result.Diagnostics, CodeMissingNode) {
				t.Fatalf("expected %s diagnostic, got: %s\nsource:\n%s", CodeMissingNode, formatDiags(result.Diagnostics), src)
			}
			if !eusocia.HasErrors(result.Diagnostics) {
				t.Fatalf("expected HasErrors == true, got: %s", formatDiags(result.Diagnostics))
			}
		})
	}
}

func TestParseErrorNodeDiagnostic(t *testing.T) {
	cases := map[string]string{
		"double equals": "stage \"x\" {\n  model = = \n}\n",
		"stray tokens":  "swarm \"x\" {\n  @@@ \n}\n",
		"extra closing": "stage \"x\" {}\n}\n",
	}
	sawErrorNode := false
	for label, src := range cases {
		t.Run(label, func(t *testing.T) {
			result, err := Parse(label+".eus", []byte(src))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			defer result.Close()
			if hasCode(result.Diagnostics, CodeErrorNode) {
				sawErrorNode = true
			}
			if !eusocia.HasErrors(result.Diagnostics) {
				t.Fatalf("expected HasErrors == true, got: %s\nsource:\n%s", formatDiags(result.Diagnostics), src)
			}
		})
	}
	if !sawErrorNode {
		t.Fatalf("expected at least one %s diagnostic across broken-syntax cases", CodeErrorNode)
	}
}

func TestParseOversizeInput(t *testing.T) {
	src := make([]byte, MaxSourceBytes+1)
	result, err := Parse("oversize.eus", src)
	if err == nil {
		if result != nil {
			result.Close()
		}
		t.Fatal("expected error for oversize input, got nil")
	}
	if result != nil {
		result.Close()
		t.Fatal("expected nil result for oversize input")
	}
	if !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversize error = %q, want it to mention exceeding the limit", err)
	}

	// Exactly at the limit is accepted (it will not parse cleanly as
	// whitespace-only source, but it must be processed, not rejected).
	atLimit := make([]byte, MaxSourceBytes)
	for i := range atLimit {
		atLimit[i] = ' '
	}
	result, err = Parse("at-limit.eus", atLimit)
	if err != nil {
		t.Fatalf("Parse at limit: %v", err)
	}
	result.Close()
}

func TestParseEmptySource(t *testing.T) {
	result, err := Parse("empty.eus", nil)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	defer result.Close()
	if result.Tree == nil {
		t.Fatal("Parse returned result with nil Tree")
	}
	if len(result.Diagnostics) != 0 {
		t.Fatalf("expected zero diagnostics for empty source, got: %s", formatDiags(result.Diagnostics))
	}
}

func TestResultCloseIdempotent(t *testing.T) {
	result, err := Parse("x.eus", []byte("stage \"x\" {}"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	result.Close()
	if result.Tree != nil {
		t.Fatal("Close did not release Tree")
	}
	// A second Close must not panic.
	result.Close()

	var nilResult *Result
	nilResult.Close()
}

func TestParseConcurrent(t *testing.T) {
	sources := make(map[string][]byte, len(exampleFixtures))
	for _, name := range exampleFixtures {
		sources[name] = readExample(t, name)
	}
	names := exampleFixtures

	const workers = 8
	const iterations = 10

	var wg sync.WaitGroup
	errs := make(chan error, workers*iterations)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				name := names[(worker+i)%len(names)]
				result, err := Parse(name, sources[name])
				if err != nil {
					errs <- fmt.Errorf("worker %d iteration %d Parse(%s): %w", worker, i, name, err)
					continue
				}
				if len(result.Diagnostics) != 0 || eusocia.HasErrors(result.Diagnostics) {
					errs <- fmt.Errorf("worker %d iteration %d: unexpected diagnostics for %s: %s", worker, i, name, formatDiags(result.Diagnostics))
				}
				result.Close()
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestParseHeredocAndPinpointDiagnostics(t *testing.T) {
	heredocSrc := `# comment with <<-IGNORED
stage "heredoc" {
  prompt = <<-PROMPT
    line one with 'single quotes' and "double quotes"
    path: C:\repo\pkg\foo and \n literal
  PROMPT
  raw = <<RAW_BLOCK
  keep indent
    and #{not_a_comment}
RAW_BLOCK
  triple = r"""
    keep \n \t raw
  """
}
`
	res, err := Parse("heredoc.eus", []byte(heredocSrc))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	defer res.Close()
	if len(res.Diagnostics) != 0 {
		t.Fatalf("expected clean parse for heredoc & raw multiline strings, got: %s", formatDiags(res.Diagnostics))
	}
	if string(res.Source) != heredocSrc {
		t.Fatalf("Result.Source mutated during heredoc masking")
	}

	unclosed := "stage \"bad\" {\n  prompt = <<-EOF\n    hello\n}\n"
	resBad, err := Parse("unclosed.eus", []byte(unclosed))
	if err != nil {
		t.Fatalf("Parse unclosed: %v", err)
	}
	defer resBad.Close()
	if !hasCode(resBad.Diagnostics, CodeUnterminatedHeredoc) {
		t.Fatalf("expected %s for unterminated heredoc, got: %s", CodeUnterminatedHeredoc, formatDiags(resBad.Diagnostics))
	}
	if resBad.Diagnostics[0].Hint == "" {
		t.Fatalf("expected actionable hint on %s", CodeUnterminatedHeredoc)
	}

	dupLine := "stage \"x\" {\n  a = = = @ @\n  b = 'bad'\n}\n"
	resDup, err := Parse("dup.eus", []byte(dupLine))
	if err != nil {
		t.Fatalf("Parse dup: %v", err)
	}
	defer resDup.Close()
	if len(resDup.Diagnostics) > 3 {
		t.Fatalf("expected line-deduplicated diagnostics (<= 3), got %d: %s", len(resDup.Diagnostics), formatDiags(resDup.Diagnostics))
	}
	seenLines := map[uint32]int{}
	for _, d := range resDup.Diagnostics {
		seenLines[d.Primary.StartLine]++
		if seenLines[d.Primary.StartLine] > 1 {
			t.Errorf("expected at most 1 error diagnostic on line %d: %s", d.Primary.StartLine, formatDiags(resDup.Diagnostics))
		}
		if d.Hint == "" {
			t.Errorf("expected non-empty Hint on syntax diagnostic: %+v", d)
		}
		if !strings.Contains(d.Message, "line ") {
			t.Errorf("expected line number context in Message: %q", d.Message)
		}
	}
}
