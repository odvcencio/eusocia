package parser

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/odvcencio/eusocia"
)

// FuzzParse asserts that parsing arbitrary input never panics, respects
// the size bound, and produces only in-bounds diagnostics.
func FuzzParse(f *testing.F) {
	for _, name := range []string{"perf.eus", "release.eus"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "examples", name))
		if err != nil {
			f.Fatalf("read seed %s: %v", name, err)
		}
		f.Add(data)
	}
	f.Add([]byte(""))
	f.Add([]byte("swarm \"x\" {"))
	f.Add([]byte("stage \"x\" {\n  model =\n}\n"))
	f.Add([]byte("stage \"x\" {\n  model = = \n}\n"))
	f.Add([]byte("\x00\xff\xfe garbage {{{ @@@"))
	f.Add([]byte("}}}}}\n\x00 stage \"unterminated"))

	f.Fuzz(func(t *testing.T, src []byte) {
		result, err := Parse("fuzz.eus", src)
		if len(src) > MaxSourceBytes {
			if err == nil {
				if result != nil {
					result.Close()
				}
				t.Fatalf("expected oversize input (%d bytes) to be rejected", len(src))
			}
			return
		}
		if err != nil {
			t.Fatalf("Parse(%d bytes) returned error: %v", len(src), err)
		}
		if result == nil {
			t.Fatal("Parse returned nil result without error")
		}
		defer result.Close()

		if result.Tree == nil {
			t.Fatal("Parse returned result with nil Tree")
		}
		if result.Language == nil {
			t.Fatal("Parse returned result with nil Language")
		}
		if len(result.Source) != len(src) {
			t.Fatalf("Result.Source length = %d, want %d", len(result.Source), len(src))
		}
		if len(result.Diagnostics) > maxDiagnostics {
			t.Fatalf("Parse produced %d diagnostics, exceeding bound %d", len(result.Diagnostics), maxDiagnostics)
		}
		for _, d := range result.Diagnostics {
			if d.Code != CodeErrorNode && d.Code != CodeMissingNode {
				t.Errorf("unexpected diagnostic code %q", d.Code)
			}
			if d.Severity != eusocia.SeverityError {
				t.Errorf("diagnostic severity = %q, want %q", d.Severity, eusocia.SeverityError)
			}
			span := d.Primary
			if span.File != "fuzz.eus" {
				t.Errorf("diagnostic file = %q, want %q", span.File, "fuzz.eus")
			}
			if span.StartByte > span.EndByte || int(span.EndByte) > len(src) {
				t.Errorf("byte span [%d,%d] out of bounds for %d-byte source", span.StartByte, span.EndByte, len(src))
			}
			if span.StartLine < 1 || span.StartCol < 1 || span.EndLine < span.StartLine {
				t.Errorf("invalid line/col span: %+v", span)
			}
		}
		if eusocia.HasErrors(result.Diagnostics) && len(result.Diagnostics) == 0 {
			t.Fatal("HasErrors inconsistency")
		}
	})
}
