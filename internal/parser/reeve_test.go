//go:build reeve

package parser

import (
	"strings"
	"testing"
)

func TestReeveLanguage_inferSyntaxHint(t *testing.T) {
	for _, closer := range []string{"]", ")", "}"} {
		hint := inferSyntaxHint("", "", closer, "", true)
		if !strings.Contains(hint, closer) || !strings.Contains(strings.ToLower(hint), "clos") {
			t.Fatalf("reeve: When missing is true and nodeType is a closing square bracket, parenthesis or brace, name the specific missing closing character in an actionable hint, including the exact symbol and the word closing. Preserve other hints. Missing %q got %q", closer, hint)
		}
	}
}
