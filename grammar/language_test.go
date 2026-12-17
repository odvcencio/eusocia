package grammar_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
)

var eusFence = regexp.MustCompile("(?ms)^```eus[ \\t]*\\r?\\n(.*?)^```[ \\t]*\\r?$")

func TestLanguageExamplesCompile(t *testing.T) {
	for _, docPath := range []string{
		filepath.Join("..", "docs", "language.md"),
		filepath.Join("..", "README.md"),
	} {
		t.Run(filepath.Base(docPath), func(t *testing.T) {
			markdown, err := os.ReadFile(docPath)
			if err != nil {
				t.Fatal(err)
			}

			matches := eusFence.FindAllStringSubmatchIndex(string(markdown), -1)
			if len(matches) == 0 {
				t.Fatal("found zero fenced eus examples")
			}

			for i, match := range matches {
				line := strings.Count(string(markdown[:match[0]]), "\n") + 1
				source := string(markdown[match[2]:match[3]])
				t.Run(fmt.Sprintf("%02d_line_%d", i+1, line), func(t *testing.T) {
					// Padding preserves the example's original line numbers in compiler diagnostics.
					source = strings.Repeat("\n", line) + source
					_, diagnostics, err := compile.Source(docPath, []byte(source), compile.Options{
						TargetName: "local-shell",
					})
					if err != nil || eusocia.HasErrors(diagnostics) {
						t.Errorf("%s:%d: compile failed: %v; diagnostics: %v", docPath, line, err, diagnostics)
					}
				})
			}
		})
	}
}
