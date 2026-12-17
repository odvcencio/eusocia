//go:build reeve

package compiler

import (
	"strings"
	"testing"
)

func TestReevePerformance_sanitizeSegment(t *testing.T) {
	ref := strings.NewReplacer(" ", "_", "/", "_", "\\", "_")
	for _, label := range []string{"", "root", "a/b c\\d", "\xff/a", "🐝 go", "\tfoo", "..", "a//b"} {
		if got := sanitizeSegment(label); got != ref.Replace(label) {
			t.Fatalf("invalid sanitized segment for %q", label)
		}
	}
	var got string
	n := testing.AllocsPerRun(100, func() { got = sanitizeSegment("build-linux_amd64") })
	if got != "build-linux_amd64" || n != 0 {
		t.Fatalf("reeve: Avoid allocating for ordinary unchanged step labels. Preserve every byte except spaces, slash and backslash, replacing each with underscore. Use only strings package functions such as strings.ContainsAny and strings.ReplaceAll, no method calls. Measured %.0f allocations per unchanged label, want zero.", n)
	}
}
