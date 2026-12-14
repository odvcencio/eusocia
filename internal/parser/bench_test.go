package parser

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/odvcencio/eusocia"
)

// BenchmarkParsePerfSwarm measures warm parsing of the perf example
// through the shared parser pool.
func BenchmarkParsePerfSwarm(b *testing.B) {
	src, err := os.ReadFile(filepath.Join("..", "..", "testdata", "examples", "perf.eus"))
	if err != nil {
		b.Fatalf("read perf.eus: %v", err)
	}

	// Warm up the shared language and parser pool before timing.
	warm, err := Parse("perf.eus", src)
	if err != nil {
		b.Fatalf("warm Parse: %v", err)
	}
	if len(warm.Diagnostics) != 0 {
		b.Fatalf("warm parse produced diagnostics: %v", warm.Diagnostics)
	}
	warm.Close()

	b.ReportAllocs()
	b.SetBytes(int64(len(src)))
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		result, err := Parse("perf.eus", src)
		if err != nil {
			b.Fatalf("Parse: %v", err)
		}
		if eusocia.HasErrors(result.Diagnostics) {
			b.Fatalf("unexpected diagnostics: %v", result.Diagnostics)
		}
		result.Close()
	}
}
